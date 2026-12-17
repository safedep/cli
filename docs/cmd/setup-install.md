# safedep setup install

Set up SafeDep for the current user in one command: sign in to SafeDep Cloud, install the tools of a
suite, and set up each use case. The command needs no administrator rights. Run it again at any time
to repair the setup.

## Synopsis

```
safedep setup install [--suite <suite>] [--without <ids>] [--endpoint-id <id>] [--inventory-projects <folder>]...
                      [--yes] [--start-trial] [--check] [flags]
```

| Flag | Meaning |
|------|---------|
| `--suite` | Install the tool versions of this suite, as in `26.12.1`. The default is the newest suite. |
| `--without` | Skip one or more use cases, as in `--without inventory,mcp`. An unknown ID is an error. |
| `--endpoint-id` | The endpoint ID for this machine, e.g. `build-box-7`. The command saves it in the user cloud file for all SafeDep tools. See [Endpoint ID](#endpoint-id). |
| `--inventory-projects` | A code folder whose repositories the daily audit scans, e.g. `~/code`. Repeat it for more folders. `--inventory-projects=` alone stops the scan. See [Code folders](#code-folders). |
| `--yes` | Accept the plan without a prompt. Without a terminal, no trial starts and no tenant is created. |
| `--start-trial` | Start the free trial without asking, for a tenant with no subscription. Use it with `--yes` when no terminal is attached. |
| `--check` | Print the plan and change nothing. |
| `--company`, `--phone`, `--country`, `--state`, `--city`, `--postal`, `--line1`, `--line2`, `--tax-id` | The billing details of a new trial, as in [`safedep subscription customer create`](./subscription-customer-create.md). A prompt asks for the missing ones. |

Inherits the root flags `--output` (`table`, `plain`, `json`), `--profile` and
`--insecure-keychain-fallback`.

## Use cases

| Id | What the command sets up |
|----|--------------------------|
| `packages` | Installs the package guard tool and turns on its cloud connection and its shims. |
| `inventory` | Installs the inventory tool, runs the first audit and adds a daily audit job. Both audits name the credential profile of the run with `--profile`, so the job uses the same tenant when the scheduler starts it. The setup record keeps the profile. The first audit reads the machine: the global package folders and the editor extensions. The daily job also scans the [code folders](#code-folders). |
| `mcp` | Adds the SafeDep MCP server to the config file of each AI agent on the machine, as [`safedep setup mcp install`](./setup-mcp-install.md) does. With no AI agent on the machine, the plan skips it. That run clears an earlier failure of the use case, and the setup record keeps the use case only while it names an MCP server entry. |

The plan names the tool of each use case. All use cases are on by default.

## What it does

1. On a managed endpoint it refuses with exit code 3 and the code `MANAGED_ENDPOINT`, before any
   request or write.
2. With no OS keychain, it refuses with exit code 3 and the code `NO_KEYCHAIN`. Run it again with
   `--insecure-keychain-fallback` to keep the credential in a plaintext file that only you can read.
   The user cloud file then records `cloud.key_storage: file`.
3. When a newer safedep CLI wrote the setup record, it refuses with exit code 3 and the code
   `NEWER_SETUP_RECORD`, before any request or write.
4. It resolves the endpoint ID, before any request or write. See [Endpoint ID](#endpoint-id). An ID
   that is not valid refuses with exit code 3 and the code `INVALID_ENDPOINT_ID`. If the machine has
   no machine ID and no endpoint ID is set, as is common in containers, it refuses with exit code 3
   and the code `ENDPOINT_ID_REQUIRED`. Run it again with `--endpoint-id <name>`.
5. A copy of a tool from another owner on PATH stops the command with the code `EXISTING_INSTALL`,
   as [`safedep tool install`](./tool-install.md) does. The command changes no file.
6. It fetches and verifies the tool manifest. Each tool version of the suite must be one that the
   current manifest allows and does not revoke. Otherwise the command refuses with exit code 3 and
   the code `SUITE_NOT_ALLOWED`.
7. It builds the plan: the endpoint ID and whether the command stores it, a warning when the
   credential goes in a plaintext file, the action and the steps of each use case, and why it skips
   a use case. With `--check` it prints the plan and stops here. Without a terminal and without
   `--yes`, as in agent mode, it prints the plan and stops with exit code 3 and the code
   `CONFIRMATION_REQUIRED`. These two plans have no account lines, because the command reads the
   account only in the next step. With `--yes` or `--check`, the command asks no question, also at a
   terminal.
8. It signs you in. It uses the stored sign-in when it is complete. Otherwise it starts the device
   code sign-in, which needs a terminal. Without a terminal, it uses the API key that
   `safedep auth login --api-key` stored. See [Authentication](#authentication). A new account
   creates its tenant on the same page. At a terminal, the plan that you accept starts with the
   account lines: the line `Use the SafeDep Cloud tenant <tenant>` for a stored sign-in or API key,
   or the line `Sign in to SafeDep Cloud` before a new sign-in, then the trial when the plan has
   one. When you do not accept it, the command exits with code 3 and the code `PLAN_DECLINED`.
9. A tenant with no subscription gets the trial when you accept the plan at a terminal. Without a
   terminal, the trial starts only with `--start-trial` and the billing flags. A tenant whose trial
   ended, or a person who is not an Owner, gets no trial. The next steps name the command to run.
   After a new sign-in, the command asks again only for the trial. A no stops the setup, as step 10
   says.
10. A step that stops the command after a new sign-in, such as a trial that you do not accept or a
    missing billing flag, gives exit code 1. The sign-in, and a new tenant, stay. The message says so.
    The code is `SIGN_IN_KEPT`, or the code of the check that stopped the command, such as
    `BILLING_DETAILS_MISSING`. The next run uses the stored sign-in.
11. It writes the tenant, the key storage and the endpoint ID that you chose to the user cloud file,
    so each tool finds the tenant and names the same endpoint.
12. It installs each tool of the suite and runs its setup steps. It then writes the MCP server
    entries. It prints a progress line for each use case. A use case that fails does not stop the
    others. The command then exits with code 1.
13. It writes the setup record `setup.json` next to the user tool cache. `safedep setup status` and
    `safedep setup uninstall` read it with no network. The record names each use case that the
    command tried, each use case whose last setup failed, and each MCP server entry that the command
    wrote. An entry that was there before and that the command did not write is not in the record,
    so `safedep setup uninstall` does not remove it.

The command holds the lock file `tools.lock` of the user tool cache from the install of the first tool
to the write of the setup record, so a parallel `safedep setup uninstall` waits.

The JSON output holds the plan or the result: the suite, the key storage, the endpoint (its ID, its
source, the stored ID and whether the command stores it), the plan lines of the account, the account
result, each use case with its tool, versions, action, the reason for a skip,
steps, agents and outcome, the startup files that changed, and the next steps.

A second run changes nothing that is in place. It repairs a link, PATH, a setup step or an MCP
server entry that is missing. It runs the first audit again, and it replaces the daily audit job when
the job command changed, such as after a change of the code folders.

## Code folders

The daily audit can also scan the repositories in the folders where you keep code. It then sends
their package names, versions and file paths to SafeDep Cloud. The command does not guess the
folders, because each person keeps code in a different place.

- At a terminal, the command asks once, before the plan: `Where do you keep your code?`. Type one or
  more folders, separated by commas, or press Enter to skip. A leading `~` is your home folder. The
  answer does not expand `$HOME` or other variables. A folder that does not exist gets the question
  again. Ctrl-C stops the command, and nothing changes.
- With `--yes`, `--check`, in agent mode or with no terminal, the command asks nothing. Name the
  folders with `--inventory-projects`. Without it, the plan shows how to add them.
- The setup record keeps the answer, also a skip, so a later run does not ask again. The flag
  replaces the folders. `--inventory-projects=` alone stops the scan. A run whose record holds no
  answer, such as the first run after an update of the CLI, asks at a terminal.
- With code folders, the job runs
  `vet endpoint audit --preset inventory --projects <folder>...`. The preset makes no call to
  SafeDep for package data, so a large laptop takes minutes. The first audit of setup still reads only
  the machine, and setup starts the job once at the end, so the first scan of the folders runs in the
  background and setup does not wait for it.
- Each folder must exist. On Windows, each folder must be on the drive of the home folder, because
  vet scans only that drive. A folder that is gone later stops the whole daily audit, and
  [`safedep setup status`](./setup-status.md) reports `CODE_FOLDER_MISSING`. A repair run drops a
  recorded folder that is missing, isn't a folder, has a file in its path, or is not on the drive of
  the home folder. It keeps a folder that it only can't read now, such as one on a drive that is not
  mounted.
- The vet of the suite must be `2.0.0-alpha.20261217062514` or newer. With an older suite, the command
  does not ask the question and the plan does not offer the flag. `--inventory-projects`, or code
  folders in the setup record, then stop the command with exit code 1, and nothing changes. The fix
  is to drop `--suite`, or to stop the scan with `--inventory-projects=`.
- On macOS, the system asks before a background job reads `~/Desktop`, `~/Documents`, `~/Downloads`
  or iCloud Drive. The plan warns about such a folder. If the access is blocked, packages in it do not
  show.
- On Windows, the task stops a run after 1 hour.

## Endpoint ID

Every SafeDep tool of the user sends the same endpoint ID, so SafeDep Cloud shows the machine as one
endpoint. The command takes the first of:

| Source | Stored |
|--------|--------|
| `--endpoint-id` | yes |
| `SAFEDEP_ENDPOINT_ID` | yes |
| `cloud.endpoint_id` of the user cloud file, from an earlier run | already stored |
| a CI job, such as `gh:<repository>` on a GitHub-hosted runner, or a Kubernetes Pod | no |
| the hostname and the machine ID | no |

The command stores an ID that you chose, so the tools of every terminal and the daily audit job that
the scheduler starts with no `SAFEDEP_ENDPOINT_ID` name the same endpoint. A CI job, a Kubernetes Pod
and the machine name the endpoint again on each run. To change the stored ID, run the command again
with `--endpoint-id`. The MCP server entries name the endpoint too, and the run writes them again.
`SAFEDEP_ENDPOINT_ID` always wins over the stored ID.

## Files

The user cloud file holds the tenant, the key storage and the stored endpoint ID.
[`safedep setup status`](./setup-status.md) shows its path.

| OS | User cloud file |
|----|-----------------|
| Linux | `$XDG_CONFIG_HOME/safedep/cloud.yml`, default `~/.config/safedep/cloud.yml` |
| macOS | `~/Library/Application Support/safedep/cloud.yml` |
| Windows | `%APPDATA%\safedep\cloud.yml` |

```yaml
version: 1
cloud:
  tenant: acme.safedep.io
  key_storage: keychain
  endpoint_id: build-box-7
```

You can change or remove `cloud.endpoint_id` by hand. With no stored ID, the tools fall back to a CI
job, a Kubernetes Pod or the machine ID.

## Examples

```bash
safedep setup install
safedep setup install --without inventory
safedep setup install --endpoint-id build-box-7
safedep setup install --yes --inventory-projects ~/code --inventory-projects ~/oss
safedep setup install --yes --inventory-projects=
safedep setup install --check -o json
safedep auth login --api-key && safedep setup install --yes
safedep setup install --yes --start-trial --company Acme --phone "+1 555 0100" --country US \
  --city "San Jose" --postal 95113 --line1 "1 Main St"
```

## Authentication

The command signs you in when no complete sign-in is stored.

Without a terminal, as in a CI job or a provisioning script, store an API key with
[`safedep auth login --api-key`](./auth-login.md) first, then pass `--yes`. When no complete sign-in
is stored, the command uses that key and does not sign in:

- It checks the key with SafeDep Cloud. A key that SafeDep Cloud does not accept stops the command
  with exit code 3 and the code `API_KEY_REJECTED`. An expired key stops it with the code
  `SIGN_IN_REQUIRED`.
- It writes the tenant of the key to the user cloud file.
- It does not read the plan and starts no trial, because SafeDep Cloud does not show the plan to an
  API key. `safedep setup status` shows the cloud state `plan unchecked`. With `--start-trial`, the
  report has the issue `TRIAL_NOT_STARTED`.

A complete stored sign-in wins over the key, because it reads the plan. At a terminal, the command
signs you in.

## Exit codes

| Code | Meaning |
|------|---------|
| `0` | Each use case is set up, or `--check` printed the plan. |
| `1` | A check, a download, a write or a use case failed, or a step after a new sign-in stopped the command. A new sign-in stays. A flag value that is not valid, such as an unknown use case in `--without` or a code folder that does not exist, also gives `1` and changes nothing. |
| `3` | The command refused and changed nothing: a managed endpoint, no OS keychain, a setup record of a newer CLI, a tool of another owner, a suite that the manifest does not allow, an endpoint ID that is not valid, a machine with no machine ID and no endpoint ID, a plan with no `--yes` and no terminal, a plan that you did not accept, a sign-in that needs a terminal, or a stored API key that SafeDep Cloud does not accept. |
