package executor

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"sort"
	"strings"
	"testing"

	"github.com/tsukumogami/tsuku/internal/recipe"
	"github.com/tsukumogami/tsuku/internal/version"
)

// versionServer answers the first good requests with version 1.2.3 and every
// later one with a 503.
func versionServer(t *testing.T, good int) recipe.VersionSection {
	t.Helper()
	asked := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if asked++; asked > good {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		_, _ = w.Write([]byte(`{"version": "1.2.3"}`))
	}))
	t.Cleanup(srv.Close)
	return recipe.VersionSection{Source: "http_json", URL: srv.URL, VersionPath: "version"}
}

func lookupRecipe(source recipe.VersionSection, command string) *recipe.Recipe {
	return &recipe.Recipe{
		Metadata: recipe.MetadataSection{Name: "madeup"},
		Version:  source,
		Steps:    []recipe.Step{{Action: "run_command", Params: map[string]any{"command": command}}},
		Verify:   &recipe.VerifySection{Command: "madeup --version", Pattern: "{version}"},
	}
}

func newLookupExecutor(t *testing.T, r *recipe.Recipe, wanted string) *Executor {
	t.Helper()
	e, err := NewWithVersion(r, wanted)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(e.Cleanup)
	return e
}

// The plan is made for the version the install started with, so a second lookup
// can't fail.
func TestGeneratePlan_UsesTheFirstLookup(t *testing.T) {
	e := newLookupExecutor(t, lookupRecipe(versionServer(t, 1), "true"), "")
	ctx := context.Background()
	if v, err := e.ResolveVersion(ctx, ""); err != nil || v != "1.2.3" {
		t.Fatalf("ResolveVersion() = %q, %v", v, err)
	}
	plan, err := e.GeneratePlan(ctx, PlanConfig{OS: "linux", Arch: "amd64"})
	if err != nil {
		t.Fatalf("GeneratePlan() error = %v", err)
	}
	if plan.Version != "1.2.3" {
		t.Errorf("plan is for version %q, want 1.2.3", plan.Version)
	}
}

func TestGeneratePlan_FailedLookupStops(t *testing.T) {
	e := newLookupExecutor(t, lookupRecipe(versionServer(t, 0), "true"), "")
	plan, err := e.GeneratePlan(context.Background(), PlanConfig{OS: "linux", Arch: "amd64"})
	if err == nil || !strings.Contains(err.Error(), "503") {
		t.Errorf("GeneratePlan() = %+v, %v; want an error with the status 503", plan, err)
	}
}

// A source that has no version for the tool isn't the same as a tool without a
// version source.
func TestSourceWithoutAVersionStops(t *testing.T) {
	for name, answer := range map[string]string{"empty": `{"version": ""}`, "none": `{}`} {
		t.Run(name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				_, _ = w.Write([]byte(answer))
			}))
			defer srv.Close()
			source := recipe.VersionSection{Source: "http_json", URL: srv.URL, VersionPath: "version"}
			e := newLookupExecutor(t, lookupRecipe(source, "true"), "")
			_, err := e.ResolveVersion(context.Background(), "")
			if err == nil || errors.Is(err, ErrUnversioned) || !strings.Contains(err.Error(), "version_path") {
				t.Errorf("ResolveVersion() error = %v, want the source's own reason", err)
			}
			if plan, err := e.GeneratePlan(context.Background(), PlanConfig{OS: "linux", Arch: "amd64"}); err == nil {
				t.Errorf("GeneratePlan() made a plan for %s", plan.Version)
			}
		})
	}
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(req *http.Request) (*http.Response, error) { return f(req) }

// A tag that is nothing but the prefix leaves an empty version.
func TestEmptyVersionStops(t *testing.T) {
	orig := http.DefaultTransport
	t.Cleanup(func() { http.DefaultTransport = orig })
	http.DefaultTransport = roundTripFunc(func(req *http.Request) (*http.Response, error) {
		w := httptest.NewRecorder()
		if strings.HasSuffix(req.URL.Path, "/tags") {
			_, _ = w.WriteString(`[{"name": "madeup-"}]`)
		} else {
			_, _ = w.WriteString(`[]`)
		}
		return w.Result(), nil
	})
	source := recipe.VersionSection{Source: "github_releases", GitHubRepo: "o/madeup", TagPrefix: "madeup-"}
	e := newLookupExecutor(t, lookupRecipe(source, "true"), "")
	v, err := e.ResolveVersion(context.Background(), "")
	if err == nil || errors.Is(err, ErrUnversioned) || !strings.Contains(err.Error(), "gave no version") {
		t.Errorf("ResolveVersion() = %q, %v; want an error for the empty version", v, err)
	}
}

func TestUnversioned(t *testing.T) {
	for _, tc := range []struct {
		name, wanted, command string
		dev                   bool
	}{
		{"no version named", "", "true", true},
		{"latest", "latest", "true", true},
		{"dev", "dev", "true", true},
		{"a version named", "1.2.3", "true", false},
		{"a step uses the version", "", "fetch madeup-{version}.tar.gz", false},
		{"a step uses the tag", "", "fetch {version_tag}", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := newLookupExecutor(t, lookupRecipe(recipe.VersionSection{}, tc.command), tc.wanted)
			_, err := e.ResolveVersion(context.Background(), tc.wanted)
			if !errors.Is(err, version.ErrNoVersionSource) {
				t.Errorf("ResolveVersion() error = %v, want it to say there's no version source", err)
			}
			if got := errors.Is(err, ErrUnversioned); got != tc.dev {
				t.Errorf("ResolveVersion() error = %v, dev allowed = %v, want %v", err, got, tc.dev)
			}
			plan, err := e.GeneratePlan(context.Background(), PlanConfig{OS: "linux", Arch: "amd64"})
			if tc.dev && (err != nil || plan.Version != DevVersion) {
				t.Errorf("GeneratePlan() = %+v, %v; want a plan for dev", plan, err)
			}
			if !tc.dev && err == nil {
				t.Errorf("GeneratePlan() made a plan for %s", plan.Version)
			}
			if err := e.DryRun(context.Background()); (err == nil) != tc.dev {
				t.Errorf("DryRun() error = %v, dev allowed = %v", err, tc.dev)
			}
		})
	}
}

// Every other recipe says where its versions come from. A new one that doesn't
// belongs here only if it installs nothing that has a version.
func TestRecipesWithoutAVersionSource(t *testing.T) {
	want := "cuda mesa-vulkan-drivers nvidia-driver test-tuples vulkan-loader"
	var files []string
	for _, pattern := range []string{"../../recipes/*/*.toml", "../recipe/recipes/*.toml"} {
		found, err := filepath.Glob(pattern)
		if err != nil || len(found) == 0 {
			t.Fatalf("no recipes match %s (%v)", pattern, err)
		}
		files = append(files, found...)
	}
	var got []string
	for _, file := range files {
		r, err := recipe.ParseFile(file)
		if err != nil {
			t.Errorf("%s: %v", file, err)
			continue
		}
		if version.HasVersionSource(r) {
			continue
		}
		got = append(got, r.Metadata.Name)
		if action := versionedStep(r); action != "" {
			t.Errorf("%s: the %s step uses the version, and the recipe has no version source", file, action)
		}
	}
	sort.Strings(got)
	if s := strings.Join(got, " "); s != want {
		t.Errorf("recipes without a version source:\n got %s\nwant %s", s, want)
	}
}

// A source tsuku doesn't have fails every lookup, so the recipe can't be
// installed at all.
func TestRecipesNameKnownVersionSources(t *testing.T) {
	known := map[string]string{"cuda-runtime": "https://github.com/tsukumogami/tsuku/issues/2998"}
	resolver := version.New()
	// Canceled, so that a known source fails without asking anyone.
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	for _, pattern := range []string{"../../recipes/*/*.toml", "../recipe/recipes/*.toml", "../../testdata/recipes/*.toml"} {
		files, err := filepath.Glob(pattern)
		if err != nil || len(files) == 0 {
			t.Fatalf("no recipes match %s (%v)", pattern, err)
		}
		for _, file := range files {
			r, err := recipe.ParseFile(file)
			if err != nil {
				t.Errorf("%s: %v", file, err)
				continue
			}
			provider, err := version.NewProviderFactory().ProviderFromRecipe(resolver, r)
			if errors.Is(err, version.ErrNoVersionSource) {
				continue // TestRecipesWithoutAVersionSource covers these.
			}
			if err != nil {
				t.Errorf("%s: %v", file, err)
				continue
			}
			custom, ok := provider.(*version.CustomProvider)
			if !ok {
				continue
			}
			_, err = custom.ResolveLatest(ctx)
			var failed *version.ResolverError
			unknown := errors.As(err, &failed) && failed.Type == version.ErrTypeUnknownSource
			if issue := known[r.Metadata.Name]; unknown != (issue != "") {
				t.Errorf("%s: unknown version source = %v (%v), known issue %q", file, unknown, err, issue)
			}
		}
	}
}
