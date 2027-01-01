package executor

import (
	"context"
	"errors"
	"fmt"
	"runtime"
	"strings"
	"time"

	"github.com/tsukumogami/tsuku/internal/actions"
	"github.com/tsukumogami/tsuku/internal/bottletag"
	"github.com/tsukumogami/tsuku/internal/install"
	"github.com/tsukumogami/tsuku/internal/platform"
	"github.com/tsukumogami/tsuku/internal/progress"
	"github.com/tsukumogami/tsuku/internal/recipe"
	"github.com/tsukumogami/tsuku/internal/version"
)

// planAdditionalVerify converts a recipe's [[verify.additional]] entries
// into their plan representation. Returns nil for an empty list so the
// plan JSON stays unchanged for the recipes that don't use the field.
func planAdditionalVerify(additional []recipe.AdditionalVerify) []PlanAdditionalVerify {
	if len(additional) == 0 {
		return nil
	}
	out := make([]PlanAdditionalVerify, len(additional))
	for i, a := range additional {
		out[i] = PlanAdditionalVerify{Command: a.Command, Pattern: a.Pattern}
	}
	return out
}

// recipeAdditionalVerify is the inverse of planAdditionalVerify, used
// when a dependency plan is turned back into a recipe. Keeping the
// conversion lossless in both directions means a dependency's checks
// can't quietly disappear on the round trip.
func recipeAdditionalVerify(additional []PlanAdditionalVerify) []recipe.AdditionalVerify {
	if len(additional) == 0 {
		return nil
	}
	out := make([]recipe.AdditionalVerify, len(additional))
	for i, a := range additional {
		out[i] = recipe.AdditionalVerify{Command: a.Command, Pattern: a.Pattern}
	}
	return out
}

// PlanConfig configures plan generation behavior.
type PlanConfig struct {
	// OS overrides the target operating system (default: runtime.GOOS)
	OS string
	// Arch overrides the target architecture (default: runtime.GOARCH)
	Arch string
	// LinuxFamily specifies the target Linux distribution family (debian, rhel, arch, alpine, suse).
	// Only used when OS is "linux". If empty on Linux, DetectFamily() is called.
	LinuxFamily string
	// GPU specifies the detected GPU vendor (nvidia, amd, intel, apple, none).
	// Used for GPU-aware recipe step filtering. If empty, DetectGPU() is called
	// to auto-detect the GPU vendor for the current system.
	GPU string
	// RecipeSource indicates where the recipe came from ("registry" or file path)
	RecipeSource string
	// OnWarning is called when a non-evaluable step is encountered
	OnWarning func(action string, message string)
	// Downloader is used for checksum computation during plan generation.
	// Required: callers must provide a downloader that implements actions.Downloader.
	// Use validate.NewPreDownloaderAdapter(validate.NewPreDownloader()) to create one.
	Downloader actions.Downloader
	// DownloadCache is used to cache downloaded files for later use in container validation.
	// If nil, downloads are not cached.
	DownloadCache *actions.DownloadCache
	// AutoAcceptEvalDeps controls whether eval-time dependencies are installed automatically.
	// When true, missing deps are installed without prompting (equivalent to --install-deps flag).
	AutoAcceptEvalDeps bool
	// OnEvalDepsNeeded is called when eval-time dependencies are missing.
	// The callback receives the list of missing dependencies and the auto-accept flag.
	// It should install the dependencies and return nil on success.
	// If nil and deps are missing, plan generation fails with an error.
	OnEvalDepsNeeded func(deps []string, autoAccept bool) error
	// RecipeLoader loads recipes for dependency resolution.
	// If nil, plans will not include dependency installation steps.
	// When set, plans become self-contained by including steps for all dependencies.
	RecipeLoader actions.RecipeLoader
	// Constraints provides version constraints for constrained evaluation.
	// When set, ecosystem actions (pip_exec, go_build, etc.) use these constraints
	// instead of live dependency resolution, producing deterministic output.
	// Extracted from golden files using ExtractConstraints().
	Constraints *actions.EvalConstraints
	// PinnedVersion bypasses version resolution and uses this exact version.
	// Used during constrained evaluation for dependencies where the version is
	// already known from the golden file. This avoids version provider calls
	// that may not support specific version lookup.
	PinnedVersion string
	// RequireEmbedded restricts action dependency loading to embedded recipes only.
	// When true, dependency resolution fails if a dependency is not in the embedded registry.
	// Used with --require-embedded CLI flag to validate embedded recipe completeness.
	RequireEmbedded bool
	// Reporter receives warnings emitted during decomposition (e.g., version fallback).
	// When nil, warnings are silently discarded.
	Reporter progress.Reporter
	// MacOSVersion is the macOS major version of the machine that will run
	// the plan. Set it only when the plan is for this machine (installs);
	// HostMacOSVersion gives the value. Homebrew bottle selection never picks
	// a bottle built for a newer macOS. 0 leaves the plan portable: selection
	// uses bottletag.CrossMachineMacOSVersion, as `tsuku eval` and golden
	// files need.
	MacOSVersion int
	// IncludeRuntimeDeps names the runtime dependencies of the tool and of its
	// dependencies in the plan, and puts those of tools into it. Those of a
	// library are only named, since an ordinary install doesn't bring them
	// either: it links the library to the ones that are there. For a tool that
	// a step's `dependencies` bring, the plan has more than an ordinary install,
	// which leaves that tool's runtime dependencies out (#3066). Without the
	// setting, a plan holds only what a recipe needs at install time. The sandbox
	// and `tsuku eval` set it, since `tsuku install --plan` installs from nothing
	// but the plan. Golden files are made without it (`--no-runtime-deps`). Needs
	// RecipeLoader.
	IncludeRuntimeDeps bool
	// OmitSharedDeps leaves out DependencyPlan.SharedDependencies. Set it only
	// for a plan that is compared with a golden file, which has none.
	OmitSharedDeps bool
	// KeyCacheDir is where the PGP keys for signature checks are cached. If
	// empty, the executor's own directory is used (see SetKeyCacheDir), and
	// without either a key is fetched anew for each check.
	KeyCacheDir string
}

// HostMacOSVersion returns the MacOSVersion for a plan targeting os/arch
// on this machine: the host's macOS major version when the target is the
// host platform, and 0 otherwise.
func HostMacOSVersion(targetOS, targetArch string) int {
	if targetOS != runtime.GOOS || targetArch != runtime.GOARCH {
		return 0
	}
	return bottletag.HostMacOSVersion()
}

// pinnedTagProvider returns the version provider used to look up the release
// tag of a pinned version. A variable so tests can substitute a stub.
var pinnedTagProvider = func(resolver *version.Resolver, r *recipe.Recipe) (version.VersionResolver, error) {
	return version.NewProviderFactory().ProviderFromRecipe(resolver, r)
}

// pinnedVersionInfo builds the VersionInfo for a pinned version. The version
// string is kept exactly as pinned, since plans and golden files record it in
// that form; only the release tag is derived.
//
// The tag comes from, in order:
//  1. the recipe's declared [version] tag_prefix, applied locally with no
//     network call;
//  2. the version provider's lookup of that exact version, which knows
//     whether upstream tags carry a "v" (GitHub tags "v2.37.1" for "2.37.1");
//  3. the pinned version itself, with a warning. This is the old behavior,
//     and it is wrong for any upstream whose tags differ from the version, so
//     it is never taken silently: a download that 404s after this warning is
//     a tag that could not be resolved, not a missing asset.
func (e *Executor) pinnedVersionInfo(ctx context.Context, resolver *version.Resolver, cfg PlanConfig) *version.VersionInfo {
	pinned := cfg.PinnedVersion
	info := &version.VersionInfo{Version: pinned, Tag: pinned}

	if e.recipe != nil && e.recipe.Version.TagPrefix != "" {
		if !strings.HasPrefix(pinned, e.recipe.Version.TagPrefix) {
			info.Tag = e.recipe.Version.TagPrefix + pinned
		}
		return info
	}

	var lookupErr error
	if e.recipe == nil {
		lookupErr = fmt.Errorf("no recipe")
	} else if provider, err := pinnedTagProvider(resolver, e.recipe); err != nil {
		lookupErr = err
	} else if resolved, err := provider.ResolveVersion(ctx, pinned); err != nil {
		lookupErr = err
	} else if strings.TrimPrefix(resolved.Version, "v") != strings.TrimPrefix(pinned, "v") {
		lookupErr = fmt.Errorf("provider resolved %s to version %s", pinned, resolved.Version)
	} else {
		info.Tag = resolved.Tag
		info.Metadata = resolved.Metadata
		return info
	}

	if cfg.OnWarning != nil {
		cfg.OnWarning("version", fmt.Sprintf("could not look up the release tag for pinned version %s (%v); using %q as the tag", pinned, lookupErr, pinned))
	}
	return info
}

// GeneratePlan evaluates a recipe and produces an installation plan.
// The plan captures fully-resolved URLs, computed checksums, and all steps
// needed to reproduce the installation.
func (e *Executor) GeneratePlan(ctx context.Context, cfg PlanConfig) (*InstallationPlan, error) {
	// Dependencies come through here too, each with its own executor.
	if err := e.recipe.RetiredError(); err != nil {
		return nil, err
	}

	// Apply defaults
	targetOS := cfg.OS
	if targetOS == "" {
		targetOS = runtime.GOOS
	}
	targetArch := cfg.Arch
	if targetArch == "" {
		targetArch = runtime.GOARCH
	}
	recipeSource := cfg.RecipeSource
	if recipeSource == "" {
		recipeSource = "unknown"
	}

	// Detect linux_family if on Linux and not provided
	linuxFamily := cfg.LinuxFamily
	if targetOS == "linux" && linuxFamily == "" {
		detectedFamily, err := platform.DetectFamily()
		if err != nil {
			// Don't fail plan generation if family detection fails
			// Just log a warning and continue without family filtering
			if cfg.OnWarning != nil {
				cfg.OnWarning("platform", fmt.Sprintf("linux_family detection failed: %v", err))
			}
		} else {
			linuxFamily = detectedFamily
			cfg.LinuxFamily = detectedFamily
		}
	}

	// Auto-detect GPU vendor when not provided.
	// Mutates cfg.GPU so the value propagates
	// to dependency plans via depCfg without additional plumbing.
	if cfg.GPU == "" {
		cfg.GPU = platform.DetectGPU()
	}

	// Construct target for step filtering
	// This target is used to filter steps by both explicit When clauses and implicit action constraints
	// Determine libc on Linux platforms
	var libc string
	if targetOS == "linux" {
		if cfg.LinuxFamily != "" {
			// LinuxFamily is known (explicitly provided or auto-detected above).
			// Infer libc from the family to support cross-platform plan generation.
			libc = platform.LibcForFamily(cfg.LinuxFamily)
		} else {
			// No family known - detect libc from the local system
			libc = platform.DetectLibc()
		}
	}
	target := platform.NewTarget(targetOS+"/"+targetArch, linuxFamily, libc, cfg.GPU)

	// Create version resolver
	resolver := version.New()

	// Propagate the eval-deps callback into the executor so that
	// version resolution for pipx_install recipes can surface a
	// missing python-standalone before the version filter runs.
	// Without this, the cache key for the plan would be born from
	// the unfiltered absolute-latest version on a fresh machine.
	// Don't overwrite a callback set explicitly via SetEvalDepsCallback.
	if e.onEvalDepsNeeded == nil && cfg.OnEvalDepsNeeded != nil {
		e.onEvalDepsNeeded = cfg.OnEvalDepsNeeded
		e.autoAcceptEvalDeps = cfg.AutoAcceptEvalDeps
	}

	// Resolve version from recipe (or use pinned version if provided)
	var versionInfo *version.VersionInfo
	if cfg.PinnedVersion != "" {
		// Use the pinned version directly, bypassing version resolution. This is
		// used for constrained evaluation of dependencies and for golden-file
		// validation (--pin-from). The version is fixed; only its release tag
		// still has to be found, since "2.37.1" is often published as "v2.37.1".
		versionInfo = e.pinnedVersionInfo(ctx, resolver, cfg)
	} else {
		var err error
		versionInfo, err = e.resolveVersionWith(ctx, resolver)
		if err != nil {
			if !errors.Is(err, ErrUnversioned) {
				return nil, fmt.Errorf("version resolution failed: %w", err)
			}
			if cfg.OnWarning != nil {
				cfg.OnWarning("version", UnversionedNotice(e.recipe.Metadata.Name))
			}
			versionInfo = &version.VersionInfo{
				Version: DevVersion,
				Tag:     DevVersion,
			}
		}
	}

	// Store version for later use
	e.version = versionInfo.Version

	// Mutates cfg.KeyCacheDir so dependency plans, which have executors of
	// their own, use the same directory.
	if cfg.KeyCacheDir == "" {
		cfg.KeyCacheDir = e.keyCacheDir
	}

	// Get downloader for checksum computation
	// Callers must provide a Downloader; if nil, no checksums will be computed
	downloader := cfg.Downloader

	// Build variable map for template expansion
	vars := map[string]string{
		"version":     versionInfo.Version,
		"version_tag": versionInfo.Tag,
		"os":          targetOS,
		"arch":        targetArch,
	}

	// Add version metadata with dotted-path keys (e.g., "version.url", "version.checksum")
	// This enables {version.url} placeholders for Cask and other providers that return metadata
	for k, v := range versionInfo.Metadata {
		vars["version."+k] = v
	}

	// Create EvalContext for decomposition
	evalCtx := &actions.EvalContext{
		Context:       ctx,
		Version:       versionInfo.Version,
		VersionTag:    versionInfo.Tag,
		OS:            targetOS,
		Arch:          targetArch,
		Recipe:        e.recipe,
		Resolver:      resolver,
		Downloader:    downloader,
		DownloadCache: cfg.DownloadCache,
		Constraints:   cfg.Constraints,
		Reporter:      cfg.Reporter,
		KeyCacheDir:   cfg.KeyCacheDir,
		MacOSVersion:  cfg.MacOSVersion,
	}

	// Process each step
	var steps []ResolvedStep
	for _, step := range e.recipe.Steps {
		// Filter steps by target platform and linux_family
		// This implements two-stage filtering:
		// 1. Check action's implicit constraint (e.g., apt_install only on debian family)
		// 2. Check step's explicit When clause (e.g., when = { os = "linux" })

		// Stage 1: Check action's implicit constraint against target
		action := actions.Get(step.Action)
		if sysAction, ok := action.(actions.SystemAction); ok {
			if constraint := sysAction.ImplicitConstraint(); constraint != nil {
				if !constraint.MatchesTarget(target) {
					continue // Skip: action doesn't match target (e.g., apt on rhel)
				}
			}
		}
		// Actions without implicit constraint (non-SystemAction) pass stage 1

		// Stage 2: Check explicit When clause against target platform
		if step.When != nil && !step.When.Matches(target) {
			continue // Skip: explicit condition not met
		}
		// Steps without When clause pass stage 2

		// Resolve the step (handles decomposition of composites)
		resolvedSteps, err := e.resolveStep(ctx, step, vars, downloader, cfg, evalCtx)
		if err != nil {
			return nil, fmt.Errorf("failed to resolve step %s: %w", step.Action, err)
		}

		// Propagate phase from recipe step to all resolved steps
		if step.Phase != "" {
			for i := range resolvedSteps {
				resolvedSteps[i].Phase = step.Phase
			}
		}

		steps = append(steps, resolvedSteps...)
	}

	// Convert patches to apply_patch steps and insert after extraction
	if len(e.recipe.Patches) > 0 {
		steps = insertPatchSteps(steps, e.recipe.Patches)
	}

	// Generate nested dependency plans
	// This makes plans self-contained - they include all steps needed to install
	// the tool and its dependencies. Dependencies form a tree structure.
	var dependencies []DependencyPlan
	var runtimeDependencies, runtimeOnlyDependencies []string
	if cfg.RecipeLoader != nil {
		processed := make(map[string]bool)
		processed[e.recipe.Metadata.Name] = true // Avoid cycles back to root
		deps, err := generateDependencyPlans(ctx, e.recipe, cfg, processed)
		if err != nil {
			return nil, fmt.Errorf("failed to generate dependency plans: %w", err)
		}
		if !cfg.OmitSharedDeps {
			if err := nameSharedDependencies(ctx, e.recipe.Metadata.Name, deps, cfg); err != nil {
				return nil, fmt.Errorf("failed to generate dependency plans: %w", err)
			}
		}
		dependencies = deps
		runtimeDependencies = runtimeDepsForPlan(ctx, e.recipe, cfg)
		runtimeOnlyDependencies = runtimeOnlyForPlan(ctx, e.recipe, deps, cfg)
	}

	// Compute plan-level deterministic flag: true only if ALL steps are deterministic
	// (including all dependency steps recursively)
	planDeterministic := computeDeterministic(steps, dependencies)

	// Detect platform information (populates LinuxFamily only if recipe has family-specific steps)
	planPlatform, err := detectPlatform(e.recipe, cfg)
	if err != nil {
		// Platform detection failures are non-fatal - emit warning and continue
		if cfg.OnWarning != nil {
			cfg.OnWarning("platform", fmt.Sprintf("platform detection: %v", err))
		}
		// Use fallback platform without LinuxFamily
		planPlatform = Platform{
			OS:   targetOS,
			Arch: targetArch,
		}
	}

	// Capture verify section from recipe for plan execution
	var verify *PlanVerify
	if e.recipe.Verify != nil && e.recipe.Verify.Command != "" {
		verify = &PlanVerify{
			Command:    e.recipe.Verify.Command,
			Pattern:    e.recipe.Verify.Pattern,
			Patterns:   e.recipe.Verify.Patterns,
			ExitCode:   e.recipe.Verify.ExitCode,
			Additional: planAdditionalVerify(e.recipe.Verify.Additional),
		}
	}

	// Skip Binaries for libraries — system-package actions (apk_install, etc.)
	// install to system paths, not $TSUKU_HOME/tools/<name>-<ver>/bin/, so honoring
	// metadata.binaries would create wrappers pointing at non-existent paths. The
	// pre-existing fallback (bin/<toolName> wrapper) is still used for libraries.
	var planBinaries []string
	if !e.recipe.IsLibrary() {
		planBinaries = e.recipe.Metadata.Binaries
	}

	return &InstallationPlan{
		FormatVersion: PlanFormatVersion,
		// A generated plan carries every field by construction, so it is
		// marked complete. Without this, `tsuku eval` output -- which is a
		// first-class input to `tsuku install --plan` -- would be
		// indistinguishable from a plan exported before the storage
		// conversion carried everything, and the load-time warning would
		// fire on healthy plans.
		StorageVersion: install.PlanStorageVersion,
		Tool:           e.recipe.Metadata.Name,
		Version:        versionInfo.Version,
		Platform:       planPlatform,
		GeneratedAt:    time.Now().UTC(),
		RecipeSource:   recipeSource,
		Deterministic:  planDeterministic,
		Dependencies:   dependencies,
		Steps:          steps,
		Verify:         verify,
		RecipeType:     string(e.recipe.Metadata.Type),
		Binaries:       planBinaries,

		RuntimeDependencies:     runtimeDependencies,
		RuntimeOnlyDependencies: runtimeOnlyDependencies,
	}, nil
}

// computeDeterministic checks if all steps (including nested dependencies) are deterministic.
func computeDeterministic(steps []ResolvedStep, deps []DependencyPlan) bool {
	for _, step := range steps {
		if !step.Deterministic {
			return false
		}
	}
	for _, dep := range deps {
		if !computeDeterministic(dep.Steps, dep.Dependencies) {
			return false
		}
	}
	return true
}

// shouldExecuteForPlatform checks if a step should execute for the given platform.
// Package manager conditions are runtime checks and are ignored during plan generation.
func shouldExecuteForPlatform(when *recipe.WhenClause, target recipe.Matchable) bool {
	if when == nil || when.IsEmpty() {
		return true
	}

	// Use WhenClause.Matches() for platform/OS filtering
	// Package manager check is ignored at plan-time (runtime concern only)
	return when.Matches(target)
}

// resolveStep resolves a single recipe step into one or more ResolvedSteps.
// For composite actions, it decomposes them into primitive steps.
func (e *Executor) resolveStep(
	ctx context.Context,
	step recipe.Step,
	vars map[string]string,
	downloader actions.Downloader,
	cfg PlanConfig,
	evalCtx *actions.EvalContext,
) ([]ResolvedStep, error) {
	// Check if this is a decomposable action
	if actions.IsDecomposable(step.Action) {
		// Check eval-time dependencies before decomposition
		if evalDeps := actions.GetEvalDeps(step.Action); len(evalDeps) > 0 {
			missing := actions.CheckEvalDeps(evalDeps)
			if len(missing) > 0 {
				if cfg.OnEvalDepsNeeded != nil {
					if err := cfg.OnEvalDepsNeeded(missing, cfg.AutoAcceptEvalDeps); err != nil {
						return nil, fmt.Errorf("eval-time dependencies not satisfied: %w", err)
					}
				} else {
					return nil, fmt.Errorf("missing eval-time dependencies: %v (install with: tsuku install %s)", missing, missing[0])
				}
			}
		}

		// For decomposable actions, pass raw params - the Decompose method
		// handles template expansion with proper os_mapping/arch_mapping support.
		// Expanding here would bake in raw GOOS/GOARCH values before mappings apply.
		primitiveSteps, err := actions.DecomposeToPrimitives(evalCtx, step.Action, step.Params)
		if err != nil {
			return nil, fmt.Errorf("failed to decompose %s: %w", step.Action, err)
		}

		// Convert primitive steps to ResolvedSteps
		var resolved []ResolvedStep
		for _, pstep := range primitiveSteps {
			evaluable := IsActionEvaluable(pstep.Action)
			deterministic := actions.IsDeterministic(pstep.Action)

			rs := ResolvedStep{
				Action:        pstep.Action,
				Params:        pstep.Params,
				Evaluable:     evaluable,
				Deterministic: deterministic,
			}

			// For download actions, cache the file for offline container execution.
			// If Decompose already provided a checksum, it verified the download.
			// Skip re-downloading for URLs that require special auth (e.g., GHCR).
			// Handle both legacy "download" and new "download_file" actions.
			if pstep.Action == "download" || pstep.Action == "download_file" {
				if url, ok := pstep.Params["url"].(string); ok {
					rs.URL = url

					if pstep.Checksum != "" {
						// Checksum provided by Decompose - it already verified the download
						// This handles URLs requiring special auth (e.g., GHCR)
						rs.Checksum = pstep.Checksum
						rs.Size = pstep.Size
					} else if downloader != nil {
						// No checksum provided, need to download to compute it.
						// Walk any recorded fallback sources the same way
						// Decompose does, so a step that reaches here is not
						// single-sourced when its recipe was not.
						result, servingURL, fromCache, err := actions.ResolveFirstAvailable(ctx, downloader, evalCtx.DownloadCache, actions.DownloadSources(pstep.Params))
						if err != nil {
							return nil, fmt.Errorf("failed to download for caching: %w", err)
						}
						// Save to cache if configured
						if evalCtx.DownloadCache != nil && !fromCache {
							_ = evalCtx.DownloadCache.Save(servingURL, result.AssetPath, result.Checksum)
						}
						rs.Checksum = result.Checksum
						rs.Size = result.Size
						_ = result.Cleanup()
					}
				}
			} else if pstep.Checksum != "" {
				// Non-download action with checksum from decomposition
				rs.Checksum = pstep.Checksum
				rs.Size = pstep.Size
				if url, ok := pstep.Params["url"].(string); ok {
					rs.URL = url
				}
			}

			resolved = append(resolved, rs)
		}
		return resolved, nil
	}

	// Non-decomposable action: apply mappings first, then expand params
	// Create a copy of vars to apply os_mapping and arch_mapping without mutating the original
	mappedVars := make(map[string]string)
	for k, v := range vars {
		mappedVars[k] = v
	}
	ApplyOSMapping(mappedVars, step.Params)
	ApplyArchMapping(mappedVars, step.Params)
	expandedParams := expandParams(step.Params, mappedVars)

	// app_bundle with checksum_asset: fetch the checksum file now and record
	// the archive's SHA-256 as a literal checksum, so the plan carries the
	// same shape as a recipe that wrote the checksum by hand and Execute has
	// no checksum_asset work left. Steps with a literal checksum skip this.
	if step.Action == "app_bundle" {
		if asset, _ := actions.GetString(expandedParams, "checksum_asset"); asset != "" {
			sum, err := actions.ResolveAppBundleChecksumAsset(ctx, downloader, expandedParams)
			if err != nil {
				return nil, fmt.Errorf("app_bundle: %w", err)
			}
			expandedParams["checksum"] = sum
			delete(expandedParams, "checksum_asset")
		}
	}

	evaluable := IsActionEvaluable(step.Action)
	deterministic := actions.IsDeterministic(step.Action)

	// Emit warning for non-evaluable actions
	if !evaluable && cfg.OnWarning != nil {
		cfg.OnWarning(step.Action, fmt.Sprintf("action '%s' cannot be deterministically reproduced", step.Action))
	}

	// Create resolved step
	resolved := ResolvedStep{
		Action:        step.Action,
		Params:        expandedParams,
		Evaluable:     evaluable,
		Deterministic: deterministic,
	}

	// For download actions, extract checksum from params or compute via download
	// Always download when a downloader is available to cache the file for offline execution
	if isDownloadAction(step.Action) {
		url, err := extractDownloadURL(step.Action, expandedParams, mappedVars)
		if err != nil {
			return nil, fmt.Errorf("failed to extract download URL: %w", err)
		}

		if url != "" {
			resolved.URL = url

			// Check if checksum is provided in params (e.g., "sha256:...")
			checksumParam, hasChecksumParam := expandedParams["checksum"].(string)
			if hasChecksumParam && checksumParam != "" {
				resolved.Checksum = checksumParam
			}

			// Always download to cache the file for offline execution (e.g., sandbox mode)
			// Even if checksum is provided in params, we need the file cached
			if downloader != nil {
				// url here comes from extractDownloadURL, which knows the
				// per-action shape, so it is the primary rather than
				// expandedParams["url"]. The alternates come from params.
				fallbacks, _ := actions.GetStringSlice(expandedParams, actions.FallbackURLsParam)
				var cache *actions.DownloadCache
				if evalCtx != nil {
					cache = evalCtx.DownloadCache
				}
				result, servingURL, fromCache, err := actions.ResolveFirstAvailable(ctx, downloader, cache, append([]string{url}, fallbacks...))
				if err != nil {
					return nil, fmt.Errorf("failed to download for caching: %w", err)
				}

				// Save to cache if configured
				if cache != nil && !fromCache {
					checksum := resolved.Checksum
					if checksum == "" {
						checksum = result.Checksum
					}
					if err := evalCtx.DownloadCache.Save(servingURL, result.AssetPath, checksum); err != nil {
						return nil, fmt.Errorf("failed to save to cache: %w", err)
					}
				}

				// Use computed checksum/size if not provided in params
				if resolved.Checksum == "" {
					resolved.Checksum = result.Checksum
				}
				if resolved.Size == 0 {
					resolved.Size = result.Size
				}

				_ = result.Cleanup()
			}
		}
	}

	return []ResolvedStep{resolved}, nil
}

// isDownloadAction returns true if the action involves downloading files.
func isDownloadAction(action string) bool {
	switch action {
	case "download", "download_archive", "github_archive", "github_file", "homebrew":
		return true
	default:
		return false
	}
}

// extractDownloadURL extracts the download URL from action parameters.
func extractDownloadURL(action string, params map[string]interface{}, vars map[string]string) (string, error) {
	switch action {
	case "download", "download_archive":
		// Direct URL in params
		url, ok := params["url"].(string)
		if !ok {
			return "", fmt.Errorf("missing 'url' parameter")
		}
		return url, nil

	case "github_archive", "github_file":
		// Construct URL from repo and asset_pattern or file
		repo, ok := params["repo"].(string)
		if !ok {
			return "", fmt.Errorf("missing 'repo' parameter")
		}

		// Get version from vars
		ver := vars["version"]

		// Determine asset name
		var assetName string
		if pattern, ok := params["asset_pattern"].(string); ok {
			assetName = pattern
		} else if file, ok := params["file"].(string); ok {
			assetName = file
		} else {
			return "", fmt.Errorf("missing 'asset_pattern' or 'file' parameter")
		}

		// Build GitHub release download URL
		// Format: https://github.com/{repo}/releases/download/{tag}/{asset}
		url := fmt.Sprintf("https://github.com/%s/releases/download/v%s/%s", repo, ver, assetName)
		return url, nil

	case "homebrew":
		// Homebrew URLs are complex and depend on formula
		// For now, return empty to skip checksum (bottles have upstream checksums)
		return "", nil

	default:
		return "", nil
	}
}

// expandParams recursively expands template variables in parameters.
func expandParams(params map[string]interface{}, vars map[string]string) map[string]interface{} {
	result := make(map[string]interface{})
	for k, v := range params {
		result[k] = expandValue(v, vars)
	}
	return result
}

// expandValue expands template variables in a value.
func expandValue(v interface{}, vars map[string]string) interface{} {
	switch val := v.(type) {
	case string:
		return expandVarsInString(val, vars)
	case []interface{}:
		result := make([]interface{}, len(val))
		for i, item := range val {
			result[i] = expandValue(item, vars)
		}
		return result
	case map[string]interface{}:
		return expandParams(val, vars)
	default:
		return v
	}
}

// expandVarsInString replaces {var} placeholders in a string.
func expandVarsInString(s string, vars map[string]string) string {
	result := s
	for k, v := range vars {
		result = strings.ReplaceAll(result, "{"+k+"}", v)
	}
	return result
}

// GetStandardPlanVars returns the standard variable map for plan generation.
// This can be used by callers to understand what variables are available.
func GetStandardPlanVars(version, versionTag, os, arch string) map[string]string {
	return map[string]string{
		"version":     version,
		"version_tag": versionTag,
		"os":          os,
		"arch":        arch,
	}
}

// ApplyOSMapping applies OS mapping from params to the vars map.
func ApplyOSMapping(vars map[string]string, params map[string]interface{}) {
	if osMapping, ok := params["os_mapping"].(map[string]interface{}); ok {
		if mappedOS, ok := osMapping[vars["os"]].(string); ok {
			vars["os"] = mappedOS
		}
	}
}

// ApplyArchMapping applies arch mapping from params to the vars map.
func ApplyArchMapping(vars map[string]string, params map[string]interface{}) {
	if archMapping, ok := params["arch_mapping"].(map[string]interface{}); ok {
		if mappedArch, ok := archMapping[vars["arch"]].(string); ok {
			vars["arch"] = mappedArch
		}
	}
}

// Ensure actions package is imported for compatibility
var _ = actions.GetStandardVars

// insertPatchSteps converts recipe patches to apply_patch steps and inserts them
// after the last extraction step. This ensures patches are applied after source
// extraction but before build steps.
func insertPatchSteps(steps []ResolvedStep, patches []recipe.Patch) []ResolvedStep {
	// Find the position after the last "extract" step
	insertIdx := 0
	for i, step := range steps {
		if step.Action == "extract" {
			insertIdx = i + 1
		}
	}

	// If no extract step found, insert at the beginning (unusual case)
	// Patches typically need extracted source to apply to

	// Convert patches to resolved steps
	patchSteps := make([]ResolvedStep, 0, len(patches))
	for _, patch := range patches {
		params := make(map[string]interface{})

		if patch.URL != "" {
			params["url"] = patch.URL
		}
		if patch.Data != "" {
			params["data"] = patch.Data
		}
		if patch.Checksum != "" {
			params["sha256"] = patch.Checksum
		}
		if patch.Strip != 0 {
			params["strip"] = patch.Strip
		}
		if patch.Subdir != "" {
			params["subdir"] = patch.Subdir
		}

		patchSteps = append(patchSteps, ResolvedStep{
			Action:        "apply_patch",
			Params:        params,
			Evaluable:     true,                                   // apply_patch is evaluable
			Deterministic: actions.IsDeterministic("apply_patch"), // Should be true
		})
	}

	// Insert patch steps at the found position
	result := make([]ResolvedStep, 0, len(steps)+len(patchSteps))
	result = append(result, steps[:insertIdx]...)
	result = append(result, patchSteps...)
	result = append(result, steps[insertIdx:]...)

	return result
}

// planTarget returns the platform a plan is made for, with this machine's
// values where cfg names none.
func planTarget(cfg PlanConfig) platform.Target {
	targetOS := cfg.OS
	if targetOS == "" {
		targetOS = runtime.GOOS
	}
	targetArch := cfg.Arch
	if targetArch == "" {
		targetArch = runtime.GOARCH
	}
	var libc string
	if targetOS == "linux" && cfg.LinuxFamily != "" {
		libc = platform.LibcForFamily(cfg.LinuxFamily)
	} else if targetOS == "linux" {
		libc = platform.DetectLibc()
	}
	return platform.NewTarget(targetOS+"/"+targetArch, cfg.LinuxFamily, libc, cfg.GPU)
}

// RuntimeDependencyError reports that no plan could be made for a tool because
// a dependency it needs only at run time has none. Without IncludeRuntimeDeps
// that dependency isn't planned.
type RuntimeDependencyError struct {
	Name string // the dependency
	Of   string // the tool that needs it at run time
	Err  error
}

func (e *RuntimeDependencyError) Error() string { return e.Err.Error() }

func (e *RuntimeDependencyError) Unwrap() error { return e.Err }

// runtimeDepsForPlan returns the runtime dependencies of r that the plan
// names: none without cfg.IncludeRuntimeDeps, and otherwise those the recipe
// declares and the target platform supports. Like an ordinary install, it
// leaves out the others without a word.
func runtimeDepsForPlan(ctx context.Context, r *recipe.Recipe, cfg PlanConfig) []string {
	if !cfg.IncludeRuntimeDeps || cfg.RecipeLoader == nil {
		return nil
	}
	target := planTarget(cfg)
	var names []string
	for _, name := range actions.ResolveDependenciesForTarget(r, target.OS(), target).RuntimeDependencies {
		depRecipe, err := cfg.RecipeLoader.GetWithContext(ctx, name, recipe.LoaderOptions{
			RequireEmbedded: cfg.RequireEmbedded,
		})
		if err == nil && !depRecipe.SupportsPlatformWithLibc(target.OS(), target.Arch(), target.Libc()) {
			continue
		}
		names = append(names, name)
	}
	return names
}

// runtimeOnlyForPlan returns the tools in deps, the dependency plans of r, that
// r doesn't reach through install-time dependencies alone.
func runtimeOnlyForPlan(ctx context.Context, r *recipe.Recipe, deps []DependencyPlan, cfg PlanConfig) []string {
	if !cfg.IncludeRuntimeDeps || cfg.RecipeLoader == nil {
		return nil
	}
	target := planTarget(cfg)
	installTime := make(map[string]bool)
	var reach func(r *recipe.Recipe)
	reach = func(r *recipe.Recipe) {
		for name := range actions.ResolveDependenciesForTarget(r, target.OS(), target).InstallTime {
			if installTime[name] {
				continue
			}
			installTime[name] = true
			// One that doesn't load isn't in deps, or has failed the plan.
			if depRecipe, err := cfg.RecipeLoader.GetWithContext(ctx, name, recipe.LoaderOptions{
				RequireEmbedded: cfg.RequireEmbedded,
			}); err == nil {
				reach(depRecipe)
			}
		}
	}
	reach(r)

	var names []string
	var collect func(deps []DependencyPlan)
	collect = func(deps []DependencyPlan) {
		for _, dep := range deps {
			if !installTime[dep.Tool] {
				names = append(names, dep.Tool)
			}
			collect(dep.Dependencies)
		}
	}
	collect(deps)
	return names
}

// generateDependencyPlans generates nested dependency plans for all install-time dependencies,
// and for a tool's runtime dependencies when cfg.IncludeRuntimeDeps is set.
// Each dependency is represented as a DependencyPlan with its own nested dependencies,
// forming a tree structure. This allows the executor to skip already-installed dependencies.
func generateDependencyPlans(
	ctx context.Context,
	r *recipe.Recipe,
	cfg PlanConfig,
	processed map[string]bool,
) ([]DependencyPlan, error) {
	// Resolve direct dependencies from the recipe. The target filters
	// step-level dependencies, which prevents phantom dependencies from
	// platform-incompatible steps.
	target := planTarget(cfg)
	deps := actions.ResolveDependenciesForTarget(r, target.OS(), target)
	var runtimeDeps []string
	if !r.IsLibrary() { // like installLibrary in cmd/tsuku
		runtimeDeps = runtimeDepsForPlan(ctx, r, cfg)
	}

	if len(deps.InstallTime) == 0 && len(runtimeDeps) == 0 {
		return nil, nil
	}

	var plans []DependencyPlan

	// Process dependencies in deterministic order
	depNames := make([]string, 0, len(deps.InstallTime)+len(runtimeDeps))
	for name := range deps.InstallTime {
		depNames = append(depNames, name)
	}
	for _, name := range runtimeDeps {
		if _, ok := deps.InstallTime[name]; !ok {
			depNames = append(depNames, name)
		}
	}
	sortStrings(depNames)

	for _, depName := range depNames {
		// Skip if already processed (handles cycles and de-duplication)
		if processed[depName] {
			continue
		}
		processed[depName] = true

		depPlan, err := generateSingleDependencyPlan(ctx, depName, cfg, processed)
		if err != nil {
			err = fmt.Errorf("failed to generate plan for dependency %s: %w", depName, err)
			if _, ok := deps.InstallTime[depName]; !ok {
				err = &RuntimeDependencyError{Name: depName, Of: r.Metadata.Name, Err: err}
			}
			return nil, err
		}
		if depPlan != nil {
			plans = append(plans, *depPlan)
		}
	}

	return plans, nil
}

// generateSingleDependencyPlan generates a DependencyPlan for a single dependency,
// including its own nested dependencies recursively.
func generateSingleDependencyPlan(
	ctx context.Context,
	depName string,
	cfg PlanConfig,
	processed map[string]bool,
) (*DependencyPlan, error) {
	// Load the dependency recipe
	depRecipe, err := cfg.RecipeLoader.GetWithContext(ctx, depName, recipe.LoaderOptions{
		RequireEmbedded: cfg.RequireEmbedded,
	})
	if recipe.IsNotFound(err) {
		// No such recipe - skip
		// This could be a system dependency or something not in the registry
		return nil, nil
	}
	if err != nil {
		return nil, &actions.DependencyRecipeError{Name: depName, Err: err}
	}

	// Recursively generate plans for this dependency's own dependencies
	nestedDeps, err := generateDependencyPlans(ctx, depRecipe, cfg, processed)
	if err != nil {
		return nil, err
	}

	// Create executor for dependency
	exec, err := New(depRecipe)
	if err != nil {
		return nil, fmt.Errorf("failed to create executor for %s: %w", depName, err)
	}
	defer exec.Cleanup()

	// Check for pinned version from constraints
	var pinnedVersion string
	if pv, ok := GetDependencyVersionConstraint(cfg.Constraints, depName); ok {
		pinnedVersion = pv
	}

	// Generate plan without RecipeLoader to get just this tool's steps
	// Propagate constraints for nested dependency resolution
	// Use PinnedVersion to bypass version resolution when we have a constraint
	depCfg := PlanConfig{
		OS:                 cfg.OS,
		Arch:               cfg.Arch,
		LinuxFamily:        cfg.LinuxFamily, // Propagate for family-specific dependency filtering
		GPU:                cfg.GPU,         // Propagate for GPU-aware dependency filtering
		RecipeSource:       "dependency",
		OnWarning:          cfg.OnWarning,
		Downloader:         cfg.Downloader,
		DownloadCache:      cfg.DownloadCache,
		AutoAcceptEvalDeps: cfg.AutoAcceptEvalDeps,
		OnEvalDepsNeeded:   cfg.OnEvalDepsNeeded,
		RecipeLoader:       nil,             // Don't recurse here - we handle it above
		Constraints:        cfg.Constraints, // Propagate constraints for nested decomposition
		PinnedVersion:      pinnedVersion,   // Bypass version resolution for pinned deps
		MacOSVersion:       cfg.MacOSVersion,
		KeyCacheDir:        cfg.KeyCacheDir,
	}

	plan, err := exec.GeneratePlan(ctx, depCfg)
	if err != nil {
		return nil, fmt.Errorf("failed to generate plan for %s: %w", depName, err)
	}

	// Build verify info if present
	var verify *PlanVerify
	if depRecipe.Verify != nil && depRecipe.Verify.Command != "" {
		verify = &PlanVerify{
			Command:    depRecipe.Verify.Command,
			Pattern:    depRecipe.Verify.Pattern,
			Patterns:   depRecipe.Verify.Patterns,
			ExitCode:   depRecipe.Verify.ExitCode,
			Additional: planAdditionalVerify(depRecipe.Verify.Additional),
		}
	}

	return &DependencyPlan{
		Tool:         depName,
		Version:      plan.Version,
		Dependencies: nestedDeps,
		Steps:        plan.Steps,
		Verify:       verify,
		RecipeType:   plan.RecipeType,

		RuntimeDependencies:     runtimeDepsForPlan(ctx, depRecipe, cfg),
		RuntimeOnlyDependencies: runtimeOnlyForPlan(ctx, depRecipe, nestedDeps, cfg),
	}, nil
}

// sortStrings sorts a slice of strings in place.
func sortStrings(s []string) {
	for i := 1; i < len(s); i++ {
		for j := i; j > 0 && s[j] < s[j-1]; j-- {
			s[j], s[j-1] = s[j-1], s[j]
		}
	}
}

// detectPlatform populates the Platform field for a plan.
// It only includes LinuxFamily if the recipe contains family-specific steps.
// This ensures plans without family-specific requirements remain portable across all Linux distributions.
func detectPlatform(r *recipe.Recipe, cfg PlanConfig) (Platform, error) {
	targetOS := cfg.OS
	if targetOS == "" {
		targetOS = runtime.GOOS
	}
	targetArch := cfg.Arch
	if targetArch == "" {
		targetArch = runtime.GOARCH
	}

	plat := Platform{
		OS:   targetOS,
		Arch: targetArch,
	}

	// Only populate LinuxFamily if:
	// 1. Target OS is Linux
	// 2. Recipe has family-specific steps
	if targetOS == "linux" && recipeHasFamilySpecificSteps(r) {
		linuxFamily := cfg.LinuxFamily
		if linuxFamily == "" {
			detectedFamily, err := platform.DetectFamily()
			if err != nil {
				// Detection failure is non-fatal - emit warning and leave LinuxFamily empty
				// Plan will execute but may fail at runtime if family-specific steps exist
				return plat, fmt.Errorf("linux_family detection failed: %w", err)
			}
			linuxFamily = detectedFamily
		}
		plat.LinuxFamily = linuxFamily
	}

	return plat, nil
}

// recipeHasFamilySpecificSteps checks if a recipe contains any steps with
// family-specific system actions (apt_*, dnf_*, pacman_*, apk_*, zypper_*).
func recipeHasFamilySpecificSteps(r *recipe.Recipe) bool {
	for _, step := range r.Steps {
		action := actions.Get(step.Action)
		if sysAction, ok := action.(actions.SystemAction); ok {
			if constraint := sysAction.ImplicitConstraint(); constraint != nil {
				// If action has a LinuxFamily constraint, it's family-specific
				if constraint.LinuxFamily != "" {
					return true
				}
			}
		}
	}
	return false
}
