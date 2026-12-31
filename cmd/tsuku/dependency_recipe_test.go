package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/spf13/cobra"

	"github.com/tsukumogami/tsuku/internal/actions"
	"github.com/tsukumogami/tsuku/internal/distributed"
	"github.com/tsukumogami/tsuku/internal/install"
	"github.com/tsukumogami/tsuku/internal/recipe"
)

// localRecipes holds the recipes the tests ask for: "direct" needs "dep" in
// its step, "nested" needs it through "mid", "declared" and "runtime" name it
// in their metadata. "dep" itself is in none of them.
func localRecipes() recipe.RecipeProvider {
	toml := func(name, metadata, step string) []byte {
		return []byte(fmt.Sprintf(`[metadata]
name = %[1]q
description = "test tool"
binaries = ["bin/%[1]s"]
%[2]s

[[steps]]
action = "run_command"
command = "mkdir -p {install_dir}/bin && printf '#!/bin/sh\\necho ok\\n' > {install_dir}/bin/%[1]s && chmod 0755 {install_dir}/bin/%[1]s"
%[3]s

[verify]
command = "true"
`, name, metadata, step))
	}
	return &mockProvider{source: recipe.SourceLocal, recipes: map[string][]byte{
		"direct":   toml("direct", "", `dependencies = ["dep"]`),
		"nested":   toml("nested", "", `dependencies = ["mid"]`),
		"mid":      toml("mid", "", `dependencies = ["dep"]`),
		"declared": toml("declared", `dependencies = ["dep"]`, ""),
		"runtime":  toml("runtime", `runtime_dependencies = ["dep"]`, ""),
	}}
}

// damagedRecipe is a source whose recipe for "dep" can't be parsed.
func damagedRecipe() recipe.RecipeProvider {
	return &mockProvider{source: recipe.SourceRegistry, recipes: map[string][]byte{"dep": []byte("[metadata\n")}}
}

func TestInstall_DependencyRecipeLoadFailure(t *testing.T) {
	origJSON := installJSON
	t.Cleanup(func() { installJSON = origJSON })

	causes := []struct {
		name, subcategory, message string
		source                     func(*testing.T) recipe.RecipeProvider
	}{
		{"transport fault", "connection_error", "connection refused", unreachableRegistry},
		{"http 503", "http_error", "503", func(t *testing.T) recipe.RecipeProvider {
			return registryAnswering(t, http.StatusServiceUnavailable)
		}},
		{"unreadable recipe", "recipe_unreadable", "failed to parse recipe", func(*testing.T) recipe.RecipeProvider {
			return damagedRecipe()
		}},
	}
	for _, cause := range causes {
		for _, tool := range []string{"direct", "nested", "declared", "runtime"} {
			t.Run(cause.name+"/"+tool, func(t *testing.T) {
				installJSON = false
				run := runInstallCommand(t, []string{tool}, localRecipes(), cause.source(t))
				run.assertStopped(t, ExitDependencyFailed, `"dep"`, cause.message)
				if strings.Contains(run.stderr, "To create a recipe") {
					t.Errorf("stderr = %q, want no hint to create a recipe", run.stderr)
				}
				if run.installed(t, tool) {
					t.Errorf("%s is recorded as installed", tool)
				}

				installJSON = true
				run = runInstallCommand(t, []string{tool}, localRecipes(), cause.source(t))
				run.assertStopped(t, ExitDependencyFailed)
				var got installError
				if err := json.Unmarshal([]byte(run.stdout), &got); err != nil {
					t.Fatalf("stdout = %q: %v", run.stdout, err)
				}
				if got.Category != "missing_dep" || got.Subcategory != cause.subcategory || got.ExitCode != ExitDependencyFailed {
					t.Errorf("got category %q, subcategory %q, exit code %d", got.Category, got.Subcategory, got.ExitCode)
				}
				if len(got.MissingRecipes) != 0 {
					t.Errorf("missing recipes = %v, want none", got.MissingRecipes)
				}
				if !strings.Contains(got.Message, `"dep"`) || !strings.Contains(got.Message, cause.message) {
					t.Errorf("message = %q, want the dependency and %q", got.Message, cause.message)
				}
			})
		}
	}
}

func TestInstall_StoredPlanAndDependencyRecipeLoadFailure(t *testing.T) {
	origFresh, origReinstall := installFresh, installReinstall
	t.Cleanup(func() { installFresh, installReinstall = origFresh, origReinstall })

	// Without a recipe for dep the plan is made, and stored, without it.
	first := runInstallCommand(t, []string{"direct"}, localRecipes(), registryAnswering(t, http.StatusNotFound))
	if first.exited {
		t.Fatalf("exited with code %d, stderr = %q", first.exit, first.stderr)
	}
	stored := func() *install.Plan {
		t.Helper()
		plan, err := install.New(first.cfg).GetState().GetCachedPlan("direct", "dev")
		if err != nil || plan == nil {
			t.Fatalf("stored plan = %v, error = %v", plan, err)
		}
		return plan
	}
	before := stored()
	if len(before.Dependencies) != 0 {
		t.Fatalf("stored dependencies = %+v, want none", before.Dependencies)
	}

	again := func(providers ...recipe.RecipeProvider) commandOutcome {
		loader = recipe.NewLoader(providers...)
		return runCommandOutcome(t, func() error {
			installCmd.Run(installCmd, []string{"direct"})
			return nil
		})
	}

	installReinstall = true
	if out := again(localRecipes(), registryAnswering(t, http.StatusServiceUnavailable)); out.exited {
		t.Errorf("with the stored plan: exited with code %d, stderr = %q", out.exit, out.stderr)
	} else if !strings.Contains(out.stderr, "from its stored plan") || !strings.Contains(out.stderr, "--fresh") {
		t.Errorf("stderr = %q, want it to say that the stored plan was used and to name --fresh", out.stderr)
	}

	installFresh = true
	if out := again(localRecipes(), registryAnswering(t, http.StatusServiceUnavailable)); !out.exited || out.exit != ExitDependencyFailed {
		t.Errorf("with a new plan: exited = %v with code %d, want %d", out.exited, out.exit, ExitDependencyFailed)
	}
	if after := stored(); !after.GeneratedAt.Equal(before.GeneratedAt) {
		t.Errorf("the stored plan was replaced")
	}

	withDep := &mockProvider{source: recipe.SourceRegistry, recipes: map[string][]byte{
		"dep": []byte("[metadata]\nname = \"dep\"\ndescription = \"test tool\"\n\n[[steps]]\naction = \"run_command\"\ncommand = \"mkdir -p {install_dir}/bin\"\n\n[verify]\ncommand = \"true\"\n"),
	}}
	if out := again(localRecipes(), withDep); out.exited {
		t.Fatalf("with dep's recipe back: exited with code %d, stderr = %q", out.exit, out.stderr)
	}
	if after := stored(); len(after.Dependencies) != 1 {
		t.Errorf("stored dependencies = %+v, want dep", after.Dependencies)
	}
}

// runWithRecipes runs another command against the given recipe sources.
func runWithRecipes(t *testing.T, cmd *cobra.Command, flags map[string]string, args []string, providers ...recipe.RecipeProvider) commandOutcome {
	t.Helper()
	t.Setenv("TSUKU_NO_TELEMETRY", "1")
	setupNoticeHome(t, linuxTarget)
	loader = recipe.NewLoader(providers...)
	for name, value := range flags {
		f := cmd.Flags().Lookup(name)
		if f == nil {
			t.Fatalf("no flag --%s", name)
		}
		orig, changed := f.Value.String(), f.Changed
		t.Cleanup(func() { _ = f.Value.Set(orig); f.Changed = changed })
		if err := cmd.Flags().Set(name, value); err != nil {
			t.Fatal(err)
		}
	}
	return runCommandOutcome(t, func() error {
		cmd.Run(cmd, args)
		return nil
	})
}

// A dependency without a recipe is named, whatever words a source has for it.
func TestInstall_MissingDependencyRecipeIsNamed(t *testing.T) {
	origJSON := installJSON
	t.Cleanup(func() { installJSON = origJSON })
	installJSON = true

	sources := map[string]func(*testing.T) recipe.RecipeProvider{
		"http 404": func(t *testing.T) recipe.RecipeProvider { return registryAnswering(t, http.StatusNotFound) },
		"third-party source": func(*testing.T) recipe.RecipeProvider {
			return &failingProvider{source: "owner/repo", err: errors.New(`recipe "dep" not found in owner/repo`)}
		},
	}
	for name, source := range sources {
		for _, tool := range []string{"declared", "runtime", "outer"} {
			t.Run(name+"/"+tool, func(t *testing.T) {
				local := localRecipes().(*mockProvider)
				local.recipes["outer"] = bytes.ReplaceAll(bytes.ReplaceAll(local.recipes["declared"],
					[]byte("declared"), []byte("outer")), []byte(`["dep"]`), []byte(`["declared"]`))
				run := runInstallCommand(t, []string{tool}, local, source(t))
				run.assertStopped(t, ExitDependencyFailed)
				var got installError
				if err := json.Unmarshal([]byte(run.stdout), &got); err != nil {
					t.Fatalf("stdout = %q: %v", run.stdout, err)
				}
				if !slices.Equal(got.MissingRecipes, []string{"dep"}) {
					t.Errorf("missing recipes = %q, want dep", got.MissingRecipes)
				}
				if got.Category != "missing_dep" || got.Subcategory != "" || got.ExitCode != ExitDependencyFailed {
					t.Errorf("got category %q, subcategory %q, exit code %d", got.Category, got.Subcategory, got.ExitCode)
				}
				if run.installed(t, tool) {
					t.Errorf("%s is recorded as installed", tool)
				}
			})
		}
	}
}

// No source can be asked for such a name, so nobody knows that the dependency
// has no recipe.
func TestInstall_DependencyNameNotAllowed(t *testing.T) {
	const name = "owner/dep"
	local := localRecipes().(*mockProvider)
	local.recipes["direct"] = bytes.ReplaceAll(local.recipes["direct"], []byte(`["dep"]`), []byte(`["`+name+`"]`))
	run := runInstallCommand(t, []string{"direct"}, local, registryAnswering(t, http.StatusNotFound))
	run.assertStopped(t, ExitDependencyFailed, name, "invalid recipe name")
	if run.installed(t, "direct") {
		t.Error("direct is recorded as installed")
	}
}

func TestEval_DependencyRecipeLoadFailure(t *testing.T) {
	for _, tool := range []string{"direct", "nested"} {
		t.Run(tool, func(t *testing.T) {
			out := runWithRecipes(t, evalCmd, nil, []string{tool}, localRecipes(), registryAnswering(t, http.StatusServiceUnavailable))
			if !out.exited || out.exit != ExitGeneral {
				t.Errorf("exited = %v with code %d, want %d", out.exited, out.exit, ExitGeneral)
			}
			if out.stdout != "" {
				t.Errorf("stdout = %q, want no plan", out.stdout)
			}
			if !strings.Contains(out.stderr, `"dep"`) || !strings.Contains(out.stderr, "503") {
				t.Errorf("stderr = %q, want the dependency and the cause", out.stderr)
			}
		})
	}
	t.Run("no recipe", func(t *testing.T) {
		out := runWithRecipes(t, evalCmd, nil, []string{"direct"}, localRecipes(), registryAnswering(t, http.StatusNotFound))
		if out.exited || !json.Valid([]byte(out.stdout)) {
			t.Errorf("exited = %v with code %d, stdout = %q, stderr = %q", out.exited, out.exit, out.stdout, out.stderr)
		}
	})
}

func TestCheckDeps_DependencyRecipeLoadFailure(t *testing.T) {
	out := runWithRecipes(t, checkDepsCmd, nil, []string{"nested"}, localRecipes(), registryAnswering(t, http.StatusServiceUnavailable))
	if !out.exited || out.exit != ExitDependencyFailed {
		t.Errorf("exited = %v with code %d, want %d", out.exited, out.exit, ExitDependencyFailed)
	}
	if !strings.Contains(out.stderr, `"dep"`) || !strings.Contains(out.stderr, "503") {
		t.Errorf("stderr = %q, want the dependency and the cause", out.stderr)
	}
}

func TestInfo_DependencyRecipeLoadFailure(t *testing.T) {
	const warning = "the dependency list may be incomplete"

	lists := map[string]map[string]string{
		"info":                  {"json": "true"},
		"dependency names only": {"json": "true", "deps-only": "true"},
	}
	for name, flags := range lists {
		t.Run(name, func(t *testing.T) {
			out := runWithRecipes(t, infoCmd, flags, []string{"nested"}, localRecipes(), registryAnswering(t, http.StatusServiceUnavailable))
			if out.exited {
				t.Fatalf("exited with code %d, stderr = %q", out.exit, out.stderr)
			}
			if !json.Valid([]byte(out.stdout)) || !strings.Contains(out.stdout, `"mid"`) {
				t.Errorf("stdout = %q, want JSON with the direct dependency", out.stdout)
			}
			if !strings.Contains(out.stderr, warning) || !strings.Contains(out.stderr, "503") {
				t.Errorf("stderr = %q, want %q and the cause", out.stderr, warning)
			}

			out = runWithRecipes(t, infoCmd, flags, []string{"nested"}, localRecipes(), registryAnswering(t, http.StatusNotFound))
			if out.exited || strings.Contains(out.stderr, warning) {
				t.Errorf("with a missing recipe: exited = %v, stderr = %q, want no warning", out.exited, out.stderr)
			}
		})
	}

	t.Run("system packages", func(t *testing.T) {
		flags := map[string]string{"deps-only": "true", "system": "true", "family": "debian"}
		out := runWithRecipes(t, infoCmd, flags, []string{"nested"}, localRecipes(), registryAnswering(t, http.StatusServiceUnavailable))
		if !out.exited || out.exit != ExitDependencyFailed || out.stdout != "" {
			t.Errorf("exited = %v with code %d, stdout = %q, want %d and no list", out.exited, out.exit, out.stdout, ExitDependencyFailed)
		}
		if !strings.Contains(out.stderr, `"dep"`) || !strings.Contains(out.stderr, "503") {
			t.Errorf("stderr = %q, want the dependency and the cause", out.stderr)
		}

		out = runWithRecipes(t, infoCmd, flags, []string{"nested"}, localRecipes(), registryAnswering(t, http.StatusNotFound))
		if out.exited {
			t.Errorf("with a missing recipe: exited with code %d, stderr = %q", out.exit, out.stderr)
		}
	})
}

// A source that no longer exists stops the search for a dependency nobody has a
// recipe for. The error says which source that is and how to get rid of it.
func TestDependencyRecipeFailureNamesMissingSource(t *testing.T) {
	origJSON := installJSON
	t.Cleanup(func() { installJSON = origJSON })
	const hint = "tsuku registry remove owner/repo"
	gone := func() recipe.RecipeProvider {
		return &failingProvider{
			source: "owner/repo",
			err:    fmt.Errorf("listing recipes from owner/repo: %w", &distributed.ErrNoRecipeDir{Owner: "owner", Repo: "repo"}),
		}
	}
	check := func(t *testing.T, output string) {
		t.Helper()
		if !strings.Contains(output, "in owner/repo") || !strings.Contains(output, hint) {
			t.Errorf("output = %q, want the source and %q", output, hint)
		}
	}

	t.Run("hint only once", func(t *testing.T) {
		_, err := gone().Get(context.Background(), "dep")
		err = explainDependencyFailure(&actions.DependencyRecipeError{Name: "dep", Err: err})
		err = explainDependencyFailure(fmt.Errorf("failed to install tool: %w", err))
		if got := strings.Count(err.Error(), hint); got != 1 {
			t.Errorf("error = %q, want %q once", err, hint)
		}
	})

	for _, tool := range []string{"direct", "nested", "declared", "runtime"} {
		for _, asJSON := range []bool{false, true} {
			t.Run(fmt.Sprintf("install %s, json %v", tool, asJSON), func(t *testing.T) {
				installJSON = asJSON
				run := runInstallCommand(t, []string{tool}, localRecipes(), gone())
				run.assertStopped(t, ExitDependencyFailed)
				if asJSON {
					check(t, run.stdout)
				} else {
					check(t, run.stderr)
				}
			})
		}
	}

	others := []struct {
		name  string
		cmd   *cobra.Command
		flags map[string]string
	}{
		{"eval", evalCmd, nil},
		{"check-deps", checkDepsCmd, nil},
		{"info", infoCmd, nil},
		{"info system packages", infoCmd, map[string]string{"deps-only": "true", "system": "true", "family": "debian"}},
	}
	for _, tt := range others {
		t.Run(tt.name, func(t *testing.T) {
			check(t, runWithRecipes(t, tt.cmd, tt.flags, []string{"nested"}, localRecipes(), gone()).stderr)
		})
	}
}

// A background update has nobody to show its error to, so its notice has to name
// the dependency and the cause.
func TestApplyUpdates_DependencyRecipeLoadFailure(t *testing.T) {
	metadata := recipe.MetadataSection{Name: bgTool, Binaries: []string{"bin/" + bgTool}}
	declared, runtime := metadata, metadata
	declared.Dependencies = []string{"dep"}
	runtime.RuntimeDependencies = []string{"dep"}

	for _, tt := range []struct {
		name     string
		metadata recipe.MetadataSection
		stepDeps []any
		want     string
	}{
		{"named in a step", metadata, []any{"dep"}, `recipe of dependency "dep" could not be loaded: `},
		{"declared", declared, nil, `failed to install dependency 'dep': recipe "dep" could not be fetched: `},
		{"runtime", runtime, nil, `failed to install runtime dependency 'dep': recipe "dep" could not be fetched: `},
	} {
		t.Run(tt.name, func(t *testing.T) {
			b := newBgUpdate(t)
			loader = recipe.NewLoader(registryAnswering(t, http.StatusServiceUnavailable))
			for count := 1; count <= 2; count++ {
				params := map[string]any{"command": goodStep}
				if tt.stepDeps != nil {
					params["dependencies"] = tt.stepDeps
				}
				b.runRecipe(&recipe.Recipe{
					Metadata: tt.metadata,
					Version:  bgSource,
					Steps:    []recipe.Step{{Action: "run_command", Params: params}},
					Verify:   &recipe.VerifySection{Command: "true"},
				})

				n := b.stored()
				if n.AttemptedVersion != "2.0.0" || n.ActiveVersion != "1.0.0" || n.ConsecutiveFailures != count {
					t.Errorf("stored notice = %+v, want failure %d of 2.0.0 with 1.0.0 active", n, count)
				}
				b.wantAll("the stored error", n.Error, tt.want, "503")
				b.wantAll("the next command", b.nextCommand(), "Update failed: "+bgTool+" -> 2.0.0", tt.want, "503", "1.0.0 is still active")
				b.wantAll("tsuku notices", b.noticesCommand(), tt.want, "503")

				state, err := install.New(b.cfg).GetState().GetToolState(bgTool)
				if err != nil {
					t.Fatal(err)
				}
				if state.ActiveVersion != "1.0.0" || len(state.Versions) != 1 {
					t.Errorf("state = %+v, want only 1.0.0, and active", state)
				}
			}
		})
	}
}

func TestRecipeFailureSubcategory(t *testing.T) {
	for _, tt := range []struct {
		name string
		err  error
		want string
	}{
		{"connection lost in the middle of the answer", io.ErrUnexpectedEOF, "connection_error"},
		{"rate limit of a third-party source", &distributed.ErrRateLimited{}, "http_error"},
		{"other status of a third-party source", &distributed.ErrUnexpectedStatus{StatusCode: 502}, "http_error"},
		{"unknown cause", errors.New("something else"), ""},
	} {
		t.Run(tt.name, func(t *testing.T) {
			if got := recipeFailureSubcategory(fmt.Errorf("loading: %w", tt.err)); got != tt.want {
				t.Errorf("subcategory = %q, want %q", got, tt.want)
			}
		})
	}
}
