package opencode

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"

	assets "github.com/virtru/wgo/contrib/opencode"
	"github.com/virtru/wgo/internal/atomicfile"
)

type Installer struct {
	Dir      string
	Out      io.Writer
	DryRun   bool
	Commands bool
}

type manifest struct {
	Version    int               `json:"version"`
	Files      map[string]string `json:"files"`
	Registered bool              `json:"registered"`
}

const manifestPath = "plugins/wgo/.wgo-manifest.json"

func ConfigDir(home, override, xdg string) string {
	if override != "" {
		return override
	}
	if xdg != "" {
		return filepath.Join(xdg, "opencode")
	}
	return filepath.Join(home, ".config", "opencode")
}

func hash(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

func assetFiles(commands bool) (map[string][]byte, error) {
	files := map[string][]byte{}
	for _, dir := range []string{"plugins/wgo", "commands"} {
		if dir == "commands" && !commands {
			continue
		}
		entries, err := fs.ReadDir(assets.Assets, dir)
		if err != nil {
			return nil, err
		}
		for _, entry := range entries {
			if entry.IsDir() {
				continue
			}
			name := filepath.ToSlash(filepath.Join(dir, entry.Name()))
			b, err := assets.Assets.ReadFile(name)
			if err != nil {
				return nil, err
			}
			files[name] = b
		}
	}
	return files, nil
}

func (in Installer) readManifest() (*manifest, error) {
	path, err := in.safePath(manifestPath)
	if err != nil {
		return nil, err
	}
	b, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var m manifest
	if err := json.Unmarshal(b, &m); err != nil || m.Version != 1 || m.Files == nil {
		return nil, fmt.Errorf("invalid wgo OpenCode manifest; inspect %s before changing it", filepath.Join(in.Dir, manifestPath))
	}
	known, err := assetFiles(true)
	if err != nil {
		return nil, err
	}
	for rel := range m.Files {
		if _, ok := known[rel]; !ok {
			return nil, fmt.Errorf("invalid wgo OpenCode manifest file %q", rel)
		}
	}
	return &m, nil
}

func (in Installer) safePath(rel string) (string, error) {
	if !filepath.IsLocal(rel) {
		return "", fmt.Errorf("unsafe OpenCode path %q", rel)
	}
	path := in.Dir
	if info, err := os.Lstat(path); err == nil && info.Mode()&os.ModeSymlink != 0 {
		return "", fmt.Errorf("%s is a symlink; wgo will not change it", path)
	}
	for _, part := range strings.Split(filepath.FromSlash(rel), string(filepath.Separator)) {
		path = filepath.Join(path, part)
		info, err := os.Lstat(path)
		if os.IsNotExist(err) {
			continue
		}
		if err != nil {
			return "", err
		}
		if info.Mode()&os.ModeSymlink != 0 {
			return "", fmt.Errorf("%s is a symlink; wgo will not change it", path)
		}
	}
	return path, nil
}

func (in Installer) print(action, path string) { fmt.Fprintf(in.Out, "%s %s\n", action, path) }

func (in Installer) Run(uninstall bool) error {
	if in.Out == nil {
		in.Out = io.Discard
	}
	if in.Dir == "" {
		return fmt.Errorf("OpenCode config directory is empty")
	}
	m, err := in.readManifest()
	if err != nil {
		return err
	}
	if uninstall && m == nil {
		return fmt.Errorf("no wgo installation manifest found; nothing removed")
	}
	wanted, err := assetFiles(in.Commands)
	if err != nil {
		return err
	}
	if uninstall {
		wanted = nil
	}
	// Verify ownership and every destination before the first write.
	if m != nil {
		for rel, oldHash := range m.Files {
			path, err := in.safePath(rel)
			if err != nil {
				return err
			}
			b, err := os.ReadFile(path)
			if err != nil && !os.IsNotExist(err) {
				return err
			}
			if err == nil && hash(b) != oldHash {
				return fmt.Errorf("%s was modified; preserve your edits before running setup", path)
			}
		}
	}
	for rel := range wanted {
		path, err := in.safePath(rel)
		if err != nil {
			return err
		}
		if m == nil || m.Files[rel] == "" {
			if _, err := os.Lstat(path); err == nil {
				return fmt.Errorf("%s already exists and is not managed by wgo", path)
			} else if !os.IsNotExist(err) {
				return err
			}
		}
	}
	configPath, err := in.safePath("opencode.jsonc")
	if err != nil {
		return err
	}
	config, err := os.ReadFile(configPath)
	if err != nil && !os.IsNotExist(err) {
		return err
	}
	if os.IsNotExist(err) {
		config = nil
	}
	changeRegistration := !uninstall || m.Registered
	updated, changed, err := updateConfig(config, !uninstall && changeRegistration)
	if err != nil {
		return fmt.Errorf("%s: %w", configPath, err)
	}
	if uninstall && !m.Registered {
		changed = false
	}
	if m == nil {
		m = &manifest{Version: 1, Files: map[string]string{}}
	}
	if !uninstall && changed {
		m.Registered = true
	}
	if uninstall && changed {
		in.print("update", configPath)
		if !in.DryRun {
			if err := writeFile(configPath, updated); err != nil {
				return err
			}
		}
	}
	if uninstall {
		for _, rel := range sortedKeys(m.Files) {
			path, _ := in.safePath(rel)
			in.print("remove", path)
			if !in.DryRun {
				if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
					return err
				}
			}
		}
		manifestFile, _ := in.safePath(manifestPath)
		in.print("remove", manifestFile)
		if !in.DryRun {
			if err := os.Remove(manifestFile); err != nil {
				return err
			}
		}
	} else {
		for _, rel := range sortedKeys(wanted) {
			path, _ := in.safePath(rel)
			if hash(wanted[rel]) == m.Files[rel] {
				continue
			}
			in.print("write", path)
			if !in.DryRun {
				if err := writeFile(path, wanted[rel]); err != nil {
					return err
				}
			}
			m.Files[rel] = hash(wanted[rel])
		}
		manifestFile, _ := in.safePath(manifestPath)
		manifestBytes, err := json.MarshalIndent(m, "", "  ")
		if err != nil {
			return err
		}
		manifestBytes = append(manifestBytes, '\n')
		old, _ := os.ReadFile(manifestFile)
		if string(old) != string(manifestBytes) {
			in.print("write", manifestFile)
			if !in.DryRun {
				if err := writeFile(manifestFile, manifestBytes); err != nil {
					return err
				}
			}
		}
	}
	if changed && !uninstall {
		in.print("update", configPath)
		if !in.DryRun {
			if err := writeFile(configPath, updated); err != nil {
				return err
			}
		}
	}
	return nil
}

func sortedKeys[V any](m map[string]V) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

func writeFile(path string, data []byte) error {
	mode := os.FileMode(0644)
	if info, err := os.Stat(path); err == nil {
		mode = info.Mode().Perm()
	}
	return atomicfile.Write(path, data, mode)
}

func (in Installer) Check() []string {
	var issues []string
	for _, binary := range []string{"opencode", "wgo", "jj"} {
		if _, err := exec.LookPath(binary); err != nil {
			issues = append(issues, binary+" is missing from PATH; install "+binary+" and run `wgo setup opencode --check` again")
		}
	}
	m, err := in.readManifest()
	if err != nil {
		issues = append(issues, err.Error())
		return issues
	}
	if m == nil {
		issues = append(issues, "OpenCode plugin is not installed by wgo; run `wgo setup opencode`")
	}
	config, err := os.ReadFile(filepath.Join(in.Dir, "opencode.jsonc"))
	if os.IsNotExist(err) {
		issues = append(issues, "opencode.jsonc is missing; run `wgo setup opencode`")
	} else if err != nil {
		issues = append(issues, err.Error())
	} else {
		ts, _, err := tokens(config)
		if err != nil {
			issues = append(issues, "opencode.jsonc is invalid: "+err.Error())
		} else {
			_, _, entries, err := pluginArray(ts)
			if err != nil {
				issues = append(issues, err.Error())
			} else {
				found := false
				for _, i := range entries {
					s, _ := strconv.Unquote(ts[i].value)
					if s == registration {
						found = true
					}
				}
				if !found {
					issues = append(issues, "opencode.jsonc does not register ./plugins/wgo; run `wgo setup opencode`")
				}
			}
		}
	}
	wanted, err := assetFiles(true)
	if err != nil {
		return append(issues, err.Error())
	}
	if m == nil {
		sort.Strings(issues)
		return issues
	}
	for rel, expected := range wanted {
		if m.Files[rel] == "" {
			if strings.HasPrefix(rel, "plugins/") {
				issues = append(issues, rel+" is not installed; run `wgo setup opencode`")
			}
			continue
		}
		actual, err := os.ReadFile(filepath.Join(in.Dir, rel))
		if err != nil || hash(actual) != hash(expected) {
			issues = append(issues, rel+" differs from this wgo binary; run `wgo setup opencode`")
		}
	}
	sort.Strings(issues)
	return issues
}
