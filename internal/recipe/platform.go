package recipe

import (
	"fmt"
	"runtime"
	"slices"
	"strings"

	"github.com/tsukumogami/tsuku/internal/platform"
)

// UnsupportedPlatformError is returned when a recipe doesn't support the current platform
type UnsupportedPlatformError struct {
	RecipeName           string
	CurrentOS            string
	CurrentArch          string
	CurrentLibc          string
	SupportedOS          []string
	SupportedArch        []string
	SupportedLibc        []string
	UnsupportedPlatforms []string
	UnsupportedReason    string

	// Retired says that the recipe can't be installed anywhere. See
	// Recipe.Retired.
	Retired bool
}

// Platform names the current platform. On Linux the name includes the libc,
// as in "linux/amd64 (glibc)".
func (e *UnsupportedPlatformError) Platform() string {
	if e.CurrentOS == "linux" && e.CurrentLibc != "" {
		return fmt.Sprintf("%s/%s (%s)", e.CurrentOS, e.CurrentArch, e.CurrentLibc)
	}
	return fmt.Sprintf("%s/%s", e.CurrentOS, e.CurrentArch)
}

func (e *UnsupportedPlatformError) Error() string {
	if e.Retired {
		return fmt.Sprintf("recipe '%s' can't be installed anymore: %s", e.RecipeName, e.UnsupportedReason)
	}

	var msg strings.Builder

	fmt.Fprintf(&msg, "recipe '%s' is not available for %s\n\n",
		e.RecipeName, e.Platform())

	// Determine if we have constraints to show
	hasAllowlist := len(e.SupportedOS) > 0 || len(e.SupportedArch) > 0 || len(e.SupportedLibc) > 0
	hasDenylist := len(e.UnsupportedPlatforms) > 0

	if hasAllowlist || hasDenylist {
		msg.WriteString("Platform constraints:\n")

		// Show allowlist
		osStr := "all"
		if len(e.SupportedOS) > 0 {
			osStr = strings.Join(e.SupportedOS, ", ")
		}

		archStr := "all"
		if len(e.SupportedArch) > 0 {
			archStr = strings.Join(e.SupportedArch, ", ")
		}

		fmt.Fprintf(&msg, "  Allowed: %s OS, %s arch\n", osStr, archStr)

		// Show libc constraint if present
		if len(e.SupportedLibc) > 0 {
			fmt.Fprintf(&msg, "  Libc: %s\n", strings.Join(e.SupportedLibc, ", "))
		}

		// Show denylist if present
		if hasDenylist {
			fmt.Fprintf(&msg, "  Except: %s\n", strings.Join(e.UnsupportedPlatforms, ", "))
		}
	}

	// Show reason if present
	if e.UnsupportedReason != "" {
		fmt.Fprintf(&msg, "\nReason: %s\n", e.UnsupportedReason)
	}

	return msg.String()
}

// TsukuSupportedOS returns the operating systems that tsuku supports
func TsukuSupportedOS() []string {
	return []string{"linux", "darwin"}
}

// TsukuSupportedArch returns the architectures that tsuku supports
func TsukuSupportedArch() []string {
	return []string{"amd64", "arm64"}
}

// containsString checks if a string slice contains a given value
func containsString(slice []string, value string) bool {
	for _, item := range slice {
		if item == value {
			return true
		}
	}
	return false
}

// SupportsPlatform returns true if the recipe supports the given OS and architecture.
// Uses complementary hybrid: (allowlist_os × allowlist_arch) - denylist_platforms
//
// Platform support is computed as:
//  1. Build Cartesian product of supported_os × supported_arch (defaults: all OS, all arch)
//  2. Remove platforms in unsupported_platforms list (default: empty)
//
// Examples:
//   - Missing fields: supports all platforms
//   - supported_os = ["linux"]: supports Linux on any arch
//   - unsupported_platforms = ["darwin/arm64"]: supports all except macOS ARM64
//   - supported_os = ["linux", "darwin"] + unsupported_platforms = ["darwin/arm64"]:
//     supports Linux (any arch) and macOS (non-ARM64)
func (r *Recipe) SupportsPlatform(targetOS, targetArch string) bool {
	// Build allowlist with defaults
	// nil = use defaults (tsuku-supported platforms)
	// empty slice [] = explicit empty set (no platforms)
	supportedOS := r.Metadata.SupportedOS
	if supportedOS == nil {
		supportedOS = TsukuSupportedOS() // Default: tsuku-supported OS
	}

	supportedArch := r.Metadata.SupportedArch
	if supportedArch == nil {
		supportedArch = TsukuSupportedArch() // Default: tsuku-supported arch
	}

	// Check if in Cartesian product (allowlist)
	inAllowlist := containsString(supportedOS, targetOS) && containsString(supportedArch, targetArch)
	if !inAllowlist {
		return false
	}

	// Check if in denylist (exceptions)
	platformTuple := fmt.Sprintf("%s/%s", targetOS, targetArch)
	inDenylist := containsString(r.Metadata.UnsupportedPlatforms, platformTuple)

	return !inDenylist
}

// SupportsPlatformWithLibc returns true if the recipe supports the given OS, architecture, and libc.
// This extends SupportsPlatform with libc constraint checking.
//
// Libc constraint semantics:
//   - Empty supported_libc: all libc types allowed (glibc and musl)
//   - Non-empty: only listed types allowed (allowlist)
//   - Libc constraint only applies when targetOS is "linux"
func (r *Recipe) SupportsPlatformWithLibc(targetOS, targetArch, targetLibc string) bool {
	// First check OS/arch constraints
	if !r.SupportsPlatform(targetOS, targetArch) {
		return false
	}

	// Libc constraint only applies to Linux
	if targetOS != "linux" {
		return true
	}

	// Check os/arch/libc denylist entries (e.g., "linux/arm64/musl")
	if targetLibc != "" {
		libcTuple := fmt.Sprintf("%s/%s/%s", targetOS, targetArch, targetLibc)
		if containsString(r.Metadata.UnsupportedPlatforms, libcTuple) {
			return false
		}
	}

	// Empty supported_libc means all libc types allowed
	if len(r.Metadata.SupportedLibc) == 0 {
		return true
	}

	// Check if target libc is in the allowlist
	return containsString(r.Metadata.SupportedLibc, targetLibc)
}

// SupportsPlatformRuntime is a convenience method that checks platform support
// using the current runtime's GOOS, GOARCH, and detected libc.
func (r *Recipe) SupportsPlatformRuntime() bool {
	libc := ""
	if runtime.GOOS == "linux" {
		libc = platform.DetectLibc()
	}
	return r.SupportsPlatformWithLibc(runtime.GOOS, runtime.GOARCH, libc)
}

// Retired reports whether the recipe is kept only to say why its tool can't be
// installed anymore: it leaves out every platform and gives a reason. Such a
// recipe is refused. One that leaves out only some platforms isn't, since its
// limits may be out of date.
func (r *Recipe) Retired() bool {
	return r.Metadata.UnsupportedReason != "" && len(r.GetSupportedPlatforms()) == 0
}

// RetiredError returns the refusal of a retired recipe, and nil for any other
// recipe.
func (r *Recipe) RetiredError() error {
	if !r.Retired() {
		return nil
	}
	return r.NewUnsupportedPlatformError()
}

// NewUnsupportedPlatformError creates an UnsupportedPlatformError for the current platform
func (r *Recipe) NewUnsupportedPlatformError() *UnsupportedPlatformError {
	libc := ""
	if runtime.GOOS == "linux" {
		libc = platform.DetectLibc()
	}
	return r.NewUnsupportedPlatformErrorFor(runtime.GOOS, runtime.GOARCH, libc)
}

// NewUnsupportedPlatformErrorFor creates an UnsupportedPlatformError for the
// given platform. The libc may be empty.
func (r *Recipe) NewUnsupportedPlatformErrorFor(targetOS, targetArch, libc string) *UnsupportedPlatformError {
	return &UnsupportedPlatformError{
		RecipeName:           r.Metadata.Name,
		CurrentOS:            targetOS,
		CurrentArch:          targetArch,
		CurrentLibc:          libc,
		SupportedOS:          r.Metadata.SupportedOS,
		SupportedArch:        r.Metadata.SupportedArch,
		SupportedLibc:        r.Metadata.SupportedLibc,
		UnsupportedPlatforms: r.Metadata.UnsupportedPlatforms,
		UnsupportedReason:    r.Metadata.UnsupportedReason,
		Retired:              r.Retired(),
	}
}

// PlatformConstraintWarning represents a non-critical issue with platform constraints
type PlatformConstraintWarning struct {
	Message string
}

func (w *PlatformConstraintWarning) Error() string {
	return w.Message
}

// ValidatePlatformConstraints performs edge case validation on platform fields.
// Returns warnings for no-op constraints, errors for empty result sets or invalid values.
//
// Warnings (fail in strict mode):
//   - unsupported_platforms contains entry not in (supported_os × supported_arch)
//
// Errors:
//   - Result set of supported platforms is empty (all platforms excluded) and
//     the recipe gives no unsupported_reason; with one it is retired
//   - supported_libc contains invalid values (must be "glibc" or "musl")
func (r *Recipe) ValidatePlatformConstraints() (warnings []PlatformConstraintWarning, err error) {
	// Validate libc constraint values
	for _, libc := range r.Metadata.SupportedLibc {
		if !slices.Contains(platform.ValidLibcTypes, libc) {
			return warnings, fmt.Errorf(
				"supported_libc contains invalid value '%s'; must be one of: %v",
				libc, platform.ValidLibcTypes,
			)
		}
	}

	// Compute effective supported platforms
	// nil = use defaults (tsuku-supported platforms)
	// empty slice [] = explicit empty set (no platforms)
	supportedOS := r.Metadata.SupportedOS
	if supportedOS == nil {
		supportedOS = TsukuSupportedOS()
	}

	supportedArch := r.Metadata.SupportedArch
	if supportedArch == nil {
		supportedArch = TsukuSupportedArch()
	}

	// Build Cartesian product
	allowedPlatforms := make(map[string]bool)
	for _, os := range supportedOS {
		for _, arch := range supportedArch {
			allowedPlatforms[fmt.Sprintf("%s/%s", os, arch)] = true
		}
	}

	// Check for no-op exclusions (warning in strict mode)
	for _, unsupported := range r.Metadata.UnsupportedPlatforms {
		parts := strings.SplitN(unsupported, "/", 3)
		if len(parts) == 3 {
			// os/arch/libc format: validate os/arch is reachable, libc is valid
			baseKey := parts[0] + "/" + parts[1]
			if !allowedPlatforms[baseKey] {
				warnings = append(warnings, PlatformConstraintWarning{
					Message: fmt.Sprintf(
						"unsupported_platforms contains '%s' which is not in (supported_os × supported_arch); this constraint has no effect",
						unsupported,
					),
				})
			} else if !slices.Contains(platform.ValidLibcTypes, parts[2]) {
				return warnings, fmt.Errorf(
					"unsupported_platforms contains '%s' with invalid libc '%s'; must be one of: %v",
					unsupported, parts[2], platform.ValidLibcTypes,
				)
			}
			// Don't remove base platform from allowedPlatforms: only the specific libc is blocked
			continue
		}
		if !allowedPlatforms[unsupported] {
			warnings = append(warnings, PlatformConstraintWarning{
				Message: fmt.Sprintf(
					"unsupported_platforms contains '%s' which is not in (supported_os × supported_arch); this constraint has no effect",
					unsupported,
				),
			})
		} else {
			delete(allowedPlatforms, unsupported)
		}
	}

	// Check for empty result set (error, unless the recipe is retired)
	if len(allowedPlatforms) == 0 && !r.Retired() {
		return warnings, fmt.Errorf(
			"platform constraints result in no supported platforms (all platforms excluded); to retire the recipe, give an unsupported_reason",
		)
	}

	return warnings, nil
}

// GetSupportedPlatforms returns a list of all supported platform tuples ("os/arch")
// after applying the complementary hybrid constraint logic.
func (r *Recipe) GetSupportedPlatforms() []string {
	supportedOS := r.Metadata.SupportedOS
	if supportedOS == nil {
		supportedOS = TsukuSupportedOS()
	}

	supportedArch := r.Metadata.SupportedArch
	if supportedArch == nil {
		supportedArch = TsukuSupportedArch()
	}

	// Build Cartesian product
	var platforms []string
	for _, os := range supportedOS {
		for _, arch := range supportedArch {
			platform := fmt.Sprintf("%s/%s", os, arch)
			// Skip if in denylist
			if !containsString(r.Metadata.UnsupportedPlatforms, platform) {
				platforms = append(platforms, platform)
			}
		}
	}

	return platforms
}

// FormatPlatformConstraints returns a human-readable string describing the platform constraints.
// Used for displaying constraints in commands like `tsuku info`.
func (r *Recipe) FormatPlatformConstraints() string {
	if r.Retired() {
		return fmt.Sprintf("none | Reason: %s", r.Metadata.UnsupportedReason)
	}

	hasConstraints := len(r.Metadata.SupportedOS) > 0 ||
		len(r.Metadata.SupportedArch) > 0 ||
		len(r.Metadata.SupportedLibc) > 0 ||
		len(r.Metadata.UnsupportedPlatforms) > 0

	if !hasConstraints {
		return "all platforms"
	}

	var parts []string

	// Show OS constraints
	if len(r.Metadata.SupportedOS) > 0 {
		parts = append(parts, fmt.Sprintf("OS: %s", strings.Join(r.Metadata.SupportedOS, ", ")))
	} else {
		parts = append(parts, "OS: all")
	}

	// Show arch constraints
	if len(r.Metadata.SupportedArch) > 0 {
		parts = append(parts, fmt.Sprintf("Arch: %s", strings.Join(r.Metadata.SupportedArch, ", ")))
	} else {
		parts = append(parts, "Arch: all")
	}

	// Show libc constraints
	if len(r.Metadata.SupportedLibc) > 0 {
		parts = append(parts, fmt.Sprintf("Libc: %s", strings.Join(r.Metadata.SupportedLibc, ", ")))
	}

	// Show exceptions
	if len(r.Metadata.UnsupportedPlatforms) > 0 {
		parts = append(parts, fmt.Sprintf("Except: %s", strings.Join(r.Metadata.UnsupportedPlatforms, ", ")))
	}

	// Show reason if present
	if r.Metadata.UnsupportedReason != "" {
		parts = append(parts, fmt.Sprintf("Reason: %s", r.Metadata.UnsupportedReason))
	}

	return strings.Join(parts, " | ")
}

// StepValidationError represents an error found during step validation
type StepValidationError struct {
	StepIndex int
	Message   string
}

func (e *StepValidationError) Error() string {
	return fmt.Sprintf("step %d: %s", e.StepIndex, e.Message)
}

// ValidateStepsAgainstPlatforms validates that step mappings are consistent
// with the recipe's platform constraints.
//
// This validation checks:
// 1. os_mapping keys exist in the final set of supported OS values
// 2. arch_mapping keys exist in the final set of supported arch values
// 3. when clause platform tuples and OS arrays
//
// Returns a slice of errors for any inconsistencies found.
func (r *Recipe) ValidateStepsAgainstPlatforms() []error {
	// The steps of a retired recipe never run, so they may stay as they were.
	if r.Retired() {
		return nil
	}

	var errors []error

	// Get final supported platforms and extract unique OS/arch sets
	platforms := r.GetSupportedPlatforms()
	supportedOS := make(map[string]bool)
	supportedArch := make(map[string]bool)

	for _, platform := range platforms {
		parts := strings.Split(platform, "/")
		if len(parts) == 2 {
			supportedOS[parts[0]] = true
			supportedArch[parts[1]] = true
		}
	}

	// Validate each step
	for i, step := range r.Steps {
		// Check os_mapping
		if osMapping, ok := step.Params["os_mapping"].(map[string]interface{}); ok {
			for os := range osMapping {
				if !supportedOS[os] {
					errors = append(errors, &StepValidationError{
						StepIndex: i,
						Message:   fmt.Sprintf("os_mapping contains '%s' which is not in the recipe's supported platforms", os),
					})
				}
			}
		}

		// Check arch_mapping
		if archMapping, ok := step.Params["arch_mapping"].(map[string]interface{}); ok {
			for arch := range archMapping {
				if !supportedArch[arch] {
					errors = append(errors, &StepValidationError{
						StepIndex: i,
						Message:   fmt.Sprintf("arch_mapping contains '%s' which is not in the recipe's supported platforms", arch),
					})
				}
			}
		}

		// Validate when clause platform tuples and OS arrays
		if step.When != nil {
			// Validate platform tuples exist in supported platforms
			for _, p := range step.When.Platform {
				// Check tuple format
				if !strings.Contains(p, "/") {
					errors = append(errors, &StepValidationError{
						StepIndex: i,
						Message:   fmt.Sprintf("when.platform contains invalid tuple '%s' (must be 'os/arch' format)", p),
					})
					continue
				}

				// Check against supported platforms
				if !containsString(platforms, p) {
					errors = append(errors, &StepValidationError{
						StepIndex: i,
						Message:   fmt.Sprintf("when.platform contains '%s' which is not in the recipe's supported platforms", p),
					})
				}
			}

			// Validate OS values exist in supported OS set
			for _, os := range step.When.OS {
				if !supportedOS[os] {
					errors = append(errors, &StepValidationError{
						StepIndex: i,
						Message:   fmt.Sprintf("when.os contains '%s' which is not in the recipe's supported platforms", os),
					})
				}
			}

			// Validate libc filter
			if len(step.When.Libc) > 0 {
				// libc filter is only valid when OS is omitted or includes "linux"
				if len(step.When.OS) > 0 && !slices.Contains(step.When.OS, "linux") {
					errors = append(errors, &StepValidationError{
						StepIndex: i,
						Message:   "when.libc is only valid when os includes 'linux' or is omitted",
					})
				}

				// Validate libc values
				for _, libc := range step.When.Libc {
					if !slices.Contains(platform.ValidLibcTypes, libc) {
						errors = append(errors, &StepValidationError{
							StepIndex: i,
							Message:   fmt.Sprintf("when.libc contains invalid value '%s'; must be one of: %v", libc, platform.ValidLibcTypes),
						})
					}
				}
			}

			// Validate GPU filter values
			if len(step.When.GPU) > 0 {
				for _, gpu := range step.When.GPU {
					if !slices.Contains(platform.ValidGPUTypes, gpu) {
						errors = append(errors, &StepValidationError{
							StepIndex: i,
							Message:   fmt.Sprintf("when.gpu contains invalid value '%s'; must be one of: %v", gpu, platform.ValidGPUTypes),
						})
					}
				}
			}
		}
	}

	return errors
}
