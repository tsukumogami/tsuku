package executor

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/tsukumogami/tsuku/internal/actions"
	"github.com/tsukumogami/tsuku/internal/recipe"
)

func libraryRecipe(name string, runtimeDeps []string, installDeps ...string) *recipe.Recipe {
	r := recipeWithStepDep(name, installDeps...)
	r.Metadata.Type = recipe.RecipeTypeLibrary
	r.Metadata.RuntimeDependencies = runtimeDeps
	return r
}

// cairoRecipes has the shape of cairo: glib needs gettext, which the plan holds
// below fontconfig.
func cairoRecipes() (*recipe.Recipe, *mockRecipeLoader) {
	return recipeWithStepDep("cairo", "fontconfig", "glib", "pixman"), &mockRecipeLoader{recipes: map[string]*recipe.Recipe{
		"fontconfig": libraryRecipe("fontconfig", nil, "freetype", "gettext"),
		"freetype":   libraryRecipe("freetype", nil), "gettext": libraryRecipe("gettext", nil),
		"glib": libraryRecipe("glib", nil, "gettext", "pcre2"), "pcre2": libraryRecipe("pcre2", nil),
		"pixman": libraryRecipe("pixman", nil),
	}}
}

// sharedIn renders the entries of a plan that name shared dependencies.
func sharedIn(deps []DependencyPlan) string {
	var parts []string
	walkDependencies(deps, func(d *DependencyPlan) {
		if len(d.SharedDependencies) > 0 {
			parts = append(parts, d.Tool+":"+strings.Join(slices.Sorted(maps.Keys(d.SharedDependencies)), ","))
		}
	})
	return strings.Join(parts, " ")
}

func generatePlan(t *testing.T, root *recipe.Recipe, cfg PlanConfig) *InstallationPlan {
	t.Helper()
	e, err := New(root)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(e.Cleanup)
	cfg.OS, cfg.Arch, cfg.PinnedVersion = "darwin", "arm64", "1.0.0"
	plan, err := e.GeneratePlan(context.Background(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	return plan
}

func TestGeneratePlan_NamesSharedDependencies(t *testing.T) {
	root, loader := cairoRecipes()
	plan := generatePlan(t, root, PlanConfig{RecipeLoader: loader})
	if got, want := depTree(plan.Dependencies), "fontconfig(freetype gettext) glib(pcre2) pixman"; got != want {
		t.Fatalf("dependencies = %q, want %q", got, want)
	}
	if got, want := sharedIn(plan.Dependencies), "glib:gettext"; got != want {
		t.Errorf("shared dependencies = %q, want %q", got, want)
	}
	if got, want := plan.Dependencies[1].SharedDependencies["gettext"], plan.Dependencies[0].Dependencies[1].Version; got != want {
		t.Errorf("glib's gettext = %q, want %q as in the plan", got, want)
	}

	// Golden files have no such field.
	plan = generatePlan(t, root, PlanConfig{RecipeLoader: loader, OmitSharedDeps: true})
	if data, err := json.Marshal(plan); err != nil || strings.Contains(string(data), "shared_dependencies") {
		t.Errorf("error = %v, plan with OmitSharedDeps names shared dependencies: %s", err, data)
	}
}

// Inherited dependencies count too, and a circle ends the walk without an
// entry that names itself or one it is installed before.
func TestGeneratePlan_SharedDependenciesInheritedAndCircular(t *testing.T) {
	loader := &mockRecipeLoader{recipes: map[string]*recipe.Recipe{
		"a": libraryRecipe("a", nil, "b"), "b": libraryRecipe("b", nil, "c"),
		"c": libraryRecipe("c", nil, "a", "root"),
		"z": libraryRecipe("z", nil, "b"),
	}}
	plan := generatePlan(t, recipeWithStepDep("root", "a", "z"), PlanConfig{RecipeLoader: loader})
	if got, want := depTree(plan.Dependencies), "a(b(c)) z"; got != want {
		t.Fatalf("dependencies = %q, want %q", got, want)
	}
	if got, want := sharedIn(plan.Dependencies), "z:a,b,c"; got != want {
		t.Errorf("shared dependencies = %q, want %q", got, want)
	}
}

// A stored plan from before the field gets it when it is read.
func TestNameSharedDependencies_StoredPlan(t *testing.T) {
	root, loader := cairoRecipes()
	plan := generatePlan(t, root, PlanConfig{RecipeLoader: loader, OmitSharedDeps: true})
	if err := NameSharedDependencies(context.Background(), plan, loader, false); err != nil {
		t.Fatal(err)
	}
	if got, want := sharedIn(plan.Dependencies), "glib:gettext"; got != want {
		t.Errorf("shared dependencies = %q, want %q", got, want)
	}

	failing := &failingRecipeLoader{mockRecipeLoader: *loader, errs: map[string]error{"glib": errors.New("unreachable")}}
	if err := NameSharedDependencies(context.Background(), plan, failing, false); err == nil {
		t.Error("no error for a recipe that doesn't load")
	}
}

func TestPlanHash_SharedDependencies(t *testing.T) {
	hash := func(top, nested map[string]string) string {
		return ComputePlanContentHash(&InstallationPlan{
			Tool: "root", SharedDependencies: top,
			Dependencies: []DependencyPlan{{Tool: "outer", SharedDependencies: nested}},
		})
	}
	shared := map[string]string{"inner": "1.0.0"}
	if none := hash(nil, nil); hash(shared, nil) == none || hash(nil, shared) == none {
		t.Error("the plan's hash doesn't depend on its shared dependencies")
	}
}

func planLibrary(name, version string, runtimeDeps ...string) DependencyPlan {
	return DependencyPlan{Tool: name, Version: version, RecipeType: "library", RuntimeDependencies: runtimeDeps}
}

func TestInstallOrder(t *testing.T) {
	with := func(dep DependencyPlan, shared map[string]string, below ...DependencyPlan) DependencyPlan {
		dep.SharedDependencies, dep.Dependencies = shared, below
		return dep
	}
	lib := planLibrary
	tool := lib("tool", "1")
	tool.RecipeType = "tool"
	for _, tt := range []struct {
		name string
		deps []DependencyPlan
		want string
	}{
		{"nothing to move", []DependencyPlan{with(lib("a", "1"), nil, lib("b", "1")), lib("c", "1")}, "b@1 a@1 c@1"},
		{"runtime library first", []DependencyPlan{lib("freetype", "1", "libpng"), lib("gettext", "1"), lib("libpng", "1")},
			"libpng@1 freetype@1 gettext@1"},
		{"runtime tool stays", []DependencyPlan{lib("a", "1", "tool"), tool}, "a@1 tool@1"},
		{"runtime library that isn't in the plan", []DependencyPlan{lib("a", "1", "missing")}, "a@1"},
		{"runtime circle", []DependencyPlan{lib("a", "1", "b"), lib("b", "1", "a")}, "b@1 a@1"},
		// b needs a at install time, so a can't wait for it.
		{"install time beats run time", []DependencyPlan{lib("a", "1", "b"), with(lib("b", "1"), map[string]string{"a": "1"})}, "a@1 b@1"},
		{"shared first", []DependencyPlan{with(lib("a", "1"), map[string]string{"b": "1"}), lib("b", "1")}, "b@1 a@1"},
		// A generated plan holds one version of each; one made by hand may not.
		{"shared by its version", []DependencyPlan{lib("b", "1"), with(lib("a", "1"), map[string]string{"b": "2"}), lib("b", "2")},
			"b@1 b@2 a@1"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			var got []string
			for _, dep := range InstallOrder(tt.deps) {
				got = append(got, dep.Tool+"@"+dep.Version)
			}
			if got := strings.Join(got, " "); got != tt.want {
				t.Errorf("order = %q, want %q", got, tt.want)
			}
		})
	}
}

// Two entries of one name in a plan are refused nowhere, so the version that
// the field names decides, not what else is installed.
func TestExecutePlan_SharedDependencyByItsVersion(t *testing.T) {
	seen := map[string]string{}
	action := &sharedLibsAction{seen: seen}
	actions.Register(action)
	run := func(t *testing.T, shared map[string]string, deps ...DependencyPlan) error {
		t.Helper()
		user := planLibrary("user", "1.0.0")
		user.SharedDependencies = shared
		deps = append(deps, user)
		for i := range deps {
			deps[i].Steps = []ResolvedStep{{Action: action.Name()}}
		}
		e, err := NewWithVersion(&recipe.Recipe{Metadata: recipe.MetadataSection{Name: "root"}}, "1.0.0")
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(e.Cleanup)
		home := t.TempDir()
		e.SetToolsDir(filepath.Join(home, "tools"))
		e.SetLibsDir(filepath.Join(home, "libs"))
		return e.ExecutePlan(context.Background(), &InstallationPlan{
			FormatVersion: PlanFormatVersion, Tool: "root", Version: "1.0.0", RecipeType: "tool",
			Platform: Platform{OS: runtime.GOOS, Arch: runtime.GOARCH}, Dependencies: deps,
		})
	}

	tool := planLibrary("tool", "1.0.0")
	tool.RecipeType = "tool"
	err := run(t, map[string]string{"lib": "2.0.0", "tool": "1.0.0"},
		planLibrary("lib", "1.0.0"), planLibrary("lib", "2.0.0"), planLibrary("lib", "3.0.0"), tool)
	if err != nil {
		t.Fatal(err)
	}
	if got, want := seen["user"], "lib 2.0.0"; got != want {
		t.Errorf("user is linked to %q, want %q", got, want)
	}

	for name, shared := range map[string]map[string]string{
		"not in the plan": {"missing": "1.0.0"},
		"another version": {"lib": "9.0.0"},
	} {
		t.Run(name, func(t *testing.T) {
			err := run(t, shared, planLibrary("lib", "1.0.0"))
			if err == nil || !strings.Contains(err.Error(), "neither in the plan nor installed") {
				t.Errorf("error = %v, want one that says what is missing", err)
			}
		})
	}
}

// sharedLibsAction records the shared libraries its step gets.
type sharedLibsAction struct {
	actions.BaseAction
	seen map[string]string
}

func (a *sharedLibsAction) Name() string { return "test_shared_libs" }

func (a *sharedLibsAction) Execute(ctx *actions.ExecutionContext, _ map[string]any) error {
	var libs []string
	for _, name := range slices.Sorted(maps.Keys(ctx.Dependencies.SharedLibraries)) {
		libs = append(libs, name+" "+ctx.Dependencies.SharedLibraries[name])
	}
	a.seen[ctx.Recipe.Metadata.Name] = strings.Join(libs, ", ")
	return nil
}

func needLinker(t *testing.T) {
	t.Helper()
	needed := []string{"cc", "patchelf"}
	if runtime.GOOS == "darwin" {
		needed = []string{"cc", "install_name_tool"}
	}
	for _, tool := range needed {
		if _, err := exec.LookPath(tool); err != nil {
			if os.Getenv("GITHUB_ACTIONS") == "true" {
				t.Fatalf("%s not on PATH: this test has to run in the hosted checks", tool)
			}
			t.Skipf("%s not on PATH", tool)
		}
	}
}

// TestExecutePlan_LinksDependencyToOneInstalledLater installs a program and
// starts it. libouter needs libinner at run time, and the plan holds it after
// libouter, as it does freetype and libpng.
func TestExecutePlan_LinksDependencyToOneInstalledLater(t *testing.T) {
	needLinker(t)
	plan := linkedPlan(buildLinkedBottles(t), true)
	outer := &plan.Dependencies[0]
	inner := outer.Dependencies[0]
	outer.Dependencies = nil
	plan.Dependencies = append(plan.Dependencies, inner)
	if out, err := installAndStart(t, plan); err != nil {
		t.Errorf("the program doesn't start: %v\n%s", err, out)
	}
}

// TestExecutePlan_LinksDependencyToOneElsewhereInThePlan installs a program and
// starts it. libouter needs libinner at install time, and the plan holds it
// below another library, as it does glib and gettext. Only macOS links a
// library to its install-time dependencies.
func TestExecutePlan_LinksDependencyToOneElsewhereInThePlan(t *testing.T) {
	if runtime.GOOS != "darwin" {
		t.Skip("macOS only")
	}
	needLinker(t)
	bottles := buildLinkedBottles(t)
	plan := func(shared map[string]string) *InstallationPlan {
		plan := linkedPlan(bottles, true)
		outer := plan.Dependencies[0]
		first := DependencyPlan{Tool: "first", Version: "1.0.0", RecipeType: "library", Dependencies: outer.Dependencies}
		outer.Dependencies, outer.RuntimeDependencies = nil, nil
		outer.SharedDependencies = shared
		plan.Dependencies = []DependencyPlan{first, outer}
		return plan
	}
	if out, err := installAndStart(t, plan(map[string]string{"inner": "1.0.0"})); err != nil {
		t.Errorf("the program doesn't start: %v\n%s", err, out)
	}
	if out, err := installAndStart(t, plan(nil)); err == nil {
		t.Errorf("the program starts without the field, so this test proves nothing: %s", out)
	}
}

// A library that was installed without a run path stays that way, so an install
// that comes across it says how to repair it.
func TestExecutePlan_LinksDependencyOrWarnsAboutAnInstalledOne(t *testing.T) {
	needLinker(t)
	bottles := buildLinkedBottles(t)
	home, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("TSUKU_HOME", home)
	install := func(plan *InstallationPlan) *testReporter {
		t.Helper()
		e, err := NewWithVersion(&recipe.Recipe{Metadata: recipe.MetadataSection{Name: plan.Tool}}, plan.Version)
		if err != nil {
			t.Fatal(err)
		}
		defer e.Cleanup()
		reporter := &testReporter{}
		e.SetReporter(reporter)
		e.SetToolsDir(filepath.Join(home, "tools"))
		e.SetLibsDir(filepath.Join(home, "libs"))
		if err := e.ExecutePlan(context.Background(), plan); err != nil {
			t.Fatal(err)
		}
		return reporter
	}
	const advice = "tsuku install outer@1.0.0 --reinstall"

	broken := linkedPlan(bottles, false)
	broken.Dependencies[0].Dependencies, broken.Dependencies = nil, append(broken.Dependencies, broken.Dependencies[0].Dependencies...)
	if r := install(broken); r.hasLog(advice) {
		t.Errorf("a first install warns: %v", r.Logs)
	}
	if r := install(linkedPlan(bottles, true)); !r.hasLog(advice) || !r.hasLog("without a run path to inner") {
		t.Errorf("no word about the missing run path: %v", r.Logs)
	}

	if err := os.RemoveAll(filepath.Join(home, "libs", "outer-1.0.0")); err != nil {
		t.Fatal(err)
	}
	warnedRunPaths.Clear()
	install(linkedPlan(bottles, true))
	if r := install(linkedPlan(bottles, true)); r.hasLog(advice) {
		t.Errorf("a library with its run path is reported: %v", r.Logs)
	}
}
