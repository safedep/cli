# safedep tool install

Install a SafeDep tool for the current user: `safedep`, `pmg` or `vet`. The command needs no
administrator rights.

## Synopsis

```
safedep tool install <tool> [version] [flags]
```

With no version, the command installs the newest version that the tool manifest allows. A version
may start with `v`, as in `v0.38.0`.

Inherits the root flag `--output` (`table`, `plain`, `json`).

## What it does

1. It looks for each copy of the tool on PATH and in the user link folder. A copy that another owner
   installed, such as Homebrew, npm, an MSI or a downloaded release, stops the install. The command
   names each copy and the commands that remove it, and changes nothing. At a terminal it asks to
   check again after you remove the copies.
2. It fetches and verifies the tool manifest, as [`safedep tool manifest sync`](./tool-manifest-sync.md)
   does.
3. It refuses a version that the manifest revokes, a version below the minimum version of the
   manifest, and a version that the allowed list of the manifest does not name.
4. It verifies the archive for this platform: the release workflow of the tool must match the
   identity pin that the CLI holds, the Sigstore bundle of `checksums.txt` must carry that identity
   and the commit of the release, and the archive must have the digest of `checksums.txt` and of the
   manifest.
5. It unpacks the archive. It refuses an entry with an absolute path, a `..` part, a link of any
   kind, or a size above the limit. Each file must have the digest that the manifest names.
6. It puts the files in the user tool cache, writes a receipt, and links the binary in the user link
   folder: `~/.local/bin` on macOS and Linux, a copy in `%LOCALAPPDATA%\safedep\bin` on Windows.
7. It puts the link folder on PATH: a marked block in the startup files of zsh, bash and fish, or the
   user PATH on Windows. Open a new terminal to use the tool. When no startup file fits, the command
   prints the line to add by hand.

A second install of the same version changes nothing.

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
| `1` | A check, a download or a write failed. A failed check installs nothing. |
| `3` | A copy of the tool from another owner is on PATH or in the link folder. The command changed nothing. |
