package executor

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/tsukumogami/tsuku/internal/actions"
	"github.com/tsukumogami/tsuku/internal/log"
	"github.com/tsukumogami/tsuku/internal/platform"
	"github.com/tsukumogami/tsuku/internal/progress"
	"github.com/tsukumogami/tsuku/internal/recipe"
	"github.com/tsukumogami/tsuku/internal/version"
)

// Executor executes action-based recipes
type Executor struct {
	workDir                 string
	installDir              string
	downloadCacheDir        string // Download cache directory
	keyCacheDir             string // PGP key cache directory
	skipCacheSecurityChecks bool   // Skip symlink/permission checks on cache dir
	recipe                  *recipe.Recipe
	ctx                     *actions.ExecutionContext
	version                 string               // Resolved version
	reqVersion              string               // Requested version (optional)
	execPaths               []string             // Additional bin paths for execution (e.g., nodejs for npm tools)
	toolsDir                string               // Tools directory (~/.tsuku/tools/) for finding other installed tools
	libsDir                 string               // Libraries directory (~/.tsuku/libs/) for finding installed libraries
	appsDir                 string               // Applications directory (~/.tsuku/apps/) for macOS .app bundles
	currentDir              string               // Current symlinks directory (~/.tsuku/tools/current/) for binary symlinks
	resolvedDeps            actions.ResolvedDeps // Pre-resolved dependencies (from state manager)
	noShellInit             bool                 // Skip install_shell_init in post-install phase
	reporter                progress.Reporter    // Progress reporter propagated to all execution contexts

	// depInstalls records what each dependency this executor installed left
	// behind. It cannot live on e.ctx: ExecutePlan installs dependencies
	// before it assigns e.ctx, so anything written there would be discarded
	// by the assignment moments later.
	depInstalls []DependencyInstall

	// onEvalDepsNeeded installs missing eval-time dependencies. Set
	// once via SetEvalDepsCallback before version resolution runs.
	// When nil, version resolution skips the early eval-deps surface;
	// missing deps are detected later by resolveStep's per-step
	// CheckEvalDeps and surfaced as an error there.
	onEvalDepsNeeded   func(deps []string, autoAccept bool) error
	autoAcceptEvalDeps bool
}

// SetEvalDepsCallback installs a callback that ensures eval-time
// dependencies (like python-standalone for pipx_install recipes) are
// installed before version resolution constructs the version provider.
// Without this, the provider's Python-compatibility filter cannot probe
// the bundled Python on a fresh machine, and the install plan's cache
// key would be born from the unfiltered absolute-latest version.
func (e *Executor) SetEvalDepsCallback(fn func(deps []string, autoAccept bool) error, autoAccept bool) {
	e.onEvalDepsNeeded = fn
	e.autoAcceptEvalDeps = autoAccept
}

// New creates a new executor
func New(r *recipe.Recipe) (*Executor, error) {
	// Create temporary work directory
	workDir, err := os.MkdirTemp("", "action-validator-*")
	if err != nil {
		return nil, fmt.Errorf("failed to create work dir: %w", err)
	}

	// Create temporary install directory (use .install to avoid conflicts with archive contents)
	installDir := filepath.Join(workDir, ".install")
	if err := os.MkdirAll(installDir, 0755); err != nil {
		return nil, fmt.Errorf("failed to create install dir: %w", err)
	}

	return &Executor{
		workDir:    workDir,
		installDir: installDir,
		recipe:     r,
	}, nil
}

// NewWithVersion creates a new executor with a requested version
func NewWithVersion(r *recipe.Recipe, version string) (*Executor, error) {
	exec, err := New(r)
	if err != nil {
		return nil, err
	}
	exec.reqVersion = version
	return exec, nil
}

// SetDownloadCacheDir sets the download cache directory
func (e *Executor) SetDownloadCacheDir(dir string) {
	e.downloadCacheDir = dir
}

// SetKeyCacheDir sets the PGP key cache directory
func (e *Executor) SetKeyCacheDir(dir string) {
	e.keyCacheDir = dir
}

// SetSkipCacheSecurityChecks disables symlink/permission checks on the cache directory.
func (e *Executor) SetSkipCacheSecurityChecks(skip bool) {
	e.skipCacheSecurityChecks = skip
}

// resolveVersionWith attempts to resolve the latest version for the recipe using the given resolver.
//
// For pipx_install recipes, the executor first ensures python-standalone
// is installed (via the eval-deps callback set by SetEvalDepsCallback)
// and then probes its major.minor so PyPI's per-release requires_python
// filtering runs at the cache-key seam. See
// docs/designs/DESIGN-pipx-pypi-version-pinning.md.
func (e *Executor) resolveVersionWith(ctx context.Context, resolver *version.Resolver) (*version.VersionInfo, error) {
	pythonMajorMinor, err := e.resolvePipxPythonMajorMinor()
	if err != nil {
		return nil, err
	}

	factory := version.NewProviderFactory()
	provider, err := factory.ProviderFromRecipeForPipx(resolver, e.recipe, pythonMajorMinor)
	if err != nil {
		return nil, err
	}

	// Resolve version using boundary-aware resolution so that partial semver
	// constraints (e.g., "1.7", "2") match the highest version within that
	// prefix for providers that implement VersionLister.
	return version.ResolveWithinBoundary(ctx, provider, e.reqVersion)
}

// resolvePipxPythonMajorMinor returns the bundled Python's major.minor
// for pipx_install recipes, or "" for non-pipx recipes.
//
// For pipx recipes, this is the binding seam between the design's
// requirement (the cache-key version must be filtered against the
// Python that runs the install) and reality (python-standalone may
// not be installed yet on the user's machine). It runs in three steps:
//
//  1. Scan the recipe for pipx_install steps. If none, return "".
//  2. Surface the action's eval-deps. If python-standalone is missing
//     and a callback is set (via SetEvalDepsCallback), invoke it to
//     install it. Without the callback, return "" — the per-step
//     CheckEvalDeps in resolveStep will surface the missing dep to
//     the user later, but the cache key for this run will not be
//     Python-compat-filtered.
//  3. Probe the (now-installed) binary via getPythonVersion and
//     truncate to major.minor.
func (e *Executor) resolvePipxPythonMajorMinor() (string, error) {
	if e.recipe == nil {
		return "", nil
	}
	if !recipeHasPipxInstall(e.recipe) {
		return "", nil
	}

	// Surface eval-deps before the probe. This is what makes the
	// first-run install of a pipx recipe pick a Python-compatible
	// version.
	deps := actions.GetEvalDeps("pipx_install")
	if missing := actions.CheckEvalDeps(deps); len(missing) > 0 {
		if e.onEvalDepsNeeded == nil {
			// No callback wired (e.g., a caller path that hasn't
			// opted into auto-install). Fall through silently: the
			// per-step CheckEvalDeps will surface this to the user
			// later. The cache key for this run won't be filtered,
			// but resolveStep will still fail clearly.
			return "", nil
		}
		if err := e.onEvalDepsNeeded(missing, e.autoAcceptEvalDeps); err != nil {
			return "", fmt.Errorf("eval-time dependencies not satisfied: %w", err)
		}
	}

	pythonPath := actions.ResolvePythonStandalone()
	if pythonPath == "" {
		return "", nil
	}
	full, err := actions.GetPythonVersion(pythonPath)
	if err != nil {
		return "", nil
	}
	return truncatePythonMajorMinor(full), nil
}

// recipeHasPipxInstall reports whether the recipe contains any
// pipx_install steps.
func recipeHasPipxInstall(r *recipe.Recipe) bool {
	if r == nil {
		return false
	}
	for _, step := range r.Steps {
		if step.Action == "pipx_install" {
			return true
		}
	}
	return false
}

// truncatePythonMajorMinor returns the leading "X.Y" of a CPython
// version string. Falls back to the full string if the input is
// shorter than two dot-separated components.
func truncatePythonMajorMinor(full string) string {
	parts := strings.SplitN(full, ".", 3)
	if len(parts) < 2 {
		return full
	}
	return parts[0] + "." + parts[1]
}

// ResolveVersion resolves a version constraint to a concrete version string.
// This is Phase 1 of the two-phase installation model: version resolution runs
// before cache lookup to determine the cache key.
//
// If constraint is empty, resolves to the latest version.
// If constraint is specified, attempts to resolve that specific version.
// Returns the resolved version string (e.g., "14.1.0").
//
// For pipx_install recipes, this routes through the same Python-compat-aware
// path as resolveVersionWith so the cache key produced here matches the
// version the install plan will install. See
// docs/designs/DESIGN-pipx-pypi-version-pinning.md.
func (e *Executor) ResolveVersion(ctx context.Context, constraint string) (string, error) {
	pythonMajorMinor, err := e.resolvePipxPythonMajorMinor()
	if err != nil {
		return "", err
	}

	resolver := version.New()
	factory := version.NewProviderFactory()
	provider, err := factory.ProviderFromRecipeForPipx(resolver, e.recipe, pythonMajorMinor)
	if err != nil {
		return "", err
	}

	// Use boundary-aware resolution so that partial semver constraints
	// (e.g., "1.7", "2") match the highest version within that prefix
	// for providers that implement VersionLister.
	versionInfo, err := version.ResolveWithinBoundary(ctx, provider, constraint)
	if err != nil {
		return "", err
	}

	return versionInfo.Version, nil
}

// shouldExecute checks if a step should be executed based on 'when' conditions.
// Evaluates platform conditions (OS/arch) and package manager availability.
func (e *Executor) shouldExecute(when *recipe.WhenClause) bool {
	if when == nil || when.IsEmpty() {
		return true
	}

	// Check platform conditions (OS, arch, and GPU)
	// Note: At runtime, linux_family would be detected if needed
	target := recipe.NewMatchTarget(runtime.GOOS, runtime.GOARCH, "", "", platform.DetectGPU())
	if !when.Matches(target) {
		return false
	}

	// Check package_manager condition (stub - always true for validation)
	// In real implementation, would detect system package manager (brew, apt, etc.)
	if when.PackageManager != "" {
		return true
	}

	return true
}

// Cleanup removes temporary directories
func (e *Executor) Cleanup() {
	if e.workDir != "" {
		os.RemoveAll(e.workDir)
	}
}

// Version returns the resolved version
func (e *Executor) Version() string {
	return e.version
}

// WorkDir returns the work directory
func (e *Executor) WorkDir() string {
	return e.workDir
}

// SetExecPaths sets additional bin paths needed for execution (e.g., nodejs for npm tools)
func (e *Executor) SetExecPaths(paths []string) {
	e.execPaths = paths
}

// SetToolsDir sets the tools directory for finding other installed tools
func (e *Executor) SetToolsDir(dir string) {
	e.toolsDir = dir
}

// SetLibsDir sets the libraries directory for finding installed libraries
func (e *Executor) SetLibsDir(dir string) {
	e.libsDir = dir
}

// SetAppsDir sets the applications directory for macOS .app bundles
func (e *Executor) SetAppsDir(dir string) {
	e.appsDir = dir
}

// SetCurrentDir sets the current symlinks directory for binary symlinks
func (e *Executor) SetCurrentDir(dir string) {
	e.currentDir = dir
}

// SetResolvedDeps sets the pre-resolved dependency versions (from state manager).
// When dependencies are installed before generating the plan, the plan's Dependencies
// will be empty. Use this to pass the actual installed dependency versions so they
// can be used in variable expansion (e.g., {deps.openssl.version}).
func (e *Executor) SetResolvedDeps(deps actions.ResolvedDeps) {
	e.resolvedDeps = deps
}

// SetNoShellInit sets the flag to skip install_shell_init actions during
// post-install phase execution. When true, no shell.d files are written
// and no CleanupActions are recorded for shell init.
func (e *Executor) SetNoShellInit(skip bool) {
	e.noShellInit = skip
}

// SetReporter sets the progress reporter used for all execution contexts created
// by this executor, including dependency installation. The reporter is propagated
// to installSingleDependency so all steps share a single reporter instance.
func (e *Executor) SetReporter(r progress.Reporter) {
	e.reporter = r
}

// getReporter returns the executor's progress reporter, falling back to NoopReporter
// when none has been set.
func (e *Executor) getReporter() progress.Reporter {
	if e.reporter != nil {
		return e.reporter
	}
	return progress.NoopReporter{}
}

// SetToolInstallDir sets the ToolInstallDir on the execution context.
// This must be called after ExecutePlan and before ExecutePhase("post-install")
// so that post-install actions can find the installed tool's binary.
func (e *Executor) SetToolInstallDir(dir string) {
	if e.ctx != nil {
		e.ctx.ToolInstallDir = dir
	}
}

// GetCleanupActions returns the cleanup actions accumulated during phase execution.
// Returns nil if no cleanup actions were recorded or if the execution context
// is not initialized.
//
// Dependencies are not included. A dependency writes under its own name and its
// own version, so its files belong to its own state entry rather than to the
// tool that happened to pull it in -- see GetDependencyInstalls.
func (e *Executor) GetCleanupActions() []actions.CleanupAction {
	if e.ctx == nil {
		return nil
	}
	return e.ctx.CleanupActions
}

// GetAppResult returns what an app_bundle step installed outside the tool
// directory (the .app bundle and its ~/Applications symlink), or nil when the
// plan has no app_bundle step. The caller records it in state so removal can
// find those paths.
func (e *Executor) GetAppResult() *actions.AppBundleResult {
	if e.ctx == nil {
		return nil
	}
	result, _ := e.ctx.AppResult.(*actions.AppBundleResult)
	return result
}

// GetDesktopFiles returns the desktop entry and icon a desktop_entry step
// wrote under $XDG_DATA_HOME, or nil when the plan has none or it was skipped.
// The caller records them in state so removal can delete them.
func (e *Executor) GetDesktopFiles() []string {
	if e.ctx == nil {
		return nil
	}
	return e.ctx.DesktopFiles
}

// DependencyInstall describes one dependency this executor installed itself,
// through installSingleDependency rather than through the normal install path.
//
// The caller needs all of it to record the install: the tool and version name
// the state entry, RecipeType says whether the payload landed in
// $TSUKU_HOME/tools or $TSUKU_HOME/libs, CleanupActions lists what the
// dependency's steps wrote outside its own install directory, and Binaries
// names what the dependency provides.
//
// Binaries matters more than it looks. A dependency's state entry is hidden,
// and the only way out of hidden is ExposeHidden, which links exactly the
// binaries the entry records. An entry that records none is one `tsuku install
// <dep>` away from a dangling symlink.
type DependencyInstall struct {
	Tool           string
	Version        string
	RecipeType     string
	Binaries       []string
	CleanupActions []actions.CleanupAction
}

// GetDependencyInstalls returns one entry per dependency this executor
// installed. It is empty when every dependency was already present, which is
// the common case: the CLI installs a recipe's declared dependencies through
// the normal path before the plan runs, so only action-inherited dependencies
// and `tsuku install --plan` reach installSingleDependency.
func (e *Executor) GetDependencyInstalls() []DependencyInstall {
	return e.depInstalls
}

// expandVars replaces {var} placeholders in a string
func expandVars(s string, vars map[string]string) string {
	result := s
	for k, v := range vars {
		result = strings.ReplaceAll(result, "{"+k+"}", v)
	}
	return result
}

// DryRun shows what would be done without actually executing
func (e *Executor) DryRun(ctx context.Context) error {
	// Create version resolver
	resolver := version.New()

	// Resolve version from recipe steps
	versionInfo, err := e.resolveVersionWith(ctx, resolver)
	if err != nil {
		return fmt.Errorf("version resolution failed: %w", err)
	}

	// Store version
	e.version = versionInfo.Version

	// Print dry-run header
	fmt.Printf("Would install: %s@%s\n", e.recipe.Metadata.Name, versionInfo.Version)

	// Print dependencies
	if len(e.recipe.Metadata.Dependencies) > 0 {
		fmt.Printf("  Dependencies: %s\n", strings.Join(e.recipe.Metadata.Dependencies, ", "))
	} else {
		fmt.Printf("  Dependencies: (none)\n")
	}

	// Print actions
	fmt.Printf("  Actions:\n")

	stepNum := 0
	for _, step := range e.recipe.Steps {
		// Check conditional execution
		if !e.shouldExecute(step.When) {
			continue
		}

		stepNum++
		action := actions.Get(step.Action)
		var actionDesc string
		if action != nil {
			if d, ok := action.(actions.ActionDescriber); ok {
				actionDesc = d.StatusMessage(step.Params)
			}
		}
		if actionDesc != "" {
			fmt.Printf("    %d. %s: %s\n", stepNum, step.Action, actionDesc)
		} else {
			fmt.Printf("    %d. %s\n", stepNum, step.Action)
		}
	}

	// Print verification command
	if e.recipe.Verify != nil && e.recipe.Verify.Command != "" {
		fmt.Printf("  Verification: %s\n", e.recipe.Verify.Command)
	}

	return nil
}

// ExecutePlan executes an installation plan, verifying checksums for download steps.
// All downloads are verified against the checksums recorded in the plan.
// Returns ChecksumMismatchError if a download's checksum doesn't match the plan.
// Returns PlanValidationError if the plan contains invalid actions or missing checksums.
func (e *Executor) ExecutePlan(ctx context.Context, plan *InstallationPlan) error {
	// Validate plan before execution (ensures primitives-only, checksums present, etc.)
	if err := ValidatePlan(plan); err != nil {
		return fmt.Errorf("plan validation failed: %w", err)
	}

	// Validate platform compatibility
	if err := validatePlatform(plan); err != nil {
		return fmt.Errorf("platform validation failed: %w", err)
	}

	// Validate resource limits (dependency depth and count)
	if err := validateResourceLimits(plan); err != nil {
		return fmt.Errorf("resource limits exceeded: %w", err)
	}

	// Install dependencies first (depth-first, each in its own work directory)
	if err := e.installDependencies(ctx, plan.Dependencies, plan.Platform); err != nil {
		return fmt.Errorf("failed to install dependencies: %w", err)
	}

	// Now execute main tool's steps (original flattening approach but only for main tool)
	allSteps := plan.Steps

	// Store version for later use
	e.version = plan.Version

	// When executing from a plan file, the recipe may be nil or have empty Verify.
	// We always need to ensure recipe metadata (especially Type) is available
	// so that actions can check whether this is a library or tool.
	recipeForContext := e.recipe
	if recipeForContext == nil {
		// Always create a recipe context with at least the metadata from the plan
		recipeForContext = &recipe.Recipe{
			Metadata: recipe.MetadataSection{
				Name: plan.Tool,
				Type: plan.RecipeType,
			},
		}
		// Add verify info if available
		if plan.Verify != nil && plan.Verify.Command != "" {
			recipeForContext.Verify = &recipe.VerifySection{
				Command:  plan.Verify.Command,
				Pattern:  plan.Verify.Pattern,
				Patterns: plan.Verify.Patterns,
			}
		}
	} else if (recipeForContext.Verify == nil || recipeForContext.Verify.Command == "") && plan.Verify != nil && plan.Verify.Command != "" {
		// Recipe exists but has no verify, add from plan
		recipeForContext.Verify = &recipe.VerifySection{
			Command:  plan.Verify.Command,
			Pattern:  plan.Verify.Pattern,
			Patterns: plan.Verify.Patterns,
		}
	}

	// Build resolved dependencies: prefer pre-resolved deps (from state manager)
	// over plan deps. When dependencies are installed before plan generation,
	// plan.Dependencies will be empty but e.resolvedDeps will be populated.
	resolvedDeps := e.resolvedDeps
	if len(resolvedDeps.InstallTime) == 0 && len(resolvedDeps.Runtime) == 0 && len(resolvedDeps.RuntimeDependencies) == 0 {
		// Fall back to building from plan if no pre-resolved deps
		resolvedDeps = buildResolvedDepsFromPlan(plan.Dependencies)
	}

	// Always carry the recipe's metadata-level runtime_dependencies into
	// the execution context. The plan JSON does not encode this list, so
	// the resolver-driven path (e.resolvedDeps) and the plan-fallback path
	// both need to layer it back on from the recipe before downstream
	// consumers (wrapper PATH, RPATH chain) read it.
	if recipeForContext != nil && len(recipeForContext.Metadata.RuntimeDependencies) > 0 && len(resolvedDeps.RuntimeDependencies) == 0 {
		resolvedDeps.RuntimeDependencies = append([]string{}, recipeForContext.Metadata.RuntimeDependencies...)
	}

	// Create execution context from plan
	execCtx := &actions.ExecutionContext{
		Context:                 ctx,
		WorkDir:                 e.workDir,
		InstallDir:              e.installDir,
		ToolInstallDir:          "",
		ToolsDir:                e.toolsDir,
		LibsDir:                 e.libsDir,
		AppsDir:                 e.appsDir,
		CurrentDir:              e.currentDir,
		DownloadCacheDir:        e.downloadCacheDir,
		SkipCacheSecurityChecks: e.skipCacheSecurityChecks,
		KeyCacheDir:             e.keyCacheDir,
		Version:                 plan.Version,
		VersionTag:              plan.Version, // Plan doesn't track tag separately
		OS:                      plan.Platform.OS,
		Arch:                    plan.Platform.Arch,
		Recipe:                  recipeForContext,
		ExecPaths:               e.execPaths,
		Logger:                  log.Default(),
		Dependencies:            resolvedDeps,
		NoShellInit:             e.noShellInit,
		Reporter:                e.getReporter(),
	}
	e.ctx = execCtx

	// Validate all steps before execution (fail fast)
	for i, step := range allSteps {
		action := actions.Get(step.Action)
		if action == nil {
			return fmt.Errorf("step %d: unknown action '%s'", i+1, step.Action)
		}
		if result := actions.ValidateAction(step.Action, step.Params); result.HasErrors() {
			return fmt.Errorf("step %d (%s): %s", i+1, step.Action, result.ToError())
		}
	}

	// Execute the main tool's steps. Dependencies were installed above, each in
	// its own context, and their steps are not in this list.
	// Post-install steps are skipped here — they run after SetToolInstallDir
	// is called, via a separate ExecutePhase("post-install") call.
	for i, step := range allSteps {
		// Check for context cancellation
		if err := ctx.Err(); err != nil {
			return err
		}

		// Skip post-install steps — ToolInstallDir is not set yet.
		if StepPhase(step) != "install" {
			continue
		}

		// Get action
		action := actions.Get(step.Action)
		if action == nil {
			return fmt.Errorf("unknown action: %s", step.Action)
		}

		// Resolve a human-readable status message for the progress reporter.
		// Type-assert to ActionDescriber; fall back to the action name when
		// the interface is not implemented or StatusMessage returns "".
		var actionMsg string
		if d, ok := action.(actions.ActionDescriber); ok {
			actionMsg = d.StatusMessage(step.Params)
		}
		if actionMsg == "" {
			actionMsg = step.Action
		}
		execCtx.GetReporter().Status(actionMsg)

		// For download steps with checksums, verify after download
		if step.Action == "download" && step.Checksum != "" {
			if err := e.executeDownloadWithVerification(ctx, execCtx, step, plan); err != nil {
				return fmt.Errorf("step %d (%s) failed: %w", i+1, step.Action, err)
			}
		} else {
			// Execute (validation already done upfront)
			if err := action.Execute(execCtx, step.Params); err != nil {
				return fmt.Errorf("step %d (%s) failed: %w", i+1, step.Action, err)
			}
		}

		// After install_binaries completes, add the bin directory to ExecPaths
		// so subsequent steps (like npm_exec) can find the installed binaries
		if step.Action == "install_binaries" {
			binDir := filepath.Join(execCtx.InstallDir, "bin")
			if _, err := os.Stat(binDir); err != nil {
				e.getReporter().Warn("bin dir %s does not exist: %v", binDir, err)
			} else {
				execCtx.ExecPaths = append(execCtx.ExecPaths, binDir)
			}
		}
	}

	return nil
}

// StepPhase returns the effective phase of a ResolvedStep.
//
// A phase named by the recipe wins. Otherwise the action decides: most run in
// "install", but an action implementing actions.PhaseDeclarer can ask for a
// later phase because it needs state the install phase cannot provide. The
// lookup goes through the action registry rather than the stored plan, so plans
// written before an action started declaring a phase still route correctly.
func StepPhase(step ResolvedStep) string {
	if step.Phase == "" {
		return actions.DefaultPhase(step.Action)
	}
	return step.Phase
}

// ExecutePhase executes only the steps matching the given phase from an installation plan.
// Steps with an empty Phase field fall back to their action's default (see StepPhase),
// which is "install" for all but a few actions.
// The execution context (e.ctx) must already be set up by a prior call to ExecutePlan.
func (e *Executor) ExecutePhase(ctx context.Context, plan *InstallationPlan, phase string) error {
	if e.ctx == nil {
		return fmt.Errorf("execution context not initialized; call ExecutePlan first")
	}

	// Filter steps by phase
	var phaseSteps []ResolvedStep
	for _, step := range plan.Steps {
		if StepPhase(step) == phase {
			phaseSteps = append(phaseSteps, step)
		}
	}

	if len(phaseSteps) == 0 {
		return nil
	}

	for i, step := range phaseSteps {
		if err := ctx.Err(); err != nil {
			return err
		}

		action := actions.Get(step.Action)
		if action == nil {
			return fmt.Errorf("unknown action: %s", step.Action)
		}

		var actionMsg string
		if d, ok := action.(actions.ActionDescriber); ok {
			actionMsg = d.StatusMessage(step.Params)
		}
		if actionMsg == "" {
			actionMsg = step.Action
		}
		e.ctx.GetReporter().Status(actionMsg)

		if err := action.Execute(e.ctx, step.Params); err != nil {
			return fmt.Errorf("phase %q step %d (%s) failed: %w", phase, i+1, step.Action, err)
		}
	}

	return nil
}

// executeDownloadWithVerification downloads a file and verifies its checksum against the plan.
func (e *Executor) executeDownloadWithVerification(
	ctx context.Context,
	execCtx *actions.ExecutionContext,
	step ResolvedStep,
	plan *InstallationPlan,
) error {
	// Execute the download action (validation already done upfront)
	action := actions.Get("download")
	if err := action.Execute(execCtx, step.Params); err != nil {
		return err
	}

	// Determine the destination file path
	destPath := e.resolveDownloadDest(step, execCtx)

	// Compute checksum of downloaded file
	actualChecksum, err := computeFileChecksum(destPath)
	if err != nil {
		return fmt.Errorf("failed to compute checksum: %w", err)
	}

	// Verify checksum matches plan
	expectedChecksum := strings.ToLower(strings.TrimSpace(step.Checksum))
	// Strip algorithm prefix if present (e.g., "sha256:abc123" -> "abc123")
	if idx := strings.Index(expectedChecksum, ":"); idx != -1 {
		expectedChecksum = expectedChecksum[idx+1:]
	}
	if actualChecksum != expectedChecksum {
		return &ChecksumMismatchError{
			Tool:             plan.Tool,
			Version:          plan.Version,
			URL:              step.URL,
			ExpectedChecksum: expectedChecksum,
			ActualChecksum:   actualChecksum,
		}
	}

	return nil
}

// resolveDownloadDest determines the destination file path for a download step.
func (e *Executor) resolveDownloadDest(step ResolvedStep, execCtx *actions.ExecutionContext) string {
	// Check for explicit dest in params
	if dest, ok := step.Params["dest"].(string); ok && dest != "" {
		return filepath.Join(execCtx.WorkDir, dest)
	}

	// Fall back to basename of URL
	if step.URL != "" {
		dest := filepath.Base(step.URL)
		// Remove query parameters if present
		if idx := strings.Index(dest, "?"); idx != -1 {
			dest = dest[:idx]
		}
		return filepath.Join(execCtx.WorkDir, dest)
	}

	// Last resort: check url param
	if url, ok := step.Params["url"].(string); ok {
		dest := filepath.Base(url)
		if idx := strings.Index(dest, "?"); idx != -1 {
			dest = dest[:idx]
		}
		return filepath.Join(execCtx.WorkDir, dest)
	}

	return ""
}

// computeFileChecksum computes the SHA256 checksum of a file.
func computeFileChecksum(path string) (string, error) {
	file, err := os.Open(path)
	if err != nil {
		return "", fmt.Errorf("failed to open file: %w", err)
	}
	defer file.Close()

	h := sha256.New()
	if _, err := io.Copy(h, file); err != nil {
		return "", fmt.Errorf("failed to hash file: %w", err)
	}

	return hex.EncodeToString(h.Sum(nil)), nil
}

// countDependencySteps counts total steps in all dependencies recursively.
func countDependencySteps(deps []DependencyPlan) int {
	count := 0
	for _, dep := range deps {
		count += len(dep.Steps)
		count += countDependencySteps(dep.Dependencies)
	}
	return count
}

// installDependencies installs all dependencies in depth-first order.
// Each dependency is installed in its own work directory and copied to the final location.
func (e *Executor) installDependencies(ctx context.Context, deps []DependencyPlan, platform Platform) error {
	for _, dep := range deps {
		// First install nested dependencies (depth-first)
		if err := e.installDependencies(ctx, dep.Dependencies, platform); err != nil {
			return err
		}

		// Then install this dependency
		if err := e.installSingleDependency(ctx, &dep, platform); err != nil {
			e.getReporter().Log("❌ %s@%s", dep.Tool, dep.Version)
			return fmt.Errorf("failed to install dependency %s: %w", dep.Tool, err)
		}
	}
	return nil
}

// installSingleDependency installs a single dependency to its final location.
func (e *Executor) installSingleDependency(ctx context.Context, dep *DependencyPlan, platform Platform) error {
	// Determine final destination based on recipe type (check before installation)
	var finalDir string
	if dep.RecipeType == "library" {
		// Libraries go to $TSUKU_HOME/libs/{name}-{version}/
		tsukuHome := filepath.Dir(e.toolsDir)
		libsDir := filepath.Join(tsukuHome, "libs")
		finalDir = filepath.Join(libsDir, fmt.Sprintf("%s-%s", dep.Tool, dep.Version))
	} else {
		// Tools go to $TSUKU_HOME/tools/{name}-{version}/
		finalDir = filepath.Join(e.toolsDir, fmt.Sprintf("%s-%s", dep.Tool, dep.Version))
	}

	// Skip if already installed (deduplication)
	if _, err := os.Stat(finalDir); err == nil {
		e.getReporter().Status(fmt.Sprintf("Skipping dependency: %s@%s (already installed)", dep.Tool, dep.Version))

		// Still add bin directory to exec paths for tools (needed for subsequent steps)
		if dep.RecipeType != "library" {
			binDir := filepath.Join(finalDir, "bin")
			if _, err := os.Stat(binDir); err == nil {
				e.execPaths = append(e.execPaths, binDir)
			}
		}

		return nil
	}

	e.getReporter().Status(fmt.Sprintf("Installing %s@%s", dep.Tool, dep.Version))

	// Create temporary work directory for this dependency
	depWorkDir, err := os.MkdirTemp("", fmt.Sprintf("dep-%s-*", dep.Tool))
	if err != nil {
		return fmt.Errorf("failed to create work dir: %w", err)
	}
	defer os.RemoveAll(depWorkDir)

	// Create install directory within work directory
	depInstallDir := filepath.Join(depWorkDir, ".install")
	if err := os.MkdirAll(depInstallDir, 0755); err != nil {
		return fmt.Errorf("failed to create install dir: %w", err)
	}

	// Build recipe with verify section if available
	depRecipe := &recipe.Recipe{
		Metadata: recipe.MetadataSection{
			Name: dep.Tool,
			Type: dep.RecipeType,
		},
	}
	if dep.Verify != nil {
		depRecipe.Verify = &recipe.VerifySection{
			Command:    dep.Verify.Command,
			Pattern:    dep.Verify.Pattern,
			Patterns:   dep.Verify.Patterns,
			Additional: recipeAdditionalVerify(dep.Verify.Additional),
		}
	}

	// Build resolved deps from the plan's nested dependencies
	// This uses actual resolved versions (e.g., "3.6.0") rather than
	// constraints from recipe parsing (e.g., "latest")
	depResolvedDeps := buildResolvedDepsFromPlan(dep.Dependencies)

	// Create execution context for this dependency.
	//
	// ToolInstallDir stays empty for the install phase, the same as it does in
	// ExecutePlan: the dependency has not reached finalDir yet. It is filled in
	// after the copy, before the post-install phase runs.
	execCtx := &actions.ExecutionContext{
		Context:                 ctx,
		WorkDir:                 depWorkDir,
		InstallDir:              depInstallDir,
		ToolInstallDir:          "",
		ToolsDir:                e.toolsDir,
		LibsDir:                 e.libsDir,
		AppsDir:                 e.appsDir,
		CurrentDir:              e.currentDir,
		DownloadCacheDir:        e.downloadCacheDir,
		SkipCacheSecurityChecks: e.skipCacheSecurityChecks,
		KeyCacheDir:             e.keyCacheDir,
		Version:                 dep.Version,
		VersionTag:              dep.Version,
		OS:                      platform.OS,
		Arch:                    platform.Arch,
		Recipe:                  depRecipe,
		ExecPaths:               e.execPaths,
		Logger:                  log.Default(),
		Dependencies:            depResolvedDeps,
		NoShellInit:             e.noShellInit,
		Reporter:                e.getReporter(),
	}

	// Hand the dependency's cleanup actions to the caller on every exit, not
	// only the successful one. They describe files outside finalDir -- shell.d
	// fragments, mostly -- that are already written by the time a later step
	// fails, and the os.Stat(finalDir) dedup above means a retry will not run
	// these steps again to re-record them. Dropping them on the error path is
	// the same permanent orphan as dropping them altogether.
	//
	// Nothing is recorded when the dependency left nothing behind: no payload
	// at its permanent path and no files written outside it.
	defer func() {
		_, payloadLanded := os.Stat(finalDir)
		if payloadLanded != nil && len(execCtx.CleanupActions) == 0 {
			return
		}
		e.depInstalls = append(e.depInstalls, DependencyInstall{
			Tool:           dep.Tool,
			Version:        dep.Version,
			RecipeType:     dep.RecipeType,
			Binaries:       ExtractBinariesFromSteps(dep.Steps),
			CleanupActions: execCtx.CleanupActions,
		})
	}()

	// Validate all steps before execution (fail fast)
	for i, step := range dep.Steps {
		action := actions.Get(step.Action)
		if action == nil {
			return fmt.Errorf("dependency %s step %d: unknown action '%s'", dep.Tool, i+1, step.Action)
		}
		if result := actions.ValidateAction(step.Action, step.Params); result.HasErrors() {
			return fmt.Errorf("dependency %s step %d (%s): %s", dep.Tool, i+1, step.Action, result.ToError())
		}
	}

	// Run the install phase. Post-install steps are held back for the same
	// reason ExecutePlan holds them back: they need the permanent directory,
	// which does not exist until the copy below.
	if err := e.executeDependencySteps(ctx, dep, execCtx, "install"); err != nil {
		return err
	}

	// Create final directory
	if err := os.MkdirAll(finalDir, 0755); err != nil {
		return fmt.Errorf("failed to create final dir: %w", err)
	}

	// Copy contents from install directory to final location
	if err := copyDir(depInstallDir, finalDir); err != nil {
		return fmt.Errorf("failed to copy to final location: %w", err)
	}

	// For tools, add bin directory to exec paths
	if dep.RecipeType != "library" {
		binDir := filepath.Join(finalDir, "bin")
		if _, err := os.Stat(binDir); err == nil {
			e.execPaths = append(e.execPaths, binDir)
			// Post-install steps run below and may need the dependency's own
			// binaries. Re-point rather than append a second time: the two
			// slices were aliased when the context was built, so appending to
			// both happens to work only while they share a backing array.
			execCtx.ExecPaths = e.execPaths
		}
	}

	// The dependency now lives at its permanent path, so post-install steps
	// can be told where it is. Without this, set_env fails outright and
	// install_shell_init's source_command rejects every executable it is
	// handed, because an empty ToolInstallDir contains nothing.
	execCtx.ToolInstallDir = finalDir
	if err := e.executeDependencySteps(ctx, dep, execCtx, "post-install"); err != nil {
		return err
	}

	e.getReporter().Log("✅ %s@%s", dep.Tool, dep.Version)
	return nil
}

// executeDependencySteps runs the dependency's steps for one lifecycle phase,
// in recipe order. Phase resolution goes through StepPhase, so a step the
// recipe marked post-install and a step whose action declares post-install are
// both held back until the caller runs that phase.
func (e *Executor) executeDependencySteps(
	ctx context.Context,
	dep *DependencyPlan,
	execCtx *actions.ExecutionContext,
	phase string,
) error {
	for i, step := range dep.Steps {
		if StepPhase(step) != phase {
			continue
		}

		if err := ctx.Err(); err != nil {
			return err
		}

		action := actions.Get(step.Action)
		if action == nil {
			return fmt.Errorf("unknown action: %s", step.Action)
		}

		var actionMsg string
		if d, ok := action.(actions.ActionDescriber); ok {
			actionMsg = d.StatusMessage(step.Params)
		}
		if actionMsg == "" {
			actionMsg = step.Action
		}
		execCtx.GetReporter().Status(actionMsg)

		// Execute (validation already done upfront)
		if err := action.Execute(execCtx, step.Params); err != nil {
			return fmt.Errorf("step %d (%s) failed: %w", i+1, step.Action, err)
		}
	}

	return nil
}

// copyDir recursively copies a directory from src to dst.
func copyDir(src, dst string) error {
	return filepath.Walk(src, func(path string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}

		// Get relative path
		relPath, err := filepath.Rel(src, path)
		if err != nil {
			return err
		}

		dstPath := filepath.Join(dst, relPath)

		if info.IsDir() {
			return os.MkdirAll(dstPath, info.Mode())
		}

		// Handle symlinks
		if info.Mode()&os.ModeSymlink != 0 {
			target, err := os.Readlink(path)
			if err != nil {
				return err
			}
			// Remove existing if present
			os.Remove(dstPath)
			return os.Symlink(target, dstPath)
		}

		// Copy regular file
		srcFile, err := os.Open(path)
		if err != nil {
			return err
		}
		defer srcFile.Close()

		dstFile, err := os.OpenFile(dstPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, info.Mode())
		if err != nil {
			return err
		}
		defer dstFile.Close()

		_, err = io.Copy(dstFile, srcFile)
		return err
	})
}

// buildResolvedDepsFromPlan creates a ResolvedDeps from the plan's dependency list.
// This ensures we use actual installed versions (e.g., "3.6.0") rather than
// version constraints (e.g., "latest") from recipe parsing.
func buildResolvedDepsFromPlan(deps []DependencyPlan) actions.ResolvedDeps {
	result := actions.ResolvedDeps{
		InstallTime: make(map[string]string),
		Runtime:     make(map[string]string),
	}

	// Collect all dependencies recursively (flatten the tree)
	var collectDeps func(deps []DependencyPlan)
	collectDeps = func(deps []DependencyPlan) {
		for _, dep := range deps {
			// Use actual resolved version from plan
			result.InstallTime[dep.Tool] = dep.Version
			// Recursively collect nested dependencies
			if len(dep.Dependencies) > 0 {
				collectDeps(dep.Dependencies)
			}
		}
	}

	collectDeps(deps)
	return result
}

// validatePlatform checks if the plan's target platform matches the execution environment.
// Returns an error if the platform mismatch would cause the installation to fail.
func validatePlatform(plan *InstallationPlan) error {
	// OS and architecture must match exactly
	if plan.Platform.OS != runtime.GOOS {
		return fmt.Errorf("plan is for OS %q, but this system is %q", plan.Platform.OS, runtime.GOOS)
	}
	if plan.Platform.Arch != runtime.GOARCH {
		return fmt.Errorf("plan is for architecture %q, but this system is %q", plan.Platform.Arch, runtime.GOARCH)
	}

	// Note: LinuxFamily validation is handled by ValidatePlan in plan.go
	// which checks platform compatibility including family constraints.
	// This function focuses on basic OS/Arch validation for clarity.

	return nil
}

// validateResourceLimits checks that a plan's dependency tree doesn't exceed resource limits.
// This prevents pathological cases like circular dependencies or dependency bombs.
func validateResourceLimits(plan *InstallationPlan) error {
	const maxDepth = 5
	const maxTotalDeps = 100

	// Check depth
	depth := computeDepth(plan.Dependencies)
	if depth > maxDepth {
		return fmt.Errorf("dependency tree depth %d exceeds maximum %d", depth, maxDepth)
	}

	// Check total count
	totalDeps := countTotalDependencies(plan.Dependencies)
	if totalDeps > maxTotalDeps {
		return fmt.Errorf("total dependencies %d exceeds maximum %d", totalDeps, maxTotalDeps)
	}

	return nil
}

// computeDepth calculates the maximum depth of a dependency tree.
func computeDepth(deps []DependencyPlan) int {
	if len(deps) == 0 {
		return 0
	}
	maxChildDepth := 0
	for _, dep := range deps {
		childDepth := computeDepth(dep.Dependencies)
		if childDepth > maxChildDepth {
			maxChildDepth = childDepth
		}
	}
	return 1 + maxChildDepth
}

// countTotalDependencies counts all dependencies recursively.
func countTotalDependencies(deps []DependencyPlan) int {
	count := len(deps)
	for _, dep := range deps {
		count += countTotalDependencies(dep.Dependencies)
	}
	return count
}
