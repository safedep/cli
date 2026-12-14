# safedep auth login

Authenticate with SafeDep Cloud and store credentials in the keychain under the active profile.

By default, runs the OAuth2 device-code flow in the browser, picks an accessible tenant, makes sure the profile holds a valid API key, and stores the OAuth tokens and the API key in the keychain. Pass `--api-key` to skip the OAuth flow and store an API key you already have.

## API key

The device flow keeps the API key that the keychain holds for the profile only when all of these hold:

1. The key belongs to the tenant that you picked.
2. Its recorded expiry is more than 14 days away.
3. SafeDep Cloud accepts it.

Otherwise login creates a new key and prints why, for example `Created a new API key: the stored API key expired on 2026-11-20.` The key is saved with its id and expiry, so the next login and `safedep auth status` can tell when it expires.

A key with no recorded expiry, such as a key saved with `--api-key` or by an earlier CLI, is replaced, because `safedep auth status` cannot warn before it expires.

Login does not revoke the key that it replaces. That key stops working at its own expiry. SafeDep Cloud still sends the expiry email for it. Delete it in app.safedep.io to revoke it at once.

Login keeps the stored key and prints a warning when SafeDep Cloud cannot be reached.

When login cannot create a new key, for example for a user who cannot create keys:

- If SafeDep Cloud still accepts the stored key, login keeps it and prints a warning.
- If the stored key belongs to another tenant, login fails and stores nothing. The OAuth tokens of one tenant next to the key of another would send pmg, vet and data plane commands to the other tenant.
- Otherwise login stores the OAuth tokens, prints a warning and exits with success. `safedep auth status` then shows the state of the old key. pmg and vet need a key: ask a tenant admin for one and save it with `safedep auth login --api-key`.
- With `--rotate-api-key`, login fails and stores nothing.

pmg and vet read the API key from the keychain. Login checks the keychain key, not `SAFEDEP_API_KEY`.

## MCP server entries

`safedep setup install` and `safedep protect mcp install` write a copy of the API key into the SafeDep MCP server entry of each AI agent. When login stores a new API key, with the device flow or with `--api-key`, it also writes the new key into these entries. It changes only the `Authorization` and `X-Tenant-ID` headers of an entry and keeps every other setting, such as an entry that the person disabled. Login prints one line that names the agents, for example:

```
Updated the API key of the SafeDep MCP server for claude-code, cursor. Restart claude-code, cursor to load it.
```

Login updates the global entry of an agent only when all of these hold:

1. The entry has an `Authorization: Bearer` key and an `X-Tenant-ID`, as SafeDep writes them.
2. The entry holds exactly the key that login replaced. An entry with another value, such as a variable reference like `${env:SAFEDEP_API_KEY}` or the key of another profile, stays. `safedep setup status` reports an entry with an older key of the tenant.
3. The new key is of the same tenant as the entry. The entry keeps its URL, so login does not send the key of a new tenant to the server of the old one. It prints a warning that names `safedep protect mcp install` instead.
4. The global config file of the agent has an absolute path. When the home folder is not known, login changes no entry.

Login keeps the URL and the other headers of the entry. It adds no entry to an agent that has none, and it does not change a workspace entry. When login keeps the stored key, it changes no entry.

The key is stored before login writes the entries. When login cannot update the entry of an agent, it prints a warning that names the agent and exits with success. Run `safedep protect mcp install` to write the entries again.

## Synopsis

```
safedep auth login [flags]
safedep auth login --api-key [--api-key-value <key> | --from-stdin] [--tenant <domain>]
```

## Flags

| Flag | Description |
|---|---|
| `--api-key` | Use static API-key login instead of OAuth2 device flow. |
| `--api-key-value <key>` | Supply the API key inline. Only with `--api-key`; prefer `--from-stdin` or `SAFEDEP_API_KEY`. |
| `--from-stdin` | Read API key from stdin. Only with `--api-key`. |
| `--tenant <domain>` | Tenant domain. Used as fallback when none is stored for the profile. |
| `--api-key-expiry-days <n>` | Expiry for API keys created during device login (default 90). Must be more than 14, because login replaces a key that expires within 14 days. With `--rotate-api-key`, any positive value is accepted. |
| `--rotate-api-key` | Create a new API key during device login even when the stored key is valid. |
| `--no-api-key` | Skip API key creation during device login. OAuth tokens are still stored. |

Inherits root flags `--output`, `--profile`, and `--insecure-keychain-fallback`.

## Inputs (precedence)

For `--api-key`:
1. `--api-key-value`
2. `--from-stdin`
3. `SAFEDEP_API_KEY` env var
4. interactive prompt

## Outputs

- Device flow: opens the verification URL in your browser (rich mode) and prints the user code. After the IdP confirms the grant, prints a success line with tenant, profile, and the expiry of the API key that it created or kept.
- API-key flow: verifies the key against the data plane before storing. Prints success on completion.
- Both flows: after a new API key, a line that names each AI agent whose MCP server entry got the key, and a warning for each agent whose entry could not be updated.

## Exit codes

- `0` on success.
- `1` on any failure (cancelled flow, network error, verification failure, missing tenant).
