package main

import (
	"context"
	"io"
	"os"
	"strings"
	"testing"

	"github.com/tsukumogami/tsuku/internal/autoinstall"
	"github.com/tsukumogami/tsuku/internal/index"
	"github.com/tsukumogami/tsuku/internal/install"
	"github.com/tsukumogami/tsuku/internal/project"
	"github.com/tsukumogami/tsuku/internal/recipe"
)

// A retired recipe leaves out every platform and says why. Nothing may install
// it anymore, and everybody who tries has to see the reason.

const (
	retiredTool   = "retiredtool"
	retiredReason = "Its project ended in March; use newtool instead."
)

// noPlatforms are the two ways to leave out every platform.
var noPlatforms = map[string]recipe.MetadataSection{
	"empty list": {SupportedOS: []string{}},
	"every platform listed": {UnsupportedPlatforms: []string{
		"linux/amd64", "linux/arm64", "darwin/amd64", "darwin/arm64",
	}},
}

// retire makes the recipe of a tool a retired one that would install without a
// network.
func retire(name string, limits recipe.MetadataSection) {
	r := bgRecipe(recipe.VersionSection{})
	limits.Name = name
	limits.Binaries = r.Metadata.Binaries
	limits.UnsupportedReason = retiredReason
	r.Metadata = limits
	loader.CacheRecipe(name, r)
}

func wantRefused(t *testing.T, err error) {
	t.Helper()
	if err == nil {
		t.Fatal("the install went on")
	}
	if !strings.Contains(err.Error(), retiredTool) || !strings.Contains(err.Error(), retiredReason) {
		t.Errorf("the error doesn't name the recipe and its reason: %v", err)
	}
}

func (b *bgUpdate) wantAbsent(tool string) {
	b.t.Helper()
	ts, err := install.New(b.cfg).GetState().GetToolState(tool)
	if err != nil {
		b.t.Fatal(err)
	}
	if ts != nil && len(ts.Versions) > 0 {
		b.t.Errorf("%s was installed: %+v", tool, ts)
	}
}

func TestInstall_RefusesARetiredRecipe(t *testing.T) {
	for name, limits := range noPlatforms {
		for _, version := range []string{"", "1.2.3"} {
			t.Run(name+" "+version, func(t *testing.T) {
				b := newBgUpdate(t)
				noNetwork(t)
				retire(retiredTool, limits)
				wantRefused(t, runInstallWithReporter(globalCtx, installArgs{
					Tool: retiredTool, ReqVersion: version, IsExplicit: true, Reporter: &countingReporter{},
				}))
				b.wantAbsent(retiredTool)
			})
		}
	}
}

func TestInstall_RefusesARetiredDependency(t *testing.T) {
	for name, depend := range map[string]func(*recipe.MetadataSection){
		"install": func(m *recipe.MetadataSection) { m.Dependencies = []string{retiredTool} },
		"runtime": func(m *recipe.MetadataSection) { m.RuntimeDependencies = []string{retiredTool} },
	} {
		t.Run(name, func(t *testing.T) {
			const parent = "parenttool"
			b := newBgUpdate(t)
			noNetwork(t)
			retire(retiredTool, noPlatforms["empty list"])
			r := bgRecipe(recipe.VersionSection{})
			r.Metadata.Name = parent
			depend(&r.Metadata)
			loader.CacheRecipe(parent, r)
			wantRefused(t, runInstallWithReporter(globalCtx, installArgs{
				Tool: parent, IsExplicit: true, Reporter: &countingReporter{},
			}))
			b.wantAbsent(retiredTool)
			b.wantAbsent(parent)
		})
	}
}

func TestDryRunAndEval_NameTheReasonOfARetiredRecipe(t *testing.T) {
	newBgUpdate(t)
	noNetwork(t)
	retire(retiredTool, noPlatforms["empty list"])
	wantRefused(t, runDryRun(retiredTool, ""))

	got := runCommandOutcome(t, func() error { evalCmd.Run(evalCmd, []string{retiredTool}); return nil })
	if !got.exited || got.exit == ExitSuccess || !strings.Contains(got.stderr, retiredReason) {
		t.Errorf("tsuku eval: exit code %d, want a refusal with the reason:\n%s", got.exit, got.stderr)
	}
}

func TestInfo_ShowsTheReasonOfARetiredRecipe(t *testing.T) {
	newBgUpdate(t)
	noNetwork(t)
	retire(retiredTool, noPlatforms["empty list"])
	got := runCommandOutcome(t, func() error { infoCmd.Run(infoCmd, []string{retiredTool}); return nil })
	if !strings.Contains(got.stdout, "none | Reason: "+retiredReason) {
		t.Errorf("the reason isn't in:\n%s%s", got.stdout, got.stderr)
	}
}

func TestUpdate_StopsAtARetiredRecipe(t *testing.T) {
	b := newBgUpdate(t)
	noNetwork(t)
	retire(bgTool, noPlatforms["empty list"])
	got := b.update(false, bgTool)
	if !got.exited || got.exit != ExitInstallFailed || !strings.Contains(got.stderr, retiredReason) {
		t.Errorf("exit code %d, want %d and the reason:\n%s", got.exit, ExitInstallFailed, got.stderr)
	}
	b.unchanged()
}

// The other tools still get their updates.
func TestUpdateAll_GoesOnPastARetiredRecipe(t *testing.T) {
	b := newBgUpdate(t)
	noNetwork(t)
	b.installedAs("0.59", "0.60")
	loader.CacheRecipe(bgTool, bgRecipe(bgSource))
	// "aaa" sorts before the other tool.
	const first = "aaa-retired"
	b.installedToo(first, "1.0.0")
	retire(first, noPlatforms["empty list"])

	got := b.update(true)
	if got.exited || !strings.Contains(got.stdout+got.stderr, "Updated 1, up to date 1.") {
		t.Errorf("update --all: exit code %d, want one update and no failure:\n%s%s", got.exit, got.stdout, got.stderr)
	}
	if !strings.Contains(got.stderr, retiredReason) {
		t.Errorf("the reason isn't in:\n%s", got.stderr)
	}
	if active := b.active(first); active != "1.0.0" {
		t.Errorf("the retired tool is at %s, want 1.0.0", active)
	}
	if active := b.active(bgTool); active != "0.60" {
		t.Errorf("the other tool is at %s, want 0.60", active)
	}
}

// installedToo records another tool with one active version.
func (b *bgUpdate) installedToo(tool, version string) {
	b.t.Helper()
	err := install.New(b.cfg).GetState().UpdateTool(tool, func(ts *install.ToolState) {
		ts.ActiveVersion = version
		ts.Versions = map[string]install.VersionState{version: {}}
	})
	if err != nil {
		b.t.Fatal(err)
	}
	if err := os.MkdirAll(b.cfg.ToolDir(tool, version), 0o755); err != nil {
		b.t.Fatal(err)
	}
}

// A retired tool has no update to offer, though its version source may still
// name one.
func TestOutdated_LeavesOutARetiredTool(t *testing.T) {
	b := newBgUpdate(t)
	noNetwork(t)
	b.installedAs("dev", "1.2.3")
	r := bgRecipe(bgSource)
	r.Metadata.SupportedOS = []string{}
	r.Metadata.UnsupportedReason = retiredReason
	loader.CacheRecipe(bgTool, r)
	if got := b.outdated(); len(got) != 0 {
		t.Errorf("tsuku outdated lists %+v", got)
	}

	_ = outdatedCmd.Flags().Set("json", "false")
	got := runCommandOutcome(t, func() error { outdatedCmd.Run(outdatedCmd, nil); return nil })
	if !strings.Contains(got.stdout, retiredReason) {
		t.Errorf("the reason isn't in:\n%s", got.stdout)
	}
}

// tsuku run refuses before it asks, and still runs what is installed.
func TestRun_RetiredRecipe(t *testing.T) {
	run := func(b *bgUpdate, tool, declared string) (ran bool, stdout string, err error) {
		var out strings.Builder
		runner := autoinstall.NewRunner(b.cfg, &out, io.Discard)
		(&runInstaller{cfg: b.cfg, command: tool}).attach(runner)
		runner.Lookup = func(context.Context, string) ([]index.BinaryMatch, error) {
			return []index.BinaryMatch{{Recipe: tool, Command: tool, Source: "registry"}}, nil
		}
		runner.IsTerminal = func() bool { return true }
		runner.ConsentReader = strings.NewReader("y\n")
		runner.RecipeHasVerification = func(string) bool { return true }
		runner.Exec = func(string, []string, []string) error { ran = true; return nil }
		projectCfg := &project.ConfigResult{
			Path:   "/project/.tsuku.toml",
			Config: &project.ProjectConfig{Tools: map[string]project.ToolRequirement{tool: {Version: declared}}},
		}
		err = runner.Run(globalCtx, tool, nil, autoinstall.ModeConfirm, autoinstall.OriginFlag, project.NewResolver(projectCfg))
		return ran, out.String(), err
	}

	t.Run("not installed", func(t *testing.T) {
		b := newBgUpdate(t)
		noNetwork(t)
		retire(retiredTool, noPlatforms["empty list"])
		ran, stdout, err := run(b, retiredTool, "")
		wantRefused(t, err)
		if ran || strings.Contains(stdout, "Install") {
			t.Errorf("ran %v, or asked about the install:\n%s", ran, stdout)
		}
		b.wantAbsent(retiredTool)
	})
	t.Run("installed and fits the project", func(t *testing.T) {
		b := newBgUpdate(t)
		noNetwork(t)
		b.linkBgTool()
		retire(bgTool, noPlatforms["empty list"])
		if ran, _, err := run(b, bgTool, "1"); err != nil || !ran {
			t.Errorf("ran %v, error %v; want the installed version to run", ran, err)
		}
	})
	t.Run("another version declared", func(t *testing.T) {
		b := newBgUpdate(t)
		noNetwork(t)
		b.linkBgTool()
		retire(bgTool, noPlatforms["empty list"])
		ran, _, err := run(b, bgTool, "2.0.0")
		if ran || err == nil || !strings.Contains(err.Error(), retiredReason) {
			t.Errorf("ran %v, error %v; want the reason", ran, err)
		}
		b.unchanged()
	})
}

// linkBgTool puts the installed tool's command where tsuku run looks for it.
func (b *bgUpdate) linkBgTool() {
	b.t.Helper()
	mgr := install.New(b.cfg)
	if err := mgr.GetState().UpdateTool(bgTool, func(ts *install.ToolState) { ts.ActiveVersion = "" }); err != nil {
		b.t.Fatal(err)
	}
	if err := mgr.Activate(globalCtx, bgTool, "1.0.0"); err != nil {
		b.t.Fatal(err)
	}
}
