# safedep tool suite show

Show the suite of the cached tool manifest. A suite names one version of each tool that SafeDep
tested together, such as suite `26.12.1`.

## Synopsis

```
safedep tool suite show [flags]
```

Inherits the root flag `--output` (`table`, `plain`, `json`).

## What it shows

- The channel, the serial, the suite version, the issue time and the expiry of the manifest.
- The base suite: the newest suite that a receipt in the user tool cache names. `safedep tool install`
  and `safedep tool update` record the suite in the receipt. JSON field `base_suite`, empty when no
  receipt names a suite. The command compares suites by number: the year, the month and the serial.
- The link to the release report of the suite in `safedep/packages`. The command prints the link and
  not the report.
- For each tool of the CLI catalog: the version in the suite, whether the manifest revokes that
  version, the installed version, the owner, and the change that an install of the suite makes:

| Change | Meaning |
|--------|---------|
| `none` | The installed version is the version of the suite. |
| `install` | No copy of the tool is on the machine. |
| `update` | `safedep` owns the tool, and its version is older than the version of the suite. |
| `downgrade` | `safedep` owns the tool, and its version is newer than the version of the suite. |
| `other_owner` | Another owner installed the tool. The CLI does not change that copy. |
| `not_in_suite` | The suite does not name the tool. |

The command makes no network call and writes no file. It reads the tool manifest that the last
[`safedep tool manifest sync`](./tool-manifest-sync.md) verified and kept in the cache. Without a
cached manifest it stops with exit code 1.

## JSON

```json
{
  "channel": "stable",
  "serial": 9,
  "suite": "26.12.1",
  "issued_at": "2026-12-10T15:46:37Z",
  "expires_at": "2026-12-24T15:46:37Z",
  "base_suite": "26.12.1",
  "release_report": "https://github.com/safedep/packages/blob/main/releases/26.12.1.md",
  "tools": [
    { "name": "pmg", "version": "0.38.0", "revoked": false, "installed": "0.37.0", "owner": "safedep", "change": "update" },
    { "name": "safedep", "version": "1.0.0", "revoked": false, "installed": "", "owner": "", "change": "install" },
    { "name": "vet", "version": "1.0.0", "revoked": false, "installed": "", "owner": "external", "change": "other_owner" }
  ]
}
```

`installed` is empty for a tool that `safedep` does not own, because the CLI does not run a copy of
another owner. `owner` is empty for a tool with no copy on the machine.

## Examples

```bash
safedep tool suite show
safedep tool suite show -o json
```

## Authentication

None.

## Exit codes

| Code | Meaning |
|------|---------|
| `0` | The command printed the suite. |
| `1` | No verified tool manifest is in the cache, a read failed, or a receipt names a suite that is not `<yy>.<mm>.<n>`. |
