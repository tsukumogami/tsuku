package main

import (
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/tsukumogami/tsuku/internal/config"
	"github.com/tsukumogami/tsuku/internal/recipe"
	"github.com/tsukumogami/tsuku/internal/registry"
)

// The addresses of the registry and of its recipe list can hold a login. No
// command prints it, whatever goes wrong with the address. The notice that a
// newer tsuku is required isn't printed by a test build, and has a test of its
// own beside formatDeprecationWarning's.
func TestRegistryLogin_NoCommandPrintsIt(t *testing.T) {
	serve := func(answer http.HandlerFunc) string {
		srv := httptest.NewServer(answer)
		t.Cleanup(srv.Close)
		return strings.TrimPrefix(srv.URL, "http://")
	}
	gone := httptest.NewServer(http.NotFoundHandler())
	gone.Close()
	unavailable := serve(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusServiceUnavailable)
	})
	breaksOff := serve(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Length", "1000")
		_, _ = w.Write([]byte("[metadata]"))
	})

	addresses := map[string]string{"not a URL": "http://example-user:example-password%zz@localhost"}
	for state, host := range map[string]string{
		"no server":         strings.TrimPrefix(gone.URL, "http://"),
		"error status":      unavailable,
		"answer breaks off": breaksOff,
	} {
		addresses[state+", name and password"] = "http://example-user:example-password@" + host
		addresses[state+", name alone"] = "http://example-token@" + host
		addresses[state+", query"] = "http://" + host + "/x?token=example-token"
	}

	for name, address := range addresses {
		t.Run(name, func(t *testing.T) {
			assertNoLoginPrinted(t, address, address)
		})
	}
	t.Run("local registry with a web address for the recipe list", func(t *testing.T) {
		assertNoLoginPrinted(t, t.TempDir(), "https://example-user:example-password@registry.invalid/recipes.json")
	})
}

// assertNoLoginPrinted runs the commands that ask the registry, with these two
// addresses in the environment.
func assertNoLoginPrinted(t *testing.T, registryAddress, manifestAddress string) {
	t.Helper()
	t.Setenv(registry.EnvRegistryURL, registryAddress)
	t.Setenv(registry.EnvManifestURL, manifestAddress)

	check := func(command string, got commandOutcome) {
		t.Helper()
		if got.stderr == "" {
			t.Errorf("%s reports nothing on stderr, want an error to look at", command)
		}
		if strings.Contains(got.stdout+got.stderr, "example-") {
			t.Errorf("%s prints the login:\nstdout: %s\nstderr: %s", command, got.stdout, got.stderr)
		}
	}
	central := func(cfg *config.Config) recipe.RecipeProvider {
		return recipe.NewCentralRegistryProvider(registry.New(cfg.RegistryDir))
	}

	cfg := outdatedHome(t)
	loader = recipe.NewLoader(central(cfg))
	recordInstalled(t, cfg, "sometool", "", "1.0.0")
	check("outdated", runOutdated(t, false))
	check("outdated --json", runOutdated(t, true))

	check("install", runInstallCommand(t, []string{"sometool"}, central(cfg)).commandOutcome)

	cfg = outdatedHome(t)
	loader = recipe.NewLoader(central(cfg))
	cached := filepath.Join(cfg.RegistryDir, "s", "sometool.toml")
	if err := os.MkdirAll(filepath.Dir(cached), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(cached, []byte("[metadata]\nname = \"sometool\"\n"), 0644); err != nil {
		t.Fatal(err)
	}
	origLog := slog.Default()
	defer slog.SetDefault(origLog)
	check("update-registry", runCommandOutcome(t, func() error {
		slog.SetDefault(slog.New(slog.NewTextHandler(os.Stderr, nil)))
		updateRegistryCmd.Run(updateRegistryCmd, nil)
		return nil
	}))
}
