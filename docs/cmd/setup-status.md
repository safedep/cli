# safedep setup status

Show the SafeDep setup of the current user on one screen, with the compliance value of the machine.
The exit code follows the compliance value, so a script or an agent can act on it.

## Synopsis

```
safedep setup status [flags]
```

Inherits the root flag `--output` (`table`, `plain`, `json`). With `-o json`, only the JSON goes to
stdout. The line about a compliance value other than `compliant` goes to stderr.

## Contract

The command reads local files: the user cloud file, the setup record that
[`safedep setup install`](./setup-install.md) writes, the tool receipts, PATH, the config files of the
AI agents and the cached tool manifest. After a setup in `user` mode, it also reads the API key of the
profile that the setup record names from the keychain. It makes no network call, asks no question and writes no file, except that the keychain library can move a plaintext credential file of an older release to its current path. It
runs no tool command. It asks the OS scheduler for the daily audit job, with the credential profile
that the setup record names.

On a managed endpoint it stops with exit code 3 and the code `MANAGED_ENDPOINT`. This CLI shows only
the setup of the current user.

## What it shows

- **Mode.** `user` with the path of the user cloud file and the tenant, or `unconfigured` when no user
  cloud file names a tenant.
- **Base suite.** The newest suite that a tool receipt names.
- **Cloud.** The state of the cloud link at the last `setup install`: `linked`, `activating`,
  `not in plan` or `plan unchecked`. An API key cannot read the plan, so a setup that links the
  stored API key in place of a sign-in records `plan unchecked`. It is `off` in `unconfigured` mode
  and before setup ran. A plan that does not include a SafeDep Cloud feature gives the issue
  `PLAN_FEATURE_MISSING`, which names the feature and the command `safedep subscription create`. The
  tools keep their baseline protection, so this issue does not change the compliance value.
- **Key storage.** Where the shared credential is: `keychain` or `file`, from the user cloud file.
- **API key.** pmg, vet and the MCP entries send the API key of the keychain, and they stop when it
  expires. Status reads the key of the profile that the setup record names, as the daily audit job does, and
  its recorded expiry, with the rule of
  [`safedep auth status`](./auth-status.md). It reports an issue for each state other than `valid`.
  The fix of each one is `safedep auth login`, which replaces the key and updates the MCP entries. When
  the setup record names a profile, each fix adds `--profile <name>`. When the record names none, as
  after a setup without the inventory use case, status reads the key of the active profile.

  | Code | Compliance | Condition |
  |---|---|---|
  | `API_KEY_EXPIRED` | `noncompliant` | The recorded expiry has passed. |
  | `API_KEY_EXPIRING` | `degraded` | The key expires within 14 days. |
  | `API_KEY_MISSING` | `degraded` | The keychain holds no API key for the profile. |
  | `API_KEY_EXPIRY_UNKNOWN` | no change | No expiry is recorded, for example for a key saved with `--api-key`. |
  | `API_KEY_UNREADABLE` | no change | The keychain cannot be read. The detail gives the error. |

  Status checks the key only in `user` mode, after a setup that linked SafeDep Cloud.
- **Endpoint.** The endpoint ID that the tools send and its source: `SAFEDEP_ENDPOINT_ID`, the user
  cloud file, a CI job, a Kubernetes Pod, or the hostname and machine ID. See
  [Endpoint ID](./setup-install.md#endpoint-id). An endpoint that does not resolve gives the issue
  `INVALID_ENDPOINT_ID`, or `ENDPOINT_ID_REQUIRED` when the machine has no machine ID and no endpoint
  ID is set. pmg and vet cannot sync then, so the compliance value is `degraded`. The fix is
  `safedep setup install --endpoint-id <name>`.
- **Code folders.** The folders whose repositories the daily audit scans, from the setup record, or
  `not scanned`. See [Code folders](./setup-install.md#code-folders).
- **Use cases.** Each use case with its tool and its state: `ready`, `degraded`, `broken`, or `off` for
  a use case that setup did not try. Each issue has a code, a detail and a fix. A use case whose last
  `setup install` failed is `broken` with the issue `SETUP_FAILED`, until a run sets it up. The
  state of a use case comes from local facts only:

  | Code | State | Condition |
  |---|---|---|
  | `TOOL_MISSING` | `broken` | The link or the copy of the tool is gone. |
  | `TOOL_TAMPERED` | `broken` | The link or the copy is not the file that the receipt of the tool names. |
  | `CLOUD_OFF` | `degraded` | The receipt of the package guard tool does not show that setup turned on its cloud connection. |
  | `SETUP_STEP_MISSING` | `broken` | The receipt of the package guard tool does not record the step that installs its shims. |
  | `PER_USER_JOB_MISSING` | `degraded` | The OS scheduler does not hold or does not run the daily audit job. The fix is `safedep setup install`, with the `--profile` of the setup record. With no systemd user manager, the fix names the `systemctl --user` commands that start the job. |
  | `CODE_FOLDER_MISSING` | `degraded` | A code folder of the daily audit is gone, is not a folder, or is not on the drive of the home folder, so the whole audit fails. The fix names the folders to keep, or `--inventory-projects=` when none is left, with the `--profile` of the setup record. |
  | `MCP_KEY_STALE` | `degraded` | The MCP entry of an AI agent holds an API key of the tenant that is not the key of the keychain. The entry stops working when its key expires. The fix is `safedep protect mcp install`, with the `--profile` of the setup record. That command prefers `SAFEDEP_API_KEY` and `SAFEDEP_TENANT_ID` to the keychain, so unset them before you run it. An entry of another tenant belongs to another profile, so status does not report it. |
- **Tools.** Each tool of the CLI catalog with its version, owner, integrity, path and the latest
  version of the cached tool manifest. A tool that the CLI did not install shows its real owner, such
  as `external` for a copy that a person installed by hand.
- **CLI update.** The running CLI version, the latest version and whether an update is available,
  with the command of the owner that installs it.

## Compliance and exit codes

| `compliance` | Exit | Condition |
|---|---|---|
| `compliant` | `0` | Every use case that setup turned on is ready, and every tool that the CLI installed is `verified`. |
| `degraded` | `10` | A use case is degraded, a tool is missing, a shadow copy comes first on PATH, the manifest revokes a tool version or puts it below its minimum version, the endpoint does not resolve, or the API key is missing or expires within 14 days. |
| `noncompliant` | `1` | A use case is broken for a reason other than a missing tool, such as `SETUP_FAILED`, a tool is `tampered`, or the API key expired. |
| `not_configured` | `1` | Setup has not run for this user. The issue `SETUP_NOT_RUN` names `safedep setup install`. |

Other exit codes:

| Code | Meaning |
|------|---------|
| `1` | The command could not read a local file, such as a user cloud file that is not valid. |
| `3` | The machine is a managed endpoint, or a managed source is present that a user can change. |

These issues are warnings and do not change the compliance value:

| Code | Meaning |
|------|---------|
| `PLAN_FEATURE_MISSING` | Your plan doesn't include a SafeDep Cloud feature. |
| `LINK_DIR_NOT_ON_PATH` | The user link folder is not on PATH in this shell. Run `exec $SHELL -l`, or open a new terminal on Windows. |
| `MANIFEST_NOT_CACHED` | No tool manifest is cached. Run `safedep tool manifest sync`. |
| `API_KEY_EXPIRY_UNKNOWN` | The expiry of the API key is not recorded. Run `safedep auth login`, with the `--profile` of the setup record, to replace it with a key whose expiry is recorded. |
| `API_KEY_UNREADABLE` | The keychain cannot be read. |

## JSON

```json
{
  "schema": "safedep.endpoint.status.v1",
  "mode": "user",
  "compliance": "degraded",
  "config": { "source": "/home/me/.config/safedep/cloud.yml", "tenant": "acme.safedep.io" },
  "suite": { "installed": "26.12.1" },
  "cloud": { "state": "not-in-plan", "key_storage": "keychain" },
  "endpoint": { "id": "build-box-7", "source": "user-cloud-file" },
  "use_cases": [
    { "id": "packages", "tool": "pmg", "state": "ready" },
    { "id": "inventory", "tool": "vet", "state": "degraded",
      "issues": [ { "code": "PER_USER_JOB_MISSING", "detail": "the daily audit job is missing from systemd",
                    "fix": "safedep setup install" } ] },
    { "id": "mcp", "state": "ready" }
  ],
  "code_folders": ["/home/me/code"],
  "cli_update": { "current": "1.0.0", "latest": "1.0.0", "available": false },
  "tools": [
    { "name": "pmg", "version": "0.38.0", "owner": "safedep", "integrity": "verified",
      "path": "/home/me/.local/bin/pmg", "update": { "latest": "0.38.0", "available": false } }
  ],
  "shadow_copies": [],
  "issues": [
    { "code": "PLAN_FEATURE_MISSING", "feature": "policy-management",
      "detail": "Your plan doesn't include policy-management. The tools still provide baseline protection",
      "fix": "safedep subscription create" }
  ]
}
```

`cli_update` and `tools[].update` are there when the cached tool manifest names the CLI or the tool.
When an update is available, `available` is `true` and `command` names the command of the owner. They
never carry release notes.

## Examples

```bash
safedep setup status
safedep setup status -o json
```

An expired key gives this issue line in the table mode:

```
API_KEY_EXPIRED: Your API key expired on 2026-12-13. pmg, vet and the MCP server can't reach SafeDep Cloud. Fix: safedep auth login
```

## Authentication

None. The command reads the API key of the profile that the setup record names from the keychain, or
of the active profile when the record names none, as `safedep auth status` does. It does not send the
key.
