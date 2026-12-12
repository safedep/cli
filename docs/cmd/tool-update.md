# safedep tool update

Move each SafeDep tool that `safedep` owns to its version in the newest suite of the tool manifest.

## Synopsis

```
safedep tool update [--check] [flags]
```

| Flag | Meaning |
|------|---------|
| `--check` | Print the plan. Change no tool file, link, receipt or PATH. |

Inherits the root flag `--output` (`table`, `plain`, `json`).

## What it does

On a managed endpoint, or when a user can change a managed source, the command refuses first with
exit code 3 and the code `MANAGED_ENDPOINT` or `UNTRUSTED_MANAGED_SOURCE`, with no network and no write.

1. It reads the receipts and PATH. A tool with a receipt in the user tool cache is a tool that
   `safedep` owns.
2. A copy of another owner on PATH or in the user link folder of a tool that `safedep` owns stops the
   command with exit code 3 and the code `EXISTING_INSTALL`, as in
   [`safedep tool install`](./tool-install.md). The command changed nothing.
3. It fetches and verifies the tool manifest, as [`safedep tool manifest sync`](./tool-manifest-sync.md)
   does. The floor record keeps the highest serial. A manifest whose suite is older than the base suite
   of the receipts stops the command with exit code 3 and the code `SUITE_ROLLBACK`. The command
   changed nothing. This stops a replayed old manifest, for example after the floor record was deleted.
   The command compares suites by number: the year, the month and the serial. So `27.01.1` is newer
   than `26.12.9`. A suite that is not `<yy>.<mm>.<n>`, in the manifest or in a receipt, stops the
   command with exit code 1.
4. For each tool it plans one action:

   | Action | Meaning |
   |--------|---------|
   | `update` | `safedep` owns the tool, and the newest suite names a higher version. |
   | `repair` | `safedep` owns the tool at the version of the suite, but its link or its cached binary is gone. The command installs the version of the receipt again. |
   | `none` | The tool is up to date. A tool above the version of the suite also stays as it is, with a note. The command never moves a tool to a lower version. It does not repair such a tool, because the manifest need not allow its version. The note gives the `safedep tool install` command that installs the version of the suite. |
   | `skipped` | Another safedep process changed the tool after the plan. The command leaves the version of that run. |
   | `other_owner` | Another owner, such as Homebrew, npm or an MSI, owns the tool. The command changes nothing and prints the commands of that owner. |
   | `not_installed` | No copy of the tool is on the machine. The command installs nothing. Use `safedep tool install`. |
   | `not_in_suite` | The manifest does not name the tool. |
   | `failed` | The install of this tool failed. The result stops at this tool, and the error follows the result. |

5. With `--check` it prints the plan and stops.
6. It installs each `update` and `repair` through the verified install of `safedep tool install`:
   the identity pin, the Sigstore bundle, the digests, the receipt, the link and the PATH block. Under
   the lock of the tool cache it checks again that the receipt names the version of the plan.
7. Each receipt records the suite. A tool at the version of the suite gets the new suite in its receipt.

`--check` syncs the tool manifest into the cache. It writes no tool file, link, receipt or startup file.

When the newest version has no archive for this platform, the download takes the next allowed version,
as `safedep tool install` does. The command installs it only when it is higher than the installed
version. Otherwise the tool stays as it is, with the action `none` and a note, and its receipt keeps
its suite.

## JSON

```json
{
  "check": false,
  "suite": "26.12.2",
  "tools": [
    { "name": "pmg", "owner": "safedep", "from": "0.37.0", "to": "0.38.0", "action": "update" },
    { "name": "safedep", "owner": "safedep", "from": "1.0.0", "to": "1.0.0", "action": "none" },
    { "name": "vet", "owner": "external", "from": "", "to": "1.0.0", "action": "other_owner",
      "owner_steps": ["brew uninstall vet"] }
  ],
  "path_changed": []
}
```

`check` is `true` for a plan. `note` says why a tool stays as it is. `from` is empty for a tool that `safedep` does not own, because the
command does not run a copy of another owner. `owner_steps` are the commands of the owner, in order.

## Examples

```bash
safedep tool update --check
safedep tool update
safedep tool update -o json
```

## Authentication

None. The releases are public.

## Exit codes

| Code | Meaning |
|------|---------|
| `0` | Each tool that `safedep` owns is at its version of the newest suite, or `--check` printed the plan. |
| `1` | A check, a download or a write failed. A tool that the command moved before the failure keeps its new version, and the result lists the tools up to the failed one. A refusal after the command changed a tool also gives this code. |
| `3` | The command refused before it changed a tool: a managed endpoint, a copy of another owner of a tool that `safedep` owns, or a manifest whose suite is older than the base suite (`SUITE_ROLLBACK`). |
