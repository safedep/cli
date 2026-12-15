package toolupdate

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"time"

	"github.com/safedep/dry/cloud/managed"
	"github.com/safedep/dry/log"
	"github.com/safedep/dry/release/schema"
	"github.com/safedep/dry/tui"
	"github.com/safedep/dry/tui/output"
	"github.com/safedep/dry/updater"

	"github.com/safedep/cli/internal/toolcache"
	"github.com/safedep/cli/internal/toolrelease"
	clitui "github.com/safedep/cli/internal/tui"
	"github.com/safedep/cli/internal/version"
)

const checkInterval = time.Hour

var (
	// The longest time that Show waits for the check. A check that ends later
	// shows its notice on the next run.
	refreshWait      = 100 * time.Millisecond
	stderrIsTerminal = clitui.StderrIsTerminal
	quiet            = managed.Quiet
)

// Notice is the check of the running CLI for one command. A nil Notice shows
// nothing.
type Notice struct {
	checker *updater.CachedChecker
	store   *toolcache.Store
	done    <-chan error
}

// StartNotice starts the check of the running CLI against the cached tool
// manifest in the background. It returns nil and writes nothing when a person
// cannot see the notice: in agent mode, with JSON output, with no terminal on
// stderr, or when IT or the package manager of the system owns the update of
// the CLI, as managed.Quiet reports.
func StartNotice(ctx context.Context, jsonOutput bool) *Notice {
	if jsonOutput || output.CurrentMode() == output.Agent || version.Version == unstamped || !stderrIsTerminal() || quiet() {
		return nil
	}
	layout, err := toolcache.UserLayout()
	if err != nil {
		log.Warnf("toolupdate: user layout: %v", err)
		return nil
	}
	dirs, err := toolrelease.UserDirs(layout)
	if err != nil {
		log.Warnf("toolupdate: manifest folders: %v", err)
		return nil
	}
	checker, err := updater.NewManifestChecker(updater.ManifestConfig{
		Tool: cliTool,
		// The sync verified the cached manifest, so the check does not verify it again.
		Manifest: func(ctx context.Context) (schema.Manifest, error) { return toolrelease.CachedManifest(ctx, dirs) },
	})
	if err != nil {
		log.Warnf("toolupdate: manifest checker: %v", err)
		return nil
	}
	cached, err := updater.NewCachedChecker(checker, updater.CacheConfig{
		Path:          filepath.Join(dirs.Cache, "cli-update.json"),
		CheckInterval: checkInterval,
	})
	if err != nil {
		log.Warnf("toolupdate: cached checker: %v", err)
		return nil
	}
	return &Notice{checker: cached, store: toolcache.New(layout), done: cached.RefreshIfStale(ctx)}
}

// Show prints the notice on stderr when it is due, at most once a day. A
// failed check prints no new offer.
func (n *Notice) Show() {
	if n == nil {
		return
	}
	select {
	case err := <-n.done:
		if err != nil {
			log.Warnf("toolupdate: check the CLI version: %v", err)
		}
	case <-time.After(refreshWait):
	}
	res, ok := n.checker.DueNotice(version.Version)
	if !ok {
		return
	}
	// A tool update that just moved the copy in the user tool cache still runs as the old version.
	if runsFromCache(n.store) && n.cacheCopyIsLatest(res.LatestVersion) {
		return
	}
	current := strings.TrimPrefix(res.CurrentVersion, "v")
	if command := cliCommand(n.store); command != "" {
		tui.Info("SafeDep CLI %s is available. You have %s. To update, run: %s", res.LatestVersion, current, command)
	} else {
		tui.Info("SafeDep CLI %s is available. You have %s. Update it with the tool that installed it.", res.LatestVersion, current)
	}
	if err := n.checker.MarkNotified(); err != nil {
		log.Warnf("toolupdate: record the notice: %v", err)
	}
}

func (n *Notice) cacheCopyIsLatest(latest string) bool {
	r, err := n.store.Receipt(cliTool)
	if err != nil {
		if !errors.Is(err, toolcache.ErrNoReceipt) {
			log.Warnf("toolupdate: receipt of the CLI: %v", err)
		}
		return false
	}
	return !toolrelease.Older(r.Version, latest)
}
