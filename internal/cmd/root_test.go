package cmd

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestRootCommandHasNoTodaySubcommand(t *testing.T) {
	for _, sub := range rootCmd.Commands() {
		assert.NotEqual(t, "today", sub.Name(), "wgo today command should be removed")
	}
}

func TestRootCommandHasNoOpenSubcommand(t *testing.T) {
	for _, sub := range rootCmd.Commands() {
		assert.NotEqual(t, "open", sub.Name(), "wgo open command should be removed")
	}
}

func TestSetupCommandHasNoURLHandlerSubcommand(t *testing.T) {
	for _, sub := range setupCmd.Commands() {
		assert.NotEqual(t, "url-handler", sub.Name(), "wgo setup url-handler command should be removed")
	}
}

func TestRootCommandHasNoLFSSubcommand(t *testing.T) {
	for _, sub := range rootCmd.Commands() {
		assert.NotEqual(t, "lfs", sub.Name(), "wgo lfs command should be removed")
	}
}
func TestRootCommandHasNoStandupSubcommand(t *testing.T) {
	for _, sub := range rootCmd.Commands() {
		assert.NotEqual(t, "standup", sub.Name(), "wgo standup command should be removed")
		assert.NotContains(t, sub.Aliases, "sprint", "wgo standup alias sprint should be removed")
	}
}

func TestPRCommandIsTriageGroupOnly(t *testing.T) {
	assert.Nil(t, prCmd.Run, "wgo pr should not execute a top-level dashboard")
	assert.Nil(t, prCmd.RunE, "wgo pr should not execute a top-level dashboard")
	for _, flag := range []string{"mine", "review", "since", "watch", "json", "open"} {
		assert.Nil(t, prCmd.Flags().Lookup(flag), "wgo pr dashboard flag --%s should be removed", flag)
	}
	var names []string
	for _, sub := range prCmd.Commands() {
		names = append(names, sub.Name())
	}
	assert.Equal(t, []string{"triage"}, names, "wgo pr should preserve only the triage subcommand")
}
