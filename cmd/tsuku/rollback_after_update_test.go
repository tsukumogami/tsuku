package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/tsukumogami/tsuku/internal/install"
	"github.com/tsukumogami/tsuku/internal/progress"
	"github.com/tsukumogami/tsuku/internal/recipe"
	"github.com/tsukumogami/tsuku/internal/updates"
)

// The version that the background update wants to install was installed by hand
// before. The background run then has nothing to install, but it still deletes
// old versions, and the one that `tsuku rollback` goes back to has to stay.
func TestRollbackVersion_SurvivesAnUpdateThatIsAlreadyActive(t *testing.T) {
	b := newBgUpdate(t)
	long := time.Now().Add(-365 * 24 * time.Hour)
	for _, v := range []string{"0.9.0", "1.0.0"} {
		bin := filepath.Join(b.cfg.ToolDir(bgTool, v), "bin")
		if err := os.MkdirAll(bin, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(bin, bgTool), []byte("#!/bin/sh\necho "+v+"\n"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(b.cfg.ToolDir(bgTool, v), long, long); err != nil {
			t.Fatal(err)
		}
	}
	err := install.New(b.cfg).GetState().UpdateTool(bgTool, func(ts *install.ToolState) {
		ts.Versions["0.9.0"] = install.VersionState{Binaries: []string{"bin/" + bgTool}}
	})
	if err != nil {
		t.Fatal(err)
	}
	loader.CacheRecipe(bgTool, &recipe.Recipe{
		Metadata: recipe.MetadataSection{Name: bgTool, Binaries: []string{"bin/" + bgTool}},
		// Never asked: both installations name their version.
		Version: recipe.VersionSection{Source: "http_json", URL: "https://tsuku-fixture.invalid/version.json", VersionPath: "version"},
		Steps: []recipe.Step{{Action: "run_command", Params: map[string]any{
			"command": "mkdir -p {install_dir}/bin && printf '#!/bin/sh\\necho 2.0.0\\n' > {install_dir}/bin/" + bgTool +
				" && chmod 0755 {install_dir}/bin/" + bgTool,
		}}},
		Verify: &recipe.VerifySection{Command: "true"},
	})

	cacheDir := updates.CacheDir(b.cfg.HomeDir)
	if err := os.MkdirAll(cacheDir, 0o755); err != nil {
		t.Fatal(err)
	}
	err = updates.WriteEntry(cacheDir, &updates.UpdateCheckEntry{
		Tool:            bgTool,
		ActiveVersion:   "1.0.0",
		LatestWithinPin: "2.0.0",
		CheckedAt:       time.Now(),
		ExpiresAt:       time.Now().Add(time.Hour),
	})
	if err != nil {
		t.Fatal(err)
	}

	byHand := runCommandOutcome(t, func() error {
		return runInstallWithReporter(globalCtx, installArgs{
			Tool:              bgTool,
			ReqVersion:        "2.0.0",
			VersionConstraint: "2.0.0",
			IsExplicit:        true,
			Reporter:          progress.NewTTYReporter(os.Stderr),
		})
	})
	if byHand.err != nil || b.active(bgTool) != "2.0.0" {
		t.Fatalf("installing 2.0.0 by hand: %v, active %s\n%s", byHand.err, b.active(bgTool), byHand.stderr)
	}
	if !b.waiting(bgTool) {
		t.Fatal("the entry for the background update is gone before it ran")
	}

	b.applyUpdates()
	if b.waiting(bgTool) {
		t.Fatal("the background update didn't take the entry")
	}
	if _, err := os.Stat(b.cfg.ToolDir(bgTool, "1.0.0")); err != nil {
		t.Errorf("The folder of 1.0.0 was deleted, and that's the version to roll back to: %v", err)
	}
	if _, err := os.Stat(b.cfg.ToolDir(bgTool, "0.9.0")); !os.IsNotExist(err) {
		t.Errorf("0.9.0 is past the retention period and nothing goes back to it, but it wasn't deleted: %v", err)
	}

	back := runCommandOutcome(t, func() error {
		rollbackCmd.Run(rollbackCmd, []string{bgTool})
		return nil
	})
	if back.err != nil {
		t.Fatalf("tsuku rollback: %v\n%s", back.err, back.stderr)
	}
	if v := b.active(bgTool); v != "1.0.0" {
		t.Errorf("%s is active after tsuku rollback, want 1.0.0", v)
	}
	out, err := exec.Command(filepath.Join(b.cfg.HomeDir, "tools", "current", bgTool)).CombinedOutput()
	if err != nil || strings.TrimSpace(string(out)) != "1.0.0" {
		t.Errorf("the tool answers %q, %v after tsuku rollback, want 1.0.0", out, err)
	}
}
