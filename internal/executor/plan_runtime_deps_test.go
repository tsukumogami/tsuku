package executor

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/tsukumogami/tsuku/internal/actions"
	"github.com/tsukumogami/tsuku/internal/recipe"
)

// runtimeDepRecipes is a tool that needs a library at install time, which
// needs one library at install time and run time and another at run time only.
func runtimeDepRecipes() (*recipe.Recipe, map[string]*recipe.Recipe) {
	root := recipeWithStepDep("root", "outer")
	root.Metadata.RuntimeDependencies = []string{"extra", "elsewhere"}
	outer := recipeWithStepDep("outer", "inner")
	outer.Metadata.Type = recipe.RecipeTypeLibrary
	outer.Metadata.RuntimeDependencies = []string{"inner", "unlisted"}
	elsewhere := recipeWithStepDep("elsewhere")
	elsewhere.Metadata.SupportedOS = []string{"darwin"}
	return root, map[string]*recipe.Recipe{
		"outer": outer, "inner": recipeWithStepDep("inner"),
		"extra": recipeWithStepDep("extra"), "elsewhere": elsewhere,
		"unlisted": recipeWithStepDep("unlisted"),
	}
}

func generateWithRuntimeDeps(t *testing.T, root *recipe.Recipe, loader actions.RecipeLoader, include bool) (*InstallationPlan, error) {
	t.Helper()
	e, err := New(root)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(e.Cleanup)
	return e.GeneratePlan(context.Background(), PlanConfig{
		OS: "linux", Arch: "amd64", LinuxFamily: "debian",
		RecipeSource: "test", PinnedVersion: "1.0.0",
		RecipeLoader: loader, IncludeRuntimeDeps: include,
	})
}

// depTree renders a dependency tree with each entry's runtime dependencies.
func depTree(deps []DependencyPlan) string {
	var parts []string
	for _, d := range deps {
		s := d.Tool
		if len(d.RuntimeDependencies) > 0 {
			s += "[" + strings.Join(d.RuntimeDependencies, ",") + "]"
		}
		if len(d.Dependencies) > 0 {
			s += "(" + depTree(d.Dependencies) + ")"
		}
		parts = append(parts, s)
	}
	return strings.Join(parts, " ")
}

func TestGeneratePlan_IncludeRuntimeDeps(t *testing.T) {
	root, recipes := runtimeDepRecipes()
	loader := &mockRecipeLoader{recipes: recipes}

	plan, err := generateWithRuntimeDeps(t, root, loader, true)
	if err != nil {
		t.Fatal(err)
	}
	// "elsewhere" doesn't support the target, so it is left out as in an
	// ordinary install.
	if want := []string{"extra"}; !reflect.DeepEqual(plan.RuntimeDependencies, want) {
		t.Errorf("runtime dependencies = %v, want %v", plan.RuntimeDependencies, want)
	}
	// "unlisted" is only named: an ordinary install doesn't bring what a
	// library needs at run time only.
	if got, want := depTree(plan.Dependencies), "extra outer[inner,unlisted](inner)"; got != want {
		t.Errorf("dependencies = %q, want %q", got, want)
	}

	// Without the setting, as for `tsuku eval`, nothing in the plan changes.
	plan, err = generateWithRuntimeDeps(t, root, loader, false)
	if err != nil {
		t.Fatal(err)
	}
	if got, want := depTree(plan.Dependencies), "outer(inner)"; got != want {
		t.Errorf("dependencies without the setting = %q, want %q", got, want)
	}
	data, err := json.Marshal(plan)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(data), "runtime_") {
		t.Errorf("plan without the setting names runtime dependencies: %s", data)
	}
}

// A source build is configured with what InstallTime holds. As in an ordinary
// install, that is only what the recipe needs at install time, however the
// plan nests its dependencies.
func TestGeneratePlan_RuntimeDepsStayOutOfTheBuild(t *testing.T) {
	needs := func(name string, runtimeDeps []string, installDeps ...string) *recipe.Recipe {
		r := recipeWithStepDep(name, installDeps...)
		r.Metadata.RuntimeDependencies = runtimeDeps
		return r
	}
	// "shared" is needed to build root and to run "tool", below which the plan
	// holds it.
	root := needs("root", []string{"zeta", "alpha"}, "tool", "zlib")
	loader := &mockRecipeLoader{recipes: map[string]*recipe.Recipe{
		"tool": needs("tool", []string{"shared", "helper"}),
		"zlib": needs("zlib", nil, "shared"),
		"zeta": needs("zeta", nil, "below"), "alpha": needs("alpha", nil),
		"shared": needs("shared", nil), "helper": needs("helper", nil), "below": needs("below", nil),
	}}
	plan, err := generateWithRuntimeDeps(t, root, loader, true)
	if err != nil {
		t.Fatal(err)
	}
	if got, want := depTree(plan.Dependencies), "alpha tool[shared,helper](helper shared) zeta(below) zlib"; got != want {
		t.Fatalf("dependencies = %q, want %q", got, want)
	}
	names := func(m map[string]string) string {
		return strings.Join(slices.Sorted(maps.Keys(m)), " ")
	}
	resolved := buildResolvedDepsFromPlan(plan.Dependencies, plan.RuntimeOnlyDependencies...)
	if got, want := names(resolved.InstallTime), "shared tool zlib"; got != want {
		t.Errorf("root is built against %q, want %q", got, want)
	}
	if got := names(resolved.Runtime); got != "" {
		t.Errorf("run paths are added unseen for %q, want none", got)
	}
	tool := plan.Dependencies[0]
	resolved = buildResolvedDepsFromPlan(tool.Dependencies, tool.RuntimeOnlyDependencies...)
	if got := names(resolved.InstallTime); got != "" {
		t.Errorf("tool is built against %q, want nothing", got)
	}
}

func TestGeneratePlan_RuntimeDepRecipeLoadFailure(t *testing.T) {
	root, recipes := runtimeDepRecipes()
	cause := &recipe.HTTPError{StatusCode: 503}
	loader := &failingRecipeLoader{
		mockRecipeLoader: mockRecipeLoader{recipes: recipes},
		errs:             map[string]error{"extra": cause},
	}
	_, err := generateWithRuntimeDeps(t, root, loader, true)
	var depErr *actions.DependencyRecipeError
	if !errors.As(err, &depErr) || depErr.Name != "extra" {
		t.Fatalf("error = %v, want a DependencyRecipeError for extra", err)
	}
}

// Runtime dependencies in a circle end the walk instead of making the plan
// endless, and a chain that is too long is refused before anything installs.
func TestGeneratePlan_RuntimeDepsCircleAndDepth(t *testing.T) {
	needs := func(name string, deps ...string) *recipe.Recipe {
		r := recipeWithStepDep(name)
		r.Metadata.RuntimeDependencies = deps
		return r
	}
	circle := &mockRecipeLoader{recipes: map[string]*recipe.Recipe{
		"a": needs("a", "b"), "b": needs("b", "a", "root"),
	}}
	plan, err := generateWithRuntimeDeps(t, needs("root", "a"), circle, true)
	if err != nil {
		t.Fatal(err)
	}
	if got, want := depTree(plan.Dependencies), "a[b](b[a,root])"; got != want {
		t.Errorf("dependencies = %q, want %q", got, want)
	}

	chain := &mockRecipeLoader{recipes: map[string]*recipe.Recipe{}}
	for i := 0; i < 6; i++ { // one level more than validateResourceLimits allows
		name := string(rune('a' + i))
		chain.recipes[name] = needs(name, string(rune('a'+i+1)))
	}
	root := needs("root", "a")
	plan, err = generateWithRuntimeDeps(t, root, chain, true)
	if err != nil {
		t.Fatal(err)
	}
	if err := validateResourceLimits(&InstallationPlan{Dependencies: plan.Dependencies[0].Dependencies}); err != nil {
		t.Errorf("a plan one level less deep is refused: %v", err)
	}
	e, err := New(root)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(e.Cleanup)
	if err := e.ExecutePlan(context.Background(), plan); err == nil || !strings.Contains(err.Error(), "exceeds maximum") {
		t.Errorf("error = %v, want a refusal of a plan this deep", err)
	}
}

func TestPlanHash_RuntimeDependencies(t *testing.T) {
	plan := func(top, nested []string) *InstallationPlan {
		return &InstallationPlan{
			Tool: "root", RuntimeDependencies: top,
			Dependencies: []DependencyPlan{{Tool: "outer", RuntimeDependencies: nested}},
		}
	}
	none := ComputePlanContentHash(plan(nil, nil))
	if ComputePlanContentHash(plan([]string{"extra"}, nil)) == none ||
		ComputePlanContentHash(plan(nil, []string{"inner"})) == none {
		t.Error("the plan's hash doesn't depend on its runtime dependencies")
	}
	top, nested := plan(nil, nil), plan(nil, nil)
	top.RuntimeOnlyDependencies = []string{"extra"}
	nested.Dependencies[0].RuntimeOnlyDependencies = []string{"extra"}
	if ComputePlanContentHash(top) == none || ComputePlanContentHash(nested) == none {
		t.Error("the plan's hash doesn't depend on what is there for run time only")
	}
}

// seenDepsAction records the install-time dependencies its step gets.
type seenDepsAction struct {
	actions.BaseAction
	seen map[string]string
}

func (a *seenDepsAction) Name() string { return "test_seen_deps" }

func (a *seenDepsAction) Execute(ctx *actions.ExecutionContext, _ map[string]any) error {
	a.seen[ctx.Recipe.Metadata.Name] = strings.Join(slices.Sorted(maps.Keys(ctx.Dependencies.InstallTime)), " ")
	return nil
}

// The steps of the tool and of its dependency see only what each is built
// against, not what the plan installs for run time.
func TestExecutePlan_RuntimeOnlyDepsStayOutOfTheBuild(t *testing.T) {
	action := &seenDepsAction{seen: map[string]string{}}
	actions.Register(action)
	steps := []ResolvedStep{{Action: action.Name()}}
	leaf := func(name string) DependencyPlan {
		return DependencyPlan{Tool: name, Version: "1.0.0", RecipeType: "library", Steps: steps}
	}
	dep := leaf("dep")
	dep.Dependencies = []DependencyPlan{leaf("build"), leaf("run")}
	dep.RuntimeOnlyDependencies = []string{"run"}
	plan := &InstallationPlan{
		FormatVersion: PlanFormatVersion, Tool: "root", Version: "1.0.0", RecipeType: "tool",
		Platform: Platform{OS: runtime.GOOS, Arch: runtime.GOARCH}, Steps: steps,
		Dependencies:            []DependencyPlan{dep, leaf("extra")},
		RuntimeOnlyDependencies: []string{"extra", "run"},
	}
	home := t.TempDir()
	e, err := NewWithVersion(&recipe.Recipe{Metadata: recipe.MetadataSection{Name: "root"}}, "1.0.0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(e.Cleanup)
	e.SetToolsDir(filepath.Join(home, "tools"))
	e.SetLibsDir(filepath.Join(home, "libs"))
	if err := e.ExecutePlan(context.Background(), plan); err != nil {
		t.Fatal(err)
	}
	want := map[string]string{"root": "build dep", "dep": "build", "build": "", "run": "", "extra": ""}
	if !maps.Equal(action.seen, want) {
		t.Errorf("install-time dependencies seen = %v, want %v", action.seen, want)
	}
}

// TestExecutePlan_LinksDependencyToItsRuntimeDependency installs a program
// from a plan and starts it. The program needs libouter, which needs libinner.
// Nothing but the run paths the install adds leads to either, so the program
// starts only if both the tool and its dependency were linked.
func TestExecutePlan_LinksDependencyToItsRuntimeDependency(t *testing.T) {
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
	bottles := buildLinkedBottles(t)

	// The order of a plan with the runtime dependencies named, read back from
	// a file as `tsuku install --plan` does.
	named := linkedPlan(bottles, true)
	data, err := json.Marshal(named)
	if err != nil {
		t.Fatal(err)
	}
	var fromFile InstallationPlan
	if err := json.Unmarshal(data, &fromFile); err != nil {
		t.Fatal(err)
	}
	if out, err := installAndStart(t, &fromFile); err != nil {
		t.Errorf("the program doesn't start: %v\n%s", err, out)
	}

	// A plan from before the field installs as it did, and its program doesn't
	// find the libraries. This also shows that the check above can fail.
	if out, err := installAndStart(t, linkedPlan(bottles, false)); err == nil {
		t.Errorf("the program starts without the run paths, so this test proves nothing: %s", out)
	}
}

// buildLinkedBottles compiles the program and its two libraries, each into a
// folder of its own laid out like an unpacked Homebrew bottle.
func buildLinkedBottles(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	ext, shared, name := ".so", "-shared", func(lib string) string { return "-Wl,-soname," + lib }
	var extra []string
	if runtime.GOOS == "darwin" {
		ext, shared, name = ".dylib", "-dynamiclib", func(lib string) string { return "-Wl,-install_name,@rpath/" + lib }
		extra = []string{"-Wl,-headerpad_max_install_names"}
	} else {
		extra = []string{"-Wl,--allow-shlib-undefined"}
	}
	compile := func(out, src string, args ...string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(out), 0o755); err != nil {
			t.Fatal(err)
		}
		c := filepath.Join(dir, filepath.Base(out)+".c")
		if err := os.WriteFile(c, []byte(src), 0o600); err != nil {
			t.Fatal(err)
		}
		args = append([]string{"-o", out, c}, append(args, extra...)...)
		if msg, err := exec.Command("cc", args...).CombinedOutput(); err != nil {
			t.Fatalf("cc %v: %v\n%s", args, err, msg)
		}
	}
	inner := filepath.Join(dir, "inner", "lib", "libinner"+ext)
	outer := filepath.Join(dir, "outer", "lib", "libouter"+ext)
	compile(inner, "int inner(void) { return 0; }\n", shared, "-fPIC", name("libinner"+ext))
	compile(outer, "int inner(void);\nint outer(void) { return inner(); }\n", shared, "-fPIC", name("libouter"+ext), inner)
	compile(filepath.Join(dir, "prog", "bin", "prog"), "int outer(void);\nint main(void) { return outer(); }\n", outer)
	return dir
}

func linkedPlan(bottles string, named bool) *InstallationPlan {
	steps := func(tool string) []ResolvedStep {
		return []ResolvedStep{
			{Action: "run_command", Params: map[string]any{"command": "cp -R '" + filepath.Join(bottles, tool) + "/.' ."}},
			{Action: "homebrew_relocate", Params: map[string]any{"formula": tool}},
			{Action: "run_command", Params: map[string]any{"command": "mkdir -p '{install_dir}' && for d in bin lib; do test ! -d $d || cp -R $d '{install_dir}/'; done"}},
		}
	}
	names := func(name string) []string {
		if !named {
			return nil
		}
		return []string{name}
	}
	return &InstallationPlan{
		FormatVersion: PlanFormatVersion, Tool: "prog", Version: "1.0.0", RecipeType: "tool",
		Platform: Platform{OS: runtime.GOOS, Arch: runtime.GOARCH},
		Steps:    steps("prog"), RuntimeDependencies: names("outer"),
		Dependencies: []DependencyPlan{{
			Tool: "outer", Version: "1.0.0", RecipeType: "library",
			Steps: steps("outer"), RuntimeDependencies: names("inner"),
			Dependencies: []DependencyPlan{{
				Tool: "inner", Version: "1.0.0", RecipeType: "library", Steps: steps("inner"),
			}},
		}},
	}
}

// installAndStart executes plan in a home of its own with only the stand-in
// recipe `tsuku install --plan` has, moves the tool to its place and starts it.
func installAndStart(t *testing.T, plan *InstallationPlan) (string, error) {
	t.Helper()
	home, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("TSUKU_HOME", home)
	for _, d := range []string{"tools", "libs"} {
		if err := os.MkdirAll(filepath.Join(home, d), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	e, err := NewWithVersion(&recipe.Recipe{Metadata: recipe.MetadataSection{Name: plan.Tool, Type: plan.RecipeType}}, plan.Version)
	if err != nil {
		t.Fatal(err)
	}
	defer e.Cleanup()
	e.SetToolsDir(filepath.Join(home, "tools"))
	e.SetLibsDir(filepath.Join(home, "libs"))
	if err := e.ExecutePlan(context.Background(), plan); err != nil {
		t.Fatalf("ExecutePlan: %v", err)
	}
	toolDir := filepath.Join(home, "tools", plan.Tool+"-"+plan.Version)
	if err := copyDir(e.installDir, toolDir); err != nil {
		t.Fatal(err)
	}
	out, err := exec.Command(filepath.Join(toolDir, "bin", "prog")).CombinedOutput()
	return string(out), err
}
