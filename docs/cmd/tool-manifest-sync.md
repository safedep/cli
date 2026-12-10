# safedep tool manifest sync

Fetch the tool manifest of the stable channel from `pkg.safedep.io`, verify it, and keep it in the
CLI cache. The manifest names the versions of safedep, pmg and vet that the CLI may install.

## Synopsis

```
safedep tool manifest sync [flags]
```

Inherits the root flag `--output` (`table`, `plain`, `json`).

## What it checks

1. The Sigstore bundle signs the manifest with the identity of `publish.yml` of `safedep/packages`
   on `main`, and Rekor logged the signature with an inclusion proof.
2. The manifest is of the stable channel.
3. The serial is not below the serial of the last verified manifest in the cache. A manifest with the
   same serial must have the same bytes. This stops a mirror that sends an old manifest, such as one
   that does not revoke a version yet.
4. The manifest has not expired.

The command fetches the Sigstore trusted root through TUF. The CLI keeps the verified manifest and
the TUF cache in its cache folder: `~/.cache/safedep/cli` on Linux, `~/Library/Caches/safedep/cli` on
macOS and `%LocalAppData%\safedep\cli` on Windows.

## Examples

```bash
safedep tool manifest sync
safedep tool manifest sync -o json
```

The output lists each tool with its current version, its minimum version, its allowed versions and
its revoked versions.

## Authentication

None. The manifest is public.

## Exit codes

| Code | Meaning |
|------|---------|
| `0` | The manifest passed each check. |
| `1` | A check failed, or a download failed. The cache keeps the last verified manifest. |
