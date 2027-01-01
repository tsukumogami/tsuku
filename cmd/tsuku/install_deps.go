package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"runtime"

	"github.com/tsukumogami/tsuku/internal/actions"
	"github.com/tsukumogami/tsuku/internal/config"
	"github.com/tsukumogami/tsuku/internal/executor"
	"github.com/tsukumogami/tsuku/internal/install"
	"github.com/tsukumogami/tsuku/internal/installevents"
	"github.com/tsukumogami/tsuku/internal/platform"
	"github.com/tsukumogami/tsuku/internal/progress"
	"github.com/tsukumogami/tsuku/internal/recipe"
	"github.com/tsukumogami/tsuku/internal/telemetry"
	"github.com/tsukumogami/tsuku/internal/toolsource"
	"github.com/tsukumogami/tsuku/internal/updates"
	"github.com/tsukumogami/tsuku/internal/validate"
)

// planRetrievalConfig configures the plan retrieval flow.
type planRetrievalConfig struct {
	Tool              string               // Tool name
	VersionConstraint string               // The version to install (e.g., "14.1.0", "", "@lts")
	Fresh             bool                 // If true, skip cache and regenerate plan
	OS                string               // Target OS (defaults to runtime.GOOS)
	Arch              string               // Target arch (defaults to runtime.GOARCH)
	DownloadCacheDir  string               // Directory for download cache (enables caching during Decompose)
	RecipeLoader      actions.RecipeLoader // Recipe loader for dependency resolution (enables self-contained plans)
	RequireEmbedded   bool                 // Require action dependencies to resolve from embedded registry

	// CachedPlanFits reports whether a stored plan still belongs to the
	// recipe. Nil accepts every plan.
	CachedPlanFits func(*install.Plan) bool

	// ChecksSignatures reports whether a stored plan was made with a check of
	// every signature that the recipes of the tool and its dependencies name.
	// Nil accepts every plan.
	ChecksSignatures func(*install.Plan) bool

	// Resolved, if set, receives the version that was looked up, also when no
	// plan is returned for it.
	Resolved *string

	// NothingToInstall reports whether the version that was looked up needs no
	// plan. Without a usable stored plan the result is then errNothingToInstall
	// instead of a new plan, whose making can download. Nil always makes one.
	NothingToInstall func(version string) bool
}

// errNothingToInstall says that no plan was made because none is needed.
var errNothingToInstall = errors.New("nothing to install")

// newPreDownloader makes the downloader a plan is made with. Tests replace it.
var newPreDownloader = validate.NewPreDownloader

// versionResolver abstracts version resolution for testing.
type versionResolver interface {
	ResolveVersion(ctx context.Context, constraint string) (string, error)
}

// planGenerator abstracts plan generation for testing.
type planGenerator interface {
	GeneratePlan(ctx context.Context, cfg executor.PlanConfig) (*executor.InstallationPlan, error)
}

// planCacheReader abstracts reading cached plans for testing.
type planCacheReader interface {
	GetCachedPlan(tool, version string) (*install.Plan, error)
}

// hostTarget is the target that a plan for this machine is made for. As there,
// the C library follows from the Linux family, and an unknown distribution has
// no family.
func hostTarget() platform.Target {
	var family, libc string
	if runtime.GOOS == "linux" {
		libc = platform.DetectLibc()
		if detected, err := platform.DetectFamily(); err == nil && detected != "" {
			family, libc = detected, platform.LibcForFamily(detected)
		}
	}
	return platform.NewTarget(runtime.GOOS+"/"+runtime.GOARCH, family, libc, platform.DetectGPU())
}

// signaturesIn returns the ChecksSignatures check for a tool's recipe.
func signaturesIn(ctx context.Context, r *recipe.Recipe, loader actions.RecipeLoader, target recipe.Matchable) func(*install.Plan) bool {
	return func(stored *install.Plan) bool {
		return executor.CarriesSignatures(r, target, stored.Steps) &&
			dependenciesCarrySignatures(ctx, loader, target, stored.Dependencies)
	}
}

// dependenciesCarrySignatures is executor.CarriesSignatures for the
// dependencies in a stored plan and theirs. A recipe that can't be loaded
// counts as one whose signature is missing, since nothing says otherwise. A
// dependency that has no recipe doesn't count. With --require-embedded a recipe
// that isn't found may still exist elsewhere.
func dependenciesCarrySignatures(ctx context.Context, loader actions.RecipeLoader, target recipe.Matchable, deps []install.PlanDependency) bool {
	for _, dep := range deps {
		r, err := loader.GetWithContext(ctx, dep.Tool, recipe.LoaderOptions{RequireEmbedded: installRequireEmbedded})
		hasNoRecipe := recipe.IsNotFound(err) && !installRequireEmbedded
		if !hasNoRecipe && (err != nil || !executor.CarriesSignatures(r, target, dep.Steps)) {
			return false
		}
		if !dependenciesCarrySignatures(ctx, loader, target, dep.Dependencies) {
			return false
		}
	}
	return true
}

// getOrGeneratePlan implements the two-phase plan retrieval flow:
// Phase 1 (resolution) always runs, then checks cache, then generates if needed.
// Returns a plan ready for ExecutePlan(), or errNothingToInstall without one
// when cfg.NothingToInstall says that none is needed.
func getOrGeneratePlan(
	ctx context.Context,
	exec *executor.Executor,
	stateMgr *install.StateManager,
	cfg planRetrievalConfig,
	reporter progress.Reporter,
) (*executor.InstallationPlan, error) {
	return getOrGeneratePlanWith(ctx, exec, exec, stateMgr, cfg, reporter)
}

// getOrGeneratePlanWith is the testable implementation that accepts interfaces.
func getOrGeneratePlanWith(
	ctx context.Context,
	resolver versionResolver,
	generator planGenerator,
	cacheReader planCacheReader,
	cfg planRetrievalConfig,
	reporter progress.Reporter,
) (*executor.InstallationPlan, error) {
	// Apply defaults
	targetOS := cfg.OS
	if targetOS == "" {
		targetOS = runtime.GOOS
	}
	targetArch := cfg.Arch
	if targetArch == "" {
		targetArch = runtime.GOARCH
	}

	// Phase 1: Version Resolution (ALWAYS runs)
	resolvedVersion, err := resolver.ResolveVersion(ctx, cfg.VersionConstraint)
	if err != nil {
		// Only a tool that has no version goes on without one.
		if !errors.Is(err, executor.ErrUnversioned) {
			return nil, fmt.Errorf("version resolution failed: %w", err)
		}
		reporter.Warn("%s", executor.UnversionedNotice(cfg.Tool))
		resolvedVersion = executor.DevVersion
	}
	if cfg.Resolved != nil {
		*cfg.Resolved = resolvedVersion
	}

	// Generate cache key from resolution output
	cacheKey := executor.CacheKeyFor(cfg.Tool, resolvedVersion, targetOS, targetArch)

	// Check cache (unless --fresh)
	if !cfg.Fresh {
		cachedPlan, err := cacheReader.GetCachedPlan(cfg.Tool, resolvedVersion)
		// A record below the current storage version was written by a
		// conversion that dropped the plan's dependencies, verify block, and
		// recipe type. Nil dependencies and a tool with no dependencies are
		// indistinguishable on disk, so the record cannot be trusted and the
		// plan is regenerated instead.
		if cachedPlan != nil && cachedPlan.StorageVersion < install.PlanStorageVersion {
			reporter.Status("Cached plan predates the current storage format, regenerating...")
			cachedPlan = nil
		}
		if cachedPlan != nil && cfg.ChecksSignatures != nil && !cfg.ChecksSignatures(cachedPlan) {
			reporter.Status("Cached plan doesn't fit the recipe, regenerating...")
			cachedPlan = nil
		}
		// The same version number can stand for another program once the
		// recipe's source has changed.
		if cachedPlan != nil && cfg.CachedPlanFits != nil && !cfg.CachedPlanFits(cachedPlan) {
			reporter.Status("Cached plan comes from another source, regenerating...")
			cachedPlan = nil
		}
		// An older tsuku could store a plan without a version for "dev".
		if cachedPlan != nil && cachedPlan.Version != resolvedVersion {
			reporter.Status("Cached plan is for another version, regenerating...")
			cachedPlan = nil
		}
		if err == nil && cachedPlan != nil {
			// Convert storage plan to executor plan for validation
			execPlan := executor.FromStoragePlan(cachedPlan)
			if execPlan != nil {
				if err := executor.ValidateCachedPlan(execPlan, cacheKey); err == nil {
					// An older tsuku stored the plan without them.
					if err := executor.NameSharedDependencies(ctx, execPlan, cfg.RecipeLoader, cfg.RequireEmbedded); err != nil && targetOS == "darwin" {
						reporter.Warn("a library that %s needs may lack a run path to another one: %v", cfg.Tool, err)
					}
					reporter.Status(fmt.Sprintf("Using cached plan for %s@%s", cfg.Tool, resolvedVersion))
					return execPlan, nil
				}
				reporter.Status("Cached plan invalid, regenerating...")
			}
		}
	}

	// Ctrl-C can be why no stored plan was usable: it isn't a success.
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if cfg.NothingToInstall != nil && cfg.NothingToInstall(resolvedVersion) {
		return nil, errNothingToInstall
	}

	// Generate fresh plan
	reporter.Status(fmt.Sprintf("Generating plan for %s@%s", cfg.Tool, resolvedVersion))

	// Create downloader and cache for plan generation
	// Downloader enables Decompose to download files (e.g., GHCR bottles with auth)
	// DownloadCache persists downloads for reuse during plan execution
	var downloadCache *actions.DownloadCache
	var downloader actions.Downloader
	if cfg.DownloadCacheDir != "" {
		downloadCache = actions.NewDownloadCache(cfg.DownloadCacheDir)
		downloader = validate.NewPreDownloaderAdapter(newPreDownloader())
	}

	plan, err := generator.GeneratePlan(ctx, executor.PlanConfig{
		OS:                 targetOS,
		Arch:               targetArch,
		MacOSVersion:       executor.HostMacOSVersion(targetOS, targetArch),
		RecipeSource:       "registry",
		Downloader:         downloader,
		DownloadCache:      downloadCache,
		RecipeLoader:       cfg.RecipeLoader,
		RequireEmbedded:    cfg.RequireEmbedded,
		Reporter:           reporter,
		AutoAcceptEvalDeps: true, // Auto-install eval-time dependencies during install
		OnEvalDepsNeeded: func(deps []string, autoAccept bool) error {
			return installEvalDeps(deps, autoAccept)
		},
	})
	return plan, explainDependencyFailure(err)
}

// installEvalDepsCallback returns a callback suitable for
// Executor.SetEvalDepsCallback that auto-installs missing eval-time
// dependencies during the install path.
func installEvalDepsCallback(deps []string, autoAccept bool) error {
	return installEvalDeps(deps, autoAccept)
}

// hiddenWithoutUpdates reports whether the tool is installed but hidden, and
// its recipe can't update it anymore.
func hiddenWithoutUpdates(cfg *config.Config, tool string) bool {
	if hidden, err := install.IsHidden(cfg, tool); err != nil || !hidden {
		return false
	}
	r, err := loader.Get(tool, recipe.LoaderOptions{})
	return err == nil && updates.NoMoreUpdates(r) != ""
}

// shouldInstallRuntimeDep reports whether depRecipe applies to the current
// runtime platform. A recipe with platform constraints (supported_os,
// supported_arch, unsupported_platforms, supported_libc) that exclude the
// current GOOS/GOARCH/libc must be skipped during the runtime_dependencies
// walk: its source-build steps may lack platform when-clauses and would
// fail with an unrelated error if the installer fell through to them.
//
// Returns true if depRecipe is nil so a missing recipe defers the decision
// to the recursive installWithDependencies call (which will surface the
// lookup error in its standard form). A retired recipe defers it too, so that
// the install is refused with the reason.
func shouldInstallRuntimeDep(depRecipe *recipe.Recipe) bool {
	if depRecipe == nil || depRecipe.Retired() {
		return true
	}
	return depRecipe.SupportsPlatformRuntime()
}

// installArgs carries the per-invocation inputs threaded through the
// install pipeline. Bundling these into a struct lets the recursive
// dependency walk derive child invocations via a copy-and-override
// pattern (`sub := args; sub.Tool = dep; ...`) instead of forwarding
// 10 positional parameters by hand. Request-scoped metadata that is
// orthogonal to a single install -- the cancellation context, the
// installevents.Source tag carried on ctx, and the visited-set used
// to detect cyclic dep walks -- is passed alongside `args`, not on it.
type installArgs struct {
	Tool              string
	ReqVersion        string
	VersionConstraint string
	IsExplicit        bool
	Parent            string
	Reporter          progress.Reporter
	TelemetryClient   *telemetry.Client

	// Reinstall re-runs the installation for a version that is already
	// installed, instead of reporting it as present and returning. It lives on
	// the args rather than being read from the --reinstall flag directly
	// because the dependency walk derives child invocations from this struct:
	// a package-level read would silently cascade the reinstall into every
	// dependency, and reinstall is scoped to the tool the user named.
	Reinstall bool

	// Notices collects the recipe notice of the tool being installed, once
	// its install has finished successfully. Like Reinstall it is scoped to
	// the tool the user named: the dependency walk clears it on every
	// sub-call. Nil means no notice is collected.
	Notices *installNotices

	// MaySwitchSource allows the install to replace a tool with the program
	// from its recipe's new source. Only 'tsuku install' sets it, for the
	// tools it was asked to install. Without it, an installed tool whose
	// recipe names another source now is left alone and a *toolsource.Held is
	// returned.
	MaySwitchSource bool

	// AsDependency marks a tool that is installed for another one. If its
	// source changed, the installed version stays and the install of the other
	// tool goes on.
	AsDependency bool

	// Inactive receives the version the install ended at, if that version is
	// already installed while another one is active. Nil if the caller doesn't
	// need it.
	Inactive *string

	// PinnedByProject marks a tool installed for a project's configuration.
	// There, another version being active is normal and not worth a word.
	PinnedByProject bool
}

// withInstallFlags applies the install command's package-level flags to a set
// of arguments. It exists so the flags reach the pipeline from one place: the
// install command builds installArgs at seven call sites, and a flag added to
// six of them is a flag that silently does nothing on the seventh.
//
// runInstall applies it; runInstallWithReporter does not. That is not an
// oversight -- only `tsuku update` and the auto-apply path call the borrowed-
// reporter entry point, and neither registers an install flag, so applying them
// there would read every value as false and claim a wiring that does not exist.
func withInstallFlags(args installArgs) installArgs {
	args.Reinstall = installReinstall
	return args
}

func runInstall(ctx context.Context, args installArgs) error {
	reporter := progress.NewTTYReporter(os.Stderr)
	defer func() {
		reporter.Stop()
		reporter.FlushDeferred()
	}()
	args.Reporter = reporter
	return installWithDependencies(ctx, withInstallFlags(args), make(map[string]bool))
}

// runInstallWithReporter runs the install flow using a caller-provided
// reporter. The caller owns the reporter lifecycle (Stop/FlushDeferred). Use
// this when the caller needs to emit a permanent outcome line via the same
// reporter after the install completes, so TTY spinner replacement works
// correctly without mixing output streams.
func runInstallWithReporter(ctx context.Context, args installArgs) error {
	return installWithDependencies(ctx, args, make(map[string]bool))
}

func installWithDependencies(ctx context.Context, args installArgs, visited map[string]bool) (err error) {
	toolName := args.Tool
	reqVersion := args.ReqVersion
	versionConstraint := args.VersionConstraint
	isExplicit := args.IsExplicit
	parent := args.Parent
	reporter := args.Reporter
	telemetryClient := args.TelemetryClient
	reinstall := args.Reinstall

	// Initialize manager for state updates. The event bus dispatches
	// lifecycle events to the notices and telemetry subscribers; src
	// tags every event so subscribers can distinguish manual / auto /
	// project-auto triggers.
	cfg, err := config.DefaultConfig()
	if err != nil {
		return fmt.Errorf("failed to load config: %w", err)
	}
	bus, finish := newInstallBus(ctx, cfg, telemetryClient, toolName)
	defer func() { err = finish(err) }()
	mgr := install.New(cfg, install.WithEventBus(bus))
	mgr.SetReporter(reporter)

	// If explicit install, check if tool is hidden and just expose it.
	//
	// Not when a version was asked for: exposing links whatever version the
	// entry already records, so taking this shortcut for `tsuku install foo@2`
	// while foo@1 sits there hidden would hand the user version 1 and report
	// success. Falling through installs the version they named.
	//
	// Not under --reinstall either. Exposing only creates symlinks; it never
	// touches the payload. Someone repairing a hidden tool's files would get
	// links to the same broken files and a success message.
	//
	// Nor when the recipe has nothing to offer for the tool anymore: a retired
	// one is refused below, and a library is installed beside the tool.
	if isExplicit && parent == "" && reqVersion == "" && versionConstraint == "" && !reinstall && !hiddenWithoutUpdates(cfg, toolName) {
		wasHidden, err := install.CheckAndExposeHidden(ctx, mgr, toolName)
		if err != nil {
			reporter.Warn("failed to check hidden status: %v", err)
		}
		if wasHidden {
			// Tool was hidden and is now exposed, we're done
			return nil
		}
	}

	// Check if already installed BEFORE checking for circular dependencies
	// This prevents false positives when multiple tools share a dependency
	//
	// State that can't be read ends the install. Going on would treat every
	// installed tool as new, and nothing would be compared with it.
	tools, err := mgr.List()
	if err != nil {
		return err
	}
	isInstalled := false
	for _, t := range tools {
		if t.Name == toolName {
			isInstalled = true
			break
		}
	}

	// The state from before this run's first write, for the way back.
	var before *install.ToolState
	if isInstalled && (isExplicit || reqVersion != "") {
		if before, err = mgr.GetToolState(toolName); err != nil {
			return fmt.Errorf("failed to read the state of %s: %w", toolName, err)
		}
	}

	if isInstalled {
		// Update state via semantic Manager methods.
		if err := recordInstallRelationship(mgr, toolName, parent, isExplicit); err != nil {
			reporter.Warn("failed to update state for %s: %v", toolName, err)
		}

		// If explicit update requested, we might want to proceed with re-installation
		// But for dependency check, we just return WITHOUT marking as visited
		// This allows shared dependencies to be recognized as already installed
		if !isExplicit && reqVersion == "" {
			setInstalledInIndex(toolName, true)
			return nil
		}
		// If it's an explicit install/update, we proceed
	}

	// Check for circular dependencies AFTER confirming tool isn't already installed
	// This ensures we only mark tools as visited when they're about to be processed
	if visited[toolName] {
		return fmt.Errorf("circular dependency detected: %s", toolName)
	}
	visited[toolName] = true

	// Load recipe
	r, err := loader.Get(toolName, recipe.LoaderOptions{})
	if err != nil && !recipe.IsNotFound(err) {
		loadErr := newRecipeLoadError(toolName, err)
		printError(loadErr)
		return loadErr
	}
	if err != nil {
		printError(err)
		fmt.Fprintf(os.Stderr, "\nTo create a recipe from a package ecosystem:\n")
		fmt.Fprintf(os.Stderr, "  tsuku create %s --from <ecosystem>\n", toolName)
		fmt.Fprintf(os.Stderr, "\nAvailable ecosystems: crates.io, rubygems, pypi, npm\n")
		if args.AsDependency {
			return &missingDependencyError{name: toolName, err: err}
		}
		return err
	}

	// A retired recipe installs nothing, whatever the version and whoever asks.
	// A version that is already installed stays as it is.
	if err := r.RetiredError(); err != nil {
		return err
	}

	// The recipe of an installed tool may have become a library's. Only
	// somebody who asks for it, or a tool that needs it, gets the library: for
	// an update it would be something else than what is installed.
	if isInstalled && r.IsLibrary() && !args.MaySwitchSource && !args.AsDependency {
		return noUpdatesFor(toolName, r)
	}

	// An update stops here when the recipe installs from another source than
	// the active version came from. This comes before anything that warns or
	// installs, so a stopped update leaves no trace of its own.
	recorded, err := mgr.GetToolState(toolName)
	if err != nil {
		return fmt.Errorf("failed to read the state of %s: %w", toolName, err)
	}
	var installedState *install.ToolState // nil if there is nothing to replace
	if isInstalled {
		installedState = recorded
	} else {
		// A hidden tool counts as not installed here, but it has a version to
		// go back to.
		before = recorded
	}
	// A library that another tool needs is the exception while only a tool of
	// that name is installed: it goes beside the tool and replaces nothing, and
	// without it the other tool would lack its library.
	addsLibrary := r.IsLibrary() && args.AsDependency && mgr.GetInstalledLibraryVersion(toolName) == ""
	if !args.MaySwitchSource && !addsLibrary {
		if held := toolsource.Check(ctx, toolName, installedState, r, versionConstraint); held != nil {
			return stopAtSource(held, args)
		}
	}

	change := toolsource.CompareRecipe(toolName, installedState, r)

	// Validate the recipe before attempting installation
	// This runs the same validation as `tsuku validate` to catch issues early
	validationResult := recipe.ValidateRecipe(r)

	// Check for shadowed dependencies (declared deps already inherited from actions)
	shadowed := actions.DetectShadowedDeps(r)
	for _, dep := range shadowed {
		msg := fmt.Sprintf("dependency '%s' is already inherited from action '%s' (remove this redundant declaration)",
			dep.Name, dep.Source)
		validationResult.Warnings = append(validationResult.Warnings, recipe.ValidationWarning{
			Field:   "dependencies",
			Message: msg,
		})
	}

	// Fail on validation errors
	if !validationResult.Valid {
		printError(fmt.Errorf("recipe validation failed for '%s'", toolName))
		for _, e := range validationResult.Errors {
			fmt.Fprintf(os.Stderr, "  - %s\n", e)
		}
		return fmt.Errorf("recipe validation failed")
	}

	// Show warnings (non-fatal)
	for _, w := range validationResult.Warnings {
		reporter.Warn("%s: %s", toolName, w)
	}

	// Say so when the recipe leaves out this platform, and go on: a recipe's
	// limits may be out of date, so the install may work. This comes before the
	// dependencies and the plan, which can download, so a tool that turns out to
	// be up to date gets the warning too. Only somebody who asked for this tool
	// is told, tsuku run included. Background updates and dependencies stay
	// silent. The line is printed with --quiet too. It uses Log because Warn
	// would put a second "warning: " in front.
	if isExplicit && !args.AsDependency && !r.SupportsPlatformRuntime() {
		unsupported := r.NewUnsupportedPlatformError()
		reporter.Log("Warning: recipe '%s' doesn't list %s as supported; trying anyway",
			unsupported.RecipeName, unsupported.Platform())
	}

	// Check if this is a library recipe
	if r.IsLibrary() {
		if err := installLibrary(ctx, toolName, reqVersion, reinstall, mgr, telemetryClient, reporter); err != nil {
			return err
		}
		if isInstalled && !args.AsDependency {
			reporter.Log("%s is a library now. The tool of that name stays installed too. To remove it, run: tsuku remove %s", toolName, toolName)
		}
		return nil
	}

	// Check and display system dependency instructions (for explicit installs only)
	// System deps are displayed before proceeding, allowing users to install them manually
	if isExplicit && !quietFlag && hasSystemDeps(r) {
		target, err := resolveTarget(installTargetFamily)
		if err != nil {
			return fmt.Errorf("failed to resolve target: %w", err)
		}

		if displaySystemDeps(r, target) {
			// System deps were displayed - exit without error
			// User should run the commands shown and try again
			return nil
		}
	}

	// Check and install dependencies
	if len(r.Metadata.Dependencies) > 0 {
		reporter.Status(fmt.Sprintf("Checking dependencies for %s...", toolName))

		for _, dep := range linkOrder(r.Metadata.Dependencies, loadRecipe) {
			reporter.Status(fmt.Sprintf("Resolving dependency '%s'...", dep))
			// Install dependency (not explicit, parent is current tool).
			// Dependencies don't have version constraints and are tracked
			// for telemetry. Construct the sub-call by copy-and-override on
			// the parent args rather than threading positional parameters.
			sub := args
			sub.Tool = dep
			sub.IsExplicit = false
			sub.Parent = toolName
			sub.ReqVersion = ""
			sub.VersionConstraint = ""
			// Reinstall is scoped to the tool the user named. A dependency that
			// is already installed stays as it is; one that is missing is
			// installed normally. Carrying the flag down would rewrite every
			// tree in the dependency graph for a repair aimed at one tool.
			sub.Reinstall = false
			// A dependency's notice is not shown; only the named tool's is.
			sub.Notices = nil
			sub.Inactive = nil
			// Nobody asked for the dependency by name.
			sub.MaySwitchSource = false
			sub.AsDependency = true
			if err := installWithDependencies(ctx, sub, visited); err != nil {
				return fmt.Errorf("failed to install dependency '%s': %w", dep, err)
			}
			// Cooperative cancellation: when ctx is canceled mid-walk, stop
			// before processing the next dep so we don't begin a fresh
			// install that will itself observe the cancellation later. The
			// recursive call above may have completed cleanly even with a
			// canceled ctx (e.g. the short-circuit path for an already-
			// installed tool); this check ensures we don't continue past it.
			if cerr := ctx.Err(); cerr != nil {
				return fmt.Errorf("install canceled: %w", cerr)
			}
		}
	}

	// Check and install runtime dependencies (these must be exposed, not hidden)
	// This happens AFTER package manager bootstrap so CheckAndExposeHidden can work
	if len(r.Metadata.RuntimeDependencies) > 0 {
		reporter.Status(fmt.Sprintf("Checking runtime dependencies for %s...", toolName))

		for _, dep := range linkOrder(r.Metadata.RuntimeDependencies, loadRecipe) {
			reporter.Status(fmt.Sprintf("Resolving runtime dependency '%s'...", dep))
			// Skip deps that don't apply to the current platform (e.g. a
			// darwin-only dep declared by a cross-platform recipe). The skip
			// is silent: the SONAME completeness scanner is the right surface
			// for warning when the binary's NEEDED list references a SONAME
			// that no platform-supported recipe ships.
			depRecipe, depErr := loader.Get(dep, recipe.LoaderOptions{})
			if depErr == nil && !shouldInstallRuntimeDep(depRecipe) {
				continue
			}
			// Install runtime dependency as explicit (exposed, not hidden).
			// No parent -- these are top-level explicit installs.
			sub := args
			sub.Tool = dep
			sub.IsExplicit = true
			sub.Parent = ""
			sub.ReqVersion = ""
			sub.VersionConstraint = ""
			// Same scoping as the install-time dependency loop above.
			sub.Reinstall = false
			sub.Notices = nil
			sub.Inactive = nil
			sub.MaySwitchSource = false
			sub.AsDependency = true
			if err := installWithDependencies(ctx, sub, visited); err != nil {
				return fmt.Errorf("failed to install runtime dependency '%s': %w", dep, err)
			}
			// Cooperative cancellation between iterations -- see the matching
			// check in the install-dependencies loop above.
			if cerr := ctx.Err(); cerr != nil {
				return fmt.Errorf("install canceled: %w", cerr)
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
		fmt.Fprintf(os.Stderr, "Failed to create executor: %v\n", err)
		return err
	}
	defer exec.Cleanup()

	// Auto-install eval-time deps during the install path. This is what
	// makes Executor.ResolveVersion (the cache-key step below) find a
	// version that fits the bundled python-standalone, which is installed
	// here if missing. The plan is then made for that version.
	exec.SetEvalDepsCallback(installEvalDepsCallback, true)

	// Set tools directory for finding other installed tools
	exec.SetToolsDir(cfg.ToolsDir)

	// Set libraries directory for finding installed libraries
	exec.SetLibsDir(cfg.LibsDir)

	// Set apps directory for macOS .app bundles
	exec.SetAppsDir(cfg.AppsDir)

	// Set current directory for binary symlinks
	exec.SetCurrentDir(cfg.CurrentDir)

	// Set download cache directory
	exec.SetDownloadCacheDir(cfg.DownloadCacheDir)
	exec.SetSkipCacheSecurityChecks(installSkipSecurity)

	// Set key cache directory for PGP signature verification
	exec.SetKeyCacheDir(cfg.KeyCacheDir)

	// Pass through --no-shell-init flag
	exec.SetNoShellInit(installNoShellInit)

	// Propagate the shared reporter to all execution contexts
	exec.SetReporter(reporter)

	// Look up resolved dependency versions for variable expansion
	// This mirrors the logic in installLibrary() for libraries
	if len(r.Metadata.Dependencies) > 0 || len(r.Metadata.RuntimeDependencies) > 0 {
		resolvedDeps := actions.ResolvedDeps{
			InstallTime: make(map[string]string),
		}
		for _, depName := range r.Metadata.Dependencies {
			// First, check if it's a library (installed in libs/)
			if libVersion := mgr.GetInstalledLibraryVersion(depName); libVersion != "" {
				resolvedDeps.InstallTime[depName] = libVersion
				continue
			}
			// Otherwise, check if it's a tool (installed in tools/)
			if toolState, err := mgr.GetState().GetToolState(depName); err == nil && toolState != nil {
				if toolState.ActiveVersion != "" {
					resolvedDeps.InstallTime[depName] = toolState.ActiveVersion
				} else if toolState.Version != "" {
					resolvedDeps.InstallTime[depName] = toolState.Version
				}
			}
		}
		// Carry the recipe's metadata-level runtime_dependencies through to
		// the execution context so the homebrew action's relocate phase
		// (RPATH chain) and wrapper-script PATH consumer can read the
		// author-declared list verbatim. The executor populates this from
		// the recipe metadata if we leave it empty here, but setting it at
		// the call site keeps the wiring explicit in the install flow.
		if len(r.Metadata.RuntimeDependencies) > 0 {
			resolvedDeps.RuntimeDependencies = append([]string{}, r.Metadata.RuntimeDependencies...)
		}
		exec.SetResolvedDeps(resolvedDeps)
	}

	// Get or generate installation plan (two-phase flow)
	planCfg := planRetrievalConfig{
		Tool:              toolName,
		VersionConstraint: reqVersion,
		Fresh:             installFresh,
		DownloadCacheDir:  cfg.DownloadCacheDir,
		RecipeLoader:      loader,
		RequireEmbedded:   installRequireEmbedded,
		CachedPlanFits: func(cached *install.Plan) bool {
			// The active version's own plan is replayed unless its source is
			// known to be another one.
			own := recorded != nil && cached.Version == recorded.ActiveVersion
			return toolsource.PlanFits(cached, r) || own && change.Verdict != toolsource.Changed
		},
	}
	planCfg.ChecksSignatures = signaturesIn(globalCtx, r, loader, hostTarget())
	// A version that is already installed ends at the short-circuit below, so it
	// gets no new plan. What goes past the short-circuit still gets one, and so
	// does a recipe whose source has changed or can be told only from a plan. A
	// source that can't be compared matters for another version than the active
	// one, as in switchSource.
	planCfg.NothingToInstall = func(version string) bool {
		devGivesWay := recorded != nil && recorded.ActiveVersion == executor.DevVersion && version != executor.DevVersion
		if reinstall || installFresh || devGivesWay || isHiddenTool(mgr, toolName) || !mgr.IsVersionInstalled(toolName, version) {
			return false
		}
		switch change.Verdict {
		case toolsource.Changed, toolsource.Deferred:
			return false
		case toolsource.Unknown:
			return version == change.Installed
		}
		return true
	}
	var planVersion string // stays empty if the version lookup fails
	planCfg.Resolved = &planVersion
	plan, err := getOrGeneratePlan(globalCtx, exec, mgr.GetState(), planCfg, reporter)
	nothingToInstall := errors.Is(err, errNothingToInstall) // there is no plan then
	if err != nil && !nothingToInstall {
		fmt.Fprintf(os.Stderr, "Failed to generate plan: %v\n", err)
		var depErr *actions.DependencyRecipeError
		if errors.As(err, &depErr) && mgr.IsVersionInstalled(toolName, planVersion) {
			fmt.Fprintf(os.Stderr, "%s@%s stays as it is. Try again once the recipe of %q can be loaded.\n",
				toolName, planVersion, depErr.Name)
		}
		return err
	}
	if plan != nil {
		planVersion = plan.Version
	}
	if nothingToInstall && change.Verdict == toolsource.Unknown {
		reporter.Warn("couldn't check whether the recipe for %s still installs from the same source", toolName)
	}

	// A recipe that learns its address from the version lookup can be compared
	// only now, with its plan.
	if change.Verdict == toolsource.Deferred {
		change = toolsource.ComparePlan(toolName, installedState, executor.ToStoragePlan(plan))
	}
	if change.Stops() && planVersion != change.Installed && !args.MaySwitchSource {
		return stopAtSource(toolsource.Hold(ctx, change, r, toolsource.Constraint(installedState, versionConstraint)), args)
	}
	if change.Stops() && args.MaySwitchSource {
		switched, again := switchSource(ctx, cfg, mgr, change, planVersion, r, args)
		if switched {
			setInstalledInIndex(toolName, true)
			return nil
		}
		reinstall = reinstall || again
	}

	// Short-circuit: if the resolved version is already installed, skip plan
	// execution entirely. This avoids re-downloading and re-extracting tools
	// that are already present (e.g., during idempotent `tsuku install -y`).
	//
	// A hidden entry is deliberately not short-circuited on. Its payload is on
	// disk but it has no symlinks, so reporting "already installed" would leave
	// the user without the command they just asked for. CheckAndExposeHidden
	// above already took the cheap path when the entry knew its own binaries;
	// reaching here means it did not, and a real install is the fix.
	//
	// --reinstall is the other way past this. It is what makes an existing
	// install able to pick up a fix: the plan runs again and the manager
	// replaces the tool directory, so files written by older code are rewritten
	// by the current code. `--force` doesn't reach that path, it only suppresses
	// security prompts, and `--fresh` only regenerates the plan.
	//
	// An active "dev" goes past it as well. It took the place of a version that
	// couldn't be looked up, so the version found now has to become active,
	// even when it's still on disk from before.
	if recorded != nil && recorded.ActiveVersion == executor.DevVersion && planVersion != executor.DevVersion {
		reinstall = true
	}
	if nothingToInstall || mgr.IsVersionInstalled(toolName, planVersion) && !isHiddenTool(mgr, toolName) && !reinstall {
		reporter.Status(fmt.Sprintf("%s@%s is already installed", toolName, planVersion))
		// Not for a project, which uses its own version whichever is active, nor
		// for a dependency. A background update does say it, in a notice: it is
		// the reason why the update changes nothing.
		forProject := args.PinnedByProject || installevents.SourceFromContext(ctx) == installevents.SourceProjectAuto
		if active := activeVersion(mgr, toolName); active != "" && active != planVersion && !forProject && !args.AsDependency {
			reporter.Warn("%s %s is installed, but %s is active. 'tsuku activate %s %s' switches to it.",
				toolName, planVersion, active, toolName, planVersion)
			if args.Inactive != nil {
				*args.Inactive = planVersion
			}
		}
		if err := recordInstallRelationship(mgr, toolName, parent, isExplicit); err != nil {
			reporter.Warn("failed to update state: %v", err)
		}
		setInstalledInIndex(toolName, true)
		return nil
	}

	// Disclose a recipe that pins no upstream checksum, for explicit installs
	// only. This sits after the already-installed short-circuit on purpose:
	// the note describes an integrity property of the download that is about
	// to happen, and on the no-op path there is no download -- the cached plan
	// is reused and nothing is hashed. Printed earlier it was a permanent line
	// narrating work that never ran, while the actual outcome ("already
	// installed") was a transient spinner message the terminal then cleared.
	if isExplicit && !quietFlag {
		if note := checksumDisclosureNote(r, toolName); note != "" {
			reporter.Log("%s", note)
		}
	}

	// Emit the install-start line now that the version is resolved from the plan.
	reporter.Status(fmt.Sprintf("Installing %s@%s", toolName, planVersion))

	// Execute the plan. The steps can already write outside the work directory.
	snapshot := mgr.SnapshotTool(toolName, before)
	snapshot.Parent = parent
	if err := exec.ExecutePlan(globalCtx, plan); err != nil {
		reporter.Log("❌ %s@%s", toolName, planVersion)
		recordDependencyInstalls(cfg, mgr, toolName, exec.GetDependencyInstalls(), reporter.Warn)
		// Handle ChecksumMismatchError specially - it has a user-friendly message
		var checksumErr *executor.ChecksumMismatchError
		if errors.As(err, &checksumErr) {
			fmt.Fprintf(os.Stderr, "\n%s\n", checksumErr.Error())
			return err
		}
		fmt.Fprintf(os.Stderr, "Installation failed: %v\n", err)
		return err
	}

	// Get version from plan (plan always has resolved version)
	version := plan.Version

	// Install to permanent location
	// cfg is already loaded
	// mgr is already initialized

	// Check if this is a system dependency recipe (only require_system steps)
	// System dependencies are validated but not managed by tsuku
	isSystemDep := isSystemDependencyPlan(plan)

	if !isSystemDep {
		// Snapshot what the version being replaced wrote outside its own tool
		// directory, before InstallWithOptions resets its VersionState. Only a
		// reinstall can reach this with a prior record under the same version
		// key -- every other path either short-circuits or writes a new key --
		// and without the snapshot a fragment the recipe has since stopped
		// writing would be orphaned: gone from state, still on disk, still
		// concatenated into the user's shell by the init cache.
		var priorCleanup []install.CleanupAction
		if reinstall {
			priorCleanup = recordedCleanupFor(mgr, toolName, version)
		}

		// Binaries to store in state: only those the steps for this
		// platform install.
		binaries := installBinaries(r, plan)
		installOpts := install.DefaultInstallOptions()
		installOpts.Binaries = binaries
		installOpts.RequestedVersion = versionConstraint // Record what user asked for ("17", "@lts", "")
		if app := exec.GetAppResult(); app != nil {
			installOpts.AppPath = app.AppPath
			installOpts.ApplicationSymlink = app.ApplicationSymlink
		}
		installOpts.DesktopFiles = exec.GetDesktopFiles()

		// Store the plan using canonical conversion
		installOpts.Plan = executor.ToStoragePlan(plan)

		// Resolve all dependencies using the central resolution algorithm
		resolvedDeps := actions.ResolveDependencies(r)

		// Resolve runtime dependencies for wrapper generation (with versions)
		runtimeDeps := resolveRuntimeDeps(r, mgr, reporter)
		if len(runtimeDeps) > 0 {
			installOpts.RuntimeDependencies = runtimeDeps
			reporter.Status(fmt.Sprintf("Runtime dependencies: %v", mapKeys(runtimeDeps)))
		}

		if err := mgr.InstallWithOptions(ctx, toolName, version, exec.WorkDir(), installOpts); err != nil {
			fmt.Fprintf(os.Stderr, "Failed to install to permanent location: %v\n", err)
			return err
		}
		setInstalledInIndex(toolName, true)

		// Execute post-install phase (e.g., install_shell_init).
		// The ToolInstallDir must point to the final installed location so
		// source_command can find the tool's binary.
		exec.SetToolInstallDir(cfg.ToolDir(toolName, version))
		if err := exec.ExecutePhase(globalCtx, plan, "post-install"); err != nil {
			// Post-install failures warn but don't block installation
			reporter.Warn("post-install phase failed: %v", err)
		}

		// Record the cleanup actions post-install produced and refresh the
		// shell caches they touched.
		finishPostInstall(cfg, mgr, toolName, version, exec.GetCleanupActions(), reporter.Warn)

		// Delete what the replaced install wrote outside the tool directory and
		// this one no longer writes. Recording comes first, so ExecuteStaleCleanup
		// reads the new record when it checks whether some other installed
		// version still claims the path.
		if reinstall {
			newCleanup := convertCleanupActions(exec.GetCleanupActions())
			if err := mgr.ExecuteStaleCleanup(install.StaleCleanupActions(priorCleanup, newCleanup)); err != nil {
				reporter.Warn("%v", err)
			}
		}

		// Update state with explicit flag, parent, and dependencies
		// via semantic Manager methods.
		if err := recordInstallRelationship(mgr, toolName, parent, isExplicit); err != nil {
			reporter.Warn("failed to update state: %v", err)
		}
		if err := mgr.SetInstallDependencies(toolName, mapKeys(resolvedDeps.InstallTime)); err != nil {
			reporter.Warn("failed to record install dependencies: %v", err)
		}
		if err := mgr.SetRuntimeDependencies(toolName, mapKeys(resolvedDeps.Runtime)); err != nil {
			reporter.Warn("failed to record runtime dependencies: %v", err)
		}
	}

	// Record the dependencies the executor installed itself. Outside the
	// system-dependency branch on purpose: whether the parent turned out to be
	// a require_system stub says nothing about the dependencies that were
	// installed on the way to finding out.
	recordDependencyInstalls(cfg, mgr, toolName, exec.GetDependencyInstalls(), reporter.Warn)

	// Update used_by for any library dependencies now that we know the tool version
	toolNameVersion := fmt.Sprintf("%s-%s", toolName, version)
	for _, dep := range r.Metadata.Dependencies {
		// Load dependency recipe to check if it's a library
		depRecipe, err := loader.Get(dep, recipe.LoaderOptions{})
		if err != nil {
			continue // Skip if recipe not found
		}
		if depRecipe.IsLibrary() {
			// Get installed library version
			libVersion := mgr.GetInstalledLibraryVersion(dep)
			if libVersion != "" {
				if err := mgr.AddLibraryUsedBy(dep, libVersion, toolNameVersion); err != nil {
					reporter.Warn("failed to update library state for %s: %v", dep, err)
				}
			}
		}
	}

	// Verify installation before reporting success
	// Skip verification for system dependencies (require_system only recipes)
	if !isSystemDep {
		if r.Verify != nil && r.Verify.Command != "" {
			reporter.Status(fmt.Sprintf("Verifying %s@%s", toolName, version))

			if err := verifyInstalled(r, toolName, cfg, mgr); err != nil {
				return stepBackFrom(snapshot, toolName, version, canceledMeanwhile(globalCtx), err)
			}
		} else {
			reporter.Log("Note: Recipe has no verify command, skipping verification")
		}
	}

	// Send telemetry event on successful installation
	if telemetryClient != nil {
		// isDependency is true when isExplicit is false (installed as a dependency)
		event := telemetry.NewInstallEvent(toolName, versionConstraint, version, !isExplicit)
		telemetryClient.Send(event)
	}

	if isSystemDep {
		reporter.Log("%s is available on your system", toolName)
		reporter.Log("Note: tsuku doesn't manage this dependency. It validated that it's installed.")
	} else {
		reporter.Log("✅ %s@%s", toolName, version)
		if isExplicit && parent == "" && !isToolPathConfigured(cfg) {
			reporter.DeferWarn("To use the installed tool, add this to your shell profile:\n  export PATH=\"%s:$PATH\"", cfg.CurrentDir)
		}
	}

	// The install finished: queue the recipe's notice for the command to
	// print last. Every earlier return -- a failure, the already-installed
	// short-circuit, exposing a hidden tool -- skips this.
	args.Notices.add(toolName, r)

	return nil
}

// activeVersion returns the tool's active version, or "" if it has none.
func activeVersion(mgr *install.Manager, toolName string) string {
	ts, err := mgr.GetToolState(toolName)
	if err != nil || ts == nil {
		return ""
	}
	return ts.ActiveVersion
}

// verifyInstalled runs the recipe's verification for the version just installed.
func verifyInstalled(r *recipe.Recipe, toolName string, cfg *config.Config, mgr *install.Manager) error {
	toolState, err := mgr.GetState().GetToolState(toolName)
	if err != nil {
		return fmt.Errorf("failed to get tool state for verification: %w", err)
	}
	if toolState == nil {
		return fmt.Errorf("%s is no longer recorded as installed", toolName)
	}

	// Load state for dependency validation
	state, err := mgr.GetState().Load()
	if err != nil {
		return fmt.Errorf("failed to load state for verification: %w", err)
	}

	// Verbose: false — post-install; sub-step output is noise during install flow.
	// The tsuku verify command passes Verbose: true to show full detail.
	opts := ToolVerifyOptions{Verbose: false, SkipPATHChecks: true, SkipDependencyValidation: true}
	return RunToolVerification(r, toolName, toolState, cfg, state, opts)
}

// resolveRuntimeDeps uses the new dependency resolution to get runtime dependencies
// and looks up their installed versions from state.
// Returns a map of dep name -> version for use in wrapper scripts.
func resolveRuntimeDeps(r *recipe.Recipe, mgr *install.Manager, reporter progress.Reporter) map[string]string {
	// Use the new dependency resolution algorithm
	return runtimeDepVersions(actions.ResolveDependencies(r).Runtime, nil, mgr, reporter.Warn)
}

// runtimeDepVersions returns the version of each runtime dependency in deps:
// the one in planned, or else the installed one. A dependency with neither is
// left out with a warning.
func runtimeDepVersions(deps, planned map[string]string, mgr *install.Manager, warnf warnFunc) map[string]string {
	if len(deps) == 0 {
		return nil
	}

	result := make(map[string]string)
	for depName := range deps {
		if version := planned[depName]; version != "" {
			result[depName] = version
			continue
		}
		// Check library state first (libraries are installed to $TSUKU_HOME/libs/)
		if libVersion := mgr.GetInstalledLibraryVersion(depName); libVersion != "" {
			result[depName] = libVersion
			continue
		}
		// Fall back to tool state (tools are installed to $TSUKU_HOME/tools/)
		toolState, err := mgr.GetState().GetToolState(depName)
		if err != nil || toolState == nil {
			// Dependency not installed - skip (shouldn't happen if install order is correct)
			warnf("runtime dependency %s not found in state", depName)
			continue
		}
		result[depName] = toolState.Version
	}

	return result
}

// isHiddenTool reports whether the tool is recorded as somebody's hidden
// dependency rather than something the user installed.
func isHiddenTool(mgr *install.Manager, toolName string) bool {
	ts, err := mgr.GetToolState(toolName)
	return err == nil && ts != nil && ts.IsHidden
}

// recordedCleanupFor returns the cleanup actions state currently records for
// one version of a tool -- the files that version wrote outside its own install
// directory. Returns nil when the tool or the version has no entry, which is
// the ordinary case for a first install.
func recordedCleanupFor(mgr *install.Manager, toolName, version string) []install.CleanupAction {
	ts, err := mgr.GetToolState(toolName)
	if err != nil || ts == nil {
		return nil
	}
	vs, ok := ts.Versions[version]
	if !ok {
		return nil
	}
	return vs.CleanupActions
}

// recordInstallRelationship records the explicit-install and required-by
// relationship for a tool via Manager's semantic methods. When isExplicit
// is true, MarkExplicit sets IsExplicit and, if parent is non-empty,
// appends parent to RequiredBy. When isExplicit is false but parent is
// non-empty, only the required-by edge is recorded via AddRequiredBy.
// Both branches are no-ops when there is nothing to record.
func recordInstallRelationship(mgr *install.Manager, toolName, parent string, isExplicit bool) error {
	if isExplicit {
		return mgr.MarkExplicit(toolName, parent)
	}
	if parent != "" {
		return mgr.GetState().AddRequiredBy(toolName, parent)
	}
	return nil
}

// mapKeys returns the keys of a map as a slice (for display)
func mapKeys(m map[string]string) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	return keys
}

// convertCleanupActions converts executor-level CleanupActions to state-level
// CleanupActions. The two types mirror each other but live in different packages.
func convertCleanupActions(execActions []actions.CleanupAction) []install.CleanupAction {
	result := make([]install.CleanupAction, len(execActions))
	for i, a := range execActions {
		result[i] = install.CleanupAction{
			Action:      a.Action,
			Path:        a.Path,
			ContentHash: a.ContentHash,
		}
	}
	return result
}

// isSystemDependencyPlan returns true if the plan only contains require_system steps.
// System dependency recipes validate that external tools are installed but don't
// actually install anything, so they shouldn't create state entries or directories.
func isSystemDependencyPlan(plan *executor.InstallationPlan) bool {
	if plan == nil || len(plan.Steps) == 0 {
		return false
	}
	for _, step := range plan.Steps {
		if step.Action != "require_system" {
			return false
		}
	}
	return true
}

// clearAndRecordInstallSuccess is a no-op kept for source compatibility
// with existing callers in install.go. With the install lifecycle event
// bus in place, Manager.Install publishes Installed/Updated on success
// and the notices subscriber writes a fresh notice that atomically
// overwrites any prior failure record — no separate clear step needed.
func clearAndRecordInstallSuccess(toolName string) {
	_ = toolName
}

// checksumDisclosureNote returns the note shown on an explicit install of a
// recipe that declares no upstream checksum, or "" when the recipe's
// verification needs no disclosure.
//
// The note describes the recipe, not the upstream project. ChecksumDynamic
// means the recipe names no checksum source; the upstream may well publish
// one that the recipe doesn't use, so the note must not claim otherwise.
func checksumDisclosureNote(r *recipe.Recipe, toolName string) string {
	switch r.GetChecksumVerification() {
	case recipe.ChecksumDynamic:
		// No upstream checksum to compare against: the plan pins whatever
		// the server served at generation time, which catches later
		// corruption but not a substitution made before we first looked.
		return fmt.Sprintf("Note: '%s' recipe declares no upstream checksum; integrity is pinned to the artifact fetched now.", toolName)
	default:
		// Ecosystem verification or an upstream-declared checksum -- silent.
		return ""
	}
}
