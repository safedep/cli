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

## Examples

```bash
safedep tool show pmg
safedep tool show vet -o json
```

In JSON, `receipt` is `null` when no receipt names the tool.

## Authentication

None.

## Exit codes

| Code | Meaning |
|------|---------|
| `0` | The command printed the tool. |
| `1` | The CLI does not know the tool, or a read failed. |
