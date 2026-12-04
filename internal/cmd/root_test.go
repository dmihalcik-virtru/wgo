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
