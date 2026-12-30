package main

import (
	"bytes"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/tsukumogami/tsuku/internal/install"
	"github.com/tsukumogami/tsuku/internal/recipe"
	"github.com/tsukumogami/tsuku/internal/toolsource"
)

// installedWithDep installs tools while dep's recipe can be loaded.
func installedWithDep(t *testing.T, tools ...string) installRun {
	t.Helper()
	origFresh, origReinstall, origAll := installFresh, installReinstall, updateAll
	t.Cleanup(func() { installFresh, installReinstall, updateAll = origFresh, origReinstall, origAll })
	dep := &mockProvider{source: recipe.SourceRegistry, recipes: map[string][]byte{
		"dep": []byte("[metadata]\nname = \"dep\"\ndescription = \"test tool\"\n\n[[steps]]\naction = \"run_command\"\ncommand = \"mkdir -p {install_dir}/bin\"\n\n[verify]\ncommand = \"true\"\n"),
	}}
	run := runInstallCommand(t, tools, localRecipes(), dep)
	if run.exited {
		t.Fatalf("first install: exited with code %d, stderr = %q", run.exit, run.stderr)
	}
	return run
}

// storedPlan returns the plan stored for tool, which has no version.
func (r installRun) storedPlan(t *testing.T, tool string) *install.Plan {
	t.Helper()
	plan, err := install.New(r.cfg).GetState().GetCachedPlan(tool, "dev")
	if err != nil || plan == nil {
		t.Fatalf("stored plan of %s = %v, error = %v", tool, plan, err)
	}
	return plan
}

// runOn runs `tsuku install <args>` or `tsuku update <args>`.
func runOn(t *testing.T, command string, args ...string) commandOutcome {
	t.Helper()
	return runCommandOutcome(t, func() error {
		if command == "update" {
			updateCmd.Run(updateCmd, args)
		} else {
			installCmd.Run(installCmd, args)
		}
		return nil
	})
}

// An installed tool needs no plan when there is nothing to install, so the
// recipe of its dependency isn't missed. Somebody who asks for the installation
// to run again gets the error, and keeps what is there.
func TestInstalledTool_DependencyRecipeLoadFailure(t *testing.T) {
	causes := map[string]func(*testing.T) recipe.RecipeProvider{
		"http 503": func(t *testing.T) recipe.RecipeProvider {
			return registryAnswering(t, http.StatusServiceUnavailable)
		},
		"unreadable recipe": func(*testing.T) recipe.RecipeProvider { return damagedRecipe() },
	}
	commands := []struct {
		name, command    string
		reinstall, fresh bool
		exit             int
	}{
		{"install", "install", false, false, 0},
		{"update", "update", false, false, 0},
		{"install --reinstall", "install", true, false, ExitDependencyFailed},
		{"install --fresh", "install", false, true, ExitDependencyFailed},
	}
	for cause, source := range causes {
		for _, tool := range []string{"direct", "nested", "declared"} {
			t.Run(cause+"/"+tool, func(t *testing.T) {
				run := installedWithDep(t, tool)
				before := run.storedPlan(t, tool)
				if len(before.Dependencies) != 1 {
					t.Fatalf("stored dependencies = %+v, want one", before.Dependencies)
				}
				for _, c := range commands {
					loader = recipe.NewLoader(localRecipes(), source(t))
					installReinstall, installFresh = c.reinstall, c.fresh
					out := runOn(t, c.command, tool)
					if out.exit != c.exit {
						t.Errorf("%s: exit code %d, want %d, stderr = %q", c.name, out.exit, c.exit, out.stderr)
					}
					const kept = "@dev stays as it is."
					want := 0
					if c.exit != 0 {
						want = 1
						if !strings.Contains(out.stderr, `"dep"`) {
							t.Errorf("%s: stderr = %q, want the dependency", c.name, out.stderr)
						}
					}
					if got := strings.Count(out.stderr, tool+kept); got != want {
						t.Errorf("%s: stderr = %q, want %q %d times", c.name, out.stderr, kept, want)
					}
					after := run.storedPlan(t, tool)
					if !after.GeneratedAt.Equal(before.GeneratedAt) || len(after.Dependencies) != 1 {
						t.Errorf("%s: the stored plan was replaced", c.name)
					}
				}
			})
		}
	}
}

func TestUpdateAll_DependencyRecipeLoadFailure(t *testing.T) {
	run := installedWithDep(t, "direct", "nested")
	// Only the tools with a recipe of their own; dep's own update fails.
	if err := install.New(run.cfg).GetState().UpdateTool("dep", func(ts *install.ToolState) {
		ts.IsHidden = true
	}); err != nil {
		t.Fatal(err)
	}
	loader = recipe.NewLoader(localRecipes(), registryAnswering(t, http.StatusServiceUnavailable))
	updateAll = true
	out := runOn(t, "update")
	for _, tool := range []string{"direct", "nested"} {
		if !strings.Contains(out.stderr, tool+" is already at the latest version (dev).") {
			t.Errorf("stderr = %q, want %s to be up to date", out.stderr, tool)
		}
	}
}

// A tool that isn't installed yet needs the whole plan, even if the dependency
// it names itself is there.
func TestInstall_InstalledDependencyWithRecipeLoadFailure(t *testing.T) {
	run := installedWithDep(t, "mid")
	loader = recipe.NewLoader(localRecipes(), registryAnswering(t, http.StatusServiceUnavailable))
	out := runOn(t, "install", "nested")
	if out.exit != ExitDependencyFailed || !strings.Contains(out.stderr, `"dep"`) {
		t.Errorf("exit code %d, want %d, stderr = %q", out.exit, ExitDependencyFailed, out.stderr)
	}
	if strings.Contains(out.stderr, "stays as it is") {
		t.Errorf("stderr = %q, but nested isn't installed", out.stderr)
	}
	if run.installed(t, "nested") || !run.installed(t, "mid") {
		t.Error("want mid to stay installed and nested not to be recorded")
	}
}

// The version that was looked up decides, together with everything else that
// keeps an install from ending at "already installed".
func TestInstall_VersionOnDiskAndDependencyRecipeLoadFailure(t *testing.T) {
	for _, tt := range []struct {
		name, version string
		setup         func(*bgUpdate)
		stops         bool
		inactive      string
	}{
		{"active version", "1.0.0", nil, false, ""},
		{"other version on disk", "2.0.0", func(b *bgUpdate) {
			b.alsoInstalled("2.0.0")
			if err := os.MkdirAll(b.cfg.ToolDir(bgTool, "2.0.0"), 0o755); err != nil {
				b.t.Fatal(err)
			}
		}, false, "2.0.0"},
		{"version not installed", "3.0.0", nil, true, ""},
		{"dev is active", "1.0.0", func(b *bgUpdate) {
			b.alsoInstalled("dev")
			if err := os.MkdirAll(filepath.Join(b.cfg.ToolDir(bgTool, "dev"), "bin"), 0o755); err != nil {
				b.t.Fatal(err)
			}
			b.setToolState(func(ts *install.ToolState) { ts.ActiveVersion = "dev" })
		}, true, ""},
		{"hidden", "1.0.0", func(b *bgUpdate) {
			b.setToolState(func(ts *install.ToolState) { ts.IsHidden = true })
		}, true, ""},
	} {
		t.Run(tt.name, func(t *testing.T) {
			b := newBgUpdate(t)
			noNetwork(t)
			if tt.setup != nil {
				tt.setup(b)
			}
			loader = recipe.NewLoader(registryAnswering(t, http.StatusServiceUnavailable))
			r := bgRecipe(bgSource)
			r.Steps[0].Params["dependencies"] = []any{"dep"}
			loader.CacheRecipe(bgTool, r)
			before := b.toolState()

			var inactive string
			err := b.installByHand(installArgs{ReqVersion: tt.version, VersionConstraint: tt.version, Inactive: &inactive})
			if (err != nil) != tt.stops {
				t.Errorf("error = %v, want one: %v", err, tt.stops)
			}
			if err != nil && !strings.Contains(err.Error(), `recipe of dependency "dep" could not be loaded`) {
				t.Errorf("error = %q, want the dependency", err)
			}
			if inactive != tt.inactive {
				t.Errorf("reported as installed but not active: %q, want %q", inactive, tt.inactive)
			}
			after := b.toolState()
			if after.ActiveVersion != before.ActiveVersion || len(after.Versions) != len(before.Versions) {
				t.Errorf("state = %+v, want %+v", after, before)
			}
		})
	}
}

// The recipe's source is compared as well. If it can't be, only the active
// version is known to be what was asked for.
func TestInstall_SourceAndDependencyRecipeLoadFailure(t *testing.T) {
	command := install.PlanStep{Action: "run_command", Params: map[string]any{"command": "echo an earlier command"}}
	system := install.PlanStep{Action: "require_command", Params: map[string]any{"command": "earlier"}}
	for _, tt := range []struct {
		name, version string
		was           install.PlanStep
		verdict       toolsource.Verdict
		stops         bool
	}{
		{"can't be compared, active version", "1.0.0", command, toolsource.Unknown, false},
		{"can't be compared, other version", "2.0.0", command, toolsource.Unknown, true},
		{"changed, active version", "1.0.0", system, toolsource.Changed, true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			b := newBgUpdate(t)
			noNetwork(t)
			b.alsoInstalled("2.0.0")
			if err := os.MkdirAll(b.cfg.ToolDir(bgTool, "2.0.0"), 0o755); err != nil {
				t.Fatal(err)
			}
			b.setToolState(func(ts *install.ToolState) {
				v := ts.Versions["1.0.0"]
				v.Plan = &install.Plan{StorageVersion: install.PlanStorageVersion, Tool: bgTool, Version: "1.0.0", Steps: []install.PlanStep{tt.was}}
				ts.Versions["1.0.0"] = v
			})
			loader = recipe.NewLoader(registryAnswering(t, http.StatusServiceUnavailable))
			r := bgRecipe(bgSource)
			r.Steps[0].Params["dependencies"] = []any{"dep"}
			loader.CacheRecipe(bgTool, r)
			if got := toolsource.CompareRecipe(bgTool, b.toolState(), r).Verdict; got != tt.verdict {
				t.Fatalf("verdict = %v, want %v", got, tt.verdict)
			}

			err := b.installByHand(installArgs{ReqVersion: tt.version, VersionConstraint: tt.version, MaySwitchSource: true})
			if tt.stops != (err != nil) || err != nil && !strings.Contains(err.Error(), `"dep"`) {
				t.Errorf("error = %v, want one that names dep: %v", err, tt.stops)
			}
			if got := b.active(bgTool); got != "1.0.0" {
				t.Errorf("active version = %s, want 1.0.0", got)
			}
		})
	}
}

// The recipe's command was edited since the install, so its source can't be
// compared. The person is told so, and nothing is installed or stored.
func TestInstalledTool_UnknownSourceAndDependencyRecipeLoadFailure(t *testing.T) {
	const line = "couldn't check whether the recipe for direct still installs from the same source"
	for _, command := range []string{"install", "update"} {
		t.Run(command, func(t *testing.T) {
			run := installedWithDep(t, "direct")
			before := run.storedPlan(t, "direct")
			bin := filepath.Join(run.cfg.ToolDir("direct", "dev"), "bin", "direct")
			fileBefore, err := os.Stat(bin)
			if err != nil {
				t.Fatal(err)
			}

			edited := localRecipes().(*mockProvider)
			edited.recipes["direct"] = bytes.ReplaceAll(edited.recipes["direct"], []byte("echo ok"), []byte("echo edited"))
			loader = recipe.NewLoader(edited, registryAnswering(t, http.StatusServiceUnavailable))
			out := runOn(t, command, "direct")
			if out.exit != 0 {
				t.Errorf("exit code %d, stderr = %q", out.exit, out.stderr)
			}
			if got := strings.Count(out.stderr, line+"\n"); got != 1 {
				t.Errorf("stderr = %q, want %q once", out.stderr, line)
			}

			if after := run.storedPlan(t, "direct"); !after.GeneratedAt.Equal(before.GeneratedAt) {
				t.Error("the stored plan was replaced")
			}
			fileAfter, err := os.Stat(bin)
			if err != nil {
				t.Fatal(err)
			}
			if !os.SameFile(fileBefore, fileAfter) || !fileAfter.ModTime().Equal(fileBefore.ModTime()) {
				t.Error("the tool was installed again")
			}
		})
	}
}

// Without a version there is nothing to compare with what is installed.
func TestInstall_VersionLookupFailureStays(t *testing.T) {
	b := newBgUpdate(t)
	noNetwork(t)
	loader = recipe.NewLoader(registryAnswering(t, http.StatusServiceUnavailable))
	r := bgRecipe(bgSource)
	r.Steps[0].Params["dependencies"] = []any{"dep"}
	loader.CacheRecipe(bgTool, r)
	err := b.installByHand(installArgs{})
	if err == nil || !strings.Contains(err.Error(), "version resolution failed") {
		t.Errorf("error = %v, want the failed version lookup", err)
	}
	if state := b.toolState(); state.ActiveVersion != "1.0.0" || len(state.Versions) != 1 {
		t.Errorf("state = %+v, want only 1.0.0, and active", state)
	}
}
