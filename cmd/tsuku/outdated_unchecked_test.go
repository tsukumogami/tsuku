package main

import (
	"encoding/json"
	"net/http"
	"os"
	"strings"
	"testing"

	"github.com/tsukumogami/tsuku/internal/config"
	"github.com/tsukumogami/tsuku/internal/install"
	"github.com/tsukumogami/tsuku/internal/recipe"
)

const allUpToDate = "All tools are up to date!"

// outdatedHome is a TSUKU_HOME of its own whose recipes come from providers.
func outdatedHome(t *testing.T, providers ...recipe.RecipeProvider) *config.Config {
	t.Helper()
	t.Setenv("TSUKU_NO_TELEMETRY", "1")
	cfg := setupNoticeHome(t, linuxTarget)
	loader = recipe.NewLoader(providers...)
	return cfg
}

// recordInstalled records a tool as installed. The last version is active and
// was asked for as requested.
func recordInstalled(t *testing.T, cfg *config.Config, name, requested string, versions ...string) {
	t.Helper()
	recorded := make(map[string]install.VersionState)
	for _, v := range versions {
		if err := os.MkdirAll(cfg.ToolDir(name, v), 0755); err != nil {
			t.Fatal(err)
		}
		recorded[v] = install.VersionState{Requested: requested}
	}
	if err := install.New(cfg).GetState().UpdateTool(name, func(ts *install.ToolState) {
		ts.ActiveVersion = versions[len(versions)-1]
		ts.Versions = recorded
	}); err != nil {
		t.Fatal(err)
	}
}

// runOutdated runs `tsuku outdated`, which has to end with exit code 0.
func runOutdated(t *testing.T, jsonOutput bool) commandOutcome {
	t.Helper()
	if jsonOutput {
		if err := outdatedCmd.Flags().Set("json", "true"); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = outdatedCmd.Flags().Set("json", "false") })
	}
	got := runCommandOutcome(t, func() error {
		outdatedCmd.Run(outdatedCmd, nil)
		return nil
	})
	if got.exited {
		t.Errorf("exited with code %d, want a normal end; stderr = %q", got.exit, got.stderr)
	}
	return got
}

// brokenRecipes is a source with one recipe that can't be parsed and one that
// doesn't say where its versions come from.
func brokenRecipes() recipe.RecipeProvider {
	return &mockProvider{source: recipe.SourceRegistry, recipes: map[string][]byte{
		"garbled": []byte("[metadata"),
		"sourceless": []byte(`[metadata]
name = "sourceless"

[[steps]]
action = "run_command"
command = "true"

[verify]
command = "sourceless --version"
`),
	}}
}

// A tool that couldn't be checked is named with the cause, and nothing says
// that all tools are up to date.
func TestOutdatedUnchecked_NamesTheTool(t *testing.T) {
	for name, tc := range map[string]struct {
		tool     string
		provider func(*testing.T) recipe.RecipeProvider
		cause    string
	}{
		"registry doesn't answer": {
			tool:     "example",
			provider: func(t *testing.T) recipe.RecipeProvider { return registryAnswering(t, http.StatusServiceUnavailable) },
			cause:    "503",
		},
		"recipe can't be parsed": {
			tool:     "garbled",
			provider: func(*testing.T) recipe.RecipeProvider { return brokenRecipes() },
			cause:    "parse",
		},
		"recipe has no version source": {
			tool:     "sourceless",
			provider: func(*testing.T) recipe.RecipeProvider { return brokenRecipes() },
			cause:    "no version source",
		},
	} {
		t.Run(name, func(t *testing.T) {
			cfg := outdatedHome(t, tc.provider(t))
			// Two versions, and still one message.
			recordInstalled(t, cfg, tc.tool, "", "1.0.0", "1.1.0")

			got := runOutdated(t, false)

			if strings.Contains(got.stdout, allUpToDate) {
				t.Errorf("stdout = %q, want no %q", got.stdout, allUpToDate)
			}
			if n := strings.Count(got.stderr, "  "+tc.tool+": "); n != 1 {
				t.Errorf("stderr names %s %d times, want once: %q", tc.tool, n, got.stderr)
			}
			if !strings.Contains(got.stderr, tc.cause) {
				t.Errorf("stderr = %q, want the cause %q", got.stderr, tc.cause)
			}
		})
	}
}

// With --json, the tools that couldn't be checked are in a field of their own.
func TestOutdatedUnchecked_JSON(t *testing.T) {
	cfg := outdatedHome(t, brokenRecipes())
	recordInstalled(t, cfg, "garbled", "", "1.0.0", "1.1.0")
	recordInstalled(t, cfg, "sourceless", "", "1.0.0")

	got := runOutdated(t, true)

	var out struct {
		Updates   []json.RawMessage `json:"updates"`
		Unchecked []struct {
			Name   string `json:"name"`
			Reason string `json:"reason"`
		} `json:"unchecked"`
	}
	if err := json.Unmarshal([]byte(got.stdout), &out); err != nil {
		t.Fatalf("stdout = %q: %v", got.stdout, err)
	}
	if out.Updates == nil || len(out.Updates) != 0 {
		t.Errorf("updates = %v, want an empty list", out.Updates)
	}
	if len(out.Unchecked) != 2 || out.Unchecked[0].Name != "garbled" || out.Unchecked[1].Name != "sourceless" {
		t.Fatalf("unchecked = %v, want garbled and sourceless once each", out.Unchecked)
	}
	for _, u := range out.Unchecked {
		if u.Reason == "" {
			t.Errorf("%s has no reason", u.Name)
		}
		if !strings.Contains(got.stderr, "  "+u.Name+": ") {
			t.Errorf("stderr = %q, want it to name %s too", got.stderr, u.Name)
		}
	}
}

// A tool pinned to an exact version is skipped on purpose, so it isn't
// reported, whatever its recipe looks like.
func TestOutdatedUnchecked_LeavesOutExactPins(t *testing.T) {
	cfg := outdatedHome(t, brokenRecipes())
	recordInstalled(t, cfg, "garbled", "1.0.0", "1.0.0")

	got := runOutdated(t, false)

	if !strings.Contains(got.stdout, allUpToDate) {
		t.Errorf("stdout = %q, want %q", got.stdout, allUpToDate)
	}
	if got.stderr != "" {
		t.Errorf("stderr = %q, want nothing", got.stderr)
	}
}
