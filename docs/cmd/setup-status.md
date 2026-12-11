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

The command reads local files only: the user cloud file, the setup record that
[`safedep setup install`](./setup-install.md) writes, the tool receipts, PATH, the config files of the
AI agents and the cached tool manifest. It makes no network call, does not open the keychain, asks no
question and writes no file. It runs no tool command. It asks the OS scheduler for the daily audit
job, with the credential profile that the setup record names.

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
- **Endpoint.** The endpoint id that the tools send and its source: `SAFEDEP_ENDPOINT_ID`, the user
  cloud file, a CI job, a Kubernetes Pod, or the host name and machine id. See
  [Endpoint id](./setup-install.md#endpoint-id). An endpoint that does not resolve gives the issue
  `INVALID_ENDPOINT_ID`, or `ENDPOINT_ID_REQUIRED` when nothing names it and the host has no machine
  id. pmg and vet cannot sync then, so the compliance value is `degraded`. The fix is
  `safedep setup install --endpoint-id <name>`.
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
  | `PER_USER_JOB_MISSING` | `degraded` | The OS scheduler does not hold or does not run the daily audit job. With no systemd user manager, the fix names the `systemctl --user` commands that start the job. |
- **Tools.** Each tool of the CLI catalog with its version, owner, integrity, path and the latest
  version of the cached tool manifest. A tool that the CLI did not install shows its real owner, such
  as `external` for a copy that a person installed by hand.
- **CLI update.** The running CLI version, the latest version and whether an update is available,
  with the command of the owner that installs it.

## Compliance and exit codes

| `compliance` | Exit | Condition |
|---|---|---|
| `compliant` | `0` | Every use case that setup turned on is ready, and every tool that the CLI installed is `verified`. |
| `degraded` | `10` | A use case is degraded, a tool is missing, a shadow copy comes first on PATH, the manifest revokes a tool version or puts it below its minimum version, or the endpoint does not resolve. |
| `noncompliant` | `1` | A use case is broken for a reason other than a missing tool, such as `SETUP_FAILED`, or a tool is `tampered`. |
| `not_configured` | `1` | Setup has not run for this user. The issue `SETUP_NOT_RUN` names `safedep setup install`. |

Other exit codes:

| Code | Meaning |
|------|---------|
| `1` | The command could not read a local file, such as a user cloud file that is not valid. |
| `3` | The machine is a managed endpoint, or a managed source is present that a user can change. |

These issues are warnings and do not change the compliance value:

| Code | Meaning |
|------|---------|
| `PLAN_FEATURE_MISSING` | The plan of the tenant does not include a SafeDep Cloud feature. |
| `LINK_DIR_NOT_ON_PATH` | The user link folder is not on PATH in this shell. Run `exec $SHELL -l`, or open a new terminal on Windows. |
| `MANIFEST_NOT_CACHED` | No verified tool manifest is in the cache. Run `safedep tool manifest sync`. |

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
      "issues": [ { "code": "PER_USER_JOB_MISSING", "detail": "the daily audit job is not in the systemd scheduler",
                    "fix": "safedep setup install" } ] },
    { "id": "mcp", "state": "ready" }
  ],
  "cli_update": { "current": "1.0.0", "latest": "1.0.0", "available": false },
  "tools": [
    { "name": "pmg", "version": "0.38.0", "owner": "safedep", "integrity": "verified",
      "path": "/home/me/.local/bin/pmg", "update": { "latest": "0.38.0", "available": false } }
  ],
  "shadow_copies": [],
  "issues": [
    { "code": "PLAN_FEATURE_MISSING", "feature": "policy-management",
      "detail": "The plan of the tenant does not include policy-management. The tools keep their baseline protection",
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

## Authentication

None. The command does not read the credential.
