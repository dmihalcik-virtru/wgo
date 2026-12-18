package cmd

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/dmihalcik-virtru/wgo/internal/config"
	"github.com/dmihalcik-virtru/wgo/internal/rigref"
	"github.com/dmihalcik-virtru/wgo/models"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func writeSampleRigManifest(t *testing.T, root string) {
	t.Helper()
	require.NoError(t, os.MkdirAll(root, 0o755))
	content := `name = "dsp"

[[checkout]]
dir = "platform-v0.9.0"
commit = "aaaaaaaa1111222233334444"
tag = "service/v0.9.0"

[[checkout]]
dir = "otdfctl-v0.3.0"
commit = "bbbbbbbb1111222233334444"
tag = "v0.3.0"
`
	require.NoError(t, os.WriteFile(rigref.ManifestPath(root), []byte(content), 0o644))
}

func TestRigRefIn(t *testing.T) {
	rigDir := t.TempDir()
	root := filepath.Join(rigDir, "dsp")
	writeSampleRigManifest(t, root)
	checkout := filepath.Join(root, rigref.SrcDir, "platform-v0.9.0")
	require.NoError(t, os.MkdirAll(filepath.Join(checkout, "service"), 0o755))

	got := rigRefIn(rigDir, checkout)
	require.NotNil(t, got)
	assert.Equal(t, "dsp", got.Name)
	assert.Equal(t, root, got.Path)
	assert.Equal(t, "service/v0.9.0", got.Pin)

	assert.Equal(t, got, rigRefIn(rigDir, filepath.Join(checkout, "service")))
	assert.Equal(t, "v0.3.0", rigRefIn(rigDir, filepath.Join(root, rigref.SrcDir, "otdfctl-v0.3.0")).Pin)
}

func TestRigRefInAtTheRigRoot(t *testing.T) {
	rigDir := t.TempDir()
	root := filepath.Join(rigDir, "dsp")
	writeSampleRigManifest(t, root)

	got := rigRefIn(rigDir, root)
	require.NotNil(t, got)
	assert.Equal(t, "dsp", got.Name)
	assert.Empty(t, got.Pin)
}

func TestRigRefInOutsideARig(t *testing.T) {
	rigDir := t.TempDir()
	writeSampleRigManifest(t, filepath.Join(rigDir, "dsp"))

	assert.Nil(t, rigRefIn(rigDir, filepath.Join(t.TempDir(), "worktrees", "WGO-136", "platform")))
	assert.Nil(t, rigRefIn("", filepath.Join(rigDir, "dsp")))
}

func TestRigRefInWithAnUnknownCheckout(t *testing.T) {
	rigDir := t.TempDir()
	root := filepath.Join(rigDir, "dsp")
	writeSampleRigManifest(t, root)
	stray := filepath.Join(root, rigref.SrcDir, "scratch")
	require.NoError(t, os.MkdirAll(stray, 0o755))

	got := rigRefIn(rigDir, stray)
	require.NotNil(t, got)
	assert.Equal(t, "dsp", got.Name)
	assert.Empty(t, got.Pin)
}

func TestRigRefLabel(t *testing.T) {
	assert.Equal(t, "dsp@v2.7.1", rigRefLabel(models.RigRef{Name: "dsp", Pin: "v2.7.1"}))
	assert.Equal(t, "dsp", rigRefLabel(models.RigRef{Name: "dsp"}))
}

func TestStatuslineLeadsWithTheRig(t *testing.T) {
	out := captureStdout(t, func() {
		err := renderStatuslineLine(os.Stdout, &models.Context{
			Repo:   "platform",
			Branch: "(no bookmark)",
			Rig:    &models.RigRef{Name: "dsp-2.7.1", Pin: "service/v0.11.6"},
		}, false)
		require.NoError(t, err)
	})
	assert.Equal(t, "⚓ dsp-2.7.1@service/v0.11.6 platform (no bookmark)\n", out)
}

func TestStatuslineOmitsTheRigSegmentOutsideARig(t *testing.T) {
	out := captureStdout(t, func() {
		err := renderStatuslineLine(os.Stdout, &models.Context{Repo: "platform", Branch: "WGO-136"}, false)
		require.NoError(t, err)
	})
	assert.Equal(t, "platform WGO-136\n", out)
}

func TestRenderTextLeadsWithTheRig(t *testing.T) {
	out := captureStdout(t, func() {
		renderText(os.Stdout, &models.Context{
			Repo:   "platform",
			Branch: "(no bookmark)",
			Rig:    &models.RigRef{Name: "dsp-2.7.1", Pin: "service/v0.11.6"},
		}, false)
	})
	assert.Contains(t, out, "rig:    ⚓ dsp-2.7.1@service/v0.11.6 — pinned source, not branch work\n")
	assert.Less(t, indexOfLine(out, "rig:"), indexOfLine(out, "repo:"),
		"the rig leads, because it changes how every line under it reads")
}

func indexOfLine(out, prefix string) int {
	for i, line := range strings.Split(out, "\n") {
		if strings.HasPrefix(line, prefix) {
			return i
		}
	}
	return -1
}

func TestCheckNotInsideRig(t *testing.T) {
	cfg := &config.Config{
		Rig:      config.RigConfig{Dir: filepath.FromSlash("/home/u/rigs")},
		Worktree: config.WorktreeConfig{WorktreesDir: filepath.FromSlash("/home/u/worktrees")},
	}

	err := checkNotInsideRig(cfg, filepath.FromSlash("/home/u/rigs/dsp-2.7.1/src/platform-v0.9.0"))
	require.Error(t, err)
	assert.Contains(t, err.Error(), "wgo rig add -m <module>@<version>")
	assert.Contains(t, err.Error(), filepath.FromSlash("/home/u/worktrees"))

	assert.NoError(t, checkNotInsideRig(cfg, filepath.FromSlash("/home/u/worktrees/WGO-136/platform")))
	assert.NoError(t, checkNotInsideRig(cfg, filepath.FromSlash("/home/u/rigsomething/platform")))
	assert.NoError(t, checkNotInsideRig(&config.Config{}, filepath.FromSlash("/home/u/worktrees/x/y")))
}
