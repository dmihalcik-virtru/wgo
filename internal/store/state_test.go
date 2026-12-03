package store

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestSetSpecPreservesPurpose(t *testing.T) {
	s := NewState()
	s.AddAnnotation("/repo", "main", "initial purpose")

	s.SetSpec("/repo", "main", "spec/FOO-1.md", "draft")

	ann := s.GetAnnotation("/repo", "main")
	require.NotNil(t, ann)
	assert.Equal(t, "initial purpose", ann.Purpose)
	assert.Equal(t, "spec/FOO-1.md", ann.SpecPath)
	assert.Equal(t, "draft", ann.SpecState)
}

func TestAddAnnotationPreservesSpecMetadata(t *testing.T) {
	s := NewState()
	s.AddAnnotation("/repo", "main", "first purpose")
	s.SetSpec("/repo", "main", "spec/FOO-1.md", "draft")

	s.AddAnnotation("/repo", "main", "updated purpose")

	ann := s.GetAnnotation("/repo", "main")
	require.NotNil(t, ann)
	assert.Equal(t, "updated purpose", ann.Purpose)
	assert.Equal(t, "spec/FOO-1.md", ann.SpecPath, "SetSpec metadata should survive AddAnnotation")
	assert.Equal(t, "draft", ann.SpecState, "SetSpec metadata should survive AddAnnotation")
}

func TestRemoveAnnotation(t *testing.T) {
	s := NewState()
	s.AddAnnotation("/repo", "foo", "purpose")
	require.NotNil(t, s.GetAnnotation("/repo", "foo"))

	s.RemoveAnnotation("/repo", "foo")
	assert.Nil(t, s.GetAnnotation("/repo", "foo"))
}

func TestUntrackRepoRemovesAnnotations(t *testing.T) {
	s := NewState()
	s.AddRepo("/repo", "git@example.com:org/repo.git")
	s.AddAnnotation("/repo", "main", "")
	s.AddAnnotation("/repo", "feature", "")
	s.AddAnnotation("/other", "keep", "")

	s.UntrackRepo("/repo")

	assert.Nil(t, s.GetRepo("/repo"))
	assert.Nil(t, s.GetAnnotation("/repo", "main"))
	assert.Nil(t, s.GetAnnotation("/repo", "feature"))
	assert.NotNil(t, s.GetAnnotation("/other", "keep"), "untracking one repo must not affect others")
}

func TestNewStateAtCurrentVersion(t *testing.T) {
	s := NewState()
	assert.Equal(t, StateVersion, s.Version)
}

func TestAddRepoPreservesExistingRemoteURL(t *testing.T) {
	s := NewState()
	s.AddRepo("/mains/org/repo", "git@github.com:org/repo.git")
	s.AddRepo("/mains/org/repo/", "")

	repo := s.GetRepo("/mains/org/repo")
	require.NotNil(t, repo)
	assert.Equal(t, "git@github.com:org/repo.git", repo.RemoteURL)
	assert.Len(t, s.Repos, 1)
}

func TestLookupAnnotationFallbackAndMerge(t *testing.T) {
	s := NewState()
	mainPath := "/mains/org/repo"
	wsPath := "/worktrees/feat/repo"

	// Legacy worktree-only annotation is found via fallback.
	s.AddAnnotation(wsPath, "feat", "legacy purpose")
	ann := s.LookupAnnotation(mainPath, wsPath, "feat")
	require.NotNil(t, ann)
	assert.Equal(t, "legacy purpose", ann.Purpose)

	// Spec recorded under main clone merges with legacy purpose from worktree.
	s.SetSpec(mainPath, "feat", "spec/gh-1.md", "draft")
	merged := s.LookupAnnotation(mainPath, wsPath, "feat")
	require.NotNil(t, merged)
	assert.Equal(t, "legacy purpose", merged.Purpose)
	assert.Equal(t, "spec/gh-1.md", merged.SpecPath)
	assert.Equal(t, "draft", merged.SpecState)

	// Purpose recorded on main clone takes precedence over legacy worktree purpose.
	s.AddAnnotation(mainPath, "feat", "canonical purpose")
	canonical := s.LookupAnnotation(mainPath, wsPath, "feat")
	require.NotNil(t, canonical)
	assert.Equal(t, "canonical purpose", canonical.Purpose)
	assert.Equal(t, "spec/gh-1.md", canonical.SpecPath)
}

func TestMigrateRepoMovesAndMergesState(t *testing.T) {
	s := NewState()
	mainPath := "/mains/org/repo"
	wsPath := "/worktrees/feat/repo"

	s.AddRepo(wsPath, "")
	s.AddAnnotation(wsPath, "feat", "worktree purpose")
	s.SetSpec(mainPath, "feat", "spec/gh-157.md", "draft")
	s.Efforts["eff-1"] = Effort{
		Name:     "eff-1",
		Branches: []string{wsPath + ":feat", mainPath + ":feat", "/other:keep"},
	}

	changed := s.MigrateRepo(wsPath, mainPath, "git@github.com:org/repo.git")
	assert.True(t, changed)
	assert.Nil(t, s.GetRepo(wsPath))

	repo := s.GetRepo(mainPath)
	require.NotNil(t, repo)
	assert.Equal(t, "git@github.com:org/repo.git", repo.RemoteURL)

	assert.Nil(t, s.GetAnnotation(wsPath, "feat"))
	ann := s.GetAnnotation(mainPath, "feat")
	require.NotNil(t, ann)
	assert.Equal(t, "worktree purpose", ann.Purpose)
	assert.Equal(t, "spec/gh-157.md", ann.SpecPath)
	assert.Equal(t, "draft", ann.SpecState)

	assert.Equal(t, []string{mainPath + ":feat", "/other:keep"}, s.Efforts["eff-1"].Branches)

	// Second call is a no-op.
	assert.False(t, s.MigrateRepo(wsPath, mainPath, "git@github.com:org/repo.git"))
}
