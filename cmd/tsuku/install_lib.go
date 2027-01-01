package main

import (
	"context"
	"fmt"
	"maps"
	"path/filepath"
	"runtime"
	"slices"

	"github.com/tsukumogami/tsuku/internal/actions"
	"github.com/tsukumogami/tsuku/internal/config"
	"github.com/tsukumogami/tsuku/internal/executor"
	"github.com/tsukumogami/tsuku/internal/install"
	"github.com/tsukumogami/tsuku/internal/progress"
	"github.com/tsukumogami/tsuku/internal/recipe"
	"github.com/tsukumogami/tsuku/internal/telemetry"
	"github.com/tsukumogami/tsuku/internal/validate"
	"github.com/tsukumogami/tsuku/internal/verify"
)

// warnMissingRunPaths checks the run paths of an installed library that stays
// as it is.
func warnMissingRunPaths(reporter progress.Reporter, mgr *install.Manager, r *recipe.Recipe, version string) {
	target := hostTarget()
	deps := actions.ResolveDependenciesForTarget(r, target.OS(), target)
	dir := mgr.LibDir(r.Metadata.Name, version)
	executor.WarnMissingRunPaths(reporter, filepath.Dir(dir), dir, r.Metadata.Name, version,
		r.Metadata.RuntimeDependencies, slices.Sorted(maps.Keys(deps.InstallTime)))
}

// installLibrary handles installation of library recipes
// Libraries are installed to $TSUKU_HOME/libs/{name}-{version}/ and track used_by
// Note: used_by tracking is handled by the caller after tool installation completes.
// The manager publishes the library's success, and the bus holds it until the
// library's own installation has ended (see newInstallBus).
//
// reinstall re-runs the install for a version that is already present. Both
// reuse checks below are skipped when it is set: `tsuku verify` tells the user
// to run `tsuku install <library> --reinstall` when a library's files no longer
// match their recorded checksums, and a flag that took either shortcut would
// answer that with "reusing" and change nothing.
func installLibrary(ctx context.Context, libName, reqVersion string, reinstall bool, mgr *install.Manager, telemetryClient *telemetry.Client, reporter progress.Reporter) error {
	// Load recipe
	r, err := loader.Get(libName, recipe.LoaderOptions{})
	if err != nil {
		return fmt.Errorf("library recipe not found: %w", err)
	}

	// Check if we can skip installation (reuse existing version)
	// For now, just check if any version is installed
	existingVersion := mgr.GetInstalledLibraryVersion(libName)
	if existingVersion != "" && reqVersion == "" && !reinstall {
		reporter.Status(fmt.Sprintf("Library %s@%s already installed, reusing", libName, existingVersion))
		warnMissingRunPaths(reporter, mgr, r, existingVersion)
		return nil
	}

	// Check and install dependencies
	if len(r.Metadata.Dependencies) > 0 {
		reporter.Status(fmt.Sprintf("Checking dependencies for %s...", libName))

		// Create a visited map for dependency resolution
		visited := make(map[string]bool)

		for _, dep := range linkOrder(r.Metadata.Dependencies, loadRecipe) {
			reporter.Status(fmt.Sprintf("Resolving dependency '%s'...", dep))
			// Install dependency (not explicit, parent is current library)
			if err := installWithDependencies(ctx, installArgs{
				Tool:            dep,
				Parent:          libName,
				Reporter:        reporter,
				TelemetryClient: telemetryClient,
				AsDependency:    true,
			}, visited); err != nil {
				return fmt.Errorf("failed to install dependency '%s': %w", dep, err)
			}
		}
	}

	// Create executor
	var exec *executor.Executor
	if reqVersion != "" {
		exec, err = executor.NewWithVersion(r, reqVersion)
	} else {
		exec, err = executor.New(r)
	}
	if err != nil {
		return fmt.Errorf("failed to create executor for library: %w", err)
	}
	defer exec.Cleanup()
	exec.SetReporter(reporter)

	// Set tools directory for finding other installed tools
	cfg, _ := config.DefaultConfig()
	exec.SetToolsDir(cfg.ToolsDir)
	exec.SetLibsDir(cfg.LibsDir)
	exec.SetAppsDir(cfg.AppsDir)
	exec.SetCurrentDir(cfg.CurrentDir)
	exec.SetDownloadCacheDir(cfg.DownloadCacheDir)
	exec.SetSkipCacheSecurityChecks(installSkipSecurity)
	exec.SetKeyCacheDir(cfg.KeyCacheDir)

	// Look up resolved dependency versions for variable expansion
	if len(r.Metadata.Dependencies) > 0 {
		resolvedDeps := actions.ResolvedDeps{
			InstallTime: make(map[string]string),
		}
		state, _ := mgr.GetState().Load()
		for _, depName := range r.Metadata.Dependencies {
			// First, check if it's a library (installed in libs/)
			if libVersion := mgr.GetInstalledLibraryVersion(depName); libVersion != "" {
				resolvedDeps.InstallTime[depName] = libVersion
				continue
			}
			// Otherwise, check if it's a tool (installed in tools/)
			if state != nil {
				if depState, exists := state.Installed[depName]; exists {
					if depState.ActiveVersion != "" {
						resolvedDeps.InstallTime[depName] = depState.ActiveVersion
					} else if depState.Version != "" {
						// Fall back to deprecated Version field for old state files
						resolvedDeps.InstallTime[depName] = depState.Version
					}
				}
			}
		}
		exec.SetResolvedDeps(resolvedDeps)
	}

	// Create downloader and cache for plan generation
	// Downloader enables Decompose to download files (e.g., GHCR bottles with auth)
	// DownloadCache persists downloads for reuse during plan execution
	var downloadCache *actions.DownloadCache
	var downloader actions.Downloader
	if cfg.DownloadCacheDir != "" {
		downloadCache = actions.NewDownloadCache(cfg.DownloadCacheDir)
		downloadCache.SetSkipSecurityChecks(installSkipSecurity)
		predownloader := validate.NewPreDownloader()
		downloader = validate.NewPreDownloaderAdapter(predownloader)
	}

	// Generate plan for library installation
	plan, err := exec.GeneratePlan(globalCtx, executor.PlanConfig{
		OS:            runtime.GOOS,
		Arch:          runtime.GOARCH,
		MacOSVersion:  executor.HostMacOSVersion(runtime.GOOS, runtime.GOARCH),
		RecipeSource:  "registry",
		Downloader:    downloader,
		DownloadCache: downloadCache,
		RecipeLoader:  loader,
	})
	if err != nil {
		return fmt.Errorf("failed to generate library plan: %w", explainDependencyFailure(err))
	}

	// Execute the plan
	planErr := exec.ExecutePlan(globalCtx, plan)

	// A library's own install-time dependencies are installed by the executor
	// the same way a tool's are, so they need the same record whether or not
	// the library itself got that far. This is not the library post-install
	// phase -- that gap is issue #2461 and is untouched here.
	recordDependencyInstalls(cfg, mgr, libName, exec.GetDependencyInstalls(), reporter.Warn)

	if planErr != nil {
		return fmt.Errorf("library installation failed: %w", planErr)
	}

	version := plan.Version

	// Check if this specific version is already installed
	if mgr.IsLibraryInstalled(libName, version) && !reinstall {
		reporter.Status(fmt.Sprintf("Library %s@%s already installed", libName, version))
		return nil
	}

	// Install to libs directory
	// Note: used_by tracking is handled by the caller (installWithDependencies) after
	// tool installation completes, since we need the tool's version for proper tracking
	opts := install.LibraryInstallOptions{}
	wasThere := mgr.IsLibraryInstalled(libName, version)

	if err := mgr.InstallLibrary(ctx, libName, version, exec.WorkDir(), opts); err != nil {
		return fmt.Errorf("failed to install library to permanent location: %w", err)
	}

	// Extract and store sonames for Tier 2 dependency validation
	// Errors are logged as warnings but do not fail installation
	libDir := mgr.LibDir(libName, version)
	sonames, sonameErr := verify.ExtractSonames(libDir)
	if sonameErr != nil {
		reporter.Warn("failed to extract sonames: %v", sonameErr)
	} else if len(sonames) > 0 {
		if err := mgr.GetState().SetLibrarySonames(libName, version, sonames); err != nil {
			reporter.Warn("failed to store sonames: %v", err)
		}
	}

	// Verify library installation (Tiers 1-3, skip Tier 4 integrity)
	reporter.Status("Verifying library...")

	if err := verifyInstalledLibrary(libName, version, cfg, mgr); err != nil {
		return failedLibrary(mgr, libName, version, wasThere, err)
	}

	// Send telemetry event
	if telemetryClient != nil {
		event := telemetry.NewInstallEvent(libName, "", version, true) // Libraries are always dependencies
		telemetryClient.Send(event)
	}

	reporter.Log("✅ %s@%s", libName, version)
	return nil
}

// verifyInstalledLibrary checks the version just installed, whatever other
// versions of the library there are.
func verifyInstalledLibrary(libName, version string, cfg *config.Config, mgr *install.Manager) error {
	state, err := mgr.GetState().Load()
	if err != nil {
		return fmt.Errorf("failed to load state for verification: %w", err)
	}

	installed, ok := state.Libs[libName][version]
	if !ok {
		return fmt.Errorf("library %s %s is not recorded as installed", libName, version)
	}

	verifyOpts := LibraryVerifyOptions{
		CheckIntegrity:           false, // Skip Tier 4 for post-install (opt-in via --integrity flag)
		SkipDlopen:               true,  // Skip Tier 3 dlopen testing for post-install (may conflict with system libs)
		SkipDependencyValidation: true,  // Skip Tier 2 dependency validation for post-install (may have false positives)
	}
	versions := map[string]install.LibraryVersionState{version: installed}
	if err := verifyTsukuManagedLibrary(libName, versions, state, cfg, verifyOpts); err != nil {
		return fmt.Errorf("library verification failed: %w", err)
	}
	return nil
}

// failedLibrary removes a library version that failed its verification, if this
// run installed it and nothing needs it, and returns the error to report.
func failedLibrary(mgr *install.Manager, libName, version string, wasThere bool, err error) error {
	if !wasThere {
		removed, removeErr := mgr.RemoveFailedLibrary(libName, version)
		if removed {
			return fmt.Errorf("library %s %s failed its verification and was removed: %w", libName, version, err)
		}
		if removeErr != nil {
			return fmt.Errorf("library %s %s failed its verification and couldn't be removed (%v): %w", libName, version, removeErr, err)
		}
	}
	// No command removes a library, so the message names the folder and the
	// command that repairs it.
	return fmt.Errorf("library %s %s failed its verification and is still installed in %s ('tsuku install %s@%s --reinstall' installs it again): %w",
		libName, version, mgr.LibDir(libName, version), libName, version, err)
}
