package builders

import (
	"context"
	"testing"

	"github.com/tsukumogami/tsuku/internal/recipe"
)

type oneRecipeLoader struct{ r *recipe.Recipe }

func (l oneRecipeLoader) GetWithContext(context.Context, string, recipe.LoaderOptions) (*recipe.Recipe, error) {
	return l.r, nil
}

// The sandbox installs from the plan alone, so what a tool needs at run time
// has to be in it.
func TestOrchestratorGeneratePlan_HasRuntimeDependencies(t *testing.T) {
	tool := func(name string, runtimeDeps ...string) *recipe.Recipe {
		return &recipe.Recipe{
			Metadata: recipe.MetadataSection{Name: name, RuntimeDependencies: runtimeDeps},
			Steps:    []recipe.Step{{Action: "run_command", Params: map[string]any{"command": "true"}}},
		}
	}
	o := NewOrchestrator(WithOrchestratorConfig(OrchestratorConfig{RecipeLoader: oneRecipeLoader{tool("needed")}}))
	plan, err := o.generatePlan(context.Background(), tool("created", "needed"))
	if err != nil {
		t.Fatal(err)
	}
	if len(plan.RuntimeDependencies) != 1 || plan.RuntimeDependencies[0] != "needed" {
		t.Errorf("runtime dependencies = %v, want [needed]", plan.RuntimeDependencies)
	}
	if len(plan.Dependencies) != 1 || plan.Dependencies[0].Tool != "needed" {
		t.Errorf("dependencies = %v, want only needed", plan.Dependencies)
	}
}
