package main

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/tsukumogami/tsuku/internal/autoinstall"
	"github.com/tsukumogami/tsuku/internal/index"
	"github.com/tsukumogami/tsuku/internal/install"
	"github.com/tsukumogami/tsuku/internal/notices"
	"github.com/tsukumogami/tsuku/internal/project"
	"github.com/tsukumogami/tsuku/internal/toolsource"
)

// movedRun is what one `tsuku run movedtool` did.
type movedRun struct {
	err    error
	ran    string // the binary that was run
	stdout string
	stderr string
}

// runMoved runs the tool's command through the runner and the installer that
// tsuku run uses. declared is the version in the project file, or nil without
// a project file.
func (h *reinstallHarness) runMoved(mode autoinstall.Mode, declared *string, precheck bool) movedRun {
	h.t.Helper()
	var projectCfg *project.ConfigResult
	if declared != nil {
		projectCfg = &project.ConfigResult{
			Path:   "/project/.tsuku.toml",
			Config: &project.ProjectConfig{Tools: map[string]project.ToolRequirement{movedTool: {Version: *declared}}},
		}
	}
	errFile, err := os.Create(filepath.Join(h.t.TempDir(), "stderr"))
	if err != nil {
		h.t.Fatal(err)
	}
	origStderr := os.Stderr
	os.Stderr = errFile
	defer func() { os.Stderr = origStderr; _ = errFile.Close() }()

	var got movedRun
	stdout := &bytes.Buffer{}
	installer := &runInstaller{cfg: h.cfg, command: movedTool}
	runner := autoinstall.NewRunner(h.cfg, stdout, errFile)
	runner.Lookup = func(context.Context, string) ([]index.BinaryMatch, error) {
		return []index.BinaryMatch{{Recipe: movedTool, Command: movedTool, Source: "registry"}}, nil
	}
	runner.IsTerminal = func() bool { return true }
	runner.ConsentReader = strings.NewReader("y\n")
	runner.RecipeHasVerification = func(string) bool { return true }
	if precheck {
		runner.BeforeInstall = installer.checkSource
		runner.BeforeDeclared = installer.checkDeclared
	}
	runner.Installer = installer
	runner.Exec = func(binary string, _ []string, _ []string) error {
		got.ran, _ = filepath.EvalSymlinks(binary)
		return nil
	}
	got.err = runner.Run(lifecycleCtx(), movedTool, nil, mode, autoinstall.OriginFlag, project.NewResolver(projectCfg))
	got.stdout = stdout.String()
	data, err := os.ReadFile(errFile.Name())
	if err != nil {
		h.t.Fatal(err)
	}
	got.stderr = string(data)
	return got
}

// linkActive makes the command of the active version runnable.
func (h *reinstallHarness) linkActive() {
	h.t.Helper()
	h.activate("") // or Activate finds nothing to do
	if err := h.mgr.Activate(lifecycleCtx(), movedTool, movedOldVersion); err != nil {
		h.t.Fatal(err)
	}
}

const movedReason = "movedtool now comes from a different source and wasn't updated."

// tsuku run never switches. It runs the installed version if that fits the
// project file, and says so once.
func TestRunSourceChange_InstalledVersionRuns(t *testing.T) {
	version := func(s string) *string { return &s }
	for name, declared := range map[string]*string{
		"no project file": nil, "no version": version(""), "latest": version("latest"), "prefix": version("1"),
		"prefix with a v": version("v1"), "version with a v": version("v1.0.0"),
	} {
		for modeName, mode := range map[string]autoinstall.Mode{"auto": autoinstall.ModeAuto, "confirm": autoinstall.ModeConfirm} {
			t.Run(name+" "+modeName, func(t *testing.T) {
				h := movedHarness(t)
				h.linkActive()
				want := filepath.Join(h.cfg.ToolDir(movedTool, movedOldVersion), "bin", movedTool)
				if resolved, err := filepath.EvalSymlinks(want); err == nil {
					want = resolved
				}

				first := h.runMoved(mode, declared, true)
				if first.err != nil || first.ran != want {
					t.Fatalf("ran %q, error %v; want %q", first.ran, first.err, want)
				}
				if strings.Count(first.stderr, movedReason) != 1 {
					t.Errorf("stderr doesn't tell the change once:\n%s", first.stderr)
				}
				if first.stdout != "" {
					t.Errorf("stdout = %q, want nothing beside the command's own output", first.stdout)
				}

				second := h.runMoved(mode, declared, true)
				if second.err != nil || second.ran != want {
					t.Fatalf("second run: ran %q, error %v; want %q", second.ran, second.err, want)
				}
				if second.stdout+second.stderr != "" {
					t.Errorf("second run printed %q", second.stdout+second.stderr)
				}

				if h.newProgramInstalled() || h.movedState().ActiveVersion != movedOldVersion {
					t.Error("the program from the new source was installed")
				}
				n, _ := notices.ReadNotice(notices.NoticesDir(h.cfg.HomeDir), notices.SourceNoticePrefix+movedTool)
				if n == nil || n.Kind != notices.KindSourceChanged || !n.Shown {
					t.Errorf("notice = %+v, want one that is listed and not shown again", n)
				}
			})
		}
	}
}

// Where the installed version can't be used, nothing is installed or run, and
// the message comes each time.
func TestRunSourceChange_Stops(t *testing.T) {
	tests := []struct {
		name, declared string
		linked         bool
		want           []string
	}{
		{"another prefix", "2", true, []string{"The project declares version 2, and 1.0.0 is installed. Nothing was run."}},
		{"another version", "2.0.0", true, []string{
			"To switch, run: tsuku install movedtool@2.0.0",
			"The project declares version 2.0.0, and 1.0.0 is installed. Nothing was run."}},
		{"no such command", "latest", false, []string{"The installed version 1.0.0 has no command movedtool. Nothing was run."}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			h := movedHarness(t)
			if tt.linked {
				h.linkActive()
			}
			for range 2 {
				got := h.runMoved(autoinstall.ModeAuto, &tt.declared, true)
				var held *toolsource.Held
				if !errors.As(got.err, &held) {
					t.Fatalf("error = %v, want a held update", got.err)
				}
				if got.ran != "" {
					t.Errorf("ran %s", got.ran)
				}
				for _, line := range append(tt.want, movedReason) {
					if !strings.Contains(got.stderr, line) {
						t.Errorf("stderr lacks %q:\n%s", line, got.stderr)
					}
				}
			}
			if h.newProgramInstalled() {
				t.Error("the program from the new source was installed")
			}
		})
	}
}

// A change that shows only during the install is stopped there, even after the
// person has answered the prompt.
func TestRunSourceChange_InstallerRefuses(t *testing.T) {
	h := movedHarness(t)
	h.linkActive()
	latest := "latest"

	got := h.runMoved(autoinstall.ModeConfirm, &latest, false)

	if !strings.Contains(got.stdout, "Install movedtool@latest?") {
		t.Fatalf("the prompt wasn't reached: %q", got.stdout)
	}
	if got.err != nil || !strings.Contains(got.ran, movedTool+"-"+movedOldVersion) {
		t.Errorf("ran %q, error %v; want the installed version", got.ran, got.err)
	}
	if h.newProgramInstalled() {
		t.Error("the program from the new source was installed")
	}
	if _, err := os.Stat(filepath.Join(h.home, "audit.log")); err == nil {
		t.Error("an install was recorded")
	}
}

// A channel can't be compared with a version number.
func TestRunInstaller_CanRunChannel(t *testing.T) {
	h := movedHarness(t)
	h.linkActive()
	i := &runInstaller{cfg: h.cfg, command: movedTool}
	ts := &install.ToolState{ActiveVersion: movedOldVersion, Versions: map[string]install.VersionState{
		movedOldVersion: {Requested: "@lts"},
	}}
	if problem := i.canRun(ts, "@lts"); problem != "" {
		t.Errorf("the channel it was installed for: %s", problem)
	}
	if problem := i.canRun(ts, "@stable"); problem == "" {
		t.Error("another channel fits")
	}
}

// After a rollback the version from the new source is still on disk. Declaring
// it isn't enough to run it. Once the person has gone on to it, both run.
func TestRunSourceChange_DeclaredVersionOnDisk(t *testing.T) {
	const movedNewVersion = "2.0.0"
	now := time.Now()
	plan := &install.Plan{Version: movedNewVersion, Steps: []install.PlanStep{{
		Action: "homebrew", Params: map[string]any{"formula": movedTool},
	}}}
	for name, tt := range map[string]struct {
		active, declared string
		plan             *install.Plan
		stops            bool
	}{
		"went back":                    {movedOldVersion, movedNewVersion, plan, true},
		"went back, two-part version":  {movedOldVersion, "2.0", plan, true},
		"went back, unreadable plan":   {movedOldVersion, movedNewVersion, &install.Plan{}, true},
		"went on, old one declared":    {movedNewVersion, movedOldVersion, plan, false},
		"went on, new one declared":    {movedNewVersion, movedNewVersion, plan, false},
		"went back, same source there": {movedOldVersion, movedNewVersion, &install.Plan{Steps: []install.PlanStep{oldSource}}, false},
	} {
		t.Run(name, func(t *testing.T) {
			h := movedHarness(t)
			newVersion := movedNewVersion
			if tt.declared != movedOldVersion {
				newVersion = tt.declared
			}
			h.addVersion(newVersion, tt.plan)
			h.updateState(func(ts *install.ToolState) {
				for i, v := range []string{movedOldVersion, newVersion} {
					vs := ts.Versions[v]
					vs.InstalledAt = now.Add(time.Duration(i) * time.Hour)
					ts.Versions[v] = vs
				}
			})
			h.activate(tt.active)

			got := h.runMoved(autoinstall.ModeAuto, &tt.declared, true)

			if !tt.stops {
				if got.err != nil || !strings.Contains(got.ran, movedTool+"-"+tt.declared) || got.stderr != "" {
					t.Errorf("ran %q, error %v, stderr %q", got.ran, got.err, got.stderr)
				}
				return
			}
			var held *toolsource.Held
			if !errors.As(got.err, &held) || got.ran != "" {
				t.Fatalf("ran %q, error %v; want a stop", got.ran, got.err)
			}
			if want := "tsuku activate " + movedTool + " " + newVersion; !strings.Contains(got.stderr, want) {
				t.Errorf("stderr lacks %q:\n%s", want, got.stderr)
			}
		})
	}
}

// Somebody who only uses tsuku run doesn't see the notice of a background check.
func TestRunSourceChange_TellsWhatTheBackgroundFound(t *testing.T) {
	h := movedHarness(t)
	h.linkActive()
	latest := "latest"
	h.runMoved(autoinstall.ModeAuto, &latest, true)
	dir := notices.NoticesDir(h.cfg.HomeDir)
	n, err := notices.ReadNotice(dir, notices.SourceNoticePrefix+movedTool)
	if err != nil || n == nil {
		t.Fatalf("notice = %v, error %v", n, err)
	}
	n.Shown = false // as the background check leaves it
	if err := notices.WriteNotice(dir, n); err != nil {
		t.Fatal(err)
	}

	for i, want := range []int{1, 0} {
		got := h.runMoved(autoinstall.ModeAuto, &latest, true)
		if got.err != nil || strings.Count(got.stderr, movedReason) != want {
			t.Errorf("run %d: error %v, want the message %d times:\n%s", i+1, got.err, want, got.stderr)
		}
	}
}

func TestRunInstaller_CanRunOwnCommand(t *testing.T) {
	h := movedHarness(t)
	h.linkActive()
	ts := h.movedState()
	vs := ts.Versions[movedOldVersion]
	vs.Binaries = []string{"bin/other"}
	ts.Versions[movedOldVersion] = vs
	i := &runInstaller{cfg: h.cfg, command: movedTool}
	if problem := i.canRun(ts, "latest"); !strings.Contains(problem, "has no command") {
		t.Errorf("problem = %q, but another tool owns the command", problem)
	}
}

// State that can't be read ends the run before anything is asked.
func TestRunSourceChange_DamagedState(t *testing.T) {
	h := movedHarness(t)
	if err := os.WriteFile(filepath.Join(h.home, "state.json"), []byte("{"), 0644); err != nil {
		t.Fatal(err)
	}
	latest := "latest"
	got := h.runMoved(autoinstall.ModeConfirm, &latest, true)
	if got.err == nil || got.ran != "" || got.stdout != "" {
		t.Errorf("got %+v, want an error and no prompt", got)
	}
}
