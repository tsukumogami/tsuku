package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/tsukumogami/tsuku/internal/install"
	"github.com/tsukumogami/tsuku/internal/notices"
	"github.com/tsukumogami/tsuku/internal/recipe"
)

// These tests install a version of a made-up tool that fails its verification,
// and look at what is left of it.

// A version that fails its verification must not replace the one that worked.
func TestFailedVerification_UpdateGoesBack(t *testing.T) {
	b := newBgUpdate(t)
	link := b.cfg.CurrentSymlink(bgTool)
	oldBinary := filepath.Join(b.cfg.ToolBinDir(bgTool, "1.0.0"), bgTool)
	if err := os.Symlink(oldBinary, link); err != nil {
		t.Fatal(err)
	}
	loader.CacheRecipe(bgTool, &recipe.Recipe{
		Metadata: recipe.MetadataSection{Name: bgTool, Binaries: []string{"bin/" + bgTool}},
		Steps:    []recipe.Step{{Action: "run_command", Params: map[string]any{"command": goodStep}}},
		Verify:   &recipe.VerifySection{Command: "echo wrong library; false"},
	})

	got := runCommandOutcome(t, func() error {
		updateCmd.Run(updateCmd, []string{bgTool})
		return nil
	})
	if !got.exited || got.exit != ExitInstallFailed {
		t.Errorf("update ended with exit code %d (exited: %v), want %d", got.exit, got.exited, ExitInstallFailed)
	}
	if !strings.Contains(got.stderr, "wrong library") {
		t.Errorf("update prints no reason for the failure:\n%s", got.stderr)
	}

	ts, err := install.New(b.cfg).GetToolState(bgTool)
	if err != nil || ts == nil {
		t.Fatalf("GetToolState = %v, %v", ts, err)
	}
	if ts.ActiveVersion != "1.0.0" {
		t.Errorf("The new version stays active: %q, want 1.0.0", ts.ActiveVersion)
	}
	if _, ok := ts.Versions["dev"]; ok {
		t.Error("the failed version is still recorded, so the next update stops at \"already installed\"")
	}
	if target, err := os.Readlink(link); err != nil || target != oldBinary {
		t.Errorf("the command points to %q (%v), want %q", target, err, oldBinary)
	}
	if n, _ := notices.ReadNotice(notices.NoticesDir(b.cfg.HomeDir), bgTool); n != nil && n.Error == "" {
		t.Errorf("tsuku stores the update as a success: %+v", n)
	}
}
