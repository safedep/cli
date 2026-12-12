# safedep tool install

Install a SafeDep tool of the CLI catalog for the current user. The command needs no administrator
rights.

## Synopsis

```
safedep tool install <tool> [version] [--check] [flags]
```

| Flag | Meaning |
|------|---------|
| `--check` | Run the checks of steps 1 to 4 and print the plan: the installed version, the version to install and the action. Change no tool file, link, receipt or PATH. |

With `--check`, the output has the form of the plan of [`safedep tool update`](./tool-update.md).
`suite` names the suite of the manifest only when the version to install is the version of that
suite, because only then does the receipt record the suite. Otherwise `suite` is empty.

With no version, the command installs the current version of the tool manifest. When the manifest
revokes the current version, the command installs the newest allowed version that passes each check.
A version with no archive for this platform is skipped, and the next allowed version is tried. A
version that you name must have an archive for this platform. A version may start with `v`, as in
`v0.38.0`.

Inherits the root flag `--output` (`table`, `plain`, `json`).

## What it does

On a managed endpoint, or when a user can change a managed source, the command refuses first with
exit code 3 and the code `MANAGED_ENDPOINT` or `UNTRUSTED_MANAGED_SOURCE`, with no network and no write.

1. It refuses a tool that the CLI catalog does not name. The error lists the tools of the catalog.
2. It looks for each copy of the tool on PATH and in the user link folder. A copy that another owner
   installed, such as Homebrew, npm, an MSI or a downloaded release, stops the install. The command
   names each copy and the commands that remove it, and changes nothing. At a terminal it asks to
   check again after you remove the copies.
3. It fetches and verifies the tool manifest, as [`safedep tool manifest sync`](./tool-manifest-sync.md)
   does.
4. It refuses a version that the manifest revokes, a version below the minimum version of the
   manifest, and a version that the allowed list of the manifest does not name.
5. It verifies the archive for this platform: the release workflow of the tool must match the
   identity pin that the CLI holds, the Sigstore bundle of `checksums.txt` must carry that identity
   and the commit of the release, and the archive must have the digest of `checksums.txt` and of the
   manifest.
6. It unpacks the archive. It refuses an entry with an absolute path, a `..` part, a link of any
   kind, a size above the limit, a Windows device name such as `CON` or `nul.txt`, or a trailing dot
   or space. Each file must have the digest that the manifest names, and a name that starts with a
   letter or a digit.
7. It puts the files in the user tool cache, writes a receipt, and links the binary in the user link
   folder: `~/.local/bin` on macOS and Linux, a copy in `%LOCALAPPDATA%\safedep\bin` on Windows.
   When the version is the version of the suite of the manifest, the receipt records that suite.
8. It puts the link folder on PATH: a marked block in the startup files of zsh, bash and fish, or the
   user PATH on Windows. Open a new terminal to use the tool. When no startup file fits, the command
   prints the line to add by hand: a `setenv` line for csh and tcsh, an `export` line for any other
   shell.

Steps 1 and 2 need no network and write nothing. A refusal there leaves the machine as it was.

A second install of the same version changes nothing.

Steps 7 and 8 hold the lock file `tools.lock` in the user tool cache. Two installs that run at the
same time take turns there, so the receipt always names the version that the link runs. When
another safedep run holds the lock, the command writes `Waiting for another safedep process to
finish...` to stderr and waits with no time limit.

## Examples

```bash
safedep tool install pmg
safedep tool install vet
safedep tool install safedep 0.12.1
```

The install script of the CLI ends with `safedep tool install safedep`.

## Authentication

None. The releases are public.

## Exit codes

| Code | Meaning |
|------|---------|
| `0` | The tool is installed. |
| `1` | A check, a download or a write failed. A failed check installs nothing. A manifest that fails verification gives this code. |
| `3` | The command refused and installed nothing. A copy of the tool from another owner is on PATH or in the link folder, or the CLI catalog does not name the tool: the command changed nothing. The manifest revokes the version, the version is below the minimum version of the manifest, or the allowed list of the manifest does not name it: the command synced the manifest first, so the cache and the floor record can hold a newer verified manifest. The CLI never lowers the floor record. |
