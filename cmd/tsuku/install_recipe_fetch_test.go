package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/tsukumogami/tsuku/internal/config"
	"github.com/tsukumogami/tsuku/internal/discover"
	"github.com/tsukumogami/tsuku/internal/distributed"
	"github.com/tsukumogami/tsuku/internal/install"
	"github.com/tsukumogami/tsuku/internal/recipe"
)

// failingProvider is a recipe source whose every lookup returns err.
type failingProvider struct {
	source recipe.RecipeSource
	err    error
}

func (p *failingProvider) Get(context.Context, string) ([]byte, error) { return nil, p.err }

func (p *failingProvider) List(context.Context) ([]recipe.RecipeInfo, error) { return nil, p.err }

func (p *failingProvider) Source() recipe.RecipeSource { return p.source }

// aliasProvider is a mockProvider that also declares aliases.
type aliasProvider struct {
	mockProvider
	aliases map[string][]string
}

func (p *aliasProvider) AliasesEntries(context.Context) (map[string][]string, error) {
	return p.aliases, nil
}

// httpRegistry is the central registry's store pointed at a local stand-in.
func httpRegistry(t *testing.T, baseURL string) recipe.RecipeProvider {
	t.Helper()
	store := recipe.NewHTTPStore(recipe.HTTPStoreConfig{BaseURL: baseURL, CacheDir: t.TempDir()})
	return recipe.NewRegistryProvider("central-registry", recipe.SourceRegistry, recipe.Manifest{Layout: "grouped"}, store)
}

// registryAnswering is a registry that answers every request with status.
func registryAnswering(t *testing.T, status int) recipe.RecipeProvider {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(status)
	}))
	t.Cleanup(srv.Close)
	return httpRegistry(t, srv.URL)
}

// truncatingRegistry is a registry whose answers break off half way.
func truncatingRegistry(t *testing.T) recipe.RecipeProvider {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Length", "1000")
		_, _ = w.Write([]byte("[metadata]"))
	}))
	t.Cleanup(srv.Close)
	return httpRegistry(t, srv.URL)
}

// unreachableRegistry is a registry nothing listens for.
func unreachableRegistry(t *testing.T) recipe.RecipeProvider {
	t.Helper()
	srv := httptest.NewServer(http.NotFoundHandler())
	srv.Close()
	return httpRegistry(t, srv.URL)
}

// installRun is what one `tsuku install` did.
type installRun struct {
	commandOutcome
	searched []string // names other package sources were searched for
	cfg      *config.Config
}

// runInstallCommand runs `tsuku install <args>` against the given recipe
// sources, with a stand-in for the search in other package sources.
func runInstallCommand(t *testing.T, args []string, providers ...recipe.RecipeProvider) installRun {
	t.Helper()
	t.Setenv("TSUKU_NO_TELEMETRY", "1")
	run := installRun{cfg: setupNoticeHome(t, linuxTarget)}
	loader = recipe.NewLoader(providers...)
	loader.CacheRecipe("satisfier", noticeTestRecipe("satisfier", nil, nil, false))

	origSearch, origYes := searchOtherSources, installYes
	t.Cleanup(func() { searchOtherSources, installYes = origSearch, origYes })
	installYes = true
	searchOtherSources = func(name string) *discover.DiscoveryResult {
		run.searched = append(run.searched, name)
		return &discover.DiscoveryResult{}
	}

	run.commandOutcome = runCommandOutcome(t, func() error {
		installCmd.Run(installCmd, args)
		return nil
	})
	return run
}

// assertStopped checks that the command ended with exit code and a message
// containing every one of want, and searched nowhere else.
func (r installRun) assertStopped(t *testing.T, code int, want ...string) {
	t.Helper()
	if len(r.searched) != 0 {
		t.Errorf("searched other sources for %v, want no search", r.searched)
	}
	if !r.exited || r.exit != code {
		t.Errorf("exited = %v with code %d, want exit code %d", r.exited, r.exit, code)
	}
	for _, w := range want {
		if !strings.Contains(r.stderr, w) {
			t.Errorf("stderr = %q, want it to contain %q", r.stderr, w)
		}
	}
}

func (r installRun) installed(t *testing.T, tool string) bool {
	t.Helper()
	ts, err := install.New(r.cfg).GetToolState(tool)
	if err != nil {
		t.Fatalf("GetToolState(%s) error = %v", tool, err)
	}
	return ts != nil
}

func TestInstall_RecipeNotFoundSearchesOtherSources(t *testing.T) {
	run := runInstallCommand(t, []string{"sometool"},
		&mockProvider{source: recipe.SourceEmbedded}, registryAnswering(t, http.StatusNotFound))

	if !slices.Equal(run.searched, []string{"sometool"}) {
		t.Errorf("searched = %v, want [sometool]", run.searched)
	}
	if run.exited {
		t.Errorf("exited with code %d, stderr = %q", run.exit, run.stderr)
	}
}

func TestInstall_RecipeFetchFailureStops(t *testing.T) {
	const message = `recipe "sometool" could not be fetched: `
	missing := &mockProvider{source: recipe.SourceEmbedded}

	tests := []struct {
		name      string
		providers []recipe.RecipeProvider
		code      int
		want      string
	}{
		{"unreachable", []recipe.RecipeProvider{unreachableRegistry(t)}, ExitNetwork, "connection refused"},
		{"server error", []recipe.RecipeProvider{registryAnswering(t, http.StatusServiceUnavailable)}, ExitNetwork, "HTTP 503"},
		{"rate limited", []recipe.RecipeProvider{registryAnswering(t, http.StatusTooManyRequests)}, ExitInstallFailed, "HTTP 429"},
		{"status that is no failure", []recipe.RecipeProvider{registryAnswering(t, http.StatusNotModified)}, ExitInstallFailed, "HTTP 304"},
		{"connection lost while reading", []recipe.RecipeProvider{truncatingRegistry(t)}, ExitNetwork, "unexpected EOF"},
		{
			"timeout while reading",
			[]recipe.RecipeProvider{&failingProvider{
				source: recipe.SourceRegistry,
				err:    fmt.Errorf("reading response: %w", context.DeadlineExceeded),
			}},
			ExitNetwork, "deadline exceeded",
		},
		{"request that could not be made", []recipe.RecipeProvider{httpRegistry(t, "http://registry.invalid:port")}, ExitInstallFailed, "invalid port"},
		{"refused by the server", []recipe.RecipeProvider{registryAnswering(t, http.StatusForbidden)}, ExitInstallFailed, "HTTP 403"},
		{"missing in one source, unreachable in the next", []recipe.RecipeProvider{missing, unreachableRegistry(t)}, ExitNetwork, "connection refused"},
		{
			"distributed source unreachable",
			[]recipe.RecipeProvider{missing, &failingProvider{
				source: "owner/repo",
				err:    &distributed.ErrNetwork{Operation: "calling Contents API", Err: errors.New("connection reset")},
			}},
			ExitNetwork, "calling Contents API",
		},
		{
			"distributed source answers with a server error",
			[]recipe.RecipeProvider{missing, &failingProvider{
				source: "owner/repo",
				err:    &distributed.ErrUnexpectedStatus{Operation: "Contents API for owner/repo returned", StatusCode: http.StatusBadGateway},
			}},
			ExitNetwork, "Contents API for owner/repo returned unexpected status 502",
		},
		{
			"distributed source rate limited",
			[]recipe.RecipeProvider{missing, &failingProvider{
				source: "owner/repo",
				err:    &distributed.ErrRateLimited{HasToken: true},
			}},
			ExitInstallFailed, "GitHub API rate limit exceeded",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			run := runInstallCommand(t, []string{"sometool"}, tt.providers...)
			run.assertStopped(t, tt.code, message, tt.want)
		})
	}
}

func TestInstall_RecipeFetchFailureNamesMissingSource(t *testing.T) {
	origJSON := installJSON
	t.Cleanup(func() { installJSON = origJSON })

	for _, asJSON := range []bool{false, true} {
		installJSON = asJSON
		run := runInstallCommand(t, []string{"sometool"}, &failingProvider{
			source: "owner/repo",
			err:    fmt.Errorf("listing recipes from owner/repo: %w", &distributed.ErrNoRecipeDir{Owner: "owner", Repo: "repo"}),
		})
		run.assertStopped(t, ExitInstallFailed)
		output := run.stdout + run.stderr
		for _, want := range []string{"could not be fetched: ", "in owner/repo", "Try again", "tsuku registry remove owner/repo"} {
			if !strings.Contains(output, want) {
				t.Errorf("json = %v: output = %q, want it to contain %q", asJSON, output, want)
			}
		}
	}
}

func TestInstall_RecipeFetchFailureJSON(t *testing.T) {
	origJSON := installJSON
	t.Cleanup(func() { installJSON = origJSON })
	installJSON = true

	run := runInstallCommand(t, []string{"sometool"}, unreachableRegistry(t))
	run.assertStopped(t, ExitNetwork)

	var got installError
	if err := json.Unmarshal([]byte(run.stdout), &got); err != nil {
		t.Fatalf("stdout = %q: %v", run.stdout, err)
	}
	if got.Category != "network_error" || got.Subcategory != "connection_error" || got.ExitCode != ExitNetwork {
		t.Errorf("got category %q, subcategory %q, exit code %d", got.Category, got.Subcategory, got.ExitCode)
	}
	if !strings.Contains(got.Message, `recipe "sometool" could not be fetched: `) {
		t.Errorf("message = %q", got.Message)
	}
}

func TestInstall_UnreadableRecipeStops(t *testing.T) {
	const message = `recipe "sometool" could not be read: `

	t.Run("damaged file", func(t *testing.T) {
		dir := t.TempDir()
		if err := os.WriteFile(filepath.Join(dir, "sometool.toml"), []byte("[metadata\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		run := runInstallCommand(t, []string{"sometool"}, recipe.NewLocalProvider(dir))
		run.assertStopped(t, ExitInstallFailed, message, "failed to parse recipe sometool from local")
	})

	t.Run("not a file", func(t *testing.T) {
		dir := t.TempDir()
		if err := os.Mkdir(filepath.Join(dir, "sometool.toml"), 0o755); err != nil {
			t.Fatal(err)
		}
		run := runInstallCommand(t, []string{"sometool"}, recipe.NewLocalProvider(dir))
		run.assertStopped(t, ExitInstallFailed, message)
	})
}

func TestInstall_AliasAndRecipeFetch(t *testing.T) {
	const message = `recipe "somealias" could not be fetched: `
	aliasFor := func(recipes ...string) recipe.RecipeProvider {
		return &aliasProvider{
			mockProvider: mockProvider{source: recipe.SourceEmbedded},
			aliases:      map[string][]string{"somealias": recipes},
		}
	}

	t.Run("one match, fetch failed", func(t *testing.T) {
		run := runInstallCommand(t, []string{"somealias"}, aliasFor("satisfier"), unreachableRegistry(t))
		run.assertStopped(t, ExitNetwork, message)
		if run.installed(t, "satisfier") {
			t.Error("satisfier was installed")
		}
	})

	t.Run("several matches, fetch failed", func(t *testing.T) {
		run := runInstallCommand(t, []string{"somealias"}, aliasFor("other", "satisfier"), unreachableRegistry(t))
		run.assertStopped(t, ExitNetwork, message)
	})

	t.Run("one match, not found", func(t *testing.T) {
		run := runInstallCommand(t, []string{"somealias"}, aliasFor("satisfier"), registryAnswering(t, http.StatusNotFound))
		if run.exited || len(run.searched) != 0 {
			t.Fatalf("exited = %v (code %d), searched = %v, stderr = %q", run.exited, run.exit, run.searched, run.stderr)
		}
		if !run.installed(t, "satisfier") {
			t.Error("satisfier was not installed")
		}
	})

	// The registry has no recipe of the typed name and fails for the one the
	// alias stands for.
	targetFails := func(t *testing.T) recipe.RecipeProvider {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if strings.HasSuffix(r.URL.Path, "/somealias.toml") {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			w.WriteHeader(http.StatusServiceUnavailable)
		}))
		t.Cleanup(srv.Close)
		return httpRegistry(t, srv.URL)
	}

	t.Run("one match, its fetch failed", func(t *testing.T) {
		run := runInstallCommand(t, []string{"somealias"}, aliasFor("target"), targetFails(t))
		run.assertStopped(t, ExitNetwork, `recipe "target" could not be fetched: HTTP 503`)
		if strings.Contains(run.stderr, "To create a recipe") {
			t.Errorf("stderr = %q, want no hint to create a recipe", run.stderr)
		}
	})

	t.Run("chosen match, its fetch failed", func(t *testing.T) {
		origPick := installPick
		t.Cleanup(func() { installPick = origPick })
		installPick = "target"
		run := runInstallCommand(t, []string{"somealias"}, aliasFor("other", "target"), targetFails(t))
		run.assertStopped(t, ExitNetwork, `recipe "target" could not be fetched: HTTP 503`)
	})

	t.Run("several matches, not found", func(t *testing.T) {
		run := runInstallCommand(t, []string{"somealias"}, aliasFor("other", "satisfier"), registryAnswering(t, http.StatusNotFound))
		run.assertStopped(t, ExitAmbiguous, "Multiple recipes satisfy alias")
	})
}

// A transport fault stays a failed fetch when its text reads like a missing
// recipe.
func TestInstall_RecipeFetchFailureIgnoresErrorText(t *testing.T) {
	run := runInstallCommand(t, []string{"sometool"}, &failingProvider{
		source: recipe.SourceRegistry,
		err:    &url.Error{Op: "Get", URL: "https://registry.invalid", Err: errors.New("proxy: host not found")},
	})
	run.assertStopped(t, ExitNetwork, `recipe "sometool" could not be fetched: `)
}

// countingRegistry is a registry without recipes that counts its requests.
func countingRegistry(t *testing.T) (recipe.RecipeProvider, *atomic.Int32) {
	t.Helper()
	var requests atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		requests.Add(1)
		w.WriteHeader(http.StatusNotFound)
	}))
	t.Cleanup(srv.Close)
	return httpRegistry(t, srv.URL), &requests
}

// countingProvider counts the lookups in a recipe source.
type countingProvider struct {
	mockProvider
	lookups int
}

func (p *countingProvider) Get(ctx context.Context, name string) ([]byte, error) {
	p.lookups++
	return p.mockProvider.Get(ctx, name)
}

// A name that no recipe can have is refused before any source is asked.
func TestInstall_NameNotAllowed(t *testing.T) {
	for _, tt := range []struct{ name, arg, shown string }{
		{"path traversal", "../etc/passwd", "../etc/passwd"},
		{"parent directory", "..", ".."},
		{"empty", "", ""},
		{"only a version", "@1.2", ""},
		{"backslash", `a\b`, `a\b`},
		{"source with traversal", "owner/../repo:tool@1.0", "owner/../repo:tool"},
		{"broken escape", "100%", "100%"},
		{"escape", "%41", "%41"},
		{"escaped traversal", "%2e%2e%2fetc%2fpasswd", "%2e%2e%2fetc%2fpasswd"},
		{"control character", "a\tb", "a\tb"},
		{"too long for a file", strings.Repeat("a", 251), strings.Repeat("a", 251)},
	} {
		t.Run(tt.name, func(t *testing.T) {
			registry, requests := countingRegistry(t)
			first := &countingProvider{mockProvider: mockProvider{source: recipe.SourceEmbedded}}

			run := runInstallCommand(t, []string{tt.arg}, first, recipe.NewLocalProvider(t.TempDir()), registry)

			run.assertStopped(t, ExitRecipeNotFound, "could not find '"+tt.shown+"'")
			if strings.Contains(run.stderr, "could not be") {
				t.Errorf("stderr = %q, want nothing about a failed fetch", run.stderr)
			}
			if first.lookups != 0 || requests.Load() != 0 {
				t.Errorf("%d lookups and %d requests, want none", first.lookups, requests.Load())
			}
		})
	}
}

// The checks above must not refuse a name that a recipe can have.
func TestInstall_UnusualNameIsLookedUp(t *testing.T) {
	for _, name := range []string{"a", "a.b", "c++", "g++-13", "a_b", "a:b", "openssl@3", strings.Repeat("a", 250)} {
		t.Run(name[:min(len(name), 20)], func(t *testing.T) {
			registry, requests := countingRegistry(t)
			run := runInstallCommand(t, []string{name}, recipe.NewLocalProvider(t.TempDir()), registry)

			tool, _, _ := strings.Cut(name, "@")
			if !slices.Equal(run.searched, []string{tool}) || requests.Load() != 1 {
				t.Errorf("searched = %v after %d requests, want [%s] after one; stderr = %q", run.searched, requests.Load(), tool, run.stderr)
			}
		})
	}
}

// A name that isn't allowed and a broken recipe are no failed fetch.
func TestNewRecipeLoadError_NamesWhatFailed(t *testing.T) {
	for _, tt := range []struct {
		name string
		tool string
		err  error
		verb string
	}{
		{"name not allowed", "../tool", errors.New(`invalid recipe name "../tool"`), "loaded"},
		{"empty name", "", errors.New(`invalid recipe name ""`), "loaded"},
		{"escape in the name", "100%", &url.Error{Op: "parse", URL: "https://registry.invalid/100%", Err: url.EscapeError("%")}, "loaded"},
		{"broken recipe", "tool", &recipe.ParseError{Recipe: "tool", Source: recipe.SourceRegistry, Err: errors.New("bad key")}, "read"},
		{"answer that makes no sense", "tool", errors.New("parsing Contents API response: unexpected end of JSON input"), "fetched"},
		{"download address not allowed", "tool", &distributed.ErrInvalidDownloadURL{URL: "http://registry.invalid", Reason: "not HTTPS"}, "fetched"},
		{"HTTP status", "tool", &recipe.HTTPError{StatusCode: http.StatusForbidden}, "fetched"},
		{"rate limit", "tool", fmt.Errorf("listing recipes: %w", &distributed.ErrRateLimited{}), "fetched"},
		{"source without recipes", "tool", &distributed.ErrNoRecipeDir{Owner: "owner", Repo: "repo"}, "fetched"},
		{"no connection", "tool", &url.Error{Op: "Get", URL: "https://registry.invalid", Err: errors.New("refused")}, "fetched"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			got := newRecipeLoadError(tt.tool, tt.err)
			if want := fmt.Sprintf("recipe %q could not be %s: ", tt.tool, tt.verb); !strings.HasPrefix(got.Error(), want) {
				t.Errorf("message = %q, want it to start with %q", got, want)
			}
		})
	}
}

// An alias can stand for a name that isn't allowed. That is no failed fetch.
func TestInstall_AliasForNameNotAllowed(t *testing.T) {
	registry, requests := countingRegistry(t)
	aliases := &aliasProvider{
		mockProvider: mockProvider{source: recipe.SourceEmbedded},
		aliases:      map[string][]string{"somealias": {"../tool"}},
	}
	run := runInstallCommand(t, []string{"somealias"}, aliases, registry)

	run.assertStopped(t, ExitInstallFailed, `recipe "../tool" could not be loaded: invalid recipe name`)
	if n := requests.Load(); n != 1 { // the one for somealias
		t.Errorf("%d requests, want 1", n)
	}
}

// A recipe the registry serves can be broken. It was fetched all the same.
func TestInstall_BrokenRecipeFromRegistry(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte("[metadata\n"))
	}))
	t.Cleanup(srv.Close)
	run := runInstallCommand(t, []string{"sometool"}, httpRegistry(t, srv.URL))
	run.assertStopped(t, ExitInstallFailed, `recipe "sometool" could not be read: `)
}
