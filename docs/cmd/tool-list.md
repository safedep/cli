# safedep tool list

List each SafeDep tool that the CLI can install, with its install state for the current user.

## Synopsis

```
safedep tool list [--outdated] [flags]
```

| Flag | Meaning |
|------|---------|
| `--outdated` | Show only the tools whose installed version is older than the latest version of the cached tool manifest. |

Inherits the root flag `--output` (`table`, `plain`, `json`).

## What it shows

For each tool of the CLI catalog:

- **Owner.** `safedep` when a receipt in the user tool cache names the tool. Otherwise the owner of the
  first copy on PATH or in the user link folder: `external` (Homebrew, npm, a downloaded release or an
  unknown copy) or `package` (an MSI). With no copy, the table shows `not installed` and the JSON
  `owner` is empty.
- **Suite.** For a tool that `safedep` owns, the suite of the tool manifest that the receipt records.
  The base suite is the newest suite that a receipt names. It shows above the manifest line.
- **Version and path.** For a tool that `safedep` owns, the version and the link of the receipt. The
  command does not run a copy of another owner, so it shows the path of that copy and no version.
- **Integrity.** For a tool that `safedep` owns: `verified` when the link runs the file of the receipt
  with the digest of the receipt, `tampered` when the link holds other bytes or points at another
  file, and `missing` when the link is gone.
- **Latest and manifest state.** From the cached tool manifest: the version that `safedep tool
  install` takes, and the state of the installed version: `current`, `allowed`, `revoked`,
  `below_min_version` or `not_allowed`.
- **Updates.** In JSON only: `cli_update` for the running CLI and `update` for each tool, when the
  cached tool manifest names a newer version. See [Updates](#updates).
- **Copies.** Each copy on PATH and in the user link folder, with its owner. A copy of another owner
  that comes before the copy of `safedep` on PATH is a shadow copy: it runs instead of the copy of
  `safedep`.

## No network, no writes

The command reads the receipts, PATH and the tool manifest that the last
[`safedep tool manifest sync`](./tool-manifest-sync.md) or [`safedep tool install`](./tool-install.md)
verified and kept in the cache. It makes no network call and writes no file. It does not check the
manifest signature again. It reads the manifest only when its digest matches the floor record.

Without a cached manifest, the list has no latest version and `--outdated` stops with exit code 1.
Run `safedep tool manifest sync` first.

## JSON

```json
{
  "manifest": { "channel": "stable", "serial": 9, "suite": "26.12.1",
                "issued_at": "2026-12-10T02:48:29Z", "expires_at": "2026-12-24T02:48:29Z" },
  "base_suite": "26.11.2",
  "cli_update": { "current": "1.0.0", "latest": "1.1.0", "command": "brew upgrade --cask safedep/tap/cli" },
  "tools": [
    { "name": "pmg", "owner": "safedep", "version": "0.37.0", "suite": "26.11.2", "path": "/home/me/.local/bin/pmg",
      "integrity": "verified", "manifest": { "latest": "0.38.0", "state": "allowed" }, "outdated": true,
      "update": { "current": "0.37.0", "latest": "0.38.0", "command": "safedep tool update" },
      "copies": [
        { "path": "/usr/local/bin/pmg", "owner": "external", "channel": "github-release", "shadow": true,
          "steps": ["'/usr/local/bin/pmg' setup remove", "rm '/usr/local/bin/pmg'"] },
        { "path": "/home/me/.local/bin/pmg", "owner": "safedep", "channel": "safedep", "shadow": false }
      ] }
  ]
}
```

`base_suite` and `suite` are empty when no receipt records a suite. `manifest` is `null` without a cached manifest. A tool's `manifest` is `null` when the cached manifest
does not name the tool. `steps` are the commands that remove a copy of another owner, in order.

## Updates

`cli_update` and `tools[].update` hold the installed version, the latest version of the cached tool
manifest, and the update command of the owner of the copy. A field is there only when the latest
version is newer. Without a cached manifest, neither field is there.

- `cli_update` is the running CLI. Its `command` is `safedep tool update` for a copy in the user tool
  cache, and the command of Homebrew or of a global npm install for a copy from there. `command` is
  not there when the owner of the copy is not certain. A build without a release version has no
  `cli_update`.
- `tools[].update` is a tool that `safedep` owns, with the command `safedep tool update`. The command
  does not run a copy of another owner, so it knows no version of that copy and gives no update.

The fields carry no release notes. Release notes are text from outside that an agent could read as
instructions.

## Examples

```bash
safedep tool list
safedep tool list --outdated
safedep tool list -o json
```

## Authentication

None.

## Exit codes

| Code | Meaning |
|------|---------|
| `0` | The command printed the list. |
| `1` | A read failed, `--outdated` found no verified tool manifest in the cache, or a receipt names a suite that is not `<yy>.<mm>.<n>`. |
