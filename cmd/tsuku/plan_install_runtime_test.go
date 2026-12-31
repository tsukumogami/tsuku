package main

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/tsukumogami/tsuku/internal/executor"
	"github.com/tsukumogami/tsuku/internal/install"
	"github.com/tsukumogami/tsuku/internal/recipe"
)

const (
	needyTool   = "needytool"
	interpreter = "interpretertool"
)

// scriptRecipe is a recipe whose one program is the given shell script.
func scriptRecipe(name, script string, runtimeDeps ...string) *recipe.Recipe {
	bin := "{install_dir}/bin/" + name
	return &recipe.Recipe{
		Metadata: recipe.MetadataSection{
			Name: name, Binaries: []string{"bin/" + name}, RuntimeDependencies: runtimeDeps,
		},
		Steps: []recipe.Step{{Action: "run_command", Params: map[string]any{
			"command": "mkdir -p {install_dir}/bin && printf '#!/bin/sh\\n" + script + "\\n' > " + bin + " && chmod 0755 " + bin,
		}}},
		Verify: &recipe.VerifySection{Command: name},
	}
}

// evalNeedyTool returns what `tsuku eval` prints for a tool whose program runs
// another tool, its runtime dependency.
func evalNeedyTool(t *testing.T, flags map[string]string) (planPath string, plan executor.InstallationPlan) {
	t.Helper()
	noNetwork(t)
	loader.CacheRecipe(interpreter, scriptRecipe(interpreter, "echo interpreted"))
	loader.CacheRecipe(needyTool, scriptRecipe(needyTool, "exec "+interpreter, interpreter))
	for name, value := range flags {
		f := evalCmd.Flags().Lookup(name)
		if f == nil {
			t.Fatalf("no flag --%s", name)
		}
		orig, changed := f.Value.String(), f.Changed
		t.Cleanup(func() { _ = f.Value.Set(orig); f.Changed = changed })
		if err := evalCmd.Flags().Set(name, value); err != nil {
			t.Fatal(err)
		}
	}
	got := runCommandOutcome(t, func() error { evalCmd.Run(evalCmd, []string{needyTool}); return nil })
	if got.exited {
		t.Fatalf("tsuku eval: exit code %d\n%s", got.exit, got.stderr)
	}
	if err := json.Unmarshal([]byte(got.stdout), &plan); err != nil {
		t.Fatalf("tsuku eval printed no plan: %v\n%s", err, got.stdout)
	}
	planPath = filepath.Join(t.TempDir(), "plan.json")
	if err := os.WriteFile(planPath, []byte(got.stdout), 0o644); err != nil {
		t.Fatal(err)
	}
	return planPath, plan
}

func installPlanFile(t *testing.T, planPath string) {
	t.Helper()
	got := runCommandOutcome(t, func() error { return runPlanBasedInstall(planPath, "") })
	if got.exited || got.err != nil {
		t.Fatalf("tsuku install --plan: %v\n%s", got.err, got.stderr)
	}
}

// The program has to start with nothing on PATH that tsuku didn't put there.
func TestEvalThenInstallPlan_ProgramFindsItsRuntimeDependency(t *testing.T) {
	b := newBgUpdate(t)
	planPath, _ := evalNeedyTool(t, nil)
	installPlanFile(t, planPath)

	cmd := exec.Command(filepath.Join(b.cfg.CurrentDir, needyTool))
	cmd.Env = []string{"PATH=" + t.TempDir()}
	out, err := cmd.CombinedOutput()
	if err != nil || strings.TrimSpace(string(out)) != "interpreted" {
		t.Errorf("the installed program: %v, printed %q", err, out)
	}

	ts, err := install.New(b.cfg).GetToolState(needyTool)
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{interpreter}; !reflect.DeepEqual(ts.RuntimeDependencies, want) {
		t.Errorf("recorded runtime dependencies = %v, want %v", ts.RuntimeDependencies, want)
	}
}

// The runtime dependency is there already, as another tool's dependency. It has
// to stay when that tool goes.
func TestInstallPlan_KeepsARuntimeDependencyThatWasThere(t *testing.T) {
	for _, explicit := range []bool{false, true} {
		t.Run(map[bool]string{false: "for another tool", true: "by name"}[explicit], func(t *testing.T) {
			b := newBgUpdate(t)
			planPath, plan := evalNeedyTool(t, nil)
			installPlanFile(t, planPath)
			mgr := install.New(b.cfg)
			if err := mgr.GetState().UpdateTool(interpreter, func(ts *install.ToolState) {
				ts.IsExplicit = explicit
				ts.RequiredBy = []string{"othertool"}
			}); err != nil {
				t.Fatal(err)
			}
			plan.Tool = "needytool2"
			data, err := json.Marshal(plan)
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(planPath, data, 0o644); err != nil {
				t.Fatal(err)
			}
			installPlanFile(t, planPath)

			if err := mgr.GetState().RemoveRequiredBy(interpreter, "othertool"); err != nil {
				t.Fatal(err)
			}
			cleanupOrphans(mgr, interpreter)
			ts, err := mgr.GetToolState(interpreter)
			if err != nil {
				t.Fatal(err)
			}
			if ts == nil {
				t.Fatal("the runtime dependency was removed")
			}
			want := []string{plan.Tool}
			if explicit {
				want = []string{}
			}
			if !reflect.DeepEqual(ts.RequiredBy, want) {
				t.Errorf("required by %v, want %v", ts.RequiredBy, want)
			}
		})
	}
}

// A program that the system's package manager installs isn't in the tool's
// directory. What tsuku leaves on PATH for it mustn't hide the system's one.
func TestInstall_RuntimeDependenciesDontHideASystemProgram(t *testing.T) {
	for name, installIt := range map[string]func(t *testing.T){
		"from a plan": func(t *testing.T) {
			got := runCommandOutcome(t, func() error { evalCmd.Run(evalCmd, []string{needyTool}); return nil })
			planPath := filepath.Join(t.TempDir(), "plan.json")
			if err := os.WriteFile(planPath, []byte(got.stdout), 0o644); err != nil {
				t.Fatal(err)
			}
			installPlanFile(t, planPath)
		},
		"from the recipe": func(t *testing.T) {
			err := runInstallWithReporter(globalCtx, installArgs{
				Tool: needyTool, IsExplicit: true, Reporter: &countingReporter{},
			})
			if err != nil {
				t.Fatal(err)
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			b := newBgUpdate(t)
			noNetwork(t)
			loader.CacheRecipe(interpreter, scriptRecipe(interpreter, "echo interpreted"))
			loader.CacheRecipe(needyTool, &recipe.Recipe{
				Metadata: recipe.MetadataSection{Name: needyTool, RuntimeDependencies: []string{interpreter}},
				Steps:    []recipe.Step{{Action: "run_command", Params: map[string]any{"command": "true"}}},
				Verify:   &recipe.VerifySection{Command: "true"},
			})
			installIt(t)

			system := t.TempDir()
			program := filepath.Join(system, needyTool)
			if err := os.WriteFile(program, []byte("#!/bin/sh\necho system\n"), 0o755); err != nil {
				t.Fatal(err)
			}
			cmd := exec.Command("/bin/sh", "-c", needyTool)
			cmd.Env = []string{"PATH=" + b.cfg.CurrentDir + ":" + system}
			out, err := cmd.CombinedOutput()
			if err != nil || strings.TrimSpace(string(out)) != "system" {
				t.Errorf("the system's program: %v, printed %q", err, out)
			}
		})
	}
}

// Golden files are made with --no-runtime-deps, and have to stay as they are.
func TestEval_NoRuntimeDeps(t *testing.T) {
	newBgUpdate(t)
	planPath, plan := evalNeedyTool(t, map[string]string{"no-runtime-deps": "true"})
	if len(plan.Dependencies) != 0 {
		t.Errorf("dependencies = %+v, want none", plan.Dependencies)
	}
	data, err := os.ReadFile(planPath)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(data), "runtime_") {
		t.Errorf("the plan names runtime dependencies:\n%s", data)
	}
	installPlanFile(t, planPath) // such a plan still installs
}

// When a dependency can't be planned, eval names it, and it names the flag that
// leaves it out if the tool needs it only at run time.
func TestEval_DependencyWithoutAPlan(t *testing.T) {
	for _, tt := range []struct {
		name                   string
		installTime, namesFlag bool
	}{
		{"needed at run time", false, true},
		{"needed at install time too", true, false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			newBgUpdate(t)
			noNetwork(t)
			broken := scriptRecipe(interpreter, "echo interpreted")
			broken.Steps = []recipe.Step{{Action: "download", Params: map[string]any{}}}
			tool := scriptRecipe(needyTool, "exec "+interpreter, interpreter)
			if tt.installTime {
				tool.Metadata.Dependencies = []string{interpreter}
			}
			loader.CacheRecipe(interpreter, broken)
			loader.CacheRecipe(needyTool, tool)

			got := runCommandOutcome(t, func() error { evalCmd.Run(evalCmd, []string{needyTool}); return nil })
			if !got.exited || got.exit != ExitGeneral {
				t.Fatalf("exited = %v with code %d, want %d\n%s", got.exited, got.exit, ExitGeneral, got.stderr)
			}
			if want := "failed to generate plan for dependency " + interpreter; !strings.Contains(got.stderr, want) {
				t.Errorf("stderr lacks %q:\n%s", want, got.stderr)
			}
			if has := strings.Contains(got.stderr, "--no-runtime-deps"); has != tt.namesFlag {
				t.Errorf("stderr names the flag: %v, want %v:\n%s", has, tt.namesFlag, got.stderr)
			}
		})
	}
}

func TestPlanRuntimeDeps(t *testing.T) {
	nodejs := []executor.DependencyPlan{{Tool: "outer", Version: "1", Dependencies: []executor.DependencyPlan{
		{Tool: "nodejs", Version: "22.0.0"},
	}}}
	npm := []executor.ResolvedStep{{Action: "npm_exec"}}
	for name, tt := range map[string]struct {
		plan     executor.InstallationPlan
		want     map[string]string
		wantWarn bool
	}{
		"a tool the steps need, in a plan that names none": {
			plan: executor.InstallationPlan{Dependencies: nodejs, Steps: npm},
			want: map[string]string{"nodejs": "22.0.0"},
		},
		"a named one replaces those of the steps": {
			plan: executor.InstallationPlan{
				Dependencies: []executor.DependencyPlan{{Tool: "bun", Version: "1.2.0"}}, Steps: npm,
				RuntimeDependencies: []string{"bun"},
			},
			want: map[string]string{"bun": "1.2.0"},
		},
		"the tool's own goes before one further down": {
			plan: executor.InstallationPlan{
				Dependencies: append([]executor.DependencyPlan{{Tool: "nodejs", Version: "24.0.0"}}, nodejs...), Steps: npm,
			},
			want: map[string]string{"nodejs": "24.0.0"},
		},
		"not in the plan but installed": {
			plan: executor.InstallationPlan{Steps: npm},
			want: map[string]string{"nodejs": "20.0.0"},
		},
		"neither": {
			plan:     executor.InstallationPlan{RuntimeDependencies: []string{"absent"}},
			want:     map[string]string{},
			wantWarn: true,
		},
		"a library": {
			plan: executor.InstallationPlan{
				RecipeType: recipe.RecipeTypeLibrary, Dependencies: nodejs, RuntimeDependencies: []string{"nodejs"},
			},
		},
		"nothing needed": {},
	} {
		t.Run(name, func(t *testing.T) {
			mgr := install.New(newBgUpdate(t).cfg)
			// Another version than the plan's is the active one.
			if err := mgr.GetState().UpdateTool("nodejs", func(ts *install.ToolState) { ts.Version = "20.0.0" }); err != nil {
				t.Fatal(err)
			}
			tt.plan.Tool = needyTool
			warned := false
			got := planRuntimeDeps(&tt.plan, mgr, func(string, ...interface{}) { warned = true })
			if !reflect.DeepEqual(got, tt.want) {
				t.Errorf("planRuntimeDeps() = %v, want %v", got, tt.want)
			}
			if warned != tt.wantWarn {
				t.Errorf("warned = %v, want %v", warned, tt.wantWarn)
			}
		})
	}
}
