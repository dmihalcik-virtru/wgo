package cmd

import (
	"fmt"
	"path/filepath"
	"sort"

	"github.com/virtru/wgo/internal/jj"
	"github.com/virtru/wgo/internal/store"
)

// resolveMainRepo returns the cleaned filesystem root of the main jj workspace
// containing path, falling back to the workspace root if MainWorkspaceRoot
// fails.
func resolveMainRepo(jjc jj.Client, path string) (string, error) {
	absPath, err := filepath.Abs(path)
	if err != nil {
		return "", fmt.Errorf("failed to resolve path: %w", err)
	}
	if mainRoot, err := jjc.MainWorkspaceRoot(absPath); err == nil && mainRoot != "" {
		return filepath.Clean(mainRoot), nil
	}
	root, err := jjc.Root(absPath)
	if err != nil {
		return "", fmt.Errorf("failed to get repository root: %w", err)
	}
	return filepath.Clean(root), nil
}

// originRemoteURL returns the "origin" remote URL for repoPath, or "" if
// unavailable.
func originRemoteURL(jjc jj.Client, repoPath string) string {
	remotes, err := jjc.RemoteURLs(repoPath)
	if err != nil {
		return ""
	}
	return remotes["origin"]
}

// canonicalPath cleans p, makes it absolute, and resolves symlinks on the
// deepest existing ancestor. Unlike filepath.EvalSymlinks, it still normalizes
// macOS /var -> /private/var when the leaf directory has already been deleted.
func canonicalPath(p string) string {
	if p == "" {
		return ""
	}
	clean := filepath.Clean(p)
	if abs, err := filepath.Abs(clean); err == nil {
		clean = abs
	}
	if resolved, err := filepath.EvalSymlinks(clean); err == nil {
		return resolved
	}
	cur := clean
	var tail []string
	for {
		parent := filepath.Dir(cur)
		if parent == cur {
			return clean
		}
		tail = append(tail, filepath.Base(cur))
		cur = parent
		if resolved, err := filepath.EvalSymlinks(cur); err == nil {
			for i := len(tail) - 1; i >= 0; i-- {
				resolved = filepath.Join(resolved, tail[i])
			}
			return resolved
		}
	}
}

// trackedMainRepos resolves every live jj repository in state.Repos to its
// MainWorkspaceRoot and returns the sorted, deduplicated list. Missing or
// non-jj entries are skipped.
func trackedMainRepos(jjc jj.Client, state *store.State) []string {
	if state == nil || len(state.Repos) == 0 {
		return nil
	}
	keys := make([]string, 0, len(state.Repos))
	for p := range state.Repos {
		keys = append(keys, p)
	}
	sort.Strings(keys)

	seen := map[string]bool{}
	var out []string
	for _, p := range keys {
		if !jjc.IsRepo(p) {
			continue
		}
		mainRoot, err := resolveMainRepo(jjc, p)
		if err != nil {
			continue
		}
		canon := canonicalPath(mainRoot)
		if seen[canon] {
			continue
		}
		seen[canon] = true
		out = append(out, mainRoot)
	}
	sort.Strings(out)
	return out
}
