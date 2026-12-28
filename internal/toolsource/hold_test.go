package toolsource

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/tsukumogami/tsuku/internal/install"
	"github.com/tsukumogami/tsuku/internal/recipe"
	"github.com/tsukumogami/tsuku/internal/version"
)

func commandRecipe(command string) *recipe.Recipe {
	return &recipe.Recipe{Steps: []recipe.Step{
		{Action: "run_command", Params: map[string]any{"command": command}},
	}}
}

func commandState(command string) *install.ToolState {
	return &install.ToolState{ActiveVersion: "1.0.0", Versions: map[string]install.VersionState{
		"1.0.0": {Plan: &install.Plan{Steps: []install.PlanStep{
			{Action: "run_command", Params: map[string]any{"command": command}},
		}}},
	}}
}

// Without a known version there is nothing to decide about a tool whose source
// can't be told, and 'tsuku install' would change nothing.
func TestCheck_UnknownWithoutAVersion(t *testing.T) {
	ts, r := commandState("old"), commandRecipe("new")
	if c := CompareRecipe("foo", ts, r); c.Verdict != Unknown {
		t.Fatalf("verdict = %v, want Unknown", c.Verdict)
	}
	if held := Check(context.Background(), "foo", ts, r, ""); held != nil {
		t.Errorf("held without another version: %v", held.Lines())
	}
}

func TestKey_AnotherCommandIsAnotherChange(t *testing.T) {
	ts := commandState("old")
	a := CompareRecipe("foo", ts, commandRecipe("new")).Key()
	b := CompareRecipe("foo", ts, commandRecipe("newer")).Key()
	if a == b {
		t.Errorf("both changes have the key %q", a)
	}
}

// An active version that the state doesn't list isn't a version without a plan.
func TestCompareRecipe_ActiveVersionMissing(t *testing.T) {
	ts := commandState("old")
	ts.ActiveVersion = "2.0.0"
	if c := CompareRecipe("foo", ts, commandRecipe("old")); c.Verdict != Unknown {
		t.Errorf("verdict = %v, want Unknown", c.Verdict)
	}
}

// The bare name of a tool from another registry would find the central recipe.
func TestLines_NameTheRegistry(t *testing.T) {
	ts := commandState("old")
	ts.Source = "owner/repo"
	for _, verdict := range []Verdict{Changed, Unknown} {
		h := &Held{Comparison: CompareRecipe("foo", ts, commandRecipe("new")), Pin: "18"}
		h.Verdict = verdict
		if got := strings.Join(h.Lines(), "\n"); !strings.Contains(got, "run: tsuku install owner/repo:foo@18\n") {
			t.Errorf("the command doesn't name the registry:\n%s", got)
		}
	}
}

// A lookup that fails says nothing about the versions within the pin.
func TestHold_FailedLookupKeepsThePin(t *testing.T) {
	r := commandRecipe("new")
	r.Version = recipe.VersionSection{Source: "npm", Module: "madeup"}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	h := Hold(ctx, Comparison{Tool: "foo"}, r, "18")
	if h.Offered != "" || h.Pin != "18" {
		t.Errorf("offered %q, pin %q; want no version and the pin 18", h.Offered, h.Pin)
	}
}

// GitHub names the latest release but can't deliver the list of releases.
// Offering 19.0.0 without the pin would say that no 18 exists.
func TestHold_UnreadableReleasesKeepThePin(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/releases/latest") {
			_, _ = fmt.Fprint(w, `{"tag_name":"v19.0.0","assets":[{"name":"foo.tar.gz"}]}`)
			return
		}
		http.Error(w, "{}", http.StatusServiceUnavailable)
	}))
	defer srv.Close()
	resolver := version.New(version.WithGitHubBaseURL(srv.URL+"/", srv.URL+"/"))
	provider := version.NewGitHubProvider(resolver, "owner/repo", nil)

	h := holdFrom(context.Background(), Comparison{Tool: "foo"}, provider, "18")
	if h.Offered != "" || h.Pin != "18" {
		t.Errorf("offered %q, pin %q; want no version and the pin 18", h.Offered, h.Pin)
	}
}
