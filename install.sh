#!/bin/sh
# Installs the SafeDep CLI for the current user on macOS and Linux. It needs no root.
#
#   curl -fsSL https://pkg.safedep.io/cli | sh
#
# The script does three things (design 6.12 of the unified SafeDep CLI spec):
#   1. It reads the tool manifest of the stable channel, picks the CLI archive for this OS and
#      architecture, downloads it from pkg.safedep.io and checks the SHA-256 that the manifest gives.
#   2. It unpacks the CLI into a temporary folder.
#   3. It runs `safedep tool install safedep` from that folder. The CLI checks the signatures and
#      writes the user tool cache, the receipt, the user link and the PATH entry.
# The script holds no PATH logic and no receipt logic. One code path in the CLI owns both.
#
# It needs curl or wget, tar with gzip, sha256sum or shasum, mktemp, uname, awk, mkdir and rm.
#
# SAFEDEP_INSTALL_BASE_URL replaces https://pkg.safedep.io for tests. It takes an https URL, or an
# http URL to 127.0.0.1 or localhost with a port.
#
# All code is in functions, and the last line calls main. A download that stops before the last
# line only defines functions or fails to parse, and runs nothing.

say() {
  printf 'safedep-install: %s\n' "$1" >&2
}

fail() {
  printf 'safedep-install: error: %s\n' "$1" >&2
  exit 1
}

has() {
  command -v "$1" >/dev/null 2>&1
}

# Sets BASE_URL and PROTO. curl gets PROTO, so a redirect cannot leave the scheme of the base URL.
resolve_base_url() {
  BASE_URL=https://pkg.safedep.io
  PROTO='=https'
  if [ -z "${SAFEDEP_INSTALL_BASE_URL:-}" ]; then
    return 0
  fi
  BASE_URL=${SAFEDEP_INSTALL_BASE_URL%/}
  port=
  case $BASE_URL in
    *[[:space:]]*) ;;
    https://?*)
      say "base URL $BASE_URL from SAFEDEP_INSTALL_BASE_URL"
      return 0
      ;;
    http://127.0.0.1:*) port=${BASE_URL#http://127.0.0.1:} ;;
    http://localhost:*) port=${BASE_URL#http://localhost:} ;;
  esac
  # Only a port may follow the host. http://127.0.0.1:1@example.com names another host.
  case $port in
    '' | *[!0-9]*) fail "SAFEDEP_INSTALL_BASE_URL must be https, or http to 127.0.0.1 or localhost with a port: $BASE_URL" ;;
  esac
  PROTO='=http'
  say "base URL $BASE_URL from SAFEDEP_INSTALL_BASE_URL"
}

# Sets PLATFORM to a key of the artifacts map of the manifest.
detect_platform() {
  os=$(uname -s) || fail "uname failed"
  arch=$(uname -m) || fail "uname failed"
  case $os in
    Linux)
      case $arch in
        x86_64 | amd64) PLATFORM=linux/amd64 ;;
        aarch64 | arm64) PLATFORM=linux/arm64 ;;
        *) fail "unsupported architecture: $os $arch. The SafeDep CLI runs on x86_64 and arm64" ;;
      esac
      ;;
    Darwin)
      # One universal archive serves Apple silicon and Intel.
      case $arch in
        x86_64 | arm64) PLATFORM=darwin/all ;;
        *) fail "unsupported architecture: $os $arch. The SafeDep CLI runs on x86_64 and arm64" ;;
      esac
      ;;
    MINGW* | MSYS* | CYGWIN*)
      fail "unsupported OS: $os. On Windows, run in PowerShell: irm https://pkg.safedep.io/cli.ps1 | iex"
      ;;
    *) fail "unsupported OS: $os. The SafeDep CLI runs on macOS, Linux and Windows" ;;
  esac
}

check_tools() {
  if has curl; then
    DOWNLOADER=curl
  elif has wget; then
    DOWNLOADER=wget
  else
    fail "install curl or wget"
  fi
  if has sha256sum; then
    HASHER=sha256sum
  elif has shasum; then
    HASHER=shasum
  else
    fail "install sha256sum or shasum"
  fi
  for tool in tar mktemp awk mkdir rm; do
    has "$tool" || fail "install $tool"
  done
}

download() {
  if [ "$DOWNLOADER" = curl ]; then
    curl --proto "$PROTO" --proto-redir "$PROTO" --tlsv1.2 --globoff -fsSL -o "$2" "$1" ||
      fail "cannot download $1"
  else
    wget -q -O "$2" "$1" || fail "cannot download $1"
  fi
}

sha256_of() {
  if [ "$HASHER" = sha256sum ]; then
    sum=$(sha256sum "$1") || fail "sha256sum failed"
  else
    sum=$(shasum -a 256 "$1") || fail "shasum failed"
  fi
  printf '%s' "${sum%% *}"
}

# Prints the string or number at a dotted path of a JSON document, such as
# tools.safedep.artifacts.linux/amd64.url. The awk program parses the whole document. It exits 2 when
# the document is not JSON, when the path occurs twice, or when the value holds an escape, and 3 when
# the path is absent. The manifest keys hold no dot, so a dotted path names one value.
json_value() {
  awk -v want="$2" '
    function bad() { exit 2 }
    function ws(   c) {
      while (i <= n) {
        c = substr(doc, i, 1)
        if (c != " " && c != "\t" && c != "\n" && c != "\r") return
        i++
      }
    }
    function str(   start, c) {
      i++
      start = i
      while (i <= n) {
        c = substr(doc, i, 1)
        if (c == "\"") { i++; return substr(doc, start, i - 1 - start) }
        if (c == "\n") bad()
        if (c == "\\") i++
        i++
      }
      bad()
    }
    function emit(path, v) {
      if (path != want) return
      if (found) bad()
      found = 1
      result = v
    }
    function value(path,   c, k) {
      ws()
      c = substr(doc, i, 1)
      if (c == "{") {
        i++
        ws()
        if (substr(doc, i, 1) == "}") { i++; return }
        for (;;) {
          ws()
          if (substr(doc, i, 1) != "\"") bad()
          k = str()
          ws()
          if (substr(doc, i, 1) != ":") bad()
          i++
          if (path == "") value(k)
          else value(path "." k)
          ws()
          c = substr(doc, i, 1)
          i++
          if (c == "}") return
          if (c != ",") bad()
        }
      }
      if (c == "[") {
        i++
        ws()
        if (substr(doc, i, 1) == "]") { i++; return }
        for (k = 0; ; k++) {
          value(path "." k)
          ws()
          c = substr(doc, i, 1)
          i++
          if (c == "]") return
          if (c != ",") bad()
        }
      }
      if (c == "\"") { emit(path, str()); return }
      if (match(substr(doc, i, 64), /^(true|false|null|-?(0|[1-9][0-9]*)(\.[0-9]+)?([eE][-+]?[0-9]+)?)/)) {
        emit(path, substr(doc, i, RLENGTH))
        i += RLENGTH
        return
      }
      bad()
    }
    { doc = doc $0 "\n" }
    END {
      n = length(doc)
      i = 1
      ws()
      if (substr(doc, i, 1) != "{") bad()
      value("")
      ws()
      if (i <= n) bad()
      if (!found) exit 3
      if (index(result, "\\")) bad()
      print result
    }
  ' "$1"
}

manifest_value() {
  if value=$(json_value "$1" "$2"); then
    printf '%s' "$value"
    return 0
  else
    rc=$?
  fi
  if [ "$rc" -eq 3 ]; then
    fail "the manifest has no $2"
  fi
  fail "the manifest is not valid JSON, or does not give one plain value for $2"
}

main() {
  set -eu
  check_tools
  detect_platform
  resolve_base_url

  tmp_root=${TMPDIR:-/tmp}
  TMP_DIR=$(mktemp -d "${tmp_root%/}/safedep-install.XXXXXX") || fail "cannot create a temporary folder in $tmp_root"
  trap 'rm -rf "$TMP_DIR"' EXIT
  trap 'exit 1' HUP INT TERM

  manifest_url="$BASE_URL/manifest/stable/manifest.json"
  download "$manifest_url" "$TMP_DIR/manifest.json"
  version=$(manifest_value "$TMP_DIR/manifest.json" tools.safedep.version)
  archive_url=$(manifest_value "$TMP_DIR/manifest.json" "tools.safedep.artifacts.$PLATFORM.url")
  want=$(manifest_value "$TMP_DIR/manifest.json" "tools.safedep.artifacts.$PLATFORM.sha256")

  case $version in
    '' | *[!0-9A-Za-z.+-]*) fail "the manifest names a CLI version that is not valid: $version" ;;
  esac
  case $archive_url in
    "$BASE_URL"/*.tar.gz) ;;
    *) fail "the manifest names a CLI archive that is not a .tar.gz under $BASE_URL: $archive_url" ;;
  esac
  case $want in
    *[!0-9a-f]*) fail "the manifest names a SHA-256 that is not valid: $want" ;;
  esac
  [ "${#want}" -eq 64 ] || fail "the manifest names a SHA-256 that is not valid: $want"

  say "downloading SafeDep CLI $version for $PLATFORM"
  download "$archive_url" "$TMP_DIR/cli.tar.gz"
  got=$(sha256_of "$TMP_DIR/cli.tar.gz")
  [ "$got" = "$want" ] ||
    fail "SHA-256 mismatch for $archive_url: the manifest gives $want, the download has $got"

  mkdir "$TMP_DIR/cli"
  tar -xzf "$TMP_DIR/cli.tar.gz" -C "$TMP_DIR/cli" safedep ||
    fail "cannot unpack safedep from $archive_url"
  [ -f "$TMP_DIR/cli/safedep" ] && [ -x "$TMP_DIR/cli/safedep" ] ||
    fail "the archive $archive_url holds no executable safedep"

  if "$TMP_DIR/cli/safedep" tool install safedep; then
    return 0
  else
    rc=$?
  fi
  say "error: safedep tool install safedep exited with $rc"
  exit "$rc"
}

main "$@"
