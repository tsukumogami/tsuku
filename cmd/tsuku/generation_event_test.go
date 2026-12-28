package main

import (
	"testing"

	"github.com/tsukumogami/tsuku/internal/telemetry"
)

// The event for a new recipe names the tool as the install event would: by the
// recipe name an install takes from the same argument.
func TestGenerationEventNamesToolLikeInstall(t *testing.T) {
	const arg = "owner/repo"
	want := parseDistributedName(arg).RecipeName
	if got := telemetry.NewLLMGenerationStartedEvent(arg).ToolName; got != want {
		t.Errorf("%s: event names %q, install names %q", arg, got, want)
	}
}
