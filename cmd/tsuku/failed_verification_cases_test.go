package main

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/tsukumogami/tsuku/internal/install"
	"github.com/tsukumogami/tsuku/internal/installevents"
	"github.com/tsukumogami/tsuku/internal/notices"
	"github.com/tsukumogami/tsuku/internal/progress"
	"github.com/tsukumogami/tsuku/internal/recipe"
	"github.com/tsukumogami/tsuku/internal/telemetry"
)

// madeupUpdate is madeupRecipe with a version source, which an update to a named
// version needs.
func madeupUpdate(verify string) *recipe.Recipe {
	r := madeupRecipe(verify)
	r.Version = bgSource
	return r
}

func madeupRecipe(verify string, steps ...recipe.Step) *recipe.Recipe {
	return &recipe.Recipe{
		Metadata: recipe.MetadataSection{Name: bgTool, Binaries: []string{"bin/" + bgTool}},
		Steps:    append([]recipe.Step{{Action: "run_command", Params: map[string]any{"command": goodStep}}}, steps...),
		Verify:   &recipe.VerifySection{Command: verify},
	}
}

// installByHand installs the tool the way `tsuku install` does.
func (b *bgUpdate) installByHand(args installArgs) error {
	b.t.Helper()
	args.Tool, args.IsExplicit, args.Reporter = bgTool, true, &countingReporter{}
	return installWithDependencies(installevents.WithSource(globalCtx, installevents.SourceManual), args, map[string]bool{})
}

func (b *bgUpdate) toolState() *install.ToolState {
	b.t.Helper()
	ts, err := install.New(b.cfg).GetToolState(bgTool)
	if err != nil {
		b.t.Fatal(err)
	}
	return ts
}

func (b *bgUpdate) setToolState(change func(*install.ToolState)) {
	b.t.Helper()
	if err := install.New(b.cfg).GetState().UpdateTool(bgTool, change); err != nil {
		b.t.Fatal(err)
	}
}

func (b *bgUpdate) wantError(err error, want ...string) {
	b.t.Helper()
	if err == nil {
		b.t.Fatal("the verification failed and the install reports a success")
	}
	b.wantAll("the error", err.Error(), want...)
}

func TestFailedVerification_InstallGoesBackAndRestoresTheRecord(t *testing.T) {
	b := newBgUpdate(t)
	b.setToolState(func(ts *install.ToolState) {
		vs := ts.Versions["1.0.0"]
		vs.Requested = "1"
		ts.Versions["1.0.0"] = vs
		ts.PreviousVersion = "0.9.0"
		ts.IsExplicit = false
		ts.RequiredBy = []string{"other"}
		ts.InstallDependencies = []string{"old-dep"}
		ts.RuntimeDependencies = []string{"old-runtime-dep"}
	})
	before := b.toolState()

	loader.CacheRecipe(bgTool, madeupRecipe("echo wrong library; false"))
	err := b.installByHand(installArgs{})
	b.wantError(err, "madeup dev failed its verification and was removed; 1.0.0 is active again", "wrong library")

	after := b.toolState()
	if after.ActiveVersion != "1.0.0" || after.PreviousVersion != "0.9.0" || after.IsExplicit ||
		after.Versions["1.0.0"].Requested != "1" || len(after.Versions) != 1 ||
		strings.Join(after.RequiredBy, " ") != "other" ||
		strings.Join(after.InstallDependencies, " ") != "old-dep" ||
		strings.Join(after.RuntimeDependencies, " ") != "old-runtime-dep" {
		t.Errorf("state after the step back = %+v, want %+v", after, before)
	}
	if _, err := os.Stat(b.cfg.ToolDir(bgTool, "dev")); !os.IsNotExist(err) {
		t.Errorf("the failed version's folder is still there (%v)", err)
	}

	// Nothing of the failed version is left that the next try stops at.
	loader.CacheRecipe(bgTool, madeupRecipe("true"))
	if err := b.installByHand(installArgs{}); err != nil {
		t.Fatal(err)
	}
	if got := b.active(bgTool); got != "dev" {
		t.Errorf("active version after the second try = %s, want dev", got)
	}
}

// A version that was there before the install isn't the install's to remove.
func TestFailedVerification_VersionFromBeforeStays(t *testing.T) {
	b := newBgUpdate(t)
	bin := filepath.Join(b.cfg.ToolBinDir(bgTool, "dev"), bgTool)
	if err := os.MkdirAll(filepath.Dir(bin), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(bin, []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	b.setToolState(func(ts *install.ToolState) {
		ts.Versions["dev"] = install.VersionState{Binaries: []string{"bin/" + bgTool}}
	})
	loader.CacheRecipe(bgTool, madeupRecipe("false"))

	err := b.installByHand(installArgs{Reinstall: true})
	b.wantError(err, "1.0.0 is active again and dev is still installed", "tsuku remove madeup@dev")
	if _, err := os.Stat(bin); err != nil {
		t.Errorf("the version from before is gone: %v", err)
	}
	if ts := b.toolState(); ts.ActiveVersion != "1.0.0" || len(ts.Versions) != 2 {
		t.Errorf("state = %+v, want both versions with 1.0.0 active", ts)
	}
}

func TestFailedVerification_NothingToGoBackTo(t *testing.T) {
	for name, reinstall := range map[string]bool{"first install": false, "reinstall of the active version": true} {
		t.Run(name, func(t *testing.T) {
			b := newBgUpdate(t)
			if err := install.New(b.cfg).GetState().RemoveTool(bgTool); err != nil {
				t.Fatal(err)
			}
			if reinstall {
				loader.CacheRecipe(bgTool, madeupRecipe("true"))
				if err := b.installByHand(installArgs{}); err != nil {
					t.Fatal(err)
				}
			}
			loader.CacheRecipe(bgTool, madeupRecipe("false"))
			err := b.installByHand(installArgs{Reinstall: reinstall})
			b.wantError(err, "is still installed and active", "tsuku remove madeup@dev")
			if got := b.active(bgTool); got != "dev" {
				t.Errorf("active version = %q, want dev", got)
			}
			if n := b.notice(bgTool); n == nil || n.Error == "" || strings.Contains(n.Error, "rollback") {
				t.Errorf("stored notice = %+v, want the failure and no hint to roll back", n)
			}
			got := runCommandOutcome(t, func() error {
				noticesCmd.Run(noticesCmd, nil)
				return nil
			})
			b.wantAll("tsuku notices", got.stdout, "is still installed and active", "1 failure(s).")
			if strings.Contains(got.stdout, "rolled back") {
				t.Errorf("tsuku notices reports a rollback that didn't happen:\n%s", got.stdout)
			}
		})
	}
}

// cancelOnceThereIs cancels the run as soon as the file exists.
func (b *bgUpdate) cancelOnceThereIs(file string) {
	ctx, cancel := context.WithCancel(globalCtx)
	b.t.Cleanup(cancel)
	globalCtx = ctx
	go func() {
		for ctx.Err() == nil {
			if _, err := os.Stat(file); err == nil {
				cancel()
			}
			time.Sleep(10 * time.Millisecond)
		}
	}()
}

// The run is canceled while the new version is being verified. It goes back
// all the same, and the next run tries the update again.
func TestFailedVerification_CanceledBackgroundRun(t *testing.T) {
	b := newBgUpdate(t)
	b.addPending(bgTool, goodStep)
	started := filepath.Join(b.cfg.HomeDir, "started")
	loader.CacheRecipe(bgTool, madeupUpdate("touch "+started+"; sleep 1; false"))

	b.cancelOnceThereIs(started)
	b.applyUpdates()
	if _, err := os.Stat(started); err != nil {
		t.Fatalf("the verification never started: %v", err)
	}
	if ts := b.toolState(); ts.ActiveVersion != "1.0.0" || len(ts.Versions) != 1 {
		t.Errorf("state after the canceled run = %+v, want only 1.0.0", ts)
	}
	if n := b.notice(bgTool); n != nil {
		t.Errorf("the canceled run left a notice: %+v", n)
	}
	if !b.waiting(bgTool) {
		t.Error("the update no longer waits for the next run")
	}

	globalCtx = lifecycleCtx()
	loader.CacheRecipe(bgTool, madeupUpdate("true"))
	b.applyUpdates()
	if got := b.active(bgTool); got != "2.0.0" {
		t.Errorf("active version after the next run = %s, want 2.0.0", got)
	}
}

// Asking for a version that is on disk doesn't make it the active one, and
// says so.
func TestAlreadyInstalled_NamesTheActiveVersion(t *testing.T) {
	b := newBgUpdate(t)
	loader.CacheRecipe(bgTool, madeupRecipe("true"))
	if err := b.installByHand(installArgs{}); err != nil {
		t.Fatal(err)
	}
	b.setToolState(func(ts *install.ToolState) { ts.ActiveVersion = "1.0.0" })

	got := runCommandOutcome(t, func() error {
		updateCmd.Run(updateCmd, []string{bgTool})
		return nil
	})
	b.wantAll("update", got.stderr, "madeup dev is installed, but 1.0.0 is active", "tsuku activate madeup dev")
	if strings.Contains(got.stderr, "already at the latest version") {
		t.Errorf("update calls the older version the latest:\n%s", got.stderr)
	}
}

// If going back fails in the background, the notice names the version that is
// active then. A canceled run reports it too: the next one has nothing to update.
func TestFailedVerification_BackgroundStepBackFails(t *testing.T) {
	for name, canceled := range map[string]bool{"run goes on": false, "run is canceled": true} {
		t.Run(name, func(t *testing.T) {
			b := newBgUpdate(t)
			const recorded = "share/completions/bash/" + bgTool
			file := filepath.Join(b.cfg.HomeDir, recorded)
			if err := os.MkdirAll(filepath.Dir(file), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(file, []byte("completions of 1.0.0"), 0o644); err != nil {
				t.Fatal(err)
			}
			b.addPending(bgTool, goodStep)
			b.setToolState(func(ts *install.ToolState) {
				vs := ts.Versions["1.0.0"]
				vs.CleanupActions = []install.CleanupAction{{Action: "delete_file", Path: recorded}}
				ts.Versions["1.0.0"] = vs
			})
			// A folder with something in it can't be replaced by the old file.
			started := filepath.Join(b.cfg.HomeDir, "started")
			loader.CacheRecipe(bgTool, madeupUpdate(
				"rm "+file+"; mkdir -p "+file+"/in-the-way; touch "+started+"; sleep 1; false"))
			if canceled {
				b.cancelOnceThereIs(started)
			}
			b.applyUpdates()

			if got := b.active(bgTool); got != "2.0.0" {
				t.Fatalf("active version = %s, want 2.0.0, since going back failed", got)
			}
			n := b.stored()
			b.wantAll("the notice", n.Error, "tsuku couldn't go back, and 2.0.0 is active now ('tsuku rollback madeup' switches back): ", "(going back failed: ")
			if n.ActiveVersion != "2.0.0" {
				t.Errorf("the notice names %q as active, want 2.0.0", n.ActiveVersion)
			}
		})
	}
}

// A version that is on disk but not active stops an update. A background run
// has to say so, or the tool would stay at the old version without a word.
func TestAlreadyInstalled_BackgroundRunSaysWhyNothingChanged(t *testing.T) {
	b := newBgUpdate(t)
	loader.CacheRecipe(bgTool, madeupUpdate("true"))
	if err := b.installByHand(installArgs{ReqVersion: "2.0.0", VersionConstraint: "2.0.0"}); err != nil {
		t.Fatal(err)
	}
	b.setToolState(func(ts *install.ToolState) { ts.ActiveVersion = "1.0.0" })
	if err := notices.RemoveNotice(notices.NoticesDir(b.cfg.HomeDir), bgTool); err != nil {
		t.Fatal(err)
	}

	b.run(goodStep, "true")
	if got := b.active(bgTool); got != "1.0.0" {
		t.Errorf("active version = %s, want 1.0.0", got)
	}
	b.wantAll("the next command", b.nextCommand(), "madeup 2.0.0 is installed, but 1.0.0 is active", "tsuku activate madeup 2.0.0")
}

// A project uses its own version whichever one is active.
func TestAlreadyInstalled_SilentForAProject(t *testing.T) {
	b := newBgUpdate(t)
	loader.CacheRecipe(bgTool, madeupRecipe("true"))
	if err := b.installByHand(installArgs{}); err != nil {
		t.Fatal(err)
	}
	b.setToolState(func(ts *install.ToolState) { ts.ActiveVersion = "1.0.0" })

	for name, tc := range map[string]struct {
		source installevents.Source
		args   installArgs
		want   bool
	}{
		"by hand":         {source: installevents.SourceManual, want: true},
		"project install": {source: installevents.SourceManual, args: installArgs{PinnedByProject: true}},
		"tsuku run":       {source: installevents.SourceProjectAuto},
		"dependency":      {source: installevents.SourceManual, args: installArgs{AsDependency: true}},
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			reporter := progress.NewInboxReporter(bgTool, dir)
			tc.args.Tool, tc.args.IsExplicit, tc.args.Reporter = bgTool, true, reporter
			if err := installWithDependencies(installevents.WithSource(globalCtx, tc.source), tc.args, map[string]bool{}); err != nil {
				t.Fatal(err)
			}
			reporter.Stop()
			n, err := notices.ReadNotice(dir, bgTool)
			if err != nil {
				t.Fatal(err)
			}
			said := n != nil && strings.Contains(strings.Join(n.Messages, "\n"), "but 1.0.0 is active")
			if said != tc.want {
				t.Errorf("named the active version = %v, want %v (%+v)", said, tc.want, n)
			}
		})
	}
}

func TestFailedVerification_InstallOfANamedVersion(t *testing.T) {
	b := newBgUpdate(t)
	b.setToolState(func(ts *install.ToolState) {
		vs := ts.Versions["1.0.0"]
		vs.Requested = "1"
		ts.Versions["1.0.0"] = vs
	})
	r := madeupRecipe("echo wrong library; false")
	// Takes a named version as it is, without a request.
	r.Version = recipe.VersionSection{Source: "http_json", URL: "https://unused.invalid/", VersionPath: "version"}
	loader.CacheRecipe(bgTool, r)

	err := b.installByHand(installArgs{ReqVersion: "2.0.0", VersionConstraint: "2.0.0"})
	b.wantError(err, "madeup 2.0.0 failed its verification and was removed; 1.0.0 is active again", "wrong library")
	if ts := b.toolState(); ts.ActiveVersion != "1.0.0" || len(ts.Versions) != 1 || ts.Versions["1.0.0"].Requested != "1" {
		t.Errorf("state = %+v, want only 1.0.0, active and with its own pin", ts)
	}
}

// A hidden tool counts as not installed, but it has a version to go back to.
func TestFailedVerification_HiddenToolStaysHidden(t *testing.T) {
	b := newBgUpdate(t)
	b.setToolState(func(ts *install.ToolState) { ts.IsHidden = true })
	r := madeupRecipe("false")
	r.Version = recipe.VersionSection{Source: "http_json", URL: "https://unused.invalid/", VersionPath: "version"}
	loader.CacheRecipe(bgTool, r)

	// Without a version, the install would only expose the hidden one.
	b.wantError(b.installByHand(installArgs{ReqVersion: "2.0.0", VersionConstraint: "2.0.0"}), "1.0.0 is active again")
	if ts := b.toolState(); ts.ActiveVersion != "1.0.0" || !ts.IsHidden || len(ts.Versions) != 1 {
		t.Errorf("state = %+v, want only 1.0.0, active and hidden", ts)
	}
}

// The tool that wanted the failed version isn't recorded as a dependent.
func TestFailedVerification_ForgetsTheParent(t *testing.T) {
	b := newBgUpdate(t)
	r := madeupRecipe("false")
	r.Version = recipe.VersionSection{Source: "http_json", URL: "https://unused.invalid/", VersionPath: "version"}
	loader.CacheRecipe(bgTool, r)
	b.setToolState(func(ts *install.ToolState) { ts.RequiredBy = []string{"before"} })

	err := installWithDependencies(installevents.WithSource(globalCtx, installevents.SourceManual), installArgs{
		Tool: bgTool, ReqVersion: "2.0.0", VersionConstraint: "2.0.0", Parent: "parent", Reporter: &countingReporter{},
	}, map[string]bool{})
	b.wantError(err, "1.0.0 is active again")
	if got := strings.Join(b.toolState().RequiredBy, ","); got != "before" {
		t.Errorf("required by %q, want only the dependent from before", got)
	}
}

func TestFailedVerification_NewDependenciesStay(t *testing.T) {
	b := newBgUpdate(t)
	const dep = "madeupdep"
	loader.CacheRecipe(dep, &recipe.Recipe{
		Metadata: recipe.MetadataSection{Name: dep, Binaries: []string{"bin/" + dep}},
		Steps:    []recipe.Step{{Action: "run_command", Params: map[string]any{"command": stepFor(dep)}}},
		Verify:   &recipe.VerifySection{Command: "true"},
	})
	r := madeupRecipe("false")
	r.Metadata.Dependencies = []string{dep}
	loader.CacheRecipe(bgTool, r)

	b.wantError(b.installByHand(installArgs{}), "1.0.0 is active again")
	if ts, err := install.New(b.cfg).GetToolState(dep); err != nil || ts == nil || ts.ActiveVersion != "dev" {
		t.Errorf("state of the dependency = %+v, %v; want it installed", ts, err)
	}
	if _, err := os.Stat(b.cfg.ToolDir(dep, "dev")); err != nil {
		t.Error(err)
	}
}

// What is reported about an install that went back: a failure and a rollback,
// and no success.
func TestFailedVerification_ReportsAFailure(t *testing.T) {
	b := newBgUpdate(t)
	loader.CacheRecipe(bgTool, madeupRecipe("false"))
	got := runCommandOutcome(t, func() error {
		return b.installByHand(installArgs{TelemetryClient: telemetry.NewClientWithOptions("", 0, false, true)})
	})
	b.wantError(got.err, "1.0.0 is active again")

	var outcomes []string
	for _, line := range strings.Split(got.stderr, "\n") {
		if strings.HasPrefix(line, "[telemetry]") {
			outcomes = append(outcomes, line)
		}
	}
	all := strings.Join(outcomes, "\n")
	if len(outcomes) != 2 || !strings.Contains(all, "update_outcome_failure") || !strings.Contains(all, "update_outcome_rollback") {
		t.Errorf("telemetry = %s, want one failure and one rollback", all)
	}
	if n := b.stored(); n.Error == "" || n.ActiveVersion != "1.0.0" || n.AttemptedVersion != "dev" {
		t.Errorf("stored notice = %+v, want a failure with 1.0.0 active", n)
	}
}

func TestFailedVerification_UpdateAllGoesOn(t *testing.T) {
	b := newBgUpdate(t)
	const other = "zother" // comes after bgTool
	b.addPending(other, stepFor(other))
	// Without a version source, so that nothing is looked up online.
	loader.CacheRecipe(other, &recipe.Recipe{
		Metadata: recipe.MetadataSection{Name: other, Binaries: []string{"bin/" + other}},
		Steps:    []recipe.Step{{Action: "run_command", Params: map[string]any{"command": stepFor(other)}}},
		Verify:   &recipe.VerifySection{Command: "true"},
	})
	loader.CacheRecipe(bgTool, madeupRecipe("echo wrong library; false"))

	got := runCommandOutcome(t, func() error {
		runUpdateAll(updateCmd)
		return nil
	})
	b.wantAll("update --all", got.stderr, "failed to update madeup", "1.0.0 is active again", "wrong library")
	if got := b.active(bgTool); got != "1.0.0" {
		t.Errorf("active version of the first tool = %s, want 1.0.0", got)
	}
	if got := b.active(other); got != "dev" {
		t.Errorf("active version of the tool after it = %s, want dev", got)
	}
}

func TestVerifyInstalled_UnreadableStateIsAFailure(t *testing.T) {
	b := newBgUpdate(t)
	if err := os.WriteFile(filepath.Join(b.cfg.HomeDir, "state.json"), []byte("{"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := verifyInstalled(madeupRecipe("true"), bgTool, b.cfg, install.New(b.cfg)); err == nil {
		t.Error("verifyInstalled() found nothing wrong without being able to read the state")
	}
}

func TestVerifyInstalled_MissingRecordIsAFailure(t *testing.T) {
	b := newBgUpdate(t)
	if err := verifyInstalled(madeupRecipe("true"), "unknown", b.cfg, install.New(b.cfg)); err == nil {
		t.Error("verifyInstalled() found nothing wrong with a tool that isn't recorded")
	}
}

func TestFailedVerification_Messages(t *testing.T) {
	switched := errors.New("switched")
	for name, tc := range map[string]struct {
		after       install.StepBackResult
		stepBackErr error
		want        string
	}{
		"another command removed the tool": {
			install.StepBackResult{}, switched,
			"; tsuku couldn't go back, and no version is active now: wrong library (going back failed: switched)",
		},
		"another command switched": {
			install.StepBackResult{Active: "1.5.0"}, switched,
			"; tsuku couldn't go back, and 1.5.0 is active now: wrong library (going back failed: switched)",
		},
		"the old folder is gone": {
			install.StepBackResult{Active: "2.0.0"}, errors.New("no such folder"),
			"; tsuku couldn't go back, and 2.0.0 is active now: wrong library (going back failed: no such folder)",
		},
		"rollback can switch back": {
			install.StepBackResult{Active: "2.0.0", CanRollBack: true}, errors.New("file in the way"),
			"; tsuku couldn't go back, and 2.0.0 is active now ('tsuku rollback madeup' switches back): wrong library (going back failed: file in the way)",
		},
		"another tool uses the version": {
			install.StepBackResult{Active: "1.0.0", InUse: true}, nil,
			"; 1.0.0 is active again and 2.0.0 stays installed, because another tool seems to use it: wrong library",
		},
	} {
		t.Run(name, func(t *testing.T) {
			err := &failedVerification{
				tool: "madeup", version: "2.0.0", after: tc.after, stepBackErr: tc.stepBackErr, err: errors.New("wrong library"),
			}
			if want := "madeup 2.0.0 failed its verification" + tc.want; err.Error() != want {
				t.Errorf("message = %q, want %q", err, want)
			}
		})
	}
}

// A stored notice is cut off at the end. The recipe's own error comes before
// the reason why going back failed, which can hold long paths.
func TestFailedVerification_LongStepBackErrorHidesNoReason(t *testing.T) {
	err := &failedVerification{
		tool: "madeup", version: "2.0.0", after: install.StepBackResult{Active: "2.0.0", CanRollBack: true},
		stepBackErr: errors.New(strings.Repeat("/a/long/path", notices.MaxErrorBytes)), err: errors.New("wrong library"),
	}
	dir := t.TempDir()
	notices.NewSubscriber(dir).Handle(installevents.UpdateFailed{Tool: "madeup", AttemptedVersion: "2.0.0", Err: err})
	n, readErr := notices.ReadNotice(dir, "madeup")
	if readErr != nil || n == nil {
		t.Fatalf("ReadNotice() = %v, %v", n, readErr)
	}
	if !strings.Contains(n.Error, "wrong library") || !strings.Contains(n.Error, "tsuku couldn't go back") {
		t.Errorf("the notice lacks the reason or what became of the version: %s", n.Error)
	}
}

// The command's own last line break doesn't end up in a message of one line.
func TestFailedVerification_NoticeEndsWithTheOutput(t *testing.T) {
	b := newBgUpdate(t)
	b.run(goodStep, "echo wrong library; false")
	if n := b.stored(); !strings.HasSuffix(n.Error, "wrong library") {
		t.Errorf("the notice ends with more than the output: %q", n.Error)
	}
}

// Ctrl-C during the verification says nothing about the version.
func TestFailedVerification_CanceledByHand(t *testing.T) {
	for name, tc := range map[string]struct {
		first bool
		want  string
		kept  string
	}{
		"goes back": {
			want: "madeup 2.0.0 couldn't be verified because the run was canceled, and was removed; 1.0.0 is active again: ",
			kept: "1.0.0",
		},
		"first install": {
			first: true,
			want:  "madeup 2.0.0 couldn't be verified because the run was canceled, and is still installed and active ('tsuku remove madeup@2.0.0' removes it): ",
			kept:  "2.0.0",
		},
	} {
		t.Run(name, func(t *testing.T) {
			b := newBgUpdate(t)
			if tc.first {
				if err := install.New(b.cfg).GetState().RemoveTool(bgTool); err != nil {
					t.Fatal(err)
				}
			}
			started := filepath.Join(b.cfg.HomeDir, "started")
			loader.CacheRecipe(bgTool, madeupUpdate("touch "+started+"; sleep 1; false"))
			b.cancelOnceThereIs(started)

			err := b.installByHand(installArgs{ReqVersion: "2.0.0", VersionConstraint: "2.0.0"})
			b.wantError(err, tc.want)
			if strings.Contains(err.Error(), "failed its verification") {
				t.Errorf("the error blames the version: %v", err)
			}
			if got := b.active(bgTool); got != tc.kept {
				t.Errorf("active version = %s, want %s", got, tc.kept)
			}
			// The user stopped the run, so there's only something to tell later
			// if the unverified version stayed.
			if n := b.notice(bgTool); (n != nil) != tc.first {
				t.Errorf("stored notice = %+v, want one: %v", n, tc.first)
			}
		})
	}
}

// Ctrl-C can end the verification command before tsuku itself notices it.
func TestFailedVerification_CancellationArrivesLate(t *testing.T) {
	grace := cancelGrace
	cancelGrace = 30 * time.Second // ends as soon as the cancellation arrives
	t.Cleanup(func() { cancelGrace = grace })

	b := newBgUpdate(t)
	ctx, cancel := context.WithCancel(globalCtx)
	t.Cleanup(cancel)
	globalCtx = ctx
	ended := filepath.Join(b.cfg.HomeDir, "ended")
	loader.CacheRecipe(bgTool, madeupUpdate("touch "+ended+"; false"))
	go func() {
		for ctx.Err() == nil {
			if _, err := os.Stat(ended); err == nil {
				time.Sleep(300 * time.Millisecond)
				cancel()
			}
			time.Sleep(10 * time.Millisecond)
		}
	}()

	err := b.installByHand(installArgs{ReqVersion: "2.0.0", VersionConstraint: "2.0.0"})
	b.wantError(err, "madeup 2.0.0 couldn't be verified because the run was canceled, and was removed; 1.0.0 is active again: ")
	if n := b.notice(bgTool); n != nil {
		t.Errorf("stored notice = %+v, want none", n)
	}
}

func TestAlreadyInstalled_ProjectInstallIsSilent(t *testing.T) {
	b := newBgUpdate(t)
	loader.CacheRecipe(bgTool, madeupRecipe("true"))
	if err := b.installByHand(installArgs{}); err != nil {
		t.Fatal(err)
	}
	b.setToolState(func(ts *install.ToolState) { ts.ActiveVersion = "1.0.0" })
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, ".tsuku.toml"), []byte("[tools]\n"+bgTool+" = \"\"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Chdir(dir)
	yes := installYes
	installYes = true
	t.Cleanup(func() { installYes = yes })

	got := runCommandOutcome(t, func() error {
		runProjectInstall(installCmd)
		return nil
	})
	if got.exited && got.exit != ExitSuccess || !strings.Contains(got.stdout, "Tools: "+bgTool) {
		t.Fatalf("outcome = %+v, want the project's tool handled", got)
	}
	if strings.Contains(got.stderr, "is active") {
		t.Errorf("the project install names the active version:\n%s", got.stderr)
	}
}

// The verification looks at the version just installed. Another one on disk
// must not decide about it.
func TestFailedVerification_Library(t *testing.T) {
	const lib = "madeuplib"
	for name, tc := range map[string]struct {
		oldFile, newFile string // what the version has as lib.so, if anything
		fails            bool
		reinstall        bool // the version was there before
	}{
		"new version broken":         {newFile: "not a library", fails: true},
		"reinstalled version broken": {newFile: "not a library", fails: true, reinstall: true},
		"old version broken":         {oldFile: "not a library"},
	} {
		t.Run(name, func(t *testing.T) {
			// Several times, because a map has no fixed order.
			for range 8 {
				b := newBgUpdate(t)
				mgr := install.New(b.cfg)
				old := filepath.Join(mgr.LibDir(lib, "1.0"), "lib")
				if err := os.MkdirAll(old, 0o755); err != nil {
					t.Fatal(err)
				}
				if tc.oldFile != "" {
					if err := os.WriteFile(filepath.Join(old, "lib.so"), []byte(tc.oldFile), 0o644); err != nil {
						t.Fatal(err)
					}
				}
				if err := mgr.GetState().UpdateLibrary(lib, "1.0", func(*install.LibraryVersionState) {}); err != nil {
					t.Fatal(err)
				}
				if tc.reinstall {
					if err := os.MkdirAll(mgr.LibDir(lib, "2.0"), 0o755); err != nil {
						t.Fatal(err)
					}
					if err := mgr.GetState().UpdateLibrary(lib, "2.0", func(*install.LibraryVersionState) {}); err != nil {
						t.Fatal(err)
					}
				}
				step := "mkdir -p {install_dir}/lib"
				if tc.newFile != "" {
					step += " && printf '" + tc.newFile + "' > {install_dir}/lib/lib.so"
				}
				loader.CacheRecipe(lib, &recipe.Recipe{
					Metadata: recipe.MetadataSection{Name: lib, Type: "library"},
					Steps:    []recipe.Step{{Action: "run_command", Params: map[string]any{"command": step}}},
					Version:  recipe.VersionSection{Source: "http_json", URL: "https://unused.invalid/", VersionPath: "version"},
				})

				err := installWithDependencies(installevents.WithSource(globalCtx, installevents.SourceManual), installArgs{
					Tool: lib, ReqVersion: "2.0", VersionConstraint: "2.0", IsExplicit: true, Reinstall: tc.reinstall, Reporter: &countingReporter{},
				}, map[string]bool{})
				n := b.notice(notices.LibraryNoticePrefix + lib)
				if tc.fails {
					if tc.reinstall {
						b.wantError(err, "is still installed in "+mgr.LibDir(lib, "2.0"), "tsuku install madeuplib@2.0 --reinstall")
					} else {
						b.wantError(err, "library madeuplib 2.0 failed its verification and was removed")
					}
					if n == nil || n.Error == "" {
						t.Errorf("stored notice = %+v, want the failure", n)
					}
				} else if err != nil || n == nil || n.Error != "" {
					t.Errorf("install = %v with notice %+v, want a success", err, n)
				}
				if there := mgr.IsLibraryInstalled(lib, "2.0"); there != (tc.reinstall || !tc.fails) {
					t.Errorf("2.0 there = %v", there)
				}
				if !mgr.IsLibraryInstalled(lib, "1.0") {
					t.Error("1.0 is gone")
				}
			}
		})
	}
}
