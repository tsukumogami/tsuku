package main

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/tsukumogami/tsuku/internal/executor"
	"github.com/tsukumogami/tsuku/internal/install"
	"github.com/tsukumogami/tsuku/internal/notices"
	"github.com/tsukumogami/tsuku/internal/recipe"
	"github.com/tsukumogami/tsuku/internal/toolsource"
	"github.com/tsukumogami/tsuku/internal/updates"
	"github.com/tsukumogami/tsuku/internal/userconfig"
)

// These tests install a made-up tool whose recipe has moved to another source.
// The recipe has no [version] section, so it always offers version "dev", and
// both of its steps run without a network.

const (
	movedTool       = "movedtool"
	movedOldVersion = "1.0.0"
	movedNewContent = "from-the-new-source\n"
)

// oldSource is the step a plan stored from the previous recipe holds.
var oldSource = install.PlanStep{Action: "gem_exec", Params: map[string]any{"gem": movedTool}}

// newSource is the step of the current recipe that names its source.
func newSource() recipe.Step {
	return recipe.Step{Action: "require_command", Params: map[string]any{"command": "sh"}}
}

// movedHarness is a home with version 1.0.0 of the tool installed from the old
// source, and a recipe that names the new one.
func movedHarness(t *testing.T) *reinstallHarness {
	t.Helper()
	h := newReinstallHarness(t)
	// Without this, an explicit install prints what the system has to have
	// and ends there.
	origQuiet := quietFlag
	t.Cleanup(func() { quietFlag = origQuiet })
	quietFlag = true
	loader.CacheRecipe(movedTool, &recipe.Recipe{
		Metadata: recipe.MetadataSection{Name: movedTool, Binaries: []string{"bin/" + movedTool}},
		Steps: []recipe.Step{newSource(), {
			Action: "run_command",
			Params: map[string]any{
				"command": "mkdir -p {install_dir}/bin {install_dir}/share && " +
					"printf '#!/bin/sh\\necho dev\\n' > {install_dir}/bin/" + movedTool + " && " +
					"chmod 0755 {install_dir}/bin/" + movedTool + " && " +
					"printf '" + movedNewContent + "' > {install_dir}/share/marker.txt",
			},
		}},
		Verify: &recipe.VerifySection{Command: "true"},
	})
	h.addVersion(movedOldVersion, &install.Plan{Version: movedOldVersion, Steps: []install.PlanStep{oldSource}})
	h.activate(movedOldVersion)
	return h
}

// addVersion puts a version of the tool on disk and in state.
func (h *reinstallHarness) addVersion(version string, plan *install.Plan) {
	h.t.Helper()
	bin := filepath.Join(h.cfg.ToolDir(movedTool, version), "bin")
	if err := os.MkdirAll(bin, 0755); err != nil {
		h.t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(bin, movedTool), []byte("#!/bin/sh\necho "+version+"\n"), 0755); err != nil {
		h.t.Fatal(err)
	}
	h.updateState(func(ts *install.ToolState) {
		ts.IsExplicit = true
		if ts.Versions == nil {
			ts.Versions = map[string]install.VersionState{}
		}
		ts.Versions[version] = install.VersionState{Binaries: []string{"bin/" + movedTool}, Plan: plan}
	})
}

func (h *reinstallHarness) activate(version string) {
	h.updateState(func(ts *install.ToolState) { ts.ActiveVersion, ts.Version = version, version })
}

func (h *reinstallHarness) updateState(change func(*install.ToolState)) {
	h.t.Helper()
	if err := h.mgr.GetState().UpdateTool(movedTool, change); err != nil {
		h.t.Fatal(err)
	}
}

func (h *reinstallHarness) movedState() *install.ToolState {
	h.t.Helper()
	ts, err := h.mgr.GetToolState(movedTool)
	if err != nil || ts == nil {
		h.t.Fatalf("GetToolState() = %v, %v", ts, err)
	}
	return ts
}

// newProgramInstalled reports whether the current recipe's plan has run.
func (h *reinstallHarness) newProgramInstalled() bool {
	data, _ := os.ReadFile(h.markerPathFor(movedTool))
	return string(data) == movedNewContent
}

func (h *reinstallHarness) installMoved(args installArgs) ([]string, error) {
	reporter := &countingReporter{}
	args.Tool, args.Reporter = movedTool, reporter
	err := installWithDependencies(lifecycleCtx(), args, map[string]bool{})
	return reporter.Logs, err
}

const switchLine = "movedtool: switching from RubyGems (movedtool) to this system (sh)"

func TestSourceChange_UpdateStops(t *testing.T) {
	h := movedHarness(t)

	_, err := h.installMoved(installArgs{IsExplicit: true})

	var held *toolsource.Held
	if !errors.As(err, &held) {
		t.Fatalf("error = %v, want a held update", err)
	}
	if held.Verdict != toolsource.Changed || held.Installed != movedOldVersion {
		t.Errorf("held = %+v", held)
	}
	if got := h.movedState().ActiveVersion; got != movedOldVersion {
		t.Errorf("active version = %s, want %s", got, movedOldVersion)
	}
	if h.newProgramInstalled() {
		t.Error("the program from the new source was installed")
	}
}

func TestSourceChange_InstallByNameSwitches(t *testing.T) {
	h := movedHarness(t)

	logs, err := h.installMoved(installArgs{IsExplicit: true, MaySwitchSource: true})
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(logs, switchLine) {
		t.Errorf("the switch wasn't announced: %q", logs)
	}
	if got := h.movedState().ActiveVersion; got != reinstallVersion || !h.newProgramInstalled() {
		t.Errorf("active version = %s, new program installed = %v", got, h.newProgramInstalled())
	}

	// The new source is the recorded one now, so the next update goes on.
	if _, err := h.installMoved(installArgs{IsExplicit: true}); err != nil {
		t.Errorf("update after the switch: %v", err)
	}
}

// After a rollback, the version from the new source is still on disk. The
// command from the message has to switch there too, without installing again.
func TestSourceChange_InstallByNameActivatesVersionOnDisk(t *testing.T) {
	h := movedHarness(t)
	step := newSource()
	h.addVersion(reinstallVersion, &install.Plan{
		Version: reinstallVersion,
		Steps:   []install.PlanStep{{Action: step.Action, Params: step.Params}},
	})

	if _, err := h.installMoved(installArgs{IsExplicit: true, MaySwitchSource: true}); err != nil {
		t.Fatal(err)
	}
	if got := h.movedState().ActiveVersion; got != reinstallVersion {
		t.Errorf("active version = %s, want %s", got, reinstallVersion)
	}
	if h.newProgramInstalled() {
		t.Error("the plan ran again although the version was on disk")
	}
}

// Both sources can use the same version number for different programs.
func TestSourceChange_SameVersionNumberFromBothSources(t *testing.T) {
	h := movedHarness(t)
	h.addVersion(reinstallVersion, &install.Plan{Version: reinstallVersion, Steps: []install.PlanStep{oldSource}})
	h.activate(reinstallVersion)

	if _, err := h.installMoved(installArgs{IsExplicit: true}); err == nil {
		t.Error("the update didn't stop")
	}
	if _, err := h.installMoved(installArgs{IsExplicit: true, MaySwitchSource: true}); err != nil {
		t.Fatal(err)
	}
	if !h.newProgramInstalled() {
		t.Error("install by name left the program from the old source in place")
	}
}

// A tool that needs this one gets the installed version and goes on.
func TestSourceChange_DependencyKeepsItsVersion(t *testing.T) {
	h := movedHarness(t)

	if _, err := h.installMoved(installArgs{ReqVersion: reinstallVersion, Parent: "other", AsDependency: true}); err != nil {
		t.Fatalf("the install of the other tool stopped: %v", err)
	}
	if got := h.movedState().ActiveVersion; got != movedOldVersion || h.newProgramInstalled() {
		t.Errorf("active version = %s, new program installed = %v", got, h.newProgramInstalled())
	}
}

func TestSourceChange_UpdateGoesOnWithoutAQuestion(t *testing.T) {
	for name, change := range map[string]func(*install.ToolState){
		"no stored plan": func(ts *install.ToolState) {
			ts.Versions[movedOldVersion] = install.VersionState{Binaries: []string{"bin/" + movedTool}}
		},
		"only here for another tool": func(ts *install.ToolState) { ts.IsHidden = true },
	} {
		t.Run(name, func(t *testing.T) {
			h := movedHarness(t)
			h.updateState(change)
			if _, err := h.installMoved(installArgs{IsExplicit: true, ReqVersion: reinstallVersion}); err != nil {
				t.Fatal(err)
			}
			if !h.newProgramInstalled() {
				t.Error("the update didn't install the new version")
			}
		})
	}
}

// A program from the new source that fails its check doesn't replace the old
// one, so the next update still has a change of source to ask about.
func TestSourceChange_AfterAFailedCheck(t *testing.T) {
	h := movedHarness(t)
	r, err := loader.Get(movedTool, recipe.LoaderOptions{})
	if err != nil {
		t.Fatal(err)
	}
	r.Verify = &recipe.VerifySection{Command: "false"}

	_, _ = h.installMoved(installArgs{IsExplicit: true, MaySwitchSource: true})
	if got := h.movedState().ActiveVersion; got != movedOldVersion {
		t.Fatalf("active version = %s, want %s", got, movedOldVersion)
	}
	var held *toolsource.Held
	if _, err := h.installMoved(installArgs{IsExplicit: true}); !errors.As(err, &held) {
		t.Errorf("the update after a failed check ends with %v, want it to stop at the source", err)
	}
}

// A version that failed its check stays active when there is none to go back
// to. Its own plan counts then.
func TestSourceChange_AfterAFailedReinstall(t *testing.T) {
	h := movedHarness(t)
	h.addVersion(reinstallVersion, &install.Plan{Version: reinstallVersion, Steps: []install.PlanStep{oldSource}})
	h.activate(reinstallVersion)
	r, err := loader.Get(movedTool, recipe.LoaderOptions{})
	if err != nil {
		t.Fatal(err)
	}
	r.Verify = &recipe.VerifySection{Command: "false"}

	if _, err := h.installMoved(installArgs{IsExplicit: true, MaySwitchSource: true}); err == nil {
		t.Fatal("the failed check was not reported")
	}
	if got := h.movedState().ActiveVersion; got != reinstallVersion || !h.newProgramInstalled() {
		t.Fatalf("active version = %s, new program installed = %v", got, h.newProgramInstalled())
	}
	var held *toolsource.Held
	if _, err := h.installMoved(installArgs{IsExplicit: true}); errors.As(err, &held) {
		t.Errorf("the update after a failed check stopped: %v", held.Lines())
	}
}

// A stored plan of another source must not be replayed for the same version.
func TestCachedPlanFits(t *testing.T) {
	h := movedHarness(t)
	stored := &executor.InstallationPlan{
		FormatVersion: executor.PlanFormatVersion, StorageVersion: install.PlanStorageVersion,
		Tool: movedTool, Version: reinstallVersion,
		Steps: []executor.ResolvedStep{{Action: oldSource.Action, Params: oldSource.Params}},
	}
	h.addVersion(reinstallVersion, executor.ToStoragePlan(stored))
	h.activate(reinstallVersion)

	if _, err := h.installMoved(installArgs{IsExplicit: true, MaySwitchSource: true, Reinstall: true}); err != nil {
		t.Fatal(err)
	}
	if !h.newProgramInstalled() {
		t.Error("the stored plan of the old source was used")
	}
}

func TestAutoApplyInstaller_HeldUpdateKeepsItsNotice(t *testing.T) {
	h := movedHarness(t)
	dir := notices.NoticesDir(h.home)
	installFn, flush := autoApplyInstaller(h.mgr, dir, func(args installArgs) error {
		args.Reporter.Warn("collected on the way")
		return &toolsource.Held{Comparison: toolsource.Comparison{Tool: movedTool}}
	})
	if err := installFn(movedTool, "", ""); err == nil {
		t.Fatal("the held update wasn't passed on")
	}
	flush()
	if n, _ := notices.ReadNotice(dir, movedTool); n != nil {
		t.Errorf("a notice replaced the one about the source: %+v", n)
	}
}

func TestUpdateAllSummary(t *testing.T) {
	for _, tt := range []struct {
		updated, upToDate, failed, undecided int
		want                                 string
	}{
		{0, 3, 0, 0, "All tools are up to date."},
		{1, 2, 0, 0, "Updated 1, up to date 2."},
		{1, 2, 1, 0, "Updated 1, up to date 2, failed 1."},
		{0, 2, 0, 1, "Updated 0, up to date 2, waiting for your decision 1."},
		{1, 2, 3, 4, "Updated 1, up to date 2, failed 3, waiting for your decision 4."},
	} {
		if got := updateAllSummary(tt.updated, tt.upToDate, tt.failed, tt.undecided); got != tt.want {
			t.Errorf("summary = %q, want %q", got, tt.want)
		}
	}
}

func TestSplitSourceChanges(t *testing.T) {
	rest, changed := splitSourceChanges([]notices.Notice{
		{Tool: "a", Error: "failed"},
		{Tool: "b", Kind: notices.KindSourceChanged},
		{Tool: "c"},
	})
	if len(rest) != 2 || len(changed) != 1 || changed[0].Tool != "b" {
		t.Errorf("rest = %+v, changed = %+v", rest, changed)
	}
}

func TestExitSourceChanged(t *testing.T) {
	if ExitSourceChanged != 17 {
		t.Errorf("ExitSourceChanged is %d, want 17", ExitSourceChanged)
	}
	if ExitSourceChanged == ExitNeedsApproval {
		t.Error("ExitSourceChanged collides with ExitNeedsApproval")
	}
}

// Once the person has agreed, the new source is the recorded one: neither an
// update nor the background check asks again.
func TestSourceChange_AgreedOnce(t *testing.T) {
	h := movedHarness(t)
	if _, err := h.installMoved(installArgs{IsExplicit: true, MaySwitchSource: true}); err != nil {
		t.Fatal(err)
	}

	if _, err := h.installMoved(installArgs{IsExplicit: true}); err != nil {
		t.Errorf("update after the switch: %v", err)
	}

	userCfg := userconfig.DefaultConfig()
	if err := updates.RunUpdateCheck(lifecycleCtx(), h.cfg, userCfg, &cmdRecipeLoader{}, nil); err != nil {
		t.Fatal(err)
	}
	entry, err := updates.ReadEntry(updates.CacheDir(h.cfg.HomeDir), movedTool)
	if err != nil || entry == nil {
		t.Fatalf("ReadEntry() = %v, %v", entry, err)
	}
	if entry.HeldBack {
		t.Error("the background check holds the tool back after the switch")
	}
	if n, _ := notices.ReadNotice(notices.NoticesDir(h.cfg.HomeDir), notices.SourceNoticePrefix+movedTool); n != nil {
		t.Error("the background check told the change after the switch")
	}
}

// State or a stored plan that can't be read must not look like a tool without
// a plan, because such a tool updates without a question.
func TestSourceChange_DamagedState(t *testing.T) {
	const tool = `{"installed":{"movedtool":{"active_version":"1.0.0","is_explicit":true,` +
		`"versions":{"1.0.0":{"requested":"","plan":PLAN}}}}}`
	tests := []struct {
		name, state string
		held        bool
	}{
		{"state cut short", tool[:60], false},
		{"plan of another type", strings.Replace(tool, "PLAN", `"x"`, 1), false},
		{"steps of another type", strings.Replace(tool, "PLAN", `{"version":"1.0.0","steps":"x"}`, 1), false},
		{"plan without steps", strings.Replace(tool, "PLAN", `{"version":"1.0.0"}`, 1), true},
		{"empty plan", strings.Replace(tool, "PLAN", `{}`, 1), true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			h := movedHarness(t)
			if err := os.WriteFile(filepath.Join(h.home, "state.json"), []byte(tt.state), 0644); err != nil {
				t.Fatal(err)
			}
			_, err := h.installMoved(installArgs{IsExplicit: true})
			if err == nil {
				t.Error("the update went on")
			}
			var held *toolsource.Held
			if errors.As(err, &held) != tt.held {
				t.Errorf("error = %v, held update = %v, want %v", err, !tt.held, tt.held)
			}
			if h.newProgramInstalled() {
				t.Error("the program from the new source was installed")
			}
		})
	}
}
