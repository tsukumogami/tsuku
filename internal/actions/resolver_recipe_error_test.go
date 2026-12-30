package actions

import (
	"context"
	"errors"
	"net"
	"net/url"
	"strings"
	"testing"

	"github.com/tsukumogami/tsuku/internal/recipe"
)

// errorLoader serves recipes from memory and fails for the names in errs.
type errorLoader struct {
	*mockLoader
	errs map[string]error
}

func (l *errorLoader) GetWithContext(ctx context.Context, name string, opts recipe.LoaderOptions) (*recipe.Recipe, error) {
	if err, ok := l.errs[name]; ok {
		return nil, err
	}
	return l.mockLoader.GetWithContext(ctx, name, opts)
}

func TestResolveTransitive_RecipeLoadFailure(t *testing.T) {
	t.Parallel()

	causes := map[string]error{
		"transport fault": &url.Error{Op: "Get", URL: "http://registry.invalid/dep.toml",
			Err: &net.OpError{Op: "dial", Err: errors.New("connection refused")}},
		"http 503":          &recipe.HTTPError{StatusCode: 503},
		"unreadable recipe": &recipe.ParseError{Recipe: "dep", Source: "local", Err: errors.New("key not found")},
	}
	direct := func(names ...string) map[string]string {
		m := make(map[string]string)
		for _, n := range names {
			m[n] = "latest"
		}
		return m
	}
	sets := map[string]ResolvedDeps{
		"direct install-time": {InstallTime: direct("dep")},
		"nested install-time": {InstallTime: direct("mid")},
		"direct runtime":      {Runtime: direct("dep")},
		"nested runtime":      {Runtime: direct("mid")},
	}

	for causeName, cause := range causes {
		for setName, deps := range sets {
			t.Run(causeName+"/"+setName, func(t *testing.T) {
				t.Parallel()
				loader := &errorLoader{mockLoader: newMockLoader(), errs: map[string]error{"dep": cause}}
				loader.addRecipe("mid", &recipe.Recipe{Metadata: recipe.MetadataSection{
					Dependencies:        []string{"dep"},
					RuntimeDependencies: []string{"dep"},
				}})

				_, err := ResolveTransitive(context.Background(), loader, deps, "root", false)

				var depErr *DependencyRecipeError
				if !errors.As(err, &depErr) {
					t.Fatalf("error = %v, want a DependencyRecipeError", err)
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

func TestResolveTransitive_NotEmbeddedIsSkipped(t *testing.T) {
	t.Parallel()
	loader := embeddedAndUnavailable(t)
	deps := ResolvedDeps{InstallTime: map[string]string{"no-such-recipe": "latest"}}

	var depErr *DependencyRecipeError
	if _, err := ResolveTransitive(context.Background(), loader, deps, "root", false); !errors.As(err, &depErr) {
		t.Fatalf("with every source: error = %v, want a DependencyRecipeError", err)
	}

	got, err := ResolveTransitive(context.Background(), loader, deps, "root", true)
	if err != nil {
		t.Fatalf("error = %v, want the dependency to be skipped", err)
	}
	if len(got.InstallTime) != 1 {
		t.Errorf("InstallTime = %v", got.InstallTime)
	}
}
