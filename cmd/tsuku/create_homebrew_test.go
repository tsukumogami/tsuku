package main

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"runtime"
	"strings"
	"testing"

	"github.com/tsukumogami/tsuku/internal/bottletag"
	"github.com/tsukumogami/tsuku/internal/recipe"
)

// homebrewFormula answers for Homebrew, with a formula "madeup" and its
// bottle, and counts the requests to the language model, which it refuses.
// Requests to this machine reach the test's own servers.
type homebrewFormula struct {
	formula, manifest, bottle []byte
	local                     http.RoundTripper
	modelRequests             int
}

func newHomebrewFormula(t *testing.T, file string, dependencies []string) *homebrewFormula {
	t.Helper()
	marshal := func(v any) []byte {
		data, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		return data
	}
	tags, err := bottletag.Candidates(runtime.GOOS, runtime.GOARCH, bottletag.HostMacOSVersion())
	if err != nil {
		t.Skip(err)
	}

	var bottle bytes.Buffer
	gzipWriter := gzip.NewWriter(&bottle)
	tarWriter := tar.NewWriter(gzipWriter)
	if err := tarWriter.WriteHeader(&tar.Header{Name: "madeup/1.0.0/" + file, Mode: 0o755, Typeflag: tar.TypeReg}); err != nil {
		t.Fatal(err)
	}
	if err := tarWriter.Close(); err != nil {
		t.Fatal(err)
	}
	if err := gzipWriter.Close(); err != nil {
		t.Fatal(err)
	}

	return &homebrewFormula{
		formula: marshal(map[string]any{
			"name":         "madeup",
			"desc":         "stand-in",
			"versions":     map[string]any{"stable": "1.0.0", "bottle": true},
			"dependencies": dependencies,
		}),
		manifest: marshal(map[string]any{"manifests": []any{map[string]any{
			"digest":      fmt.Sprintf("sha256:%x", sha256.Sum256(bottle.Bytes())),
			"annotations": map[string]string{"org.opencontainers.image.ref.name": "1.0.0." + tags[0]},
		}}}),
		bottle: bottle.Bytes(),
		local:  http.DefaultTransport,
	}
}

func (h *homebrewFormula) RoundTrip(req *http.Request) (*http.Response, error) {
	const image = "ghcr.io/v2/homebrew/core/madeup/"
	status, body := http.StatusOK, []byte("{}")
	switch address := req.URL.Host + req.URL.Path; {
	case req.URL.Hostname() == "127.0.0.1":
		return h.local.RoundTrip(req)
	case address == "formulae.brew.sh/api/formula/madeup.json":
		body = h.formula
	case address == "ghcr.io/token":
		body = []byte(`{"token":"stand-in"}`)
	case strings.HasPrefix(address, image+"manifests/"):
		body = h.manifest
	case strings.HasPrefix(address, image+"blobs/"):
		body = h.bottle
	case req.URL.Host == "api.anthropic.com":
		h.modelRequests++
		status = http.StatusBadRequest
	default:
		status = http.StatusNotFound
	}
	return &http.Response{
		StatusCode: status,
		Header:     http.Header{"Content-Type": {"application/json"}},
		Body:       io.NopCloser(bytes.NewReader(body)),
		Request:    req,
	}, nil
}

// createFromHomebrew runs `tsuku create madeup --from homebrew:madeup` with a
// language model configured, and returns how often that was asked. The
// command must not leave a recipe behind.
func createFromHomebrew(t *testing.T, formula *homebrewFormula, deterministicOnly bool, source recipe.RecipeProvider) (commandOutcome, int) {
	t.Helper()
	lt := newLocalRecipeTest(t, false)
	t.Setenv("ANTHROPIC_API_KEY", "stand-in")
	http.DefaultTransport = formula
	loader = recipe.NewLoader(source)
	createFrom, createAutoApprove, createDeterministicOnly = "homebrew:madeup", true, deterministicOnly

	out := runCommandOutcome(t, func() error {
		runCreate(createCmd, []string{"madeup"})
		return nil
	})

	if _, err := os.Lstat(lt.path); !os.IsNotExist(err) {
		t.Errorf("Lstat(%s) error = %v, want no recipe there", lt.path, err)
	}
	return out, formula.modelRequests
}

func TestCreateFromHomebrew_DependencyLookupFails(t *testing.T) {
	causes := []struct {
		name, message string
		source        func(*testing.T) recipe.RecipeProvider
		code          int
	}{
		{"transport fault", "connection refused", unreachableRegistry, ExitNetwork},
		{"http 503", "HTTP 503", func(t *testing.T) recipe.RecipeProvider {
			return registryAnswering(t, http.StatusServiceUnavailable)
		}, ExitNetwork},
		{"unreadable recipe", "failed to parse recipe", func(*testing.T) recipe.RecipeProvider {
			return damagedRecipe()
		}, ExitInstallFailed},
	}
	for _, cause := range causes {
		for kind, file := range map[string]string{"tool": "bin/madeup", "library": "lib/libmadeup.so"} {
			for _, deterministicOnly := range []bool{false, true} {
				t.Run(fmt.Sprintf("%s/%s/deterministic only %v", cause.name, kind, deterministicOnly), func(t *testing.T) {
					formula := newHomebrewFormula(t, file, []string{"dep"})

					out, modelRequests := createFromHomebrew(t, formula, deterministicOnly, cause.source(t))

					if !out.exited || out.exit != cause.code {
						t.Errorf("exited = %v with code %d, want %d", out.exited, out.exit, cause.code)
					}
					for _, want := range []string{`recipe "dep" could not be `, cause.message} {
						if !strings.Contains(out.stderr, want) {
							t.Errorf("stderr = %q, want it to contain %q", out.stderr, want)
						}
					}
					if strings.Contains(out.stderr, "not found in registry") {
						t.Errorf("stderr = %q, want no missing recipe", out.stderr)
					}
					if modelRequests != 0 {
						t.Errorf("asked the language model %d times, want 0", modelRequests)
					}
				})
			}
		}
	}
}

func TestCreateFromHomebrew_DependencyWithoutRecipe(t *testing.T) {
	formula := newHomebrewFormula(t, "bin/madeup", []string{"dep"})

	out, modelRequests := createFromHomebrew(t, formula, true, registryAnswering(t, http.StatusNotFound))

	if !out.exited || out.exit != ExitDependencyFailed || !strings.Contains(out.stderr, "recipe dep not found in registry") {
		t.Errorf("exited = %v with code %d, stderr = %q", out.exited, out.exit, out.stderr)
	}
	if modelRequests != 0 {
		t.Errorf("asked the language model %d times, want 0", modelRequests)
	}
}

// Without --deterministic-only, a missing recipe still leads to the language
// model. That also shows that the other tests would notice a request.
func TestCreateFromHomebrew_DependencyWithoutRecipeAsksModel(t *testing.T) {
	formula := newHomebrewFormula(t, "bin/madeup", []string{"dep"})

	out, modelRequests := createFromHomebrew(t, formula, false, registryAnswering(t, http.StatusNotFound))

	if modelRequests == 0 {
		t.Errorf("the language model wasn't asked, stderr = %q", out.stderr)
	}
}

func TestCreateFromHomebrew_NamesOnlyMissingRecipesAsMissing(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/limited.toml"):
			w.WriteHeader(http.StatusTooManyRequests)
		case strings.HasSuffix(r.URL.Path, "/dep.toml"):
			w.WriteHeader(http.StatusServiceUnavailable)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(srv.Close)
	formula := newHomebrewFormula(t, "bin/madeup", []string{"other", "limited", "dep"})

	out, _ := createFromHomebrew(t, formula, true, httpRegistry(t, srv.URL))

	// The 429 alone would exit 6
	if !out.exited || out.exit != ExitNetwork {
		t.Errorf("exited = %v with code %d, want %d", out.exited, out.exit, ExitNetwork)
	}
	if !strings.Contains(out.stderr, "recipe other not found in registry") ||
		!strings.Contains(out.stderr, `recipe "limited" could not be fetched`) ||
		!strings.Contains(out.stderr, `recipe "dep" could not be fetched`) ||
		!strings.Contains(out.stderr, "\nSuggestion: ") ||
		strings.Contains(out.stderr, "limited not found") ||
		strings.Contains(out.stderr, "dep not found") {
		t.Errorf("stderr = %q, want only \"other\" to be named as not found, and a suggestion", out.stderr)
	}
}

// satisfyingProvider is a mockProvider whose recipes satisfy other names.
type satisfyingProvider struct {
	mockProvider
	satisfies map[string]string
}

func (p *satisfyingProvider) SatisfiesEntries(context.Context) (map[string]string, error) {
	return p.satisfies, nil
}

func TestLoaderRegistryChecker_Alias(t *testing.T) {
	for name, status := range map[string]int{"no recipe of that name": http.StatusNotFound, "failed lookup": http.StatusServiceUnavailable} {
		t.Run(name, func(t *testing.T) {
			checker := &loaderRegistryChecker{loader: recipe.NewLoader(
				&satisfyingProvider{
					mockProvider: mockProvider{source: recipe.SourceEmbedded, recipes: map[string][]byte{"openssl": testRecipeTOML("openssl")}},
					satisfies:    map[string]string{"openssl@3": "openssl"},
				},
				registryAnswering(t, status),
			)}

			if found, err := checker.HasRecipe("openssl@3"); !found || err != nil {
				t.Errorf("HasRecipe() = %v, %v, want true", found, err)
			}
		})
	}
}
