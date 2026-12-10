[![npm](https://img.shields.io/npm/v/@safedep/cli?style=flat-square)](https://www.npmjs.com/package/@safedep/cli)
[![License](https://img.shields.io/github/license/safedep/cli?style=flat-square)](LICENSE)
[![CI](https://img.shields.io/github/actions/workflow/status/safedep/cli/goreleaser.yml?style=flat-square)](https://github.com/safedep/cli/actions)
[![Website](https://img.shields.io/badge/Website-safedep.io-3b82f6?style=flat-square)](https://safedep.io)

# SafeDep CLI

`safedep` is SafeDep Cloud on the command line. Manage auth, query endpoint
telemetry, harden AI coding agents, and integrate with your security toolchain.
Built for humans and the agents they work with.

## TL;DR

```bash
npx @safedep/cli setup mcp install
```

One command authenticates you with SafeDep Cloud, detects your AI coding agents
(Claude Code, Cursor, Gemini CLI, and more), and injects MCP-based threat protection
into each one.

## Install

Homebrew (macOS and Linux):

```bash
brew install safedep/tap/cli
```

<details>
<summary>Other installation options</summary>

npm:

```bash
npm install -g @safedep/cli
```

pnpm:

```bash
pnpm add -g @safedep/cli
```

Bun:

```bash
bun add -g @safedep/cli
```

Download prebuilt binaries for Linux, macOS, and Windows from the
[GitHub Releases](https://github.com/safedep/cli/releases) page.

</details>

At a terminal, the CLI shows at most one notice a day when the cached tool manifest names a newer CLI.
The notice names the update command of the tool that installed your copy. Agent mode, `-o json`, a
stderr that is not a terminal, and a managed endpoint show no notice. An agent reads the same facts
from [`safedep tool list -o json`](./docs/cmd/tool-list.md).

## Get started

```bash
# Authenticate with SafeDep Cloud
safedep auth login

# Check your endpoint fleet
safedep endpoint status

# Query your security telemetry
safedep query exec --sql "select name, version from packages limit 10"

# Protect your AI coding agents
safedep setup mcp install
```

## What safedep can do

**Authentication and profiles**: `safedep auth`
Log in to SafeDep Cloud, manage credential profiles, and switch between tenants.

**Endpoint fleet intelligence**: `safedep endpoint`
Monitor the health of every endpoint reporting to your tenant, list active machines,
and drill into package inventory and recent activity.

**Policy management**: `safedep policy`
Edit the one policy of your tenant: the policy base, policy overrides that select
endpoints and projects by label, and package rules that trust or block packages.
Review each policy change before you publish it, and roll back from any policy revision.
See which rule made each decision of pmg and the pull request check, and where.

**Projects and labels**: `safedep project`
List projects by label selector, set `custom/` labels, and see which policy applies
to a project and why.

**Audit log**: `safedep audit`
See who changed the policy, what, and when.

**Workload identity**: `safedep workload`
Let GitHub Actions jobs call SafeDep Cloud with no API key. Create the trust rules
that say which repositories, refs and events get a credential, and see why a job
got none.

**Security telemetry queries**: `safedep query`
Run SQL against SafeDep Cloud's query service. Inspect packages, events, and findings
across your entire fleet.

**On-demand package scanning**: `safedep package scan`
Submit a package version (OSS library, editor extension, and more) for malware
scanning via SafeDep Cloud, then track the verdict and read the full report.

**Subscription and plan**: `safedep subscription`
Check your plan status, start a free trial, subscribe, and manage on-demand
(usage-based) billing. Low-level billing is handled in the hosted portal.

**AI agent protection**: `safedep protect mcp`
Inject or remove the SafeDep MCP server from detected AI coding agents. Supports
Claude Code, Cursor, Gemini CLI, and more.

**Integrations**: `safedep integration`
Push SafeDep malware findings to external security tools. JFrog XRay is supported.

## Learn more

- [Documentation](https://docs.safedep.io): guides, concepts, and API reference
- [SafeDep Cloud](https://app.safedep.io): the platform behind the CLI
- [GitHub Issues](https://github.com/safedep/cli/issues): bug reports and feature requests

<details>
<summary>Full command reference</summary>

| Command | Description |
|---------|-------------|
| [`safedep auth login`](./docs/cmd/auth-login.md) | Authenticate with SafeDep Cloud |
| [`safedep auth logout`](./docs/cmd/auth-logout.md) | Remove credentials for the active profile |
| [`safedep auth status`](./docs/cmd/auth-status.md) | Show authentication status |
| [`safedep auth token`](./docs/cmd/auth-token.md) | Print the OAuth access token for the active profile |
| [`safedep auth profile list`](./docs/cmd/auth-profile-list.md) | List credential profiles |
| [`safedep endpoint status`](./docs/cmd/endpoint-status.md) | Show fleet health |
| [`safedep endpoint list`](./docs/cmd/endpoint-list.md) | List endpoints with filters |
| [`safedep endpoint show`](./docs/cmd/endpoint-show.md) | Show endpoint detail |
| [`safedep endpoint activity list`](./docs/cmd/endpoint-activity-list.md) | List recent endpoint activity |
| [`safedep endpoint inventory list`](./docs/cmd/endpoint-inventory-list.md) | List current endpoint inventory |
| [`safedep endpoint label set`](./docs/cmd/endpoint-label-set.md) | Set custom labels on endpoints |
| [`safedep endpoint label delete`](./docs/cmd/endpoint-label-delete.md) | Delete custom labels from endpoints |
| [`safedep endpoint policy show`](./docs/cmd/endpoint-policy-show.md) | Show the policy of an endpoint and the source of each value |
| [`safedep policy show`](./docs/cmd/policy-show.md) | Show a summary of the tenant policy |
| [`safedep policy get`](./docs/cmd/policy-get.md) | Write the policy settings document as YAML |
| [`safedep policy edit`](./docs/cmd/policy-edit.md) | Edit the policy settings document in your editor |
| [`safedep policy change list`](./docs/cmd/policy-change-list.md) | List policy changes |
| [`safedep policy change show`](./docs/cmd/policy-change-show.md) | Show what a policy change does |
| [`safedep policy change edit`](./docs/cmd/policy-change-edit.md) | Edit the policy settings of an open policy change |
| [`safedep policy change sync`](./docs/cmd/policy-change-sync.md) | Move the base of a policy change to the head revision |
| [`safedep policy change publish`](./docs/cmd/policy-change-publish.md) | Publish a policy change as a new policy revision |
| [`safedep policy change delete`](./docs/cmd/policy-change-delete.md) | Delete an open policy change |
| [`safedep policy change create`](./docs/cmd/policy-change-create.md) | Create a policy change that restores an old revision |
| [`safedep policy revision list`](./docs/cmd/policy-revision-list.md) | List policy revisions |
| [`safedep policy revision show`](./docs/cmd/policy-revision-show.md) | Show one policy revision with its policy settings |
| [`safedep policy rule create`](./docs/cmd/policy-rule-create.md) | Create a trust entry or block entries |
| [`safedep policy rule list`](./docs/cmd/policy-rule-list.md) | List package rules |
| [`safedep policy rule show`](./docs/cmd/policy-rule-show.md) | Show one package rule |
| [`safedep policy rule update`](./docs/cmd/policy-rule-update.md) | Change the reason, expiry, ticket or requester of a package rule |
| [`safedep policy rule delete`](./docs/cmd/policy-rule-delete.md) | Delete a package rule |
| [`safedep policy decision list`](./docs/cmd/policy-decision-list.md) | List the decisions that the policy made, and where |
| [`safedep audit event list`](./docs/cmd/audit-event-list.md) | List audit events of the tenant |
| [`safedep workload provider list`](./docs/cmd/workload-provider-list.md) | List the workload identity providers of the tenant |
| [`safedep workload rule create`](./docs/cmd/workload-rule-create.md) | Create a workload trust rule |
| [`safedep workload rule list`](./docs/cmd/workload-rule-list.md) | List workload trust rules |
| [`safedep workload rule show`](./docs/cmd/workload-rule-show.md) | Show one workload trust rule |
| [`safedep workload rule delete`](./docs/cmd/workload-rule-delete.md) | Delete a workload trust rule |
| [`safedep workload exchange list`](./docs/cmd/workload-exchange-list.md) | List workload exchanges, newest first |
| [`safedep query exec`](./docs/cmd/query-exec.md) | Execute a SQL query against SafeDep Cloud |
| [`safedep query schema list`](./docs/cmd/query-schema-list.md) | List tables in the query schema |
| [`safedep query schema show`](./docs/cmd/query-schema-show.md) | Show one table from the query schema |
| [`safedep query schema get`](./docs/cmd/query-schema-get.md) | Get the full schema in one call (for AI agents and scripts) |
| [`safedep project sync`](./docs/cmd/project-sync.md) | Sync GitHub or Bitbucket repositories into SafeDep projects |
| [`safedep project list`](./docs/cmd/project-list.md) | List projects with their labels |
| [`safedep project show`](./docs/cmd/project-show.md) | Show one project with its labels and policy |
| [`safedep project label set`](./docs/cmd/project-label-set.md) | Set custom labels on projects |
| [`safedep project label delete`](./docs/cmd/project-label-delete.md) | Delete custom labels from projects |
| [`safedep project policy show`](./docs/cmd/project-policy-show.md) | Show the policy of a project and the source of each value |
| [`safedep project scan create`](./docs/cmd/project-scan-create.md) | Submit project scans by name to SafeDep Cloud-hosted scanners |
| [`safedep project scan list`](./docs/cmd/project-scan-list.md) | List project scans with filters |
| [`safedep package scan run`](./docs/cmd/package-scan-run.md) | Submit a package for on-demand scanning |
| [`safedep package scan get`](./docs/cmd/package-scan-get.md) | Get the status and verdict of a scan |
| [`safedep package scan list`](./docs/cmd/package-scan-list.md) | List package scans |
| [`safedep package scan show`](./docs/cmd/package-scan-show.md) | Show the full report of a completed scan |
| [`safedep subscription status`](./docs/cmd/subscription-status.md) | Show subscription status |
| [`safedep subscription pricing`](./docs/cmd/subscription-pricing.md) | Show published plan and add-on prices |
| [`safedep subscription trial enable`](./docs/cmd/subscription-trial-enable.md) | Activate the free trial |
| [`safedep subscription create`](./docs/cmd/subscription-create.md) | Subscribe to the Team plan |
| [`safedep subscription ondemand enable`](./docs/cmd/subscription-ondemand-enable.md) | Enable on-demand (overage) billing |
| [`safedep subscription ondemand disable`](./docs/cmd/subscription-ondemand-disable.md) | Disable on-demand (overage) billing |
| [`safedep subscription ondemand status`](./docs/cmd/subscription-ondemand-status.md) | Show on-demand billing state |
| [`safedep subscription addon list`](./docs/cmd/subscription-addon-list.md) | List purchased add-ons |
| [`safedep subscription addon add`](./docs/cmd/subscription-addon-add.md) | Buy an add-on |
| [`safedep subscription addon remove`](./docs/cmd/subscription-addon-remove.md) | Remove an add-on |
| [`safedep subscription customer create`](./docs/cmd/subscription-customer-create.md) | Create the billing customer profile |
| [`safedep subscription customer show`](./docs/cmd/subscription-customer-show.md) | Show the billing customer profile |
| [`safedep subscription portal open`](./docs/cmd/subscription-portal-open.md) | Open the billing portal |
| [`safedep protect mcp status`](./docs/cmd/protect-mcp-status.md) | Show SafeDep MCP integration status for detected AI agents |
| [`safedep protect mcp install`](./docs/cmd/protect-mcp-install.md) | Inject SafeDep MCP server config into detected AI agents |
| [`safedep protect mcp uninstall`](./docs/cmd/protect-mcp-uninstall.md) | Remove SafeDep MCP server config from detected AI agents |
| [`safedep integration bitbucket link create`](./docs/cmd/integration-bitbucket-link-create.md) | Issue a link code for a Bitbucket workspace |
| [`safedep integration bitbucket link list`](./docs/cmd/integration-bitbucket-link-list.md) | List Bitbucket workspaces linked to the tenant |
| [`safedep integration bitbucket link delete`](./docs/cmd/integration-bitbucket-link-delete.md) | Unlink a Bitbucket workspace from the tenant |
| [`safedep integration bitbucket repository list`](./docs/cmd/integration-bitbucket-repository-list.md) | List repositories of a linked Bitbucket workspace |
| [`safedep integration bitbucket allowlist update`](./docs/cmd/integration-bitbucket-allowlist-update.md) | Update the Bitbucket scan scope and repository allowlist |
| [`safedep integration jfrog run`](./docs/cmd/integration-jfrog-run.md) | Push SafeDep malware findings to JFrog XRay |
| [`safedep integration jfrog cursor set`](./docs/cmd/integration-jfrog-cursor-set.md) | Set the JFrog feed cursor to a timestamp for the active profile |
| [`safedep integration jfrog cursor remove`](./docs/cmd/integration-jfrog-cursor-remove.md) | Remove the saved JFrog feed cursor for the active profile |
| [`safedep tool install`](./docs/cmd/tool-install.md) | Install safedep, pmg or vet for the current user |
| [`safedep tool update`](./docs/cmd/tool-update.md) | Move the installed SafeDep tools to the newest suite |
| [`safedep tool uninstall`](./docs/cmd/tool-uninstall.md) | Remove a SafeDep tool that safedep installed |
| [`safedep tool manifest sync`](./docs/cmd/tool-manifest-sync.md) | Fetch and verify the signed tool manifest |
| [`safedep tool list`](./docs/cmd/tool-list.md) | List the SafeDep tools and their install state |
| [`safedep tool show`](./docs/cmd/tool-show.md) | Show the install state of one SafeDep tool |
| [`safedep tool suite show`](./docs/cmd/tool-suite-show.md) | Show the tool versions of the suite |
| [`safedep setup install`](./docs/cmd/setup-install.md) | Sign in, install the tools of a suite and set up each use case |
| [`safedep setup status`](./docs/cmd/setup-status.md) | Show the SafeDep setup and its compliance for the current user |
| [`safedep setup mcp install`](./docs/cmd/setup-mcp-install.md) | Guided onboarding: authenticate and configure AI agents |
| [`safedep setup uninstall`](./docs/cmd/setup-uninstall.md) | Remove the SafeDep setup of the current user |
| [`safedep version`](./docs/cmd/version.md) | Print CLI version |

</details>
