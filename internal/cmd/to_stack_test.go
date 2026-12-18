package cmd

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/dmihalcik-virtru/wgo/internal/stack"
)

func stackMembers() []stack.StackMember {
	return []stack.StackMember{
		{Branch: "a", PRNumber: 1, Base: "main"},
		{Branch: "b", PRNumber: 2, Base: "a"},
		{Branch: "c", PRNumber: 3, Base: "b"},
	}
}

func TestMemberByPR(t *testing.T) {
	members := stackMembers()
	require.NotNil(t, memberByPR(members, 2))
	assert.Equal(t, "b", memberByPR(members, 2).Branch)
	assert.Nil(t, memberByPR(members, 99))
}

func TestMemberByBranch(t *testing.T) {
	members := stackMembers()
	pn, ok := memberByBranch(members, "c")
	assert.True(t, ok)
	assert.Equal(t, 3, pn)
	_, ok = memberByBranch(members, "nope")
	assert.False(t, ok)
}

func TestChooseLandingNode(t *testing.T) {
	members := stackMembers()
	bmFor := map[int]string{1: "a", 2: "b", 3: "c"}
	named := memberByPR(members, 3) // user passed the leaf PR #3
	noExisting := func(string) (bool, error) { return false, nil }

	// Default: land on the passed PR's bookmark.
	got, err := chooseLandingNode(members, bmFor, named, 3, "", noExisting)
	require.NoError(t, err)
	assert.Equal(t, "c", got)

	// --on an interior stack member (by branch) lands on that member's bookmark.
	got, err = chooseLandingNode(members, bmFor, named, 3, "a", noExisting)
	require.NoError(t, err)
	assert.Equal(t, "a", got)

	// --on a bookmark outside the stack but existing locally lands on it.
	got, err = chooseLandingNode(members, bmFor, named, 3, "other", func(n string) (bool, error) { return n == "other", nil })
	require.NoError(t, err)
	assert.Equal(t, "other", got)

	// --on that matches neither a stack member nor an existing bookmark errors.
	_, err = chooseLandingNode(members, bmFor, named, 3, "ghost", noExisting)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "ghost")
}

func TestChooseLandingNode_PinnedBookmarks(t *testing.T) {
	// When members were pinned (fork / protected), bmFor maps to pr-N-* names.
	members := stackMembers()
	bmFor := map[int]string{1: "pr-1-a", 2: "pr-2-b", 3: "pr-3-c"}
	named := memberByPR(members, 2)

	got, err := chooseLandingNode(members, bmFor, named, 2, "", func(string) (bool, error) { return false, nil })
	require.NoError(t, err)
	assert.Equal(t, "pr-2-b", got, "lands on the pinned bookmark of the passed PR")

	got, err = chooseLandingNode(members, bmFor, named, 2, "a", func(string) (bool, error) { return false, nil })
	require.NoError(t, err)
	assert.Equal(t, "pr-1-a", got, "--on resolves via stack membership to the pinned bookmark")
}

func TestPROriginFetchRefs(t *testing.T) {
	// Same-repo stack: stack heads come back in sameRepo, and only the bottom
	// base ("main") lands in aux (interior bases "a" and "b" are already in
	// sameRepo).
	same, aux := prOriginFetchRefs("opentdf/tests", stackMembers(), "")
	assert.Equal(t, []string{"a", "b", "c"}, same)
	assert.Equal(t, []string{"main"}, aux)

	// Fork-only PR with an explicit --on branch outside the stack: sameRepo is
	// empty (the fork head is fetched from pr-<N>-fork), while aux still carries
	// the base branch and --on parent so origin's refs for them are refreshed.
	forkOnly := []stack.StackMember{{
		Branch: "fix", PRNumber: 42, Base: "main", HeadSlug: "contrib/tests",
	}}
	same, aux = prOriginFetchRefs("opentdf/tests", forkOnly, "release/1.2")
	assert.Empty(t, same)
	assert.Equal(t, []string{"main", "release/1.2"}, aux)
}
