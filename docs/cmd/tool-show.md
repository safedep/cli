# safedep tool show

Show the install state of one SafeDep tool for the current user.

## Synopsis

```
safedep tool show <tool> [flags]
```

Inherits the root flag `--output` (`table`, `plain`, `json`).

## What it shows

The fields of [`safedep tool list`](./tool-list.md) for one tool, and the receipt of the user tool
cache when `safedep` owns the tool:

- `installed_at`: the time when the CLI last wrote a file in the version folder.
- `files`: each file that the CLI placed, with its SHA-256 digest.
- `links`: each link or copy in the user link folder. A link has a target. On Windows the folder
  holds copies.
- `setup`: each tool command that the CLI ran, such as `setup install`. `safedep tool uninstall`
  undoes them.

For each copy on PATH and in the user link folder, the command shows the owner, the channel, whether
it is a shadow copy, and the commands that remove a copy of another owner.

The command makes no network call and writes no file. It reads the tool manifest from the cache, as
`safedep tool list` does.

## JSON

```json
{
  "name": "pmg",
  "owner": "safedep",
  "version": "0.37.0",
  "suite": "26.12.1",
  "path": "/home/me/.local/bin/pmg",
  "integrity": "verified",
  "manifest": { "latest": "0.38.0", "state": "allowed" },
  "outdated": true,
  "copies": [
    { "path": "/home/me/.local/bin/pmg", "owner": "safedep", "channel": "safedep", "shadow": false }
  ],
  "receipt": {
    "format": 2,
    "installed_at": "2026-12-10T15:46:37.792415155Z",
    "files": [
      {
        "path": "/home/me/.local/share/safedep/tools/pmg/0.37.0/pmg",
        "sha256": "fa72c1fcb94d9cae2062dc16635ee4ed200dd96bce666c95edb728bc0af63a28"
      }
    ],
    "links": [
      {
        "kind": "link",
        "path": "/home/me/.local/bin/pmg",
        "target": "/home/me/.local/share/safedep/tools/pmg/0.37.0/pmg"
      }
    ],
    "setup": [["setup", "install"]]
  }
}
```

`receipt` is `null` when no receipt names the tool. `manifest` is `null` when the cached manifest
does not name the tool. A copy of another owner also has `package` when the owner names one, and
`steps`, the commands that remove it.

## Examples

```bash
safedep tool show pmg
safedep tool show vet -o json
```

## Authentication

None.

## Exit codes

| Code | Meaning |
|------|---------|
| `0` | The command printed the tool. |
| `1` | A read failed. |
| `3` | The CLI catalog does not name the tool. The error lists the tools of the catalog. |
