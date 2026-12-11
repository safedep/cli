// Package acceptance runs the real safedep binary against pkg.safedep.io and
// SafeDep Cloud. catalog.yaml lists one guarantee for each script.
package acceptance

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"

	"go.yaml.in/yaml/v3"
)

type tier string

const (
	tierP0 tier = "P0"
	tierP1 tier = "P1"
	tierP2 tier = "P2"
)

type guarantee struct {
	ID        string   `yaml:"id"`
	Title     string   `yaml:"title"`
	Category  string   `yaml:"category"`
	Tier      tier     `yaml:"tier"`
	Guarantee string   `yaml:"guarantee"`
	Labels    []string `yaml:"labels"`
	// Gap says why the guarantee has no script yet.
	Gap string `yaml:"gap"`
}

type catalog struct {
	byID map[string]guarantee
}

// selector filters guarantees by category and labels. An empty field matches
// every guarantee. A guarantee matches the labels when it has one of them.
type selector struct {
	category string
	labels   []string
}

func (s selector) empty() bool { return s.category == "" && len(s.labels) == 0 }

// selects reports whether the script with id runs under sel. A script with no
// catalog entry runs only when the selector is empty, so a filtered run never
// picks a script that the catalog does not name.
func (c *catalog) selects(id string, sel selector) bool {
	g, ok := c.byID[id]
	if !ok {
		return sel.empty()
	}
	if sel.category != "" && g.Category != sel.category {
		return false
	}
	if len(sel.labels) > 0 && !slices.ContainsFunc(sel.labels, func(l string) bool { return slices.Contains(g.Labels, l) }) {
		return false
	}
	return true
}

func (c *catalog) has(id string) bool {
	_, ok := c.byID[id]
	return ok
}

func loadCatalog(path string) (*catalog, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read catalog: %w", err)
	}
	var gs []guarantee
	if err := yaml.Unmarshal(data, &gs); err != nil {
		return nil, fmt.Errorf("parse catalog: %w", err)
	}
	c := &catalog{byID: make(map[string]guarantee, len(gs))}
	for _, g := range gs {
		if g.ID == "" {
			return nil, fmt.Errorf("catalog entry with no id: %+v", g)
		}
		// The selector filters on the category, so a category that does not
		// match the id would leave the script out of a filtered run.
		if head, _, _ := strings.Cut(g.ID, "/"); g.Category != head {
			return nil, fmt.Errorf("catalog %s: category %q must be the first segment of the id, %q", g.ID, g.Category, head)
		}
		if _, dup := c.byID[g.ID]; dup {
			return nil, fmt.Errorf("duplicate catalog id: %s", g.ID)
		}
		switch g.Tier {
		case tierP0, tierP1, tierP2:
		default:
			return nil, fmt.Errorf("catalog %s: tier %q is not P0, P1 or P2", g.ID, g.Tier)
		}
		c.byID[g.ID] = g
	}
	return c, nil
}

// scriptFile is one script: its path, its folder under the scripts root and
// its id, which is the path under the root without ".txtar".
type scriptFile struct {
	path   string
	relDir string
	id     string
}

func discoverScripts(root string) ([]scriptFile, error) {
	var out []scriptFile
	err := filepath.WalkDir(root, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() || filepath.Ext(path) != ".txtar" {
			return nil
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		out = append(out, scriptFile{
			path:   path,
			relDir: filepath.ToSlash(filepath.Dir(rel)),
			id:     strings.TrimSuffix(filepath.ToSlash(rel), ".txtar"),
		})
		return nil
	})
	sort.Slice(out, func(i, j int) bool { return out[i].id < out[j].id })
	return out, err
}
