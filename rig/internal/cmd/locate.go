package cmd

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/dmihalcik-virtru/wgo/internal/config"
	"github.com/dmihalcik-virtru/wgo/internal/discovery"
	gh "github.com/dmihalcik-virtru/wgo/internal/github"
	"github.com/dmihalcik-virtru/wgo/internal/jj"
	"github.com/dmihalcik-virtru/wgo/rig/internal/rig"
)

// findOrCloneRepoNoInit locates an existing main clone for owner/repo or clones
// it into mains_dir without falling back to an empty `jj git init`.
func findOrCloneRepoNoInit(jjc jj.Client, cfg *config.Config, owner, repo string) (string, error) {
	if mainPath := firstMatchingMainRepo(jjc, cfg, owner, repo); mainPath != "" {
		rigLogf("using existing clone: %s", mainPath)
		return mainPath, nil
	}
	return cloneRepoNoInit(jjc, cfg, owner, repo)
}

func firstMatchingMainRepo(jjc jj.Client, cfg *config.Config, owner, repo string) string {
	seen := map[string]bool{}
	ro := readOnlyJJ(jjc)
	if cfg != nil && cfg.Worktree.MainsDir != "" {
		dest := filepath.Join(cfg.Worktree.MainsDir, owner, repo)
		if !rigUnderCfg(cfg, dest) && discovery.IsRepo(dest) {
			seen[absResolved(dest)] = true
			if matchesRemote(ro, dest, owner, repo) {
				return dest
			}
		}
	}
	for _, main := range discoveredMainRepos(cfg, seen) {
		if matchesRemote(ro, main, owner, repo) {
			return main
		}
	}
	return ""
}

func cloneRepoNoInit(jjc jj.Client, cfg *config.Config, owner, repo string) (string, error) {
	if cfg.Worktree.MainsDir == "" {
		return "", fmt.Errorf("worktree.mains_dir not configured; cannot clone")
	}
	destPath := filepath.Join(cfg.Worktree.MainsDir, owner, repo)
	_, statErr := os.Stat(destPath)
	preexisting := statErr == nil
	if preexisting && jjc.IsRepo(destPath) {
		rigLogf("using existing repo at: %s", destPath)
		return destPath, nil
	}
	if err := os.MkdirAll(filepath.Dir(destPath), 0o755); err != nil {
		return "", fmt.Errorf("failed to create directory: %w", err)
	}
	cloneURL := gh.RepoCloneURL(owner, repo)
	rigLogf("cloning %s...", cloneURL)
	if err := jjc.GitClone(cloneURL, destPath); err != nil {
		if !preexisting {
			_ = os.RemoveAll(destPath)
		}
		return "", fmt.Errorf("clone %s: %w", cloneURL, err)
	}
	return destPath, nil
}

func discoveredMainRepos(cfg *config.Config, seen map[string]bool) []string {
	if cfg == nil {
		return nil
	}
	repos, err := discovery.FromConfig(cfg).DiscoverAll()
	if err != nil {
		return nil
	}
	var out []string
	for _, r := range repos {
		main := r.Path
		if r.IsWorktree && r.MainRepoPath != "" {
			main = r.MainRepoPath
		}
		main = filepath.Clean(main)
		if rigUnderCfg(cfg, main) {
			continue
		}
		key := absResolved(main)
		if key == "" || seen[key] {
			continue
		}
		if !discovery.IsRepo(main) {
			continue
		}
		seen[key] = true
		out = append(out, main)
	}
	return out
}

func matchesRemote(jjc jj.Client, repoPath, owner, repo string) bool {
	target := owner + "/" + repo
	remotes, err := jjc.RemoteURLs(repoPath)
	if err != nil {
		return false
	}
	for _, remoteURL := range remotes {
		remoteURL = strings.TrimSuffix(remoteURL, ".git")
		if remoteURL == target || strings.HasSuffix(remoteURL, "/"+target) || strings.HasSuffix(remoteURL, ":"+target) {
			return true
		}
	}
	return false
}

func rigUnderCfg(cfg *config.Config, path string) bool {
	if cfg == nil || strings.TrimSpace(cfg.Rig.Dir) == "" || strings.TrimSpace(path) == "" {
		return false
	}
	if rig.UnderDir(cfg.Rig.Dir, path) {
		return true
	}
	return rig.UnderDir(absResolved(cfg.Rig.Dir), absResolved(path))
}

func readOnlyJJ(jjc jj.Client) jj.Client {
	if cli, ok := jjc.(*jj.CLIClient); ok {
		return cli.ReadOnly()
	}
	return jjc
}

func absResolved(p string) string {
	if p == "" {
		return ""
	}
	abs, err := filepath.Abs(p)
	if err != nil {
		return filepath.Clean(p)
	}
	if resolved, err := filepath.EvalSymlinks(abs); err == nil {
		return resolved
	}
	return abs
}
