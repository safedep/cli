// Package setuprecord keeps the setup record of the user: what setup install
// set up beside the tool receipts. setup status and setup uninstall read it
// with no network call.
package setuprecord

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"path/filepath"

	"github.com/safedep/dry/safefile"

	"github.com/safedep/cli/internal/toolcache"
)

// Format is the format of the record that this CLI writes. Read refuses a
// record of a higher format, because a field that this CLI does not know can
// name a change that an uninstall must undo.
const Format = 1

// ErrNoRecord is returned when setup install has not run for the user.
var ErrNoRecord = errors.New("setuprecord: no setup record")

// ErrNewerFormat is returned for a record that a newer CLI wrote.
var ErrNewerFormat = errors.New("setuprecord: a newer CLI wrote the setup record")

// Record is the setup record. It lives in the user state folder, next to the
// user tool cache, in a file that only the user can read and write. The
// receipt of each tool records the tool files, links and setup commands, so
// the record holds only what no receipt holds. setup install writes it after
// each run. A run adds each use case that it tried and each MCP entry that it
// wrote. It never drops one that an earlier run recorded, because --without
// skips a use case and does not undo it.
//
// The JSON form, with every field present:
//
//	{
//	  "format": 1,
//	  "use_cases": ["packages", "inventory", "mcp"],
//	  "failed_use_cases": ["inventory"],
//	  "mcp_entries": {"claude-code": "/home/a/.claude.json"},
//	  "cloud": "linked",
//	  "missing_features": [],
//	  "key_storage": "keychain",
//	  "profile": "default",
//	  "inventory_projects": ["/home/a/code"]
//	}
type Record struct {
	// Format is the format of the record. See Format.
	Format int `json:"format"`
	// UseCases holds the id of each use case that setup install tried to set
	// up, also when it failed, in setup order: packages, inventory and mcp.
	UseCases []string `json:"use_cases"`
	// FailedUseCases holds the id of each use case whose last setup failed.
	// A later run that sets it up removes it.
	FailedUseCases []string `json:"failed_use_cases"`
	// MCPEntries maps the name of each AI agent whose config file got the
	// SafeDep MCP server entry from setup install, such as claude-code, to
	// the path of that config file. An uninstall removes the entry from each
	// file.
	MCPEntries map[string]string `json:"mcp_entries"`
	// Cloud is the plan scope result of the tenant at the last run: linked,
	// activating, not-in-plan or plan-unchecked.
	Cloud string `json:"cloud"`
	// MissingFeatures names each SafeDep Cloud feature that the plan of the
	// tenant did not include at the last run, such as policy-management.
	MissingFeatures []string `json:"missing_features"`
	// KeyStorage is where the shared credential is: keychain or file. It is
	// the value that setup install wrote into the user cloud file.
	KeyStorage string `json:"key_storage"`
	// Profile is the credential profile of the last setup install that set up
	// the inventory. The daily audit job names it, so setup status checks the
	// job with it.
	Profile string `json:"profile,omitempty"`
	// InventoryProjects holds the code folders whose repositories the daily
	// audit scans. nil means that the person was never asked, and an empty
	// list that they chose no folder. An uninstall removes the job by its ID,
	// so a CLI that does not know this field can ignore it.
	InventoryProjects *[]string `json:"inventory_projects,omitempty"`
}

const fileName = "setup.json"

// Path returns the path of the record of the user of layout.
func Path(layout toolcache.Layout) string {
	return filepath.Join(filepath.Dir(layout.Tools), fileName)
}

// Read returns the record at path, or ErrNoRecord when there is none.
func Read(path string) (Record, error) {
	data, err := safefile.ReadRegular(path)
	if errors.Is(err, fs.ErrNotExist) {
		return Record{}, ErrNoRecord
	}
	if err != nil {
		return Record{}, fmt.Errorf("setuprecord: read %s: %w", path, err)
	}
	var r Record
	if err := json.Unmarshal(data, &r); err != nil {
		return Record{}, fmt.Errorf("setuprecord: %s: %w", path, err)
	}
	if r.Format > Format {
		return Record{}, fmt.Errorf("%w: %s has format %d, this CLI reads format %d", ErrNewerFormat, path, r.Format, Format)
	}
	return r, nil
}

// Write stores r at path with the current format. It writes nothing when the
// file holds the same record, so a repeated setup leaves it untouched.
func Write(path string, r Record) error {
	r.Format = Format
	if r.UseCases == nil {
		r.UseCases = []string{}
	}
	if r.FailedUseCases == nil {
		r.FailedUseCases = []string{}
	}
	if r.MCPEntries == nil {
		r.MCPEntries = map[string]string{}
	}
	if r.MissingFeatures == nil {
		r.MissingFeatures = []string{}
	}
	data, err := json.MarshalIndent(r, "", "  ")
	if err != nil {
		return err
	}
	data = append(data, '\n')
	current, err := safefile.ReadRegular(path)
	switch {
	case err == nil && bytes.Equal(current, data):
		return nil
	case err != nil && !errors.Is(err, fs.ErrNotExist):
		return fmt.Errorf("setuprecord: read %s: %w", path, err)
	}
	if _, err := safefile.MkdirPrivate(filepath.Dir(path)); err != nil {
		return fmt.Errorf("setuprecord: %w", err)
	}
	return safefile.WriteFile(path, data, 0o600)
}
