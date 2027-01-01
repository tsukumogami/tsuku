package actions

import (
	"context"
	"errors"
	"fmt"
	"runtime"
	"strings"

	"github.com/tsukumogami/tsuku/internal/recipe"
)

// MaxTransitiveDepth is the maximum depth for transitive dependency resolution.
// This prevents infinite loops from undetected cycles and limits resolution time.
const MaxTransitiveDepth = 10

// Errors for transitive dependency resolution
var (
	ErrCyclicDependency = errors.New("cyclic dependency detected")
	ErrMaxDepthExceeded = errors.New("maximum dependency depth exceeded")
)

// RecipeLoader is an interface for loading recipes by name.
// This abstraction allows testing without a real registry.
type RecipeLoader interface {
	GetWithContext(ctx context.Context, name string, opts recipe.LoaderOptions) (*recipe.Recipe, error)
}

// DependencyRecipeError reports that a dependency's recipe couldn't be loaded
// for another reason than that there is none.
type DependencyRecipeError struct {
	Name string // the dependency
	Err  error  // what the loader returned
}

func (e *DependencyRecipeError) Error() string {
	return fmt.Sprintf("recipe of dependency %q could not be loaded: %v", e.Name, e.Err)
}

func (e *DependencyRecipeError) Unwrap() error { return e.Err }

// ResolvedDeps contains the resolved dependencies for a recipe.
// Keys are dependency names, values are version constraints ("latest" for implicit).
type ResolvedDeps struct {
	InstallTime map[string]string // Needed during tsuku install
	Runtime     map[string]string // Needed when tool runs

	// RuntimeDependencies carries the recipe's metadata-level
	// runtime_dependencies entries verbatim (preserving order, not merged
	// with action-implicit or step-level runtime deps). It is the
	// author-controlled list that downstream consumers rely on as a single
	// source of truth.
	//
	// Consumers:
	//   - Wrapper PATH (existing): the install manager builds wrapper
	//     scripts that prepend each runtime dependency's bin directory to
	//     PATH so a tool's children can find their declared deps.
	//   - RPATH chain (post-DESIGN-tsuku-homebrew-dylib-chaining): the
	//     homebrew action's relocate phase walks RuntimeDependencies and
	//     emits one $ORIGIN/@loader_path-relative RPATH entry per dep,
	//     pointing at $TSUKU_HOME/libs/<dep>-<version>/lib. See
	//     fixDylibRpathChain (macOS) and fixElfRpathChain (Linux) in
	//     internal/actions/homebrew_relocate.go.
	//
	// New consumers that key off "what did the author declare?" should
	// read this field rather than Runtime, which mixes in action-implicit
	// and step-level entries.
	RuntimeDependencies []string

	// SharedLibraries holds the installed libraries that a library needs at
	// install time but that sit elsewhere in the plan: name to version. Only
	// the run paths of a macOS library read it; a source build doesn't.
	SharedLibraries map[string]string
}

// ResolveDependencies collects dependencies from a recipe by examining
// each step's action and merging with step-level and recipe-level overrides.
// Uses runtime.GOOS for platform-specific dependency resolution.
//
// The resolution process follows precedence rules:
// 1. For each step:
//   - If step has "dependencies", use those (replaces action implicit)
//   - Otherwise, use action's InstallTime deps + platform-specific deps + step's extra_dependencies
//   - If step has "runtime_dependencies", use those (replaces action implicit)
//   - Otherwise, use action's Runtime deps + platform-specific deps + step's extra_runtime_dependencies
//
// 2. Recipe-level replace (if set, overrides everything from steps):
//   - Dependencies replaces all install deps
//   - RuntimeDependencies replaces all runtime deps
//
// 3. Recipe-level extend (adds to current set):
//   - ExtraDependencies adds to install deps
//   - ExtraRuntimeDependencies adds to runtime deps
//
// Note: Transitive resolution is handled separately.
func ResolveDependencies(r *recipe.Recipe) ResolvedDeps {
	return ResolveDependenciesForPlatform(r, runtime.GOOS)
}

// ResolveDependenciesForPlatform resolves dependencies for a specific target OS.
// This allows testing platform-specific behavior without mocking runtime.GOOS.
// Note: This function resolves dependencies from ALL steps regardless of When clauses.
// For platform-filtered step-level dependencies, use ResolveDependenciesForTarget instead.
func ResolveDependenciesForPlatform(r *recipe.Recipe, targetOS string) ResolvedDeps {
	return ResolveDependenciesForTarget(r, targetOS, nil)
}

// ResolveDependenciesForTarget resolves dependencies for a specific target.
// When target is non-nil, step-level dependencies are only resolved if the step's
// When clause matches the target. This prevents "phantom dependencies" where
// platform-incompatible dependencies appear in installation plans.
//
// Parameters:
//   - r: Recipe to resolve dependencies for
//   - targetOS: Target operating system (used for platform-specific action deps)
//   - target: Optional Matchable target for filtering step-level dependencies.
//     If nil, all steps contribute their dependencies (backward-compatible behavior).
func ResolveDependenciesForTarget(r *recipe.Recipe, targetOS string, target recipe.Matchable) ResolvedDeps {
	result := ResolvedDeps{
		InstallTime: make(map[string]string),
		Runtime:     make(map[string]string),
	}

	// Phase 1: Collect from steps
	for _, step := range r.Steps {
		// Check if step matches target when target filtering is enabled
		// If target is nil, process all steps (backward compatibility)
		// If target is provided and step has a When clause, skip non-matching steps
		if target != nil && step.When != nil && !step.When.Matches(target) {
			continue // Step doesn't match target, skip its dependencies
		}

		actionDeps := GetActionDeps(step.Action)

		// Aggregate dependencies from primitive actions if this is a composite action
		// This ensures composite actions automatically inherit dependencies from their primitives
		aggregatedDeps := aggregatePrimitiveDeps(step.Action, step.Params)

		// Merge aggregated deps with explicit action deps
		// Explicit deps take precedence for version constraints
		combinedDeps := ActionDeps{
			InstallTime:       append(append([]string{}, actionDeps.InstallTime...), aggregatedDeps.InstallTime...),
			Runtime:           append(append([]string{}, actionDeps.Runtime...), aggregatedDeps.Runtime...),
			LinuxInstallTime:  append(append([]string{}, actionDeps.LinuxInstallTime...), aggregatedDeps.LinuxInstallTime...),
			DarwinInstallTime: append(append([]string{}, actionDeps.DarwinInstallTime...), aggregatedDeps.DarwinInstallTime...),
			LinuxRuntime:      append(append([]string{}, actionDeps.LinuxRuntime...), aggregatedDeps.LinuxRuntime...),
			DarwinRuntime:     append(append([]string{}, actionDeps.DarwinRuntime...), aggregatedDeps.DarwinRuntime...),
		}
		actionDeps = combinedDeps

		// Install-time: step replace OR (action implicit + platform-specific + step extend)
		// Check struct field first (new approach), then Params (backward compatibility)
		stepDeps := step.Dependencies
		if stepDeps == nil {
			stepDeps = getStringSliceParam(step.Params, "dependencies")
		}
		if stepDeps != nil {
			// Step-level replace: use only what's declared
			for _, dep := range stepDeps {
				name, version := parseDependency(dep)
				result.InstallTime[name] = version
			}
		} else {
			// Action implicit (cross-platform)
			for _, dep := range actionDeps.InstallTime {
				// Skip self-dependencies to prevent circular loops
				// (e.g., patchelf uses homebrew which depends on patchelf)
				if dep != r.Metadata.Name {
					result.InstallTime[dep] = "latest"
				}
			}
			// Platform-specific install deps
			for _, dep := range getPlatformInstallDeps(actionDeps, targetOS) {
				if dep != r.Metadata.Name {
					result.InstallTime[dep] = "latest"
				}
			}
			// Step-level extend
			if extraDeps := getStringSliceParam(step.Params, "extra_dependencies"); extraDeps != nil {
				for _, dep := range extraDeps {
					name, version := parseDependency(dep)
					result.InstallTime[name] = version
				}
			}
		}

		// Runtime: step replace OR (action implicit + platform-specific + step extend)
		if stepRuntimeDeps := getStringSliceParam(step.Params, "runtime_dependencies"); stepRuntimeDeps != nil {
			// Step-level replace: use only what's declared
			for _, dep := range stepRuntimeDeps {
				name, version := parseDependency(dep)
				result.Runtime[name] = version
			}
		} else {
			// Action implicit (cross-platform)
			for _, dep := range actionDeps.Runtime {
				// Skip self-dependencies to prevent circular loops
				if dep != r.Metadata.Name {
					result.Runtime[dep] = "latest"
				}
			}
			// Platform-specific runtime deps
			for _, dep := range getPlatformRuntimeDeps(actionDeps, targetOS) {
				if dep != r.Metadata.Name {
					result.Runtime[dep] = "latest"
				}
			}
			// Step-level extend
			if extraRuntimeDeps := getStringSliceParam(step.Params, "extra_runtime_dependencies"); extraRuntimeDeps != nil {
				for _, dep := range extraRuntimeDeps {
					name, version := parseDependency(dep)
					result.Runtime[name] = version
				}
			}
		}
	}

	// Phase 2: Recipe-level replace (if set, overrides everything above)
	if len(r.Metadata.Dependencies) > 0 {
		result.InstallTime = make(map[string]string) // Clear
		for _, dep := range r.Metadata.Dependencies {
			name, version := parseDependency(dep)
			result.InstallTime[name] = version
		}
	}

	if len(r.Metadata.RuntimeDependencies) > 0 {
		result.Runtime = make(map[string]string) // Clear
		for _, dep := range r.Metadata.RuntimeDependencies {
			name, version := parseDependency(dep)
			result.Runtime[name] = version
		}
	}

	// Phase 3: Recipe-level extend (adds to current set)
	for _, dep := range r.Metadata.ExtraDependencies {
		name, version := parseDependency(dep)
		result.InstallTime[name] = version
	}

	for _, dep := range r.Metadata.ExtraRuntimeDependencies {
		name, version := parseDependency(dep)
		result.Runtime[name] = version
	}

	// Phase 4: Capture metadata.runtime_dependencies verbatim into
	// RuntimeDependencies so downstream consumers (wrapper PATH, RPATH
	// chain) read the author-declared list directly without re-parsing
	// recipe metadata or filtering action-implicit deps back out of
	// Runtime.
	if len(r.Metadata.RuntimeDependencies) > 0 {
		result.RuntimeDependencies = make([]string, 0, len(r.Metadata.RuntimeDependencies))
		for _, dep := range r.Metadata.RuntimeDependencies {
			name, _ := parseDependency(dep)
			result.RuntimeDependencies = append(result.RuntimeDependencies, name)
		}
	}

	return result
}

// getPlatformInstallDeps returns platform-specific install-time dependencies
// for the given target OS.
func getPlatformInstallDeps(deps ActionDeps, targetOS string) []string {
	switch targetOS {
	case "linux":
		return deps.LinuxInstallTime
	case "darwin":
		return deps.DarwinInstallTime
	default:
		return nil
	}
}

// getPlatformRuntimeDeps returns platform-specific runtime dependencies
// for the given target OS.
func getPlatformRuntimeDeps(deps ActionDeps, targetOS string) []string {
	switch targetOS {
	case "linux":
		return deps.LinuxRuntime
	case "darwin":
		return deps.DarwinRuntime
	default:
		return nil
	}
}

// getStringSliceParam extracts a []string from step params.
// Returns nil if the param doesn't exist or isn't a string slice.
func getStringSliceParam(params map[string]interface{}, key string) []string {
	val, ok := params[key]
	if !ok {
		return nil
	}

	// Handle []interface{} (common from TOML parsing)
	if slice, ok := val.([]interface{}); ok {
		result := make([]string, 0, len(slice))
		for _, item := range slice {
			if str, ok := item.(string); ok {
				result = append(result, str)
			}
		}
		return result
	}

	// Handle []string directly
	if slice, ok := val.([]string); ok {
		return slice
	}

	return nil
}

// parseDependency parses a dependency string into name and version.
// Supports formats: "name", "name@version"
// Returns "latest" as version if no version specified.
func parseDependency(dep string) (name, version string) {
	for i := 0; i < len(dep); i++ {
		if dep[i] == '@' {
			return dep[:i], dep[i+1:]
		}
	}
	return dep, "latest"
}

// aggregatePrimitiveDeps returns the dependencies declared by an action.
// This allows composite actions (like cargo_install, go_install) to automatically
// provide their dependencies (rust, go) without recipes needing to declare them.
// Returns empty ActionDeps if the action doesn't exist.
func aggregatePrimitiveDeps(action string, params map[string]interface{}) ActionDeps {
	// Get the action from registry
	act := Get(action)
	if act == nil {
		return ActionDeps{}
	}

	// If action is primitive, return its dependencies directly
	if IsPrimitive(action) {
		return act.Dependencies()
	}

	// For non-primitive actions (composite/decomposable), return their own declared deps
	// Don't try to decompose here to avoid chicken-and-egg problem with EvalTime dependencies
	// (e.g., cargo_install needs rust at EvalTime to decompose, but we're trying to figure out
	// what dependencies to install)
	return act.Dependencies()
}

// ResolveTransitive expands dependencies transitively by loading each dependency's
// recipe and resolving its dependencies recursively.
// Uses runtime.GOOS for platform-specific dependency filtering.
// For cross-platform plan generation, use ResolveTransitiveForPlatform instead.
//
// Parameters:
//   - ctx: Context for cancellation and timeouts
//   - loader: RecipeLoader to fetch dependency recipes
//   - deps: Direct dependencies to expand (from ResolveDependencies)
//   - rootName: Name of the root recipe (used for cycle detection)
//   - requireEmbedded: If true, dependencies must resolve from embedded recipes only
//
// The function:
//   - Resolves each dependency's own dependencies recursively
//   - Detects cycles and returns ErrCyclicDependency with the cycle path
//   - Enforces MaxTransitiveDepth to prevent excessive recursion
//   - Preserves version constraints (first encountered wins)
//
// Returns the fully expanded dependencies or an error, as
// ResolveTransitiveForPlatform does.
func ResolveTransitive(
	ctx context.Context,
	loader RecipeLoader,
	deps ResolvedDeps,
	rootName string,
	requireEmbedded bool,
) (ResolvedDeps, error) {
	return ResolveTransitiveForPlatform(ctx, loader, deps, rootName, runtime.GOOS, requireEmbedded)
}

// ResolveTransitiveForPlatform expands dependencies transitively for a specific target OS.
// This allows generating plans for a target platform different from the host.
//
// Parameters:
//   - ctx: Context for cancellation and timeouts
//   - loader: RecipeLoader to fetch dependency recipes
//   - deps: Direct dependencies to expand (from ResolveDependencies)
//   - rootName: Name of the root recipe (used for cycle detection)
//   - targetOS: Target operating system for platform-specific dependency filtering
//   - requireEmbedded: If true, dependencies must resolve from embedded recipes only
//
// Returns the fully expanded dependencies or an error if a cycle is detected,
// max depth is exceeded, or a dependency's recipe couldn't be loaded
// (DependencyRecipeError). A dependency without a recipe is kept as it is.
func ResolveTransitiveForPlatform(
	ctx context.Context,
	loader RecipeLoader,
	deps ResolvedDeps,
	rootName string,
	targetOS string,
	requireEmbedded bool,
) (ResolvedDeps, error) {
	result := ResolvedDeps{
		InstallTime: make(map[string]string),
		Runtime:     make(map[string]string),
	}

	// Copy direct deps to result
	for name, version := range deps.InstallTime {
		result.InstallTime[name] = version
	}
	for name, version := range deps.Runtime {
		result.Runtime[name] = version
	}
	// Preserve the author-declared runtime_dependencies list verbatim.
	// Transitive expansion may grow Runtime with deps-of-deps, but
	// RuntimeDependencies stays scoped to what the recipe author wrote.
	if len(deps.RuntimeDependencies) > 0 {
		result.RuntimeDependencies = append([]string{}, deps.RuntimeDependencies...)
	}

	// Resolve install-time deps transitively
	installVisited := make(map[string]bool)
	if err := resolveTransitiveSet(ctx, loader, result.InstallTime, []string{rootName}, 0, installVisited, false, targetOS, requireEmbedded); err != nil {
		return ResolvedDeps{}, err
	}

	// Resolve runtime deps transitively
	runtimeVisited := make(map[string]bool)
	if err := resolveTransitiveSet(ctx, loader, result.Runtime, []string{rootName}, 0, runtimeVisited, true, targetOS, requireEmbedded); err != nil {
		return ResolvedDeps{}, err
	}

	return result, nil
}

// resolveTransitiveSet recursively resolves a set of dependencies.
// It modifies the deps map in place, adding transitive dependencies.
// The path slice tracks the current resolution path for cycle detection.
// The visited map tracks already-processed deps to avoid redundant work.
// The forRuntime flag indicates whether to use Runtime or InstallTime deps.
// The targetOS parameter specifies the target platform for filtering platform-specific deps.
// The requireEmbedded flag is passed to the loader to restrict resolution to embedded recipes.
func resolveTransitiveSet(
	ctx context.Context,
	loader RecipeLoader,
	deps map[string]string,
	path []string,
	depth int,
	visited map[string]bool,
	forRuntime bool,
	targetOS string,
	requireEmbedded bool,
) error {
	if depth >= MaxTransitiveDepth {
		return fmt.Errorf("%w: exceeded depth %d at path %s",
			ErrMaxDepthExceeded, MaxTransitiveDepth, strings.Join(path, " -> "))
	}

	// Get current deps to process (snapshot to avoid modifying while iterating)
	toProcess := make([]string, 0, len(deps))
	for name := range deps {
		toProcess = append(toProcess, name)
	}

	for _, depName := range toProcess {
		// Check for cycle BEFORE checking visited (self-cycle: A -> A)
		for _, ancestor := range path {
			if ancestor == depName {
				cyclePath := append(path, depName)
				return fmt.Errorf("%w: %s", ErrCyclicDependency, strings.Join(cyclePath, " -> "))
			}
		}

		// Skip if already visited (processed in a different branch)
		if visited[depName] {
			continue
		}

		// Mark as visited
		visited[depName] = true

		// Load the dependency's recipe with RequireEmbedded flag
		depRecipe, err := loader.GetWithContext(ctx, depName, recipe.LoaderOptions{RequireEmbedded: requireEmbedded})
		if recipe.IsNotFound(err) {
			// No such recipe - skip (may be a system dep or not in registry)
			continue
		}
		if err != nil {
			return &DependencyRecipeError{Name: depName, Err: err}
		}

		// Resolve the dependency's own dependencies using the target OS
		depDeps := ResolveDependenciesForPlatform(depRecipe, targetOS)

		// Select the appropriate dep set based on forRuntime flag
		var sourceDeps map[string]string
		if forRuntime {
			sourceDeps = depDeps.Runtime
		} else {
			sourceDeps = depDeps.InstallTime
		}

		// Collect new transitive deps (not yet in our deps map)
		// Also check for self-reference cycle
		newDeps := make(map[string]string)
		for transName, transVersion := range sourceDeps {
			// Check for self-reference (A depends on A)
			if transName == depName {
				cyclePath := append(path, depName, transName)
				return fmt.Errorf("%w: %s", ErrCyclicDependency, strings.Join(cyclePath, " -> "))
			}
			// Check for cycle back to an ancestor in the path
			for _, ancestor := range path {
				if transName == ancestor {
					cyclePath := append(path, depName, transName)
					return fmt.Errorf("%w: %s", ErrCyclicDependency, strings.Join(cyclePath, " -> "))
				}
			}
			if _, exists := deps[transName]; !exists {
				deps[transName] = transVersion
				newDeps[transName] = transVersion
			}
		}

		// Recurse to process only newly discovered deps
		// Pass newDeps as the deps parameter so we only process new items,
		// but all additions still go to the main deps map via the parent's deps[transName] assignments
		if len(newDeps) > 0 {
			newPath := append(path, depName)
			if err := resolveTransitiveSet(ctx, loader, newDeps, newPath, depth+1, visited, forRuntime, targetOS, requireEmbedded); err != nil {
				return err
			}
			// Merge recursive results back into main deps map
			for name, version := range newDeps {
				if _, exists := deps[name]; !exists {
					deps[name] = version
				}
			}
		}
	}

	return nil
}
