package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/tsukumogami/tsuku/internal/executor"
	"github.com/tsukumogami/tsuku/internal/install"
	"github.com/tsukumogami/tsuku/internal/recipe"
)

type recipeTable map[string]*recipe.Recipe

func (r recipeTable) load(name string) (*recipe.Recipe, error) {
	if r[name] == nil {
		return nil, errors.New("no recipe")
	}
	return r[name], nil
}

func (r recipeTable) GetWithContext(_ context.Context, name string, _ recipe.LoaderOptions) (*recipe.Recipe, error) {
	return r.load(name)
}

func TestLinkOrder(t *testing.T) {
	entry := func(kind string, runtimeDeps string, deps string) *recipe.Recipe {
		return &recipe.Recipe{Metadata: recipe.MetadataSection{
			Type: kind, RuntimeDependencies: strings.Fields(runtimeDeps), Dependencies: strings.Fields(deps),
		}}
	}
	recipes := recipeTable{
		"freetype":   entry("library", "libpng", ""),
		"libpng":     entry("library", "", ""),
		"gettext":    entry("library", "", ""),
		"fontconfig": entry("library", "", "freetype libpng"),
		"viewer":     entry("tool", "freetype", ""),
		"image":      entry("tool", "libpng", ""),
		"ping":       entry("library", "pong", ""),
		"pong":       entry("library", "ping", ""),
	}
	for _, tt := range []struct{ names, want string }{
		{"gettext libpng", "gettext libpng"},
		// as in fontconfig
		{"freetype gettext libpng", "libpng freetype gettext"},
		// what another one brings along counts: a library below viewer needs
		// libpng, and only image brings it
		{"viewer image", "image viewer"},
		// fontconfig brings libpng itself
		{"fontconfig image", "fontconfig image"},
		{"ping pong", "pong ping"},
		{"unknown freetype libpng", "unknown libpng freetype"},
		{"freetype", "freetype"},
		{"", ""},
	} {
		names := strings.Fields(tt.names)
		if got := strings.Join(linkOrder(names, recipes.load), " "); got != tt.want {
			t.Errorf("linkOrder(%q) = %q, want %q", tt.names, got, tt.want)
		}
		if !slices.Equal(names, strings.Fields(tt.names)) {
			t.Errorf("linkOrder(%q) changed the recipe's list to %v", tt.names, names)
		}
	}
}

// A plan that an older tsuku stored gets the names of the dependencies that sit
// elsewhere in it, and installs without them if a recipe can't be loaded.
func TestGetOrGeneratePlanWith_CachedPlanNamesSharedDependencies(t *testing.T) {
	lib := func(name string, deps ...string) *recipe.Recipe {
		return &recipe.Recipe{
			Metadata: recipe.MetadataSection{Name: name, Type: "library", Dependencies: deps},
			Steps:    []recipe.Step{{Action: "run_command", Params: map[string]any{"command": "true"}}},
		}
	}
	recipes := recipeTable{
		"fontconfig": lib("fontconfig", "gettext"), "glib": lib("glib", "gettext"), "gettext": lib("gettext"),
	}
	get := func(t *testing.T, os string) (*executor.InstallationPlan, *warningReporter) {
		t.Helper()
		dep := func(name string, deps ...install.PlanDependency) install.PlanDependency {
			return install.PlanDependency{Tool: name, Version: "1.0.0", RecipeType: "library", Dependencies: deps}
		}
		cached := &install.Plan{
			StorageVersion: install.PlanStorageVersion, FormatVersion: executor.PlanFormatVersion,
			Tool: "cairo", Version: "1.18.0", Platform: install.PlanPlatform{OS: os, Arch: "arm64"},
			GeneratedAt: time.Now(), RecipeSource: "registry", Deterministic: true,
			Dependencies: []install.PlanDependency{dep("fontconfig", dep("gettext")), dep("glib")},
		}
		reporter := &warningReporter{}
		plan, err := getOrGeneratePlanWith(context.Background(), &mockVersionResolver{version: "1.18.0"},
			&mockPlanGenerator{err: errors.New("made a new plan")}, &mockPlanCacheReader{plan: cached},
			planRetrievalConfig{Tool: "cairo", OS: os, Arch: "arm64", RecipeLoader: recipes}, reporter)
		if err != nil {
			t.Fatal(err)
		}
		return plan, reporter
	}

	plan, reporter := get(t, "darwin")
	if got := plan.Dependencies[1].SharedDependencies["gettext"]; got != "1.0.0" {
		t.Errorf("glib's gettext = %q, want 1.0.0", got)
	}
	if len(reporter.warnings) != 0 {
		t.Errorf("warnings = %v, want none", reporter.warnings)
	}

	delete(recipes, "glib")
	if _, reporter = get(t, "darwin"); len(reporter.warnings) != 1 || !strings.Contains(reporter.warnings[0], "cairo") {
		t.Errorf("warnings = %v, want one about cairo", reporter.warnings)
	}
	// Linux doesn't use the names for run paths.
	if _, reporter = get(t, "linux"); len(reporter.warnings) != 0 {
		t.Errorf("warnings on Linux = %v, want none", reporter.warnings)
	}
}

// An ordinary install brings a library's own runtime library first, though the
// recipe lists it last, and that holds for both kinds of dependency.
func TestInstall_LibrariesInLinkOrder(t *testing.T) {
	log := filepath.Join(t.TempDir(), "order")
	entry := func(name, metadata string) []byte {
		return []byte(fmt.Sprintf(`[metadata]
name = %[1]q
description = "test"
%[2]s

[[steps]]
action = "run_command"
command = "echo %[1]s >> '%[3]s' && mkdir -p {install_dir}/bin {install_dir}/lib && printf '#!/bin/sh\\n' > {install_dir}/bin/%[1]s && chmod 0755 {install_dir}/bin/%[1]s"

[verify]
command = "true"
`, name, metadata, log))
	}
	for _, kind := range []string{"dependencies", "runtime_dependencies"} {
		t.Run(kind, func(t *testing.T) {
			if err := os.RemoveAll(log); err != nil {
				t.Fatal(err)
			}
			recipes := &mockProvider{source: recipe.SourceLocal, recipes: map[string][]byte{
				"viewer":   entry("viewer", "binaries = [\"bin/viewer\"]\n"+kind+` = ["freetype", "gettext", "libpng"]`),
				"freetype": entry("freetype", "type = \"library\"\nruntime_dependencies = [\"libpng\"]"),
				"gettext":  entry("gettext", `type = "library"`),
				"libpng":   entry("libpng", `type = "library"`),
			}}
			if run := runInstallCommand(t, []string{"viewer"}, recipes); run.exited {
				t.Fatalf("exited with code %d, stderr = %q", run.exit, run.stderr)
			}
			data, err := os.ReadFile(log)
			if err != nil {
				t.Fatal(err)
			}
			if got, want := strings.Join(strings.Fields(string(data)), " "), "libpng freetype gettext viewer"; got != want {
				t.Errorf("installed in the order %q, want %q", got, want)
			}
		})
	}
}
