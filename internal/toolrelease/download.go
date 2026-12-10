package toolrelease

import (
	"context"
	"fmt"
	"net/url"
	"path"
	"path/filepath"
	"sort"

	"github.com/safedep/dry/release/schema"
	"github.com/safedep/dry/release/verifier"
	"github.com/safedep/dry/safefile"

	"github.com/safedep/cli/internal/toolcache"
)

// Download resolves the version of tool in the verified manifest m, verifies
// the archive of that version for platform, unpacks it into dest and checks
// each file that the manifest names against its digest. An empty version
// takes the current version of the manifest. It returns the release
// for toolcache, with a link for the binary of the tool.
//
// The order of the checks: the version against revoked, min_version and
// allowed. Then the pin of the catalog against the source of the artifact,
// the signature of checksums.txt against the pin, and the digest of the
// archive. The files are unpacked only after the archive passed.
func (c *Client) Download(ctx context.Context, m schema.Manifest, tool, version, platform, dest string) (toolcache.Release, error) {
	if err := CheckTool(tool); err != nil {
		return toolcache.Release{}, err
	}
	version, err := resolveVersion(m, tool, version)
	if err != nil {
		return toolcache.Release{}, err
	}
	f := &releaseFetcher{f: c.fetcher, docs: map[string][]byte{}}
	artifacts, err := verifier.Release(ctx, m, tool, version, f)
	if err != nil {
		return toolcache.Release{}, err
	}
	a, ok := artifacts[platform]
	if !ok {
		return toolcache.Release{}, fmt.Errorf("%s %s has no release for %s", tool, version, platform)
	}
	pin, err := pinFor(tool, a)
	if err != nil {
		return toolcache.Release{}, err
	}
	f.archive = a.URL
	archive, err := c.verifier.VerifyArtifact(ctx, m, tool, version, platform, pin, f)
	if err != nil {
		return toolcache.Release{}, fmt.Errorf("verify %s %s: %w", tool, version, err)
	}
	u, err := url.Parse(a.URL)
	if err != nil {
		return toolcache.Release{}, fmt.Errorf("toolrelease: artifact URL: %w", err)
	}
	if err := unpack(archive, path.Base(u.Path), dest); err != nil {
		return toolcache.Release{}, fmt.Errorf("unpack %s %s: %w", tool, version, err)
	}
	files, err := checkFiles(a.Files, dest, binaryName(tool, platform))
	if err != nil {
		return toolcache.Release{}, fmt.Errorf("%s %s: %w", tool, version, err)
	}
	return toolcache.Release{Tool: tool, Version: version, Files: files}, nil
}

// checkFiles returns the files that the manifest names, in name order, after
// a check of each digest. The digest of the archive covers these bytes
// already. The second check keeps a file that the manifest does not describe
// out of the cache.
func checkFiles(want map[string]string, dir, binary string) ([]toolcache.File, error) {
	if _, ok := want[binary]; !ok {
		return nil, fmt.Errorf("the manifest names no file %s", binary)
	}
	names := make([]string, 0, len(want))
	for name := range want {
		names = append(names, name)
	}
	sort.Strings(names)
	files := make([]toolcache.File, 0, len(names))
	for _, name := range names {
		if !validSegment(name) {
			return nil, fmt.Errorf("the manifest names the file %s", printable(name))
		}
		p := filepath.Join(dir, name)
		got, err := safefile.SHA256(p)
		if err != nil {
			return nil, fmt.Errorf("file %s of the manifest: %w", name, err)
		}
		if got != want[name] {
			return nil, fmt.Errorf("file %s: digest %s, the manifest gives %s", name, got, want[name])
		}
		files = append(files, toolcache.File{Name: name, Source: p, Link: name == binary})
	}
	return files, nil
}
