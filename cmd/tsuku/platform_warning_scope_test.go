package main

import (
	"testing"

	"github.com/tsukumogami/tsuku/internal/installevents"
	"github.com/tsukumogami/tsuku/internal/recipe"
)

// Only somebody who asked for the tool gets the warning.
func TestPlatformWarning_WhoGetsIt(t *testing.T) {
	for name, tc := range map[string]struct {
		args installArgs
		want int
	}{
		"somebody asked for the tool": {installArgs{IsExplicit: true}, 1},
		"a background update":         {installArgs{ReqVersion: "dev"}, 0},
		"a dependency":                {installArgs{Parent: "other", AsDependency: true}, 0},
		"a runtime dependency":        {installArgs{IsExplicit: true, AsDependency: true}, 0},
	} {
		t.Run(name, func(t *testing.T) {
			h := newLimitedHome(t)
			h.offer(excludeThisPlatform)
			reporter := &countingReporter{}
			tc.args.Tool, tc.args.Reporter = limitedTool, reporter
			if err := installWithDependencies(lifecycleCtx(), tc.args, map[string]bool{}); err != nil {
				t.Fatal(err)
			}
			got := ""
			for _, line := range reporter.Logs {
				got += line + "\n"
			}
			h.wantWarnings(got, tc.want)
		})
	}
}

func TestPlatformWarning_UpdateAll(t *testing.T) {
	h := newLimitedHome(t)
	h.offer(excludeThisPlatform)
	h.installed()
	orig := updateAll
	t.Cleanup(func() { updateAll = orig })
	updateAll = true

	got := runCommandOutcome(t, func() error {
		updateCmd.Run(updateCmd, nil)
		return nil
	})
	h.wantWarnings(got.stderr, 1)
	h.wantDone(got)
}

func TestPlatformWarning_Run(t *testing.T) {
	h := newLimitedHome(t)
	h.offer(excludeThisPlatform)

	got := runCommandOutcome(t, func() error {
		ctx := installevents.WithSource(lifecycleCtx(), installevents.SourceProjectAuto)
		return (&runInstaller{cfg: h.cfg, command: limitedTool}).Install(ctx, limitedTool, "")
	})
	if got.err != nil {
		t.Fatal(got.err)
	}
	h.wantWarnings(got.stderr, 1)
}

func TestPlatformWarning_Library(t *testing.T) {
	h := newLimitedHome(t)
	r := h.offer(excludeThisPlatform)
	r.Metadata.Type = recipe.RecipeTypeLibrary

	// Whether the library installs doesn't matter here.
	h.wantWarnings(h.install().stderr, 1)
}

// An update that stops because the tool's source changed tries nothing.
func TestPlatformWarning_NotForAStoppedUpdate(t *testing.T) {
	h := movedHarness(t)
	r, err := loader.Get(movedTool, recipe.LoaderOptions{})
	if err != nil {
		t.Fatal(err)
	}
	excludeThisPlatform(&r.Metadata)

	logs, err := h.installMoved(installArgs{IsExplicit: true})
	if err == nil {
		t.Fatal("the update didn't stop")
	}
	if len(logs) != 0 {
		t.Errorf("the stopped update printed %q", logs)
	}
}

// --dry-run refuses, as it did before, and adds no warning.
func TestPlatformWarning_DryRunStillRefuses(t *testing.T) {
	h := newLimitedHome(t)
	h.offer(excludeThisPlatform)
	orig := installDryRun
	t.Cleanup(func() { installDryRun = orig })
	installDryRun = true

	got := h.install()
	h.wantWarnings(got.stderr, 0)
	if got.exit != ExitInstallFailed {
		t.Errorf("exit code = %d, want %d\n%s", got.exit, ExitInstallFailed, got.stderr)
	}
}
