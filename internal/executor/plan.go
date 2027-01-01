package executor

import (
	"fmt"
	"path"
	"runtime"
	"strings"
	"time"

	"github.com/tsukumogami/tsuku/internal/actions"
	"github.com/tsukumogami/tsuku/internal/bottletag"
)

// PlanFormatVersion is the current version of the installation plan format.
// Readers should reject plans with unsupported versions.
// Version history:
//   - Version 1: Original format with composite actions in plans
//   - Version 2: Composite actions decomposed to primitives (introduced in #440)
//   - Version 3: Nested dependencies for self-contained plans (introduced in #621)
//   - Version 4: Removed recipe_hash field (cache uses content-based hashing) (#1585)
//   - Version 5: Added ExitCode to PlanVerify for sandbox verification (#1942)
//
// PlanVerify.Additional (#2440) was added without a bump: it is additive
// and omitempty, so a v5 plan written before it existed decodes with an
// empty Additional and behaves exactly as it did. Bumping would have
// invalidated every golden plan for a field no recipe uses yet.
const PlanFormatVersion = 5

// InstallationPlan represents a fully-resolved, deterministic specification
// for installing a tool. Plans capture the exact URLs, checksums, and steps
// needed to reproduce an installation.
type InstallationPlan struct {
	// FormatVersion enables future evolution of the plan format.
	// See PlanFormatVersion for the current version.
	FormatVersion int `json:"format_version"`

	// StorageVersion records that whatever wrote this plan carried every
	// field. See install.PlanStorageVersion for what each version means; it
	// is not the plan format version, which tracks the shape of the plan
	// itself rather than the completeness of the writer.
	//
	// The field lives here, and not only on install.Plan, because a plan
	// reaches `tsuku install --plan` as a file rather than as a state.json
	// record, and the reader on that path has no recipe to fall back on.
	// Both writers stamp it: plan generation, and executor.ToStoragePlan by
	// carrying it across. Absent (0) means the file was written before the
	// conversion carried every field, so its dependency tree, verify block
	// and recipe type cannot be trusted to be absent on purpose.
	StorageVersion int `json:"storage_version,omitempty"`

	// Metadata
	Tool        string    `json:"tool"`
	Version     string    `json:"version"`
	Platform    Platform  `json:"platform"`
	GeneratedAt time.Time `json:"generated_at"`

	// Recipe provenance
	RecipeSource string `json:"recipe_source"` // "registry" or file path

	// Deterministic indicates whether the entire plan is deterministic.
	// A plan is deterministic only if ALL steps are deterministic.
	// False if any step uses ecosystem primitives (go_build, cargo_build, etc.)
	// which have residual non-determinism from compiler versions, native extensions, etc.
	Deterministic bool `json:"deterministic"`

	// Dependencies contains nested plans for install-time dependencies.
	// Each dependency may have its own dependencies, forming a tree.
	// Dependencies are installed in order before the main tool's steps.
	// The executor can skip dependencies that are already installed.
	Dependencies []DependencyPlan `json:"dependencies,omitempty"`

	// Resolved steps for this tool (not including dependency steps)
	Steps []ResolvedStep `json:"steps"`

	// Verify contains the verification command and pattern from the recipe.
	// This is needed when executing from a plan file without the original recipe.
	Verify *PlanVerify `json:"verify,omitempty"`

	// Metadata from the recipe (needed for install_binaries directory mode checks)
	RecipeType string `json:"recipe_type,omitempty"` // "tool" or "library"

	// Binaries mirrors recipe.Metadata.Binaries so the plan-based install
	// path (--plan, used by sandbox CI) can name the wrapper scripts the
	// same way the recipe-based install path does. ExtractBinariesFromPlan
	// reads this field first; without it, recipes whose binary name differs
	// from the recipe name (e.g., azure-cli installs `az`, httpie installs
	// `http`) get a wrapper pointing at a non-existent path.
	Binaries []string `json:"binaries,omitempty"`

	// RuntimeDependencies names the tool's runtime dependencies, whose own
	// plans are then among Dependencies. The homebrew steps read it to link
	// the tool to their libraries. Set only when the plan was made with
	// PlanConfig.IncludeRuntimeDeps.
	RuntimeDependencies []string `json:"runtime_dependencies,omitempty"`

	// RuntimeOnlyDependencies names the tools anywhere below Dependencies that
	// are installed but that the steps aren't built against: an ordinary
	// install doesn't show them to a source build either. Set only when the
	// plan was made with PlanConfig.IncludeRuntimeDeps.
	RuntimeOnlyDependencies []string `json:"runtime_only_dependencies,omitempty"`

	// SharedDependencies is DependencyPlan.SharedDependencies for a plan that
	// was cut out of a larger one, as the sandbox does. A plan holds all its
	// own dependencies, so a generated one never has this.
	SharedDependencies map[string]string `json:"shared_dependencies,omitempty"`
}

// DependencyPlan represents a nested installation plan for a dependency.
// It contains the same structure as InstallationPlan but is used for
// dependencies to enable recursive dependency trees.
type DependencyPlan struct {
	// Tool name
	Tool string `json:"tool"`
	// Resolved version
	Version string `json:"version"`
	// Nested dependencies (recursive)
	Dependencies []DependencyPlan `json:"dependencies,omitempty"`
	// Steps for this dependency
	Steps []ResolvedStep `json:"steps"`
	// Verify command for this dependency
	Verify *PlanVerify `json:"verify,omitempty"`
	// Recipe type
	RecipeType string `json:"recipe_type,omitempty"`
	// Runtime dependencies; see InstallationPlan.RuntimeDependencies
	RuntimeDependencies []string `json:"runtime_dependencies,omitempty"`
	// See InstallationPlan.RuntimeOnlyDependencies
	RuntimeOnlyDependencies []string `json:"runtime_only_dependencies,omitempty"`
	// SharedDependencies holds the install-time dependencies, own and
	// inherited, that aren't below this entry because another one needed them
	// first: name to version. They are installed before this one, and a
	// library gets run paths to the libraries among them. A source build's
	// flags don't take them into account. Left out with
	// PlanConfig.OmitSharedDeps, as in golden files.
	SharedDependencies map[string]string `json:"shared_dependencies,omitempty"`
}

// PlanVerify captures verification information from the recipe.
//
// Pattern and Patterns mirror VerifySection: Pattern is the legacy
// single-substring form, Patterns is the multi-substring AND-list.
// Recipes set one or the other (the validator rejects both), so the
// plan also carries one or the other.
type PlanVerify struct {
	Command  string   `json:"command,omitempty"`
	Pattern  string   `json:"pattern,omitempty"`
	Patterns []string `json:"patterns,omitempty"`
	ExitCode *int     `json:"exit_code,omitempty"` // Expected exit code (default: 0)

	// Additional carries the recipe's [[verify.additional]] entries so
	// sandbox verification can run them. Without this the entries are
	// dropped between recipe and plan and the checks they declare never
	// run there.
	Additional []PlanAdditionalVerify `json:"additional,omitempty"`
}

// PlanAdditionalVerify is one secondary verification command carried in
// the plan. It mirrors recipe.AdditionalVerify: the command must exit 0
// and Pattern must appear in its combined output.
type PlanAdditionalVerify struct {
	Command string `json:"command"`
	Pattern string `json:"pattern"`
}

// Platform identifies the target operating system and architecture.
type Platform struct {
	OS          string `json:"os"`                     // e.g., "linux", "darwin", "windows"
	Arch        string `json:"arch"`                   // e.g., "amd64", "arm64"
	LinuxFamily string `json:"linux_family,omitempty"` // e.g., "debian", "fedora" (only when recipe uses family-specific steps)
}

// ResolvedStep represents a single installation step with all templates
// expanded and parameters resolved.
type ResolvedStep struct {
	// Action is the action name (e.g., "download", "extract", "install_binaries")
	Action string `json:"action"`

	// Phase is the lifecycle phase for this step: "install", "post-install", etc.
	// Empty string means the recipe did not name one, in which case the action
	// decides -- see StepPhase. Do not resolve it here at plan-generation time:
	// the resolved value would be frozen into stored plans, so a later change to
	// an action's phase would not reach plans already written to state.json.
	Phase string `json:"phase,omitempty"`

	// Params contains the resolved action parameters
	Params map[string]interface{} `json:"params"`

	// Evaluable indicates whether this step can be deterministically reproduced.
	// False for run_command, ecosystem installs (npm, pip, cargo, etc.)
	Evaluable bool `json:"evaluable"`

	// Deterministic indicates whether this step produces identical results
	// given identical inputs. Tier 1 (core) primitives are deterministic.
	// Tier 2 (ecosystem) primitives like go_build, cargo_build have residual
	// non-determinism from compiler versions, native extensions, etc.
	Deterministic bool `json:"deterministic"`

	// For download steps only - these capture the resolved URL and computed checksum
	URL      string `json:"url,omitempty"`
	Checksum string `json:"checksum,omitempty"` // SHA256 in hex format
	Size     int64  `json:"size,omitempty"`     // File size in bytes
}

// ActionEvaluability classifies actions by whether they can be deterministically
// evaluated and reproduced. This map is used during plan generation to set
// the Evaluable field on ResolvedStep.
//
// As of format version 2, plans only contain primitive actions. Composite
// actions are decomposed during plan generation.
//
// Evaluable actions have predictable, reproducible outcomes:
// - Download actions: URL and checksum can be captured
// - File operations: Parameters are deterministic
//
// Non-evaluable actions cannot guarantee reproducibility:
// - run_command: Arbitrary shell execution
// - Package manager actions: External dependency resolution
var ActionEvaluability = map[string]bool{
	// Primitive actions - evaluable (direct execution with deterministic outcomes)
	"download_file":         true, // Primitive: requires checksum, used in plans
	"extract":               true,
	"chmod":                 true,
	"install_binaries":      true,
	"set_env":               true,
	"set_rpath":             true,
	"link_dependencies":     true,
	"install_libraries":     true,
	"validate_checksum":     true,
	"install_shell_init":    true, // Lifecycle: copies init scripts to shell.d
	"install_program_files": true, // Lifecycle: copies a tool's program files into its data dir
	"desktop_entry":         true, // Lifecycle: writes a Linux desktop entry and icon

	// Ecosystem primitives - evaluable through ecosystem-specific configuration
	"npm_exec": true,

	// System package actions - not evaluable (external package managers)
	"apt_install":    false,
	"apt_repo":       false,
	"apt_ppa":        false,
	"brew_install":   false,
	"brew_cask":      false,
	"dnf_install":    false,
	"dnf_repo":       false,
	"pacman_install": false,
	"apk_install":    false,
	"zypper_install": false,

	// Ecosystem package managers - not evaluable (external dependency resolution)
	"npm_install":   false,
	"pipx_install":  false,
	"cargo_install": false,
	"gem_install":   false,
	"cpan_install":  false,
	"go_install":    false,
	"nix_install":   false,

	// Shell execution - not evaluable (arbitrary commands)
	"run_command": false,
}

// IsActionEvaluable returns whether an action can be deterministically evaluated.
// Unknown actions are considered non-evaluable for safety.
func IsActionEvaluable(action string) bool {
	evaluable, known := ActionEvaluability[action]
	if !known {
		// Unknown actions are not evaluable for safety
		return false
	}
	return evaluable
}

// ExtractBinariesFromPlan returns the binary dest paths registered by install_binaries
// steps in the plan. The caller uses these to create correctly named symlinks in
// $TSUKU_HOME/tools/current/. Without this list, symlink creation falls back to
// bin/<toolname>, which is wrong when the installed binary has a different name
// (e.g., argo-cd installs argocd, golang installs go/gofmt).
//
// Per-step install_binaries inference takes precedence over plan.Binaries because
// it can be platform-conditional via `when` clauses (see make.toml, which ships
// `bin/make` on Linux and `bin/gmake` on macOS). plan.Binaries (mirrored from
// recipe.Metadata.Binaries) is the fallback for recipes whose actions don't
// decompose to install_binaries — pipx_install, in particular, leaves no
// install_binaries step in the plan, so its executables can't be inferred from
// per-step params.
//
// Applies the same normalization as the install_binaries action:
// - binaries mode: string "foo" → "bin/foo", string "src/foo" → "bin/foo"
// - directory mode: paths kept as-is (e.g., "bin/cmake", "cargo/bin/cargo")
// - map {src, dest}: uses dest directly
func ExtractBinariesFromPlan(plan *InstallationPlan) []string {
	if binaries := extractBinariesFromSteps(plan.Steps); len(binaries) > 0 {
		return binaries
	}
	return plan.Binaries
}

// ExtractBinariesFromSteps is ExtractBinariesFromPlan over a bare step list, so
// a DependencyPlan -- which carries steps but is not an InstallationPlan -- can
// be asked the same question.
func ExtractBinariesFromSteps(steps []ResolvedStep) []string {
	return extractBinariesFromSteps(steps)
}

func extractBinariesFromSteps(steps []ResolvedStep) []string {
	var binaries []string
	seen := make(map[string]bool)
	for _, step := range steps {
		// npm_exec and pipx_install create bin/<exe> symlinks themselves; extract
		// their executables so the install manager creates tools/current/ symlinks.
		if step.Action == "npm_exec" || step.Action == "pip_exec" {
			var names []string
			switch v := step.Params["executables"].(type) {
			case []string:
				names = v
			case []interface{}:
				for _, item := range v {
					if s, ok := item.(string); ok {
						names = append(names, s)
					}
				}
			}
			for _, name := range names {
				if seen[name] {
					continue
				}
				seen[name] = true
				binaries = append(binaries, path.Join("bin", name))
			}
			continue
		}
		// app_bundle writes bin/<name> wrappers for its binaries, so it
		// follows the same binaries-mode normalization as install_binaries.
		if step.Action != "install_binaries" && step.Action != "app_bundle" {
			continue
		}
		// Prefer "outputs" key, fall back to "binaries" (deprecated alias)
		raw, ok := step.Params["outputs"]
		if !ok {
			raw, ok = step.Params["binaries"]
			if !ok {
				continue
			}
		}
		installMode, _ := step.Params["install_mode"].(string)
		isDirectoryMode := installMode == "directory" || installMode == "directory_wrapped"

		items, ok := raw.([]interface{})
		if !ok {
			continue
		}
		for _, item := range items {
			var destPath string
			switch v := item.(type) {
			case string:
				if isDirectoryMode {
					destPath = v
				} else {
					destPath = path.Join("bin", path.Base(v))
				}
			case map[string]interface{}:
				if dest, ok := v["dest"].(string); ok {
					destPath = dest
				}
			}
			if destPath != "" {
				binaryName := path.Base(destPath)
				if !seen[binaryName] {
					binaries = append(binaries, destPath)
					seen[binaryName] = true
				}
			}
		}
	}
	return binaries
}

// ValidationError describes a plan validation failure.
type ValidationError struct {
	Step    int    // 0-indexed step number
	Action  string // Action name that failed validation
	Message string // Human-readable error description
}

// Error implements the error interface for ValidationError.
func (e *ValidationError) Error() string {
	return fmt.Sprintf("step %d (%s): %s", e.Step, e.Action, e.Message)
}

// PlanValidationError wraps multiple validation errors into a single error.
type PlanValidationError struct {
	Errors []ValidationError
}

// Error implements the error interface for PlanValidationError.
func (e *PlanValidationError) Error() string {
	if len(e.Errors) == 0 {
		return "plan validation failed"
	}
	if len(e.Errors) == 1 {
		return fmt.Sprintf("invalid plan: %s", e.Errors[0].Error())
	}
	var msgs []string
	for _, err := range e.Errors {
		msgs = append(msgs, err.Error())
	}
	return fmt.Sprintf("invalid plan: %d errors:\n  - %s", len(e.Errors), strings.Join(msgs, "\n  - "))
}

// ValidatePlan checks that a plan contains valid actions and that
// download actions have required checksum data. Returns nil if the plan is valid,
// or a PlanValidationError containing all validation failures.
//
// Validation rules:
//   - Platform must match the current OS and architecture
//   - Decomposable (composite) actions must be decomposed at eval time
//   - Unknown actions are rejected
//   - The composite "download" action is rejected (use download_file primitive)
//   - download_file actions must have a non-empty Checksum field (security requirement)
//   - Format version must be supported (version 2 through 5)
//   - All nested dependencies are validated recursively
//
// Note: Non-evaluable actions like npm_install, run_command, etc. are allowed
// in plans even though they're not primitives - they execute as-is without
// decomposition.
func ValidatePlan(plan *InstallationPlan) error {
	var errors []ValidationError

	// Check format version (version 2 for legacy, version 3 for nested deps)
	if plan.FormatVersion < 2 {
		errors = append(errors, ValidationError{
			Step:    -1,
			Action:  "",
			Message: fmt.Sprintf("unsupported plan format version %d (expected >= 2)", plan.FormatVersion),
		})
	}

	// Check platform compatibility
	if plan.Platform.OS != runtime.GOOS || plan.Platform.Arch != runtime.GOARCH {
		errors = append(errors, ValidationError{
			Step:   -1,
			Action: "",
			Message: fmt.Sprintf("plan is for %s-%s, but this system is %s-%s",
				plan.Platform.OS, plan.Platform.Arch, runtime.GOOS, runtime.GOARCH),
		})
	}

	// Validate each step
	for i, step := range plan.Steps {
		// Reject composite download action - should be decomposed to download_file
		if step.Action == "download" {
			errors = append(errors, ValidationError{
				Step:    i,
				Action:  step.Action,
				Message: "download action should not appear in plans (use download_file primitive)",
			})
			continue
		}

		// Check if action is decomposable (composite) - these should have been decomposed
		if actions.IsDecomposable(step.Action) {
			errors = append(errors, ValidationError{
				Step:    i,
				Action:  step.Action,
				Message: fmt.Sprintf("composite action %q should have been decomposed at eval time", step.Action),
			})
			continue
		}

		// Check if action is unknown
		if actions.Get(step.Action) == nil {
			errors = append(errors, ValidationError{
				Step:    i,
				Action:  step.Action,
				Message: fmt.Sprintf("unknown action %q", step.Action),
			})
			continue
		}

		// Check checksum for download_file actions
		if step.Action == "download_file" {
			hasChecksum := step.Checksum != ""
			if !hasChecksum {
				// Also check params for checksum
				if params := step.Params; params != nil {
					if cs, ok := params["checksum"].(string); ok && cs != "" {
						hasChecksum = true
					}
				}
			}
			if !hasChecksum {
				errors = append(errors, ValidationError{
					Step:    i,
					Action:  step.Action,
					Message: "download_file action missing checksum (security requirement)",
				})
			}
		}
	}

	// Validate nested dependencies recursively
	for _, dep := range plan.Dependencies {
		depErrors := validateDependencyPlan(&dep, plan.Tool)
		errors = append(errors, depErrors...)
	}

	// Refuse Homebrew bottles built for a newer macOS than this host
	if plan.Platform.OS == "darwin" {
		if host := hostMacOSVersion(); host > 0 {
			errors = append(errors, bottleFloorErrors(plan.Steps, "", host)...)
			for i := range plan.Dependencies {
				errors = append(errors, dependencyBottleFloorErrors(&plan.Dependencies[i], plan.Tool, host)...)
			}
		}
	}

	if len(errors) > 0 {
		return &PlanValidationError{Errors: errors}
	}
	return nil
}

// hostMacOSVersion returns this machine's macOS major version, or 0 when
// it isn't macOS. A variable so tests can stand in for a Mac.
var hostMacOSVersion = bottletag.HostMacOSVersion

// bottleFloorErrors reports each homebrew_relocate step whose recorded
// bottle_tag names a macOS newer than host. Steps without a bottle_tag
// come from plans written before the tag was recorded and aren't checked.
func bottleFloorErrors(steps []ResolvedStep, prefix string, host int) []ValidationError {
	var errors []ValidationError
	for i, step := range steps {
		if step.Action != "homebrew_relocate" {
			continue
		}
		tag, _ := step.Params["bottle_tag"].(string)
		if tag == "" {
			continue
		}
		if err := bottletag.CheckForHost(tag, host); err != nil {
			errors = append(errors, ValidationError{
				Step:    i,
				Action:  step.Action,
				Message: prefix + err.Error(),
			})
		}
	}
	return errors
}

// dependencyBottleFloorErrors applies bottleFloorErrors to a dependency
// plan and its own dependencies.
func dependencyBottleFloorErrors(dep *DependencyPlan, parentTool string, host int) []ValidationError {
	prefix := fmt.Sprintf("dependency %s (of %s): ", dep.Tool, parentTool)
	errors := bottleFloorErrors(dep.Steps, prefix, host)
	for i := range dep.Dependencies {
		errors = append(errors, dependencyBottleFloorErrors(&dep.Dependencies[i], dep.Tool, host)...)
	}
	return errors
}

// validateDependencyPlan validates a nested dependency plan recursively.
// The parentTool parameter is used for error context.
func validateDependencyPlan(dep *DependencyPlan, parentTool string) []ValidationError {
	var errors []ValidationError
	prefix := fmt.Sprintf("dependency %s (of %s)", dep.Tool, parentTool)

	// Validate each step in the dependency
	for i, step := range dep.Steps {
		// Reject composite download action
		if step.Action == "download" {
			errors = append(errors, ValidationError{
				Step:    i,
				Action:  step.Action,
				Message: fmt.Sprintf("%s: download action should not appear in plans", prefix),
			})
			continue
		}

		// Check if action is decomposable
		if actions.IsDecomposable(step.Action) {
			errors = append(errors, ValidationError{
				Step:    i,
				Action:  step.Action,
				Message: fmt.Sprintf("%s: composite action %q should have been decomposed", prefix, step.Action),
			})
			continue
		}

		// Check if action is unknown
		if actions.Get(step.Action) == nil {
			errors = append(errors, ValidationError{
				Step:    i,
				Action:  step.Action,
				Message: fmt.Sprintf("%s: unknown action %q", prefix, step.Action),
			})
			continue
		}

		// Check checksum for download_file actions
		if step.Action == "download_file" {
			hasChecksum := step.Checksum != ""
			if !hasChecksum {
				if params := step.Params; params != nil {
					if cs, ok := params["checksum"].(string); ok && cs != "" {
						hasChecksum = true
					}
				}
			}
			if !hasChecksum {
				errors = append(errors, ValidationError{
					Step:    i,
					Action:  step.Action,
					Message: fmt.Sprintf("%s: download_file action missing checksum", prefix),
				})
			}
		}
	}

	// Recursively validate nested dependencies
	for _, nestedDep := range dep.Dependencies {
		nestedErrors := validateDependencyPlan(&nestedDep, dep.Tool)
		errors = append(errors, nestedErrors...)
	}

	return errors
}

// ValidatePlanStrict is a stricter version of ValidatePlan that returns
// individual errors for inspection. It returns the same errors as ValidatePlan
// but in slice form for programmatic access.
func ValidatePlanStrict(plan *InstallationPlan) []ValidationError {
	err := ValidatePlan(plan)
	if err == nil {
		return nil
	}
	if pve, ok := err.(*PlanValidationError); ok {
		return pve.Errors
	}
	return nil
}
