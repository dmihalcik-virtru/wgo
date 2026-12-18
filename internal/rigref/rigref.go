// Package rigref provides the minimal rig identity boundary needed by core wgo.
//
// The full `wgo rig` implementation lives in the `rig/` Go submodule (`wgo-rig`).
// Core wgo only needs to recognise rig directories and workspaces so discovery,
// cleanup, dashboard, `wgo to`, `wgo join`, and `wgo doctor` leave them alone,
// and so `wgo .` / `wgo statusline` can label a rig checkout with its name and pin.
package rigref

import (
	"os"
	"path/filepath"
	"strings"

	"github.com/dmihalcik-virtru/wgo/models"
	"github.com/pelletier/go-toml/v2"
)

// WorkspacePrefix is the prefix every jj workspace a rig creates is named with.
const WorkspacePrefix = "rig-"

// ManifestName is the file that records a rig's contents. Its presence is what
// makes a directory a rig.
const ManifestName = "rig.toml"

// SrcDir is the subdirectory of a rig holding the checkouts.
const SrcDir = "src"

// ManifestPath returns the path to a rig's manifest file.
func ManifestPath(rigRoot string) string {
	return filepath.Join(rigRoot, ManifestName)
}

// IsWorkspace reports whether a jj workspace belongs to a rig.
//
// Both signals are checked because neither alone is sufficient. Path matching
// misses nothing but requires knowing rigDir, which callers enumerating
// workspaces from the repo side may not have configured; the name prefix
// travels with the workspace itself and survives a moved or reconfigured rig
// directory.
func IsWorkspace(rigDir, wsPath, wsName string) bool {
	if strings.HasPrefix(wsName, WorkspacePrefix) {
		return true
	}
	return UnderDir(rigDir, wsPath)
}

// UnderDir reports whether path is at or beneath rigDir. An empty rigDir
// matches nothing.
func UnderDir(rigDir, path string) bool {
	if strings.TrimSpace(rigDir) == "" || strings.TrimSpace(path) == "" {
		return false
	}
	root := filepath.Clean(rigDir)
	p := filepath.Clean(path)
	return p == root || strings.HasPrefix(p, root+string(filepath.Separator))
}

// RootContaining walks up from dir looking for a rig root (a directory with a
// rig.toml), bounded by rigDir so the search cannot wander into unrelated parents.
func RootContaining(rigDir, dir string) string {
	if !UnderDir(rigDir, dir) {
		return ""
	}
	for {
		if _, err := os.Stat(ManifestPath(dir)); err == nil {
			return dir
		}
		parent := filepath.Dir(dir)
		if parent == dir || !UnderDir(rigDir, parent) {
			return ""
		}
		dir = parent
	}
}

type manifestSummary struct {
	Name      string            `toml:"name"`
	Checkouts []checkoutSummary `toml:"checkout"`
}

type checkoutSummary struct {
	Dir    string `toml:"dir"`
	Commit string `toml:"commit"`
	Tag    string `toml:"tag"`
}

// ResolveRef identifies the rig a directory belongs to, for `wgo .` and the
// statusline. Returns nil when dir is not inside a rig under rigDir.
func ResolveRef(rigDir, dir string) *models.RigRef {
	root := RootContaining(rigDir, dir)
	if root == "" {
		return nil
	}
	ref := &models.RigRef{Name: filepath.Base(root), Path: root}
	data, err := os.ReadFile(ManifestPath(root))
	if err != nil {
		return ref
	}
	var m manifestSummary
	if err := toml.Unmarshal(data, &m); err != nil {
		return ref
	}
	if m.Name != "" {
		ref.Name = m.Name
	}
	if c := checkoutFor(m.Checkouts, root, dir); c != nil {
		ref.Pin = pinLabel(*c)
	}
	return ref
}

// Label renders a rig reference as "<name>@<pin>", or just "<name>" when the
// pin is unknown.
func Label(r models.RigRef) string {
	if r.Pin == "" {
		return r.Name
	}
	return r.Name + "@" + r.Pin
}

func checkoutFor(checkouts []checkoutSummary, rigRoot, dir string) *checkoutSummary {
	rel, err := filepath.Rel(filepath.Join(rigRoot, SrcDir), dir)
	if err != nil {
		return nil
	}
	name, _, _ := strings.Cut(filepath.ToSlash(rel), "/")
	if name == "" || name == "." || name == ".." {
		return nil
	}
	for i := range checkouts {
		if checkouts[i].Dir == name {
			return &checkouts[i]
		}
	}
	return nil
}

func pinLabel(c checkoutSummary) string {
	if c.Tag != "" {
		return c.Tag
	}
	if len(c.Commit) > 12 {
		return c.Commit[:12]
	}
	return c.Commit
}
