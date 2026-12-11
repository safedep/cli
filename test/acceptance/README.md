# Acceptance suite

The suite runs the real `safedep` binary through `setup install`, `setup status`, `tool` and
`setup uninstall`. It runs against pkg.safedep.io and SafeDep Cloud, because the release binary
verifies the manifest against the signer pins in its tool catalog and accepts no test manifest. The
unit tests on `internal/testutil/pkghost` own the cases that need a forged or broken manifest.

The workflow `acceptance.yml` runs the suite on Linux (x64 and arm64), macOS and Windows: on manual
dispatch, each night, and as an advisory check on pull requests. It is not a required check.

## Run

```bash
go test -tags acceptance -count=1 -v ./test/acceptance/
```

The harness builds the binary, or runs the one that `SAFEDEP_BIN` names. `ACCEPTANCE_CATEGORY` and
`ACCEPTANCE_LABELS` select scripts. The cloud scripts need `SAFEDEP_CLOUD_API_KEY` and
`SAFEDEP_CLOUD_TENANT_DOMAIN`, and the free plan scripts the `_FREE` pair. Without them they skip.

Run the cloud scripts only on a CI runner or on a machine that you can discard. The daily job of
`inventory` is one job for each OS user, whatever the home of the script. `setup install` in a script
replaces the daily job of your user, and the teardown removes it.

## Add a case

1. Add a script at `scripts/<category>/<area>/<name>.txtar`. Its id is that path without `.txtar`.
2. Add an entry with the same id to `catalog.yaml`. `TestCatalogIntegrity` runs under `go test ./...`
   and fails for a script with no entry, and for an entry with no script and no `gap` that says why.

## What a script gets

- Its own `HOME`, the `XDG_*` folders on Linux and macOS, and `USERPROFILE`, `APPDATA` and
  `LOCALAPPDATA` on Windows. `$LINK_DIR` is the folder of the tool links, and it is on `PATH`.
- Its own credential profile in `SAFEDEP_PROFILE`, so the scripts do not share an OS keychain entry.
- `SAFEDEP_ENDPOINT_ID=acceptance-<os>-<arch>`, so SafeDep Cloud sees a fixed set of endpoints.
- `$HOST_PATH`, a `PATH` with no copy of `safedep`, for a script that installs the CLI itself.
- The command `login`, which signs in with the key of the paid tenant, and `login free` for the free
  tenant. The key goes on stdin. It is in no argument, no env and no log.
- The conditions `cloud` and `cloudfree` (the key is present), `keychain` (the host has an OS
  keychain), `root`, and `jobscheduler` (the per-user scheduler can run the daily job of the
  script).
- On macOS, its own unlocked keychain in its home.
- A teardown that runs `safedep setup uninstall --yes` and `safedep auth logout`, also when the
  script fails.

Pass `--insecure-keychain-fallback` in each script, except one that checks that refusal. On a host
with an OS keychain the flag changes nothing.
