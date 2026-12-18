package rigref

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/dmihalcik-virtru/wgo/models"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestUnderDir(t *testing.T) {
	base := filepath.FromSlash("/home/u/rigs")
	assert.True(t, UnderDir(base, base))
	assert.True(t, UnderDir(base, filepath.FromSlash("/home/u/rigs/dsp/src/platform")))
	assert.False(t, UnderDir(base, filepath.FromSlash("/home/u/rigsomething/platform")))
	assert.False(t, UnderDir("", filepath.FromSlash("/home/u/rigs/dsp")))
	assert.False(t, UnderDir(base, ""))
}

func TestIsWorkspace(t *testing.T) {
	rigDir := filepath.FromSlash("/home/u/rigs")
	assert.True(t, IsWorkspace("", "/elsewhere/ws", "rig-dsp-platform"))
	assert.True(t, IsWorkspace(rigDir, filepath.FromSlash("/home/u/rigs/dsp/src/platform"), "custom"))
	assert.False(t, IsWorkspace(rigDir, filepath.FromSlash("/home/u/worktrees/feat/platform"), "feat"))
}

func TestResolveRef(t *testing.T) {
	rigDir := t.TempDir()
	root := filepath.Join(rigDir, "dsp")
	require.NoError(t, os.MkdirAll(filepath.Join(root, SrcDir, "platform-v0.9.0", "service"), 0o755))
	require.NoError(t, os.MkdirAll(filepath.Join(root, SrcDir, "pseudo-mod"), 0o755))
	require.NoError(t, os.MkdirAll(filepath.Join(root, SrcDir, "scratch"), 0o755))

	manifest := `name = "dsp"

[[checkout]]
dir = "platform-v0.9.0"
commit = "aaaaaaaa1111222233334444"
tag = "service/v0.9.0"

[[checkout]]
dir = "pseudo-mod"
commit = "bbbbbbbb1111222233334444"
`
	require.NoError(t, os.WriteFile(ManifestPath(root), []byte(manifest), 0o644))

	got := ResolveRef(rigDir, filepath.Join(root, SrcDir, "platform-v0.9.0"))
	require.NotNil(t, got)
	assert.Equal(t, &models.RigRef{Name: "dsp", Path: root, Pin: "service/v0.9.0"}, got)

	// Subdirectory inside checkout still resolves the checkout's pin.
	assert.Equal(t, got, ResolveRef(rigDir, filepath.Join(root, SrcDir, "platform-v0.9.0", "service")))

	// Pseudo-version pin (no tag) falls back to 12-char commit.
	pseudo := ResolveRef(rigDir, filepath.Join(root, SrcDir, "pseudo-mod"))
	require.NotNil(t, pseudo)
	assert.Equal(t, "bbbbbbbb1111", pseudo.Pin)

	// Rig root has no single checkout pin.
	atRoot := ResolveRef(rigDir, root)
	require.NotNil(t, atRoot)
	assert.Equal(t, "dsp", atRoot.Name)
	assert.Empty(t, atRoot.Pin)

	// Unknown checkout under src/ still identifies the rig.
	stray := ResolveRef(rigDir, filepath.Join(root, SrcDir, "scratch"))
	require.NotNil(t, stray)
	assert.Equal(t, "dsp", stray.Name)
	assert.Empty(t, stray.Pin)

	// Outside rigDir returns nil.
	assert.Nil(t, ResolveRef(rigDir, filepath.Join(t.TempDir(), "worktrees", "feat")))
	assert.Nil(t, ResolveRef("", root))
}

func TestLabel(t *testing.T) {
	assert.Equal(t, "dsp@v2.7.1", Label(models.RigRef{Name: "dsp", Pin: "v2.7.1"}))
	assert.Equal(t, "dsp", Label(models.RigRef{Name: "dsp"}))
}
