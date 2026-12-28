package main

import (
	"testing"

	"github.com/tsukumogami/tsuku/internal/recipe"
)

// An update that ends before it has a plan never reaches the install manager.
// Its notice still has to say why it ended.
func TestApplyUpdates_EarlyFailureKeepsItsCause(t *testing.T) {
	b := newBgUpdate(t)
	const dep = "madeupdep"
	loader.CacheRecipe(dep, &recipe.Recipe{
		Metadata: recipe.MetadataSection{Name: dep, Binaries: []string{"bin/" + dep}, Dependencies: []string{dep}},
		Steps:    []recipe.Step{{Action: "run_command", Params: map[string]any{"command": "true"}}},
		Verify:   &recipe.VerifySection{Command: "true"},
	})
	b.runRecipe(&recipe.Recipe{
		Metadata: recipe.MetadataSection{Name: bgTool, Binaries: []string{"bin/" + bgTool}, Dependencies: []string{dep}},
		Steps:    []recipe.Step{{Action: "run_command", Params: map[string]any{"command": goodStep}}},
		Verify:   &recipe.VerifySection{Command: "true"},
	})

	const cause = "failed to install dependency 'madeupdep': circular dependency detected: madeupdep"
	n := b.stored()
	if n.AttemptedVersion != "2.0.0" || n.ActiveVersion != "1.0.0" || n.ConsecutiveFailures != 1 {
		t.Errorf("stored notice = %+v, want one failure of 2.0.0 with 1.0.0 active", n)
	}
	b.wantAll("the stored error", n.Error, cause)
	b.wantAll("the next command", b.nextCommand(), "Update failed: "+bgTool+" -> 2.0.0", "circular dependency detected", "1.0.0 is still active")
	b.wantAll("tsuku notices", b.noticesCommand(), cause)
}
