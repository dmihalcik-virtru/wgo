package jj

import (
	"fmt"
	"regexp"
	"slices"
	"strings"
)

// StaleStatus describes whether a workspace's working copy is stale relative
// to the repository's current operation head.
type StaleStatus struct {
	Stale       bool
	OperationID string // operation the working copy was last updated at
}

// StaleChecker is the narrow jj surface for read-only stale-workspace detection.
// *CLIClient satisfies it.
type StaleChecker interface {
	CurrentOpID(repo string) (string, error)
	CheckWorkingCopyStale(workspacePath, commitID, headOpID string) (StaleStatus, error)
}

var _ StaleChecker = (*CLIClient)(nil)

var (
	opIDRe   = regexp.MustCompile(`OperationId\(\s*"([0-9a-f]+)",?\s*\)`)
	treeIDRe = regexp.MustCompile(`TreeId\(\s*"([0-9a-f]+)",?\s*\)`)
)

// CurrentOpID returns the repository's current head operation ID without
// snapshotting the working copy.
func (c *CLIClient) CurrentOpID(repo string) (string, error) {
	out, err := c.ReadOnly().runR(repo, "op", "log", "--no-graph", "-n", "1", "-T", "id")
	if err != nil {
		return "", err
	}
	id := strings.TrimSpace(out)
	if id == "" {
		return "", fmt.Errorf("jj op log: empty operation ID")
	}
	return id, nil
}

// CheckWorkingCopyStale reports whether workspacePath's working copy is stale
// strictly read-only (--ignore-working-copy), never snapshotting dirty files or
// advancing the operation log.
//
// commitID is the workspace's current @ commit ID (looked up read-only when
// empty). headOpID is the repository's current operation ID (optional fast
// path: when the working copy is already at headOpID, it cannot be stale).
func (c *CLIClient) CheckWorkingCopyStale(workspacePath, commitID, headOpID string) (StaleStatus, error) {
	ro := c.ReadOnly()

	wcOut, err := ro.runIn(workspacePath, "debug", "working-copy")
	if err != nil {
		return StaleStatus{}, err
	}
	opID, wcConflicted, wcTrees, err := parseWorkingCopyDebug(wcOut)
	if err != nil {
		return StaleStatus{}, err
	}
	if headOpID != "" && opID == headOpID {
		return StaleStatus{Stale: false, OperationID: opID}, nil
	}

	if commitID == "" {
		cur, err := ro.CurrentChange(workspacePath)
		if err != nil {
			return StaleStatus{}, err
		}
		commitID = cur.CommitID
	}

	objOut, err := ro.runIn(workspacePath, "debug", "object", "commit", commitID)
	if err != nil {
		return StaleStatus{}, err
	}
	commitConflicted, commitTrees, err := parseCommitRootTree(objOut)
	if err != nil {
		return StaleStatus{}, err
	}

	stale := wcConflicted != commitConflicted || !slices.Equal(wcTrees, commitTrees)
	return StaleStatus{Stale: stale, OperationID: opID}, nil
}

// parseWorkingCopyDebug extracts the working copy's OperationId and tree IDs
// from `jj debug working-copy` output.
func parseWorkingCopyDebug(out string) (opID string, conflicted bool, treeIDs []string, err error) {
	if m := opIDRe.FindStringSubmatch(out); len(m) == 2 {
		opID = m[1]
	}
	if opID == "" {
		return "", false, nil, fmt.Errorf("jj debug working-copy: missing operation ID")
	}

	_, treePart, ok := strings.Cut(out, "Current tree:")
	if !ok {
		return "", false, nil, fmt.Errorf("jj debug working-copy: missing Current tree")
	}
	conflicted = strings.Contains(treePart, "Conflicted(")
	for _, m := range treeIDRe.FindAllStringSubmatch(treePart, -1) {
		treeIDs = append(treeIDs, m[1])
	}
	if len(treeIDs) == 0 {
		return "", false, nil, fmt.Errorf("jj debug working-copy: missing tree IDs")
	}
	return opID, conflicted, treeIDs, nil
}

// parseCommitRootTree extracts the root_tree IDs from `jj debug object commit`
// output.
func parseCommitRootTree(out string) (conflicted bool, treeIDs []string, err error) {
	_, rest, ok := strings.Cut(out, "root_tree:")
	if !ok {
		return false, nil, fmt.Errorf("jj debug object commit: missing root_tree")
	}
	// Limit scanning to the root_tree field before the next struct field.
	for _, stop := range []string{"conflict_labels:", "change_id:", "description:"} {
		if before, _, found := strings.Cut(rest, stop); found {
			rest = before
			break
		}
	}
	conflicted = strings.Contains(rest, "Conflicted(")
	for _, m := range treeIDRe.FindAllStringSubmatch(rest, -1) {
		treeIDs = append(treeIDs, m[1])
	}
	if len(treeIDs) == 0 {
		return false, nil, fmt.Errorf("jj debug object commit: missing root_tree IDs")
	}
	return conflicted, treeIDs, nil
}
