package main

import (
	"testing"

	"github.com/tsukumogami/tsuku/internal/recipe"
)

// The sandbox installs from the plan alone, so what a tool needs at run time
// has to be in it.
func TestGenerateInstallPlan_HasRuntimeDependencies(t *testing.T) {
	b := newBgUpdate(t)
	noNetwork(t)
	parent := bgRecipe(recipe.VersionSection{})
	parent.Metadata.Name = "parenttool"
	parent.Metadata.RuntimeDependencies = []string{bgTool}
	loader.CacheRecipe("parenttool", parent)
	loader.CacheRecipe(bgTool, bgRecipe(recipe.VersionSection{}))

	plan, err := generateInstallPlan(globalCtx, "parenttool", "", "", b.cfg, "")
	if err != nil {
		t.Fatal(err)
	}
	if len(plan.RuntimeDependencies) != 1 || plan.RuntimeDependencies[0] != bgTool {
		t.Errorf("runtime dependencies = %v, want [%s]", plan.RuntimeDependencies, bgTool)
	}
	if len(plan.Dependencies) != 1 || plan.Dependencies[0].Tool != bgTool {
		t.Errorf("dependencies = %v, want only %s", plan.Dependencies, bgTool)
	}
}
