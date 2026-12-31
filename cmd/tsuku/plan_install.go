package main

import (
	"errors"
	"fmt"
	"os"

	"github.com/tsukumogami/tsuku/internal/actions"
	"github.com/tsukumogami/tsuku/internal/config"
	"github.com/tsukumogami/tsuku/internal/executor"
	"github.com/tsukumogami/tsuku/internal/install"
	"github.com/tsukumogami/tsuku/internal/installevents"
	"github.com/tsukumogami/tsuku/internal/recipe"
)

// runPlanBasedInstall installs a tool from an external plan file or stdin.
// It bypasses normal recipe evaluation and directly executes the provided plan.
func runPlanBasedInstall(planPath, toolName string) error {
	// Load plan from file or stdin
	plan, err := loadPlanFromSource(planPath)
	if err != nil {
		return err
	}

	// Validate plan (includes tool name check if provided)
	if err := validateExternalPlan(plan, toolName); err != nil {
		return err
	}

	// Use tool name from plan if not specified on command line
	effectiveToolName := toolName
	if effectiveToolName == "" {
		effectiveToolName = plan.Tool
	}

	// Initialize config and manager
	cfg, err := config.DefaultConfig()
	if err != nil {
		return fmt.Errorf("failed to load config: %w", err)
	}
	mgr := install.New(cfg)

	// Create minimal recipe for executor context.
	// The executor needs a recipe to set up paths, but the plan contains all actual steps.
	// Include RecipeType so actions can check if this is a library (needed for
	// directory mode verification exemption).
	minimalRecipe := &recipe.Recipe{
		Metadata: recipe.MetadataSection{
			Name: effectiveToolName,
			Type: plan.RecipeType,
		},
	}

	// Create executor with minimal recipe and plan's version
	exec, err := executor.NewWithVersion(minimalRecipe, plan.Version)
	if err != nil {
		return fmt.Errorf("failed to create executor: %w", err)
	}
	defer exec.Cleanup()

	// Set download cache directory for checksum verification
	exec.SetDownloadCacheDir(cfg.DownloadCacheDir)
	exec.SetSkipCacheSecurityChecks(installSkipSecurity)

	// Set key cache directory for PGP signature verification
	exec.SetKeyCacheDir(cfg.KeyCacheDir)

	// Set tools directory for finding other installed tools
	exec.SetToolsDir(cfg.ToolsDir)

	// Set libraries directory for rpath variable expansion
	exec.SetLibsDir(cfg.LibsDir)

	// Set apps directory for macOS .app bundles
	exec.SetAppsDir(cfg.AppsDir)

	// Set current directory for binary symlinks
	exec.SetCurrentDir(cfg.CurrentDir)

	printInfof("Installing %s@%s from plan...\n", effectiveToolName, plan.Version)

	warnf := func(format string, args ...interface{}) {
		printInfof("Warning: "+format+"\n", args...)
	}

	// Execute the plan
	if err := exec.ExecutePlan(globalCtx, plan); err != nil {
		recordDependencyInstalls(cfg, mgr, effectiveToolName, exec.GetDependencyInstalls(), warnf)
		// Handle ChecksumMismatchError specially - it has a user-friendly message
		var checksumErr *executor.ChecksumMismatchError
		if errors.As(err, &checksumErr) {
			fmt.Fprintf(os.Stderr, "\n%s\n", checksumErr.Error())
			return err
		}
		return fmt.Errorf("plan execution failed: %w", err)
	}

	// Every dependency in an external plan is installed by the executor itself
	// -- this path has no recipe loader to walk -- so this is where their state
	// entries and cleanup records come from. Outside the system-dependency
	// branch below on purpose: whether the plan turned out to be a
	// require_system stub says nothing about the dependencies installed on the
	// way to finding out.
	recordDependencyInstalls(cfg, mgr, effectiveToolName, exec.GetDependencyInstalls(), warnf)

	// Check if this is a system dependency recipe (only require_system steps)
	// System dependencies are validated but not tracked in state or installed
	isSystemDep := isSystemDependencyRecipe(plan)

	if !isSystemDep {
		// Prepare install options
		installOpts := install.DefaultInstallOptions()
		installOpts.Plan = executor.ToStoragePlan(plan)
		// Extract binary paths from install_binaries steps so the install manager
		// creates correctly named symlinks in tools/current/. Without this, the
		// fallback creates bin/<toolname>, which is wrong when the binary has a
		// different name (e.g., argo-cd installs argocd, golang installs go).
		installOpts.Binaries = executor.ExtractBinariesFromPlan(plan)
		if app := exec.GetAppResult(); app != nil {
			installOpts.AppPath = app.AppPath
			installOpts.ApplicationSymlink = app.ApplicationSymlink
		}
		installOpts.DesktopFiles = exec.GetDesktopFiles()

		// Like an ordinary install, start the tool through a wrapper that has
		// the tools it needs at run time on PATH.
		installOpts.RuntimeDependencies = planRuntimeDeps(plan, mgr, warnf)

		// Install to permanent location.
		// Plan-based installs are always user-initiated via `tsuku install --plan`, so tag
		// every event with SourceManual.
		installCtx := installevents.WithSource(globalCtx, installevents.SourceManual)
		if err := mgr.InstallWithOptions(installCtx, effectiveToolName, plan.Version, exec.WorkDir(), installOpts); err != nil {
			return fmt.Errorf("failed to install to permanent location: %w", err)
		}

		// Execute post-install phase (e.g., install_shell_init).
		// The ToolInstallDir must point to the final installed location so
		// source_command can find the tool's binary.
		exec.SetToolInstallDir(cfg.ToolDir(effectiveToolName, plan.Version))
		if err := exec.ExecutePhase(globalCtx, plan, "post-install"); err != nil {
			printInfof("Warning: post-install phase failed: %v\n", err)
		}

		// Record the cleanup actions post-install produced and refresh the
		// shell caches they touched.
		finishPostInstall(cfg, mgr, effectiveToolName, plan.Version, exec.GetCleanupActions(), warnf)

		// Update state to mark as explicit installation, with what the tool runs with
		err = mgr.GetState().UpdateTool(effectiveToolName, func(ts *install.ToolState) {
			ts.IsExplicit = true
			ts.RuntimeDependencies = mapKeys(installOpts.RuntimeDependencies)
		})
		if err != nil {
			printInfof("Warning: failed to update state: %v\n", err)
		}
		requireRuntimeDeps(mgr, effectiveToolName, installOpts.RuntimeDependencies, warnf)

		printInfo()
		printInfo("Installation successful!")
		printInfo()
		if !isToolPathConfigured(cfg) {
			printInfof("To use the installed tool, add this to your shell profile:\n")
			printInfof("  export PATH=\"%s:$PATH\"\n", cfg.CurrentDir)
		}
	} else {
		// System dependency validated successfully - no installation needed
		printInfo()
		printInfof("✓ %s is available on your system\n", effectiveToolName)
		printInfo()
		printInfo("Note: tsuku doesn't manage this dependency. It validated that it's installed.")
	}

	return nil
}

// planRuntimeDeps returns the tools and libraries that the tool of an external
// plan needs at run time, with their versions, as resolveRuntimeDeps does for a
// recipe: those the plan names, and otherwise those that the actions of its
// steps need, such as nodejs for npm_exec. The second kind is found in plans
// that name none, too. A library has no program to start, so it gets none.
func planRuntimeDeps(plan *executor.InstallationPlan, mgr *install.Manager, warnf warnFunc) map[string]string {
	if plan.RecipeType == recipe.RecipeTypeLibrary {
		return nil
	}
	r := &recipe.Recipe{Metadata: recipe.MetadataSection{
		Name:                plan.Tool,
		RuntimeDependencies: plan.RuntimeDependencies,
	}}
	for _, step := range plan.Steps {
		r.Steps = append(r.Steps, recipe.Step{Action: step.Action, Params: step.Params})
	}

	// The plan's own versions come first: another one may be the active version.
	// The tool's own dependency goes before one of the same name further down.
	planned := make(map[string]string)
	var collect func(deps []executor.DependencyPlan)
	collect = func(deps []executor.DependencyPlan) {
		for _, dep := range deps {
			collect(dep.Dependencies)
		}
		for _, dep := range deps {
			planned[dep.Tool] = dep.Version
		}
	}
	collect(plan.Dependencies)

	return runtimeDepVersions(actions.ResolveDependencies(r).Runtime, planned, mgr, warnf)
}

// requireRuntimeDeps records that tool needs deps, so that they aren't removed
// as orphans when another tool that needs them goes. recordDependencyInstalls
// does that only for those the plan installed, not for one that was there. A
// tool the user installed by name is never an orphan and gets no entry; a
// library has none.
func requireRuntimeDeps(mgr *install.Manager, tool string, deps map[string]string, warnf warnFunc) {
	for _, dep := range mapKeys(deps) {
		ts, err := mgr.GetToolState(dep)
		if err == nil && ts != nil && !ts.IsExplicit {
			err = mgr.GetState().AddRequiredBy(dep, tool)
		}
		if err != nil {
			warnf("failed to record that %s needs %s: %v", tool, dep, err)
		}
	}
}

// isSystemDependencyRecipe returns true if the plan only contains require_system steps.
// System dependency recipes validate that external tools are installed but don't
// actually install anything, so they shouldn't create state entries or directories.
func isSystemDependencyRecipe(plan *executor.InstallationPlan) bool {
	if len(plan.Steps) == 0 {
		return false
	}
	for _, step := range plan.Steps {
		if step.Action != "require_system" {
			return false
		}
	}
	return true
}
