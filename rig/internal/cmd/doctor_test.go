package cmd

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/dmihalcik-virtru/wgo/internal/config"
	"github.com/dmihalcik-virtru/wgo/internal/jj"
	"github.com/dmihalcik-virtru/wgo/rig/internal/rig"
	"github.com/spf13/cobra"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// pinnedAt answers `@ | @-` with a working copy sitting on commit.
type pinnedAt struct {
	at  map[string]string
	err error
}

func (p pinnedAt) Log(repo, _ string) ([]jj.LogEntry, error) {
	if p.err != nil {
		return nil, p.err
	}
	commit, ok := p.at[repo]
	if !ok {
		return nil, errors.New("no such workspace")
	}
	return []jj.LogEntry{
		{CommitID: "ffffffffffffffffffffffffffffffffffffffff", Empty: true, CurrentWorkingCopy: true},
		{CommitID: commit},
	}, nil
}

// rigOnDisk materialises testManifest's directories under a fresh rig.dir and
// returns the config doctor would read plus a fake reporting every checkout on
// its pin.
func rigOnDisk(t *testing.T) (*config.Config, pinnedAt, string) {
	t.Helper()
	rigDir := t.TempDir()
	root := filepath.Join(rigDir, "dsp")
	m := testManifest()
	require.NoError(t, rig.Save(root, m))

	at := map[string]string{}
	for _, c := range m.Checkouts {
		dest := filepath.Join(root, rig.SrcDir, c.Dir)
		require.NoError(t, os.MkdirAll(dest, 0o755))
		at[dest] = c.Commit
	}
	return &config.Config{Rig: config.RigConfig{Dir: rigDir}}, pinnedAt{at: at}, root
}

func TestCheckRigsIsQuietWhenEveryCheckoutIsOnItsPin(t *testing.T) {
	cfg, p, _ := rigOnDisk(t)
	assert.Empty(t, checkRigs(p, cfg))
}

func TestCheckRigsSkipsAnUnconfiguredRigDir(t *testing.T) {
	_, p, _ := rigOnDisk(t)
	assert.Nil(t, checkRigs(p, &config.Config{}))
	assert.Nil(t, checkRigs(p, &config.Config{Rig: config.RigConfig{Dir: "  "}}))
}

func TestCheckRigsReportsAMovedCheckout(t *testing.T) {
	cfg, p, root := rigOnDisk(t)
	moved := filepath.Join(root, rig.SrcDir, "platform-v0.9.0")
	p.at[moved] = "cccccccc55556666"

	got := checkRigs(p, cfg)

	require.Len(t, got, 1, "only the moved checkout is reported")
	assert.Equal(t, root, got[0].Repo)
	assert.Equal(t, "platform-v0.9.0", got[0].Workspace)
	assert.Contains(t, got[0].Issue, "pinned to service/v0.9.0")
	assert.Contains(t, got[0].Issue, "sits on cccccccc5555")
	assert.Contains(t, got[0].Issue, "jj -R "+moved+" edit aaaaaaaa1111")
	assert.Contains(t, got[0].Issue, "wgo rig sync dsp")
}

func TestCheckRigsReportsAMissingCheckout(t *testing.T) {
	cfg, p, root := rigOnDisk(t)
	require.NoError(t, os.RemoveAll(filepath.Join(root, rig.SrcDir, "cli-tool-v0.3.0")))

	got := checkRigs(p, cfg)

	require.Len(t, got, 1)
	assert.Equal(t, "cli-tool-v0.3.0", got[0].Workspace)
	assert.Contains(t, got[0].Issue, "missing")
	assert.Contains(t, got[0].Issue, "wgo rig sync dsp")
}

func TestCheckRigsReportsAnUnreadableCheckout(t *testing.T) {
	cfg, _, _ := rigOnDisk(t)

	got := checkRigs(pinnedAt{err: errors.New("workspace is stale")}, cfg)

	require.Len(t, got, 2, "neither checkout could be read, so neither is vouched for")
	assert.Contains(t, got[0].Issue, "workspace is stale")
}

func TestCheckRigsReportsAnUnreadableRigDir(t *testing.T) {
	blocked := filepath.Join(t.TempDir(), "rigs")
	require.NoError(t, os.WriteFile(blocked, []byte("not a directory"), 0o644))

	got := checkRigs(pinnedAt{}, &config.Config{Rig: config.RigConfig{Dir: blocked}})

	require.Len(t, got, 1)
	assert.Equal(t, blocked, got[0].Repo)
	assert.Contains(t, got[0].Issue, "listing rigs failed")
}

func TestRigNameCompletionsAreRegistered(t *testing.T) {
	for _, name := range []string{"show", "rm", "verify", "sync", "add"} {
		c, _, err := rigCmd.Find([]string{name})
		require.NoError(t, err)
		assert.NotNil(t, c.ValidArgsFunction, "wgo rig %s completes its name argument", name)
	}
	c, _, err := rigCmd.Find([]string{"new"})
	require.NoError(t, err)
	names, directive := c.ValidArgsFunction(c, nil, "")
	assert.Empty(t, names)
	assert.Equal(t, cobra.ShellCompDirectiveNoFileComp, directive)
}

func TestRigNameCompletionsStopAfterTheFirstArgument(t *testing.T) {
	names, directive := rigNameCompletions(nil, []string{"dsp"}, "")
	assert.Empty(t, names)
	assert.Equal(t, cobra.ShellCompDirectiveNoFileComp, directive)
}
