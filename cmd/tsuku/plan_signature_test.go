package main

import (
	"context"
	"errors"
	"net/http"
	"testing"

	"github.com/tsukumogami/tsuku/internal/executor"
	"github.com/tsukumogami/tsuku/internal/install"
	"github.com/tsukumogami/tsuku/internal/progress"
	"github.com/tsukumogami/tsuku/internal/recipe"
)

// recipesByName loads recipes from a map. One that is nil can't be fetched.
type recipesByName map[string]*recipe.Recipe

func (l recipesByName) GetWithContext(_ context.Context, name string, _ recipe.LoaderOptions) (*recipe.Recipe, error) {
	r, ok := l[name]
	switch {
	case !ok:
		return nil, errors.New("recipe not found")
	case r == nil:
		return nil, &recipe.HTTPError{StatusCode: http.StatusServiceUnavailable}
	}
	return r, nil
}

const signingKey = "AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA"

func signedRecipe() *recipe.Recipe {
	return &recipe.Recipe{Steps: []recipe.Step{{
		Action: "download",
		Params: map[string]interface{}{
			"signature_url":             "https://example.com/tool-{version}.tar.gz.asc",
			"signature_key_fingerprint": signingKey,
		},
	}}}
}

func TestGetOrGeneratePlanWith_StoredPlanOfSignedRecipe(t *testing.T) {
	unsigned := &recipe.Recipe{Steps: []recipe.Step{{Action: "download"}}}
	loader := recipesByName{"signed": signedRecipe(), "unsigned": unsigned, "unreachable": nil}
	withKey := []install.PlanStep{{Action: "download_file", Params: map[string]interface{}{"signature_key_fingerprint": signingKey}}}
	withoutKey := []install.PlanStep{{Action: "download_file"}}
	dep := func(name string, steps []install.PlanStep, nested ...install.PlanDependency) []install.PlanDependency {
		return []install.PlanDependency{{Tool: name, Steps: steps, Dependencies: nested}}
	}

	tests := []struct {
		name   string
		recipe *recipe.Recipe
		steps  []install.PlanStep
		deps   []install.PlanDependency
		remade bool
	}{
		{"names a signature, plan without its key", signedRecipe(), withoutKey, nil, true},
		{"names a signature, plan with its key", signedRecipe(), withKey, nil, false},
		{"names none", unsigned, withoutKey, dep("unsigned", withoutKey), false},
		{"dependency's plan without its key", unsigned, withoutKey, dep("signed", withoutKey), true},
		{"dependency's plan with its key", unsigned, withoutKey, dep("signed", withKey), false},
		{"dependency's dependency without its key", unsigned, withoutKey, dep("unsigned", withoutKey, dep("signed", withoutKey)...), true},
		{"dependency has no recipe", unsigned, withoutKey, dep("gone", withoutKey), false},
		{"dependency has no recipe, nested one needs a new plan", unsigned, withoutKey, dep("gone", withoutKey, dep("signed", withoutKey)...), true},
		{"dependency has no recipe, nested one doesn't", unsigned, withoutKey, dep("gone", withoutKey, dep("signed", withKey)...), false},
		{"dependency has no recipe, next one needs a new plan", unsigned, withoutKey, append(dep("gone", withoutKey), dep("signed", withoutKey)...), true},
		{"dependency's recipe can't be fetched", unsigned, withoutKey, dep("unreachable", withoutKey), true},
	}
	target := recipe.NewMatchTarget("linux", "amd64", "debian", "glibc", "")
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			stored := &install.Plan{
				StorageVersion: install.PlanStorageVersion,
				FormatVersion:  executor.PlanFormatVersion,
				Tool:           "tool",
				Version:        "1.0.0",
				Platform:       install.PlanPlatform{OS: "linux", Arch: "amd64"},
				RecipeSource:   "stored",
				Steps:          tt.steps,
				Dependencies:   tt.deps,
			}
			generator := &mockPlanGenerator{plan: &executor.InstallationPlan{RecipeSource: "remade"}}
			cfg := planRetrievalConfig{
				Tool: "tool", OS: "linux", Arch: "amd64",
				ChecksSignatures: signaturesIn(context.Background(), tt.recipe, loader, target),
			}
			plan, err := getOrGeneratePlanWith(context.Background(), &mockVersionResolver{version: "1.0.0"}, generator,
				&mockPlanCacheReader{plan: stored}, cfg, progress.NoopReporter{})
			if err != nil {
				t.Fatal(err)
			}
			if remade := plan.RecipeSource == "remade"; remade != tt.remade {
				t.Errorf("remade = %v, want %v", remade, tt.remade)
			}
		})
	}
}

// With --require-embedded, a dependency's recipe that isn't built in counts as
// one that can't be loaded: the registry may have it.
func TestStoredPlan_OnlyEmbeddedRecipes(t *testing.T) {
	orig := installRequireEmbedded
	t.Cleanup(func() { installRequireEmbedded = orig })
	deps := []install.PlanDependency{{Tool: "dep"}}
	target := recipe.NewMatchTarget("linux", "amd64", "debian", "glibc", "")
	for _, only := range []bool{false, true} {
		installRequireEmbedded = only
		if got := dependenciesCarrySignatures(context.Background(), recipe.NewLoader(registryWithDep()), target, deps); got == only {
			t.Errorf("--require-embedded = %v: got %v, want %v", only, got, !only)
		}
	}
}
