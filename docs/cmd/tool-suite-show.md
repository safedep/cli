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
  receipt names a suite.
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
| `1` | No verified tool manifest is in the cache, or a read failed. |
