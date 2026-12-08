#!/bin/sh
# Installs the SafeDep CLI for the current user on macOS and Linux. It needs no root.
#
#   curl -fsSL https://pkg.safedep.io/cli | sh
#
# The script does three things:
#   1. It reads cli.txt of the stable channel at pkg.safedep.io. cli.txt has one line for each
#      platform of the CLI: "<platform> <sha256> <url>". The script takes the line of this OS and
#      architecture, downloads the archive and checks its SHA-256.
#   2. It unpacks the CLI into a temporary folder.
#   3. It runs `safedep tool install safedep` from that folder. The CLI checks the signatures and
#      writes the user tool cache, the receipt, the user link and the PATH entry.
# The script holds no PATH logic and no receipt logic. One code path in the CLI owns both.
#
# It needs curl or GNU wget, tar with gzip, sha256sum or shasum, mktemp, uname, mkdir and rm.
#
# It does not follow redirects: pkg.safedep.io serves each file directly, so a redirect means that
# something is wrong, and a redirect could send a request to another host before the digest check.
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

# Sets PLATFORM to the first field of a line of cli.txt.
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
    # BusyBox wget follows redirects and has no --max-redirect.
    case $(wget --help 2>&1) in
      *--max-redirect*) DOWNLOADER=wget ;;
      *) fail "install curl, or a wget that has --max-redirect" ;;
    esac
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
  for tool in tar mktemp mkdir rm; do
    has "$tool" || fail "install $tool"
  done
}

# Downloads one file and refuses a redirect. pkg.safedep.io serves each file directly, so a
# redirect means that something is wrong. A redirect could also send a request to another host
# before the digest check.
download() {
  if [ "$DOWNLOADER" = curl ]; then
    # Without -L curl does not follow a redirect, and -f does not fail on one, so the script checks
    # the status code. A "location" line in ~/.curlrc turns -L on. --max-redirs 0 then makes curl
    # stop with exit 47 before it sends a request to the next host. The script keeps ~/.curlrc,
    # because a proxy or a CA bundle can be set there.
    code=$(curl --proto "$PROTO" --tlsv1.2 --globoff --max-redirs 0 -fsS -w '%{http_code}' -o "$2" "$1") || {
      [ "$?" -eq 47 ] && fail "the server sent a redirect for $1. The script does not follow redirects"
      fail "cannot download $1"
    }
    case $code in
      200) ;;
      3??) fail "the server sent a redirect for $1. The script does not follow redirects" ;;
      *) fail "cannot download $1: HTTP status $code" ;;
    esac
  else
    # LC_ALL=C keeps the message of wget in English, so the script can find the redirect in it.
    if ! out=$(LC_ALL=C wget --max-redirect=0 -O "$2" "$1" 2>&1); then
      case $out in
        *"redirections exceeded"*) fail "the server sent a redirect for $1. The script does not follow redirects" ;;
        *) fail "cannot download $1" ;;
      esac
    fi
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

# Sets ARCHIVE_SHA256 and ARCHIVE_URL from the one line of cli.txt for PLATFORM. A second line
# for the platform is an error, because the script cannot tell which one the release means.
read_cli_line() {
  found=0
  while read -r platform sha url rest || [ -n "$platform" ]; do
    [ "$platform" = "$PLATFORM" ] || continue
    found=$((found + 1))
    ARCHIVE_SHA256=$sha
    ARCHIVE_URL=$url
    extra=$rest
  done <"$1"
  case $found in
    0) fail "cli.txt has no line for $PLATFORM" ;;
    1) ;;
    *) fail "cli.txt has more than one line for $PLATFORM" ;;
  esac
  [ -n "$ARCHIVE_URL" ] && [ -z "$extra" ] ||
    fail "the line for $PLATFORM in cli.txt does not have three fields"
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

  download "$BASE_URL/manifest/stable/cli.txt" "$TMP_DIR/cli.txt"
  read_cli_line "$TMP_DIR/cli.txt"

  case $ARCHIVE_URL in
    "$BASE_URL"/*.tar.gz) ;;
    *) fail "cli.txt names a CLI archive that is not a .tar.gz under $BASE_URL: $ARCHIVE_URL" ;;
  esac
  case $ARCHIVE_SHA256 in
    *[!0-9a-f]*) fail "cli.txt names a SHA-256 that is not valid: $ARCHIVE_SHA256" ;;
  esac
  [ "${#ARCHIVE_SHA256}" -eq 64 ] || fail "cli.txt names a SHA-256 that is not valid: $ARCHIVE_SHA256"

  say "downloading $ARCHIVE_URL"
  download "$ARCHIVE_URL" "$TMP_DIR/cli.tar.gz"
  got=$(sha256_of "$TMP_DIR/cli.tar.gz")
  [ "$got" = "$ARCHIVE_SHA256" ] ||
    fail "SHA-256 mismatch for $ARCHIVE_URL: cli.txt gives $ARCHIVE_SHA256, the download has $got"

  mkdir "$TMP_DIR/cli"
  tar -xzf "$TMP_DIR/cli.tar.gz" -C "$TMP_DIR/cli" safedep ||
    fail "cannot unpack safedep from $ARCHIVE_URL"
  [ -f "$TMP_DIR/cli/safedep" ] && [ -x "$TMP_DIR/cli/safedep" ] ||
    fail "the archive $ARCHIVE_URL holds no executable safedep"

  if "$TMP_DIR/cli/safedep" tool install safedep; then
    return 0
  else
    rc=$?
  fi
  say "error: safedep tool install safedep exited with $rc"
  exit "$rc"
}

main "$@"
