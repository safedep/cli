# safedep setup uninstall

Remove the SafeDep setup of the current user.

## Synopsis

```
safedep setup uninstall [--purge] [--yes] [flags]
```

| Flag | Meaning |
|------|---------|
| `--purge` | Also clear the stored credential and remove the user cloud file. |
| `--yes` | Apply the plan with no prompt. An agent or a script must set it. |

Inherits the root flags `--output` (`table`, `plain`, `json`) and `--profile`.

## What it does

On a managed endpoint, or when a user can change a managed source, the command refuses first with
exit code 3 and the code `MANAGED_ENDPOINT` or `UNTRUSTED_MANAGED_SOURCE`, with no write.

The command first makes a plan from the receipts in the user tool cache, the local setup record and
the copies on PATH. It changes nothing for the plan.

- At a terminal without `--yes`, it shows the plan and asks before it starts.
- With no terminal or in agent mode, without `--yes`, it prints the plan and exits with code 3 and the
  code `CONFIRMATION_REQUIRED`.

Then it runs these steps in order:

1. It uninstalls each tool that has a receipt, in the reverse order of `setup install`. A tool with
   no setup, such as the CLI itself, goes last. Each tool goes through the same path as
   `safedep tool uninstall`: the undo of each setup action first, such as the shims, the cloud
   setting and the daily audit job, then the links or copies, the files and the receipt.
2. It removes the PATH block from the shell startup files, or the entry from the Windows user PATH.
   This step runs only after every tool is uninstalled.
3. It removes the MCP entries that setup wrote into the config files of AI agents.
4. It removes the local setup record.
5. With `--purge`, it clears the stored credential of the active profile, then removes the user cloud
   file. The user cloud file says where the credential is, so the credential goes first.

A copy of a tool that another owner installed, such as Homebrew or npm, stays. The result names each
such copy, its owner, and the commands of the owner that remove it. It does not fail the run.

The command stops at the first step that fails, and exits with code 1. The result names the failed
step and marks each later step as `not_run`. A tool keeps its receipt for each action that is not
undone, so a second run continues where the first run stopped.

The command holds the lock file `tools.lock` in the user tool cache while it runs the steps.

## JSON

```json
{
  "plan": false,
  "steps": [
    {
      "name": "uninstall pmg 0.38.0",
      "kind": "tool",
      "state": "done",
      "tool": "pmg",
      "version": "0.38.0",
      "undo": [["setup", "install"], ["config", "set", "cloud.enabled", "true"]],
      "paths": ["/home/me/.local/bin/pmg", "/home/me/.local/share/safedep/tools/pmg/0.38.0/pmg",
                "/home/me/.local/share/safedep/tools/pmg/0.38.0"]
    },
    {
      "name": "remove the PATH block",
      "kind": "path",
      "state": "done",
      "paths": ["/home/me/.zshrc"]
    }
  ],
  "other_owners": []
}
```

`kind` is `tool`, `path`, `mcp`, `record`, `credential` or `cloud_file`. `state` is `planned`,
`done`, `failed` or `not_run`. A failed step has `error`. Before a step runs, `paths` lists what it
would remove. After it runs, `paths` lists what it changed, and `kept` lists the paths that it kept
because another owner changed them.

## Examples

```bash
safedep setup uninstall
safedep setup uninstall --yes -o json
safedep setup uninstall --purge --yes
```

## Authentication

None.

## Exit codes

| Code | Meaning |
|------|---------|
| `0` | Each step is done, or the person said no at the prompt. |
| `1` | A step failed. The result names it. Run the command again to continue. |
| `3` | The command refused and changed nothing: a managed endpoint, or no `--yes` with no terminal or in agent mode. |
