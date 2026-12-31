package executor

import (
	"context"
	"errors"
	"net"
	"net/url"
	"strings"
	"testing"

	"github.com/tsukumogami/tsuku/internal/actions"
	"github.com/tsukumogami/tsuku/internal/recipe"
)

// failingRecipeLoader serves recipes from memory and fails for the names in errs.
type failingRecipeLoader struct {
	mockRecipeLoader
	errs map[string]error
}

func (l *failingRecipeLoader) GetWithContext(ctx context.Context, name string, opts recipe.LoaderOptions) (*recipe.Recipe, error) {
	if err, ok := l.errs[name]; ok {
		return nil, err
	}
	return l.mockRecipeLoader.GetWithContext(ctx, name, opts)
}

// recipeWithStepDep is a recipe without a version source, so that a plan for
// it needs no request.
func recipeWithStepDep(name string, deps ...string) *recipe.Recipe {
	return &recipe.Recipe{
		Metadata: recipe.MetadataSection{Name: name},
		Steps: []recipe.Step{{
			Action:       "run_command",
			Params:       map[string]any{"command": "true"},
			Dependencies: deps,
		}},
		Verify: &recipe.VerifySection{Command: "true"},
	}
}

func planWithLoader(t *testing.T, root *recipe.Recipe, loader actions.RecipeLoader, embedded bool) (*InstallationPlan, error) {
	t.Helper()
	exec, err := New(root)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(exec.Cleanup)
	return exec.GeneratePlan(context.Background(), PlanConfig{
		OS: "linux", Arch: "amd64", LinuxFamily: "debian",
		RecipeSource: "test", PinnedVersion: "1.0.0",
		RecipeLoader: loader, RequireEmbedded: embedded,
	})
}

func TestGeneratePlan_DependencyRecipeLoadFailure(t *testing.T) {
	causes := map[string]error{
		"transport fault": &url.Error{Op: "Get", URL: "http://registry.invalid/dep.toml",
			Err: &net.OpError{Op: "dial", Err: errors.New("connection refused")}},
		"http 503":          &recipe.HTTPError{StatusCode: 503},
		"unreadable recipe": &recipe.ParseError{Recipe: "dep", Source: "local", Err: errors.New("key not found")},
	}
	for causeName, cause := range causes {
		for _, first := range []string{"dep", "mid"} { // direct, nested
			t.Run(causeName+"/"+first, func(t *testing.T) {
				loader := &failingRecipeLoader{
					mockRecipeLoader: mockRecipeLoader{recipes: map[string]*recipe.Recipe{"mid": recipeWithStepDep("mid", "dep")}},
					errs:             map[string]error{"dep": cause},
				}
				plan, err := planWithLoader(t, recipeWithStepDep("root", first), loader, false)

				var depErr *actions.DependencyRecipeError
				if !errors.As(err, &depErr) {
					t.Fatalf("error = %v, want a DependencyRecipeError", err)
				}
				if plan != nil {
					t.Errorf("plan = %+v, want none", plan)
				}
				if depErr.Name != "dep" || !errors.Is(err, cause) {
					t.Errorf("error names %q and wraps %v, want dep and %v", depErr.Name, depErr.Err, cause)
				}
				if msg := err.Error(); !strings.Contains(msg, `"dep"`) || !strings.Contains(msg, cause.Error()) {
					t.Errorf("message = %q, want the dependency and the cause", msg)
				}
			})
		}
	}
}

// unavailableSource is a recipe source that never answers.
type unavailableSource struct{}

func (unavailableSource) Get(context.Context, string) ([]byte, error) {
	return nil, &recipe.HTTPError{StatusCode: 503}
}

func (unavailableSource) List(context.Context) ([]recipe.RecipeInfo, error) {
	return nil, &recipe.HTTPError{StatusCode: 503}
}

func (unavailableSource) Source() recipe.RecipeSource { return recipe.SourceRegistry }

// embeddedAndUnavailable has the recipes built into tsuku and a registry that
// doesn't answer.
func embeddedAndUnavailable(t *testing.T) *recipe.Loader {
	t.Helper()
	embedded, err := recipe.NewEmbeddedRegistry()
	if err != nil {
		t.Fatal(err)
	}
	return recipe.NewLoader(recipe.NewEmbeddedProvider(embedded), unavailableSource{})
}

func TestGeneratePlan_MissingDependencyRecipeIsSkipped(t *testing.T) {
	loader := &mockRecipeLoader{recipes: map[string]*recipe.Recipe{"mid": recipeWithStepDep("mid", "dep")}}

	t.Run("direct", func(t *testing.T) {
		plan, err := planWithLoader(t, recipeWithStepDep("root", "dep"), loader, false)
		if err != nil {
			t.Fatal(err)
		}
		if len(plan.Dependencies) != 0 {
			t.Errorf("dependencies = %+v, want none", plan.Dependencies)
		}
	})
	t.Run("nested", func(t *testing.T) {
		plan, err := planWithLoader(t, recipeWithStepDep("root", "mid"), loader, false)
		if err != nil {
			t.Fatal(err)
		}
		if len(plan.Dependencies) != 1 || plan.Dependencies[0].Tool != "mid" || len(plan.Dependencies[0].Dependencies) != 0 {
			t.Errorf("dependencies = %+v, want mid without any of its own", plan.Dependencies)
		}
	})
	t.Run("not embedded", func(t *testing.T) {
		plan, err := planWithLoader(t, recipeWithStepDep("root", "no-such-recipe"), embeddedAndUnavailable(t), true)
		if err != nil {
			t.Fatal(err)
		}
		if len(plan.Dependencies) != 0 {
			t.Errorf("dependencies = %+v, want none", plan.Dependencies)
		}
	})
}
