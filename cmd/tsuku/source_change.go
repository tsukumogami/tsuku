package main

import (
	"context"
	"fmt"
	"os"

	"github.com/tsukumogami/tsuku/internal/config"
	"github.com/tsukumogami/tsuku/internal/install"
	"github.com/tsukumogami/tsuku/internal/notices"
	"github.com/tsukumogami/tsuku/internal/recipe"
	"github.com/tsukumogami/tsuku/internal/toolsource"
	"github.com/tsukumogami/tsuku/internal/updates"
)

// stopAtSource ends an install that would replace a tool with a program from
// another source without anyone having asked for it. The caller gets the held
// update as an error and tells the person. A dependency keeps its installed
// version instead, so that the tool that needs it can go on.
func stopAtSource(held *toolsource.Held, args installArgs) error {
	if !args.AsDependency {
		return held
	}
	args.Reporter.Log("Keeping %s %s: %s", held.Tool, held.Installed, held.Reason())
	setInstalledInIndex(held.Tool, true)
	return nil
}

// switchSource handles an install by name of a tool whose source changed.
//
// done means there is nothing left to install: the version was still on disk
// from the new source and is active now. again means the version number is on
// disk but stands for another program, so the plan has to run and replace it.
func switchSource(ctx context.Context, cfg *config.Config, mgr *install.Manager, change toolsource.Comparison, version string, r *recipe.Recipe, args installArgs) (done, again bool) {
	reporter := args.Reporter
	if version == change.Installed && !args.Reinstall &&
		(change.Verdict == toolsource.Unknown || args.ReqVersion == version) {
		// The active version is what was asked for.
		return false, false
	}
	if change.Verdict == toolsource.Changed {
		reporter.Log("%s: switching from %s to %s", change.Tool, change.Was, change.Now)
	}

	ts, err := mgr.GetToolState(change.Tool)
	if err != nil || ts == nil {
		return false, false
	}
	onDisk, ok := ts.Versions[version]
	if !ok {
		return false, false
	}
	if version != change.Installed && !args.Reinstall && onDisk.Plan != nil && toolsource.PlanFits(onDisk.Plan, r) {
		err := mgr.Activate(ctx, change.Tool, version)
		if err == nil {
			if err := mgr.SetRequested(change.Tool, version, args.VersionConstraint); err != nil {
				reporter.Warn("failed to update state: %v", err)
			}
			updates.ClearSourceChange(mgr, notices.NoticesDir(cfg.HomeDir), change.Tool)
			reporter.Log("✅ %s@%s", change.Tool, version)
			return true, false
		}
		reporter.Warn("could not activate the installed %s %s, installing it again: %v", change.Tool, version, err)
	}
	return false, true
}

// heldUpdate compares an installed tool with the recipe that was loaded for
// it, and returns nil when the update may go on.
func heldUpdate(ctx context.Context, toolName string, state *install.State, r *recipe.Recipe) *toolsource.Held {
	if state == nil || r == nil {
		return nil
	}
	ts, ok := state.Installed[toolName]
	if !ok {
		return nil
	}
	return toolsource.Check(ctx, toolName, &ts, r, "")
}

// logHeld prints what a held update has to say.
func logHeld(log func(format string, args ...any), held *toolsource.Held) {
	for _, line := range held.Lines() {
		log("%s", line)
	}
}

// printStderrf prints one line on stderr.
func printStderrf(format string, args ...any) {
	fmt.Fprintf(os.Stderr, format+"\n", args...)
}
