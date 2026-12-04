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
