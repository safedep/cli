# safedep tool uninstall

Remove a SafeDep tool that `safedep` installed for the current user.

## Synopsis

```
safedep tool uninstall <tool> [--check] [flags]
```

| Flag | Meaning |
|------|---------|
| `--check` | Print what the command would remove. Change nothing. |

Inherits the root flag `--output` (`table`, `plain`, `json`).

## What it does

On a managed endpoint, or when a user can change a managed source, the command refuses first with
exit code 3 and the code `MANAGED_ENDPOINT` or `UNTRUSTED_MANAGED_SOURCE`, with no write.

1. It refuses a tool other than `safedep`, `pmg` and `vet`.
2. It reads the receipt of the tool in the user tool cache. With no receipt, `safedep` does not own the
   tool:
   - A copy of another owner on PATH or in the user link folder stops the command with exit code 3
     and the code `OWNED_BY_EXTERNAL` (Homebrew, npm, a downloaded release or an unknown copy) or
     `OWNED_BY_PACKAGE` (an MSI). The command changes nothing and prints the commands of the owner.
   - With no copy, the command fails with exit code 1: the tool is not installed.
3. With `--check` it prints the setup actions to undo and the paths to remove, and stops.
4. It undoes the receipt in reverse order. It undoes each setup action of the tool first, while the
   binary is still there. Then it removes the link or the copy in the user link folder, the files of
   the version folder, the folders and the receipt.
5. It keeps a path that another owner changed, such as a link that points elsewhere or a file with
   other bytes, and a folder that holds files that `safedep` did not place. The result lists them.

The undo of a setup action runs the command of the tool, such as `pmg setup remove`, through the
user link folder. A tool whose binary is gone counts as undone.

When an action fails, the command stops. The receipt keeps each action that is not undone, so a
second run continues. A setup action that the CLI does not know, or an undo that the tool refuses,
stops the command the same way.

The PATH block in the shell startup files stays, because other tools can use the link folder.

The command holds the lock file `tools.lock` in the user tool cache while it reads the receipt and
removes files.

## JSON

```json
{
  "tool": "pmg",
  "version": "0.38.0",
  "check": false,
  "removed": ["/home/me/.local/bin/pmg", "/home/me/.local/share/safedep/tools/pmg/0.38.0/pmg",
              "/home/me/.local/share/safedep/tools/pmg/0.38.0"],
  "kept": [],
  "setup": [["setup", "install"]]
}
```

With `check`, `removed` lists the paths that the receipt names. `setup` lists the setup actions, in
the order that the command undoes them.

## Examples

```bash
safedep tool uninstall pmg --check
safedep tool uninstall pmg
```

## Authentication

None.

## Exit codes

| Code | Meaning |
|------|---------|
| `0` | The tool is removed, or `--check` printed the plan. |
| `1` | The tool is not installed, or an undo or a removal failed. The receipt keeps the actions that are not undone. |
| `3` | The command refused and changed nothing: a managed endpoint, or another owner owns the tool. |
