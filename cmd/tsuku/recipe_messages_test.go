package main

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/tsukumogami/tsuku/internal/recipe"
	"github.com/tsukumogami/tsuku/internal/registry"
)

// centralRegistry is the central registry as the command sets it up, with its
// further tries. A stand-in answers for it: with status and body for the recipe
// called name, and with 404 for any other file. The function returns how often
// it was asked for that recipe.
func centralRegistry(t *testing.T, name string, status int, body string) (recipe.RecipeProvider, func() int) {
	t.Helper()
	var asked atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/recipes/"+name[:1]+"/"+name+".toml" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		asked.Add(1)
		w.WriteHeader(status)
		_, _ = w.Write([]byte(body))
	}))
	t.Cleanup(srv.Close)
	t.Setenv(registry.EnvRegistryURL, srv.URL)
	return recipe.NewCentralRegistryProvider(registry.New(t.TempDir())), func() int { return int(asked.Load()) }
}

// loadFailures are the ways to say that a recipe couldn't be loaded.
var loadFailures = []string{"could not be loaded", "could not be fetched", "could not be read"}

func wantNoLoadFailure(t *testing.T, stderr string) {
	t.Helper()
	for _, words := range loadFailures {
		if strings.Contains(stderr, words) {
			t.Errorf("stderr = %q, want nothing about a recipe that %s", stderr, words)
		}
	}
}

const refusal = "can't be installed anymore"

// A retired recipe was fetched and read, so the refusal gives its reason and
// doesn't speak of a recipe that couldn't be loaded.
func TestInstall_RetiredRecipeIsNoLoadFailure(t *testing.T) {
	retired := func(name string) string {
		return `[metadata]
name = "` + name + `"
description = "test tool"
supported_os = []
unsupported_reason = "` + retiredReason + `"

[[steps]]
action = "run_command"
command = "true"

[verify]
command = "true"
`
	}
	for _, tt := range []struct{ name, tool, retired string }{
		{"named tool", "sometool", "sometool"},
		{"dependency named in a step", "direct", "dep"},
		{"dependency of a dependency", "nested", "dep"},
		{"declared dependency", "declared", "dep"},
		{"runtime dependency", "runtime", "dep"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			source, _ := centralRegistry(t, tt.retired, http.StatusOK, retired(tt.retired))
			run := runInstallCommand(t, []string{tt.tool}, localRecipes(), source)
			if !run.exited || run.exit == ExitSuccess || len(run.searched) != 0 {
				t.Errorf("exited = %v with code %d, searched = %v, want a refusal", run.exited, run.exit, run.searched)
			}
			if !strings.Contains(run.stderr, "'"+tt.retired+"' "+refusal+": "+retiredReason) {
				t.Errorf("stderr = %q, want the refusal of %s with its reason", run.stderr, tt.retired)
			}
			wantNoLoadFailure(t, run.stderr)
		})
	}
}

// The registry is asked again after a 5xx answer. The failure is still reported
// when no try succeeds.
func TestInstall_LoadFailureAfterTheLastTry(t *testing.T) {
	for _, tt := range []struct {
		name, tool, missing, message string
		code                         int
	}{
		{"named tool", "sometool", "sometool", `recipe "sometool" could not be fetched: `, ExitNetwork},
		{"dependency", "direct", "dep", `recipe of dependency "dep" could not be loaded: `, ExitDependencyFailed},
	} {
		t.Run(tt.name, func(t *testing.T) {
			source, asked := centralRegistry(t, tt.missing, http.StatusServiceUnavailable, "")
			run := runInstallCommand(t, []string{tt.tool}, localRecipes(), source)
			run.assertStopped(t, tt.code, tt.message, "503")
			if strings.Contains(run.stderr, refusal) {
				t.Errorf("stderr = %q, want nothing about a retired recipe", run.stderr)
			}
			if n := asked(); n != 3 {
				t.Errorf("asked %d times for %s, want 3", n, tt.missing)
			}
		})
	}
}

// A recipe that isn't there is no failed fetch, and asking again won't help.
func TestInstall_MissingRecipeIsAskedForOnce(t *testing.T) {
	for _, tt := range []struct{ name, tool, missing string }{
		{"named tool", "sometool", "sometool"},
		{"dependency", "direct", "dep"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			source, asked := centralRegistry(t, tt.missing, http.StatusNotFound, "")
			run := runInstallCommand(t, []string{tt.tool}, localRecipes(), source)
			if run.exited {
				t.Errorf("exited with code %d, stderr = %q", run.exit, run.stderr)
			}
			wantNoLoadFailure(t, run.stderr)
			if n := asked(); n != 1 {
				t.Errorf("asked %d times for %s, want once", n, tt.missing)
			}
		})
	}
}
