package main

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/tsukumogami/tsuku/internal/install"
	"github.com/tsukumogami/tsuku/internal/installevents"
	"github.com/tsukumogami/tsuku/internal/recipe"
)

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
			if n := b.notice(bgTool); n == nil || n.Error == "" {
				t.Errorf("stored notice = %+v, want the failure", n)
			}
		})
	}
}

// The run is canceled while the new version is being verified. It goes back
// all the same, and the next run tries the update again.
func TestFailedVerification_CanceledBackgroundRun(t *testing.T) {
	b := newBgUpdate(t)
	b.addPending(bgTool, goodStep)
	started := filepath.Join(b.cfg.HomeDir, "started")
	loader.CacheRecipe(bgTool, madeupRecipe("touch "+started+"; sleep 1; false"))

	ctx, cancel := context.WithCancel(globalCtx)
	defer cancel()
	globalCtx = ctx
	go func() {
		for ctx.Err() == nil {
			if _, err := os.Stat(started); err == nil {
				cancel()
			}
			time.Sleep(10 * time.Millisecond)
		}
	}()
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
	loader.CacheRecipe(bgTool, madeupRecipe("true"))
	b.applyUpdates()
	if got := b.active(bgTool); got != "dev" {
		t.Errorf("active version after the next run = %s, want dev", got)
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
