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
3. The serial is not below the serial of the last verified manifest. A manifest with the same serial
   must have the same bytes. This stops a mirror that sends an old manifest, such as one that does
   not revoke a version yet.
4. The manifest has not expired.

The command fetches the Sigstore trusted root through TUF. The fetch stops with an error after 3
minutes. The CLI keeps the verified manifest and the TUF cache in its cache folder:
`~/.cache/safedep/cli` on Linux, `~/Library/Caches/safedep/cli` on macOS and
`%LocalAppData%\safedep\cli` on Windows.

The serial and the digest of the last verified manifest are in the floor record, next to the tool
folders: `~/.local/share/safedep/manifest/stable.json` on Linux,
`~/Library/Application Support/safedep/manifest/stable.json` on macOS and
`%LocalAppData%\safedep\manifest\stable.json` on Windows. A purge of the cache keeps the floor.
Two commands that sync at the same time take turns on the lock file `stable.lock` in the same folder,
so a sync never writes a serial below the serial that the other one stored. The
command stops with an error when the floor record exists but is not valid. Remove it only when you
trust the next manifest that the command fetches.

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
| `1` | A check failed, a download failed, the floor record is not valid, or a write failed. After a failed check or download, the cache and the floor record keep the last verified manifest. When the write of the floor record succeeds and the write of the cache fails, the floor record holds the new manifest and the cache holds the earlier one. The next sync writes the cache again. The CLI never lowers the floor record. |
