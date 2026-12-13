package recipe

import (
	"fmt"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/BurntSushi/toml"
)

// Recipe represents an action-based recipe
type Recipe struct {
	Metadata  MetadataSection `toml:"metadata"`
	Version   VersionSection  `toml:"version"`
	Resources []Resource      `toml:"resources,omitempty"`
	Patches   []Patch         `toml:"patches,omitempty"`
	Steps     []Step          `toml:"steps"`
	Verify    *VerifySection  `toml:"verify,omitempty"`
}

// Resource represents an additional download required for source builds.
// Resources are staged to specified directories before the build starts.
type Resource struct {
	Name     string `toml:"name"`     // Unique identifier for the resource
	URL      string `toml:"url"`      // Download URL for the resource archive
	Checksum string `toml:"checksum"` // SHA256 checksum for verification
	Dest     string `toml:"dest"`     // Destination directory relative to source (e.g., "deps/tree-sitter-c")
}

// Patch represents a source modification to apply before building.
// Patches can be URL-based or inline (embedded in the recipe).
type Patch struct {
	URL      string `toml:"url,omitempty"`      // URL to download patch file (mutually exclusive with Data)
	Data     string `toml:"data,omitempty"`     // Inline patch content (mutually exclusive with URL)
	Checksum string `toml:"checksum,omitempty"` // SHA256 checksum for URL-based patches (required for url, optional for data)
	Strip    int    `toml:"strip,omitempty"`    // Strip level for patch command (-p flag), default 1
	Subdir   string `toml:"subdir,omitempty"`   // Subdirectory to apply patch in (relative to source root)
}

// TextReplace represents a text substitution (maps to Homebrew's inreplace).
type TextReplace struct {
	File        string `toml:"file"`            // File path relative to source root
	Pattern     string `toml:"pattern"`         // Pattern to find (literal string or regex)
	Replacement string `toml:"replacement"`     // Replacement text
	IsRegex     bool   `toml:"regex,omitempty"` // If true, treat pattern as regex
}

// ToTOML serializes the recipe to TOML format.
// This handles the special step encoding where action params are flattened.
func (r *Recipe) ToTOML() ([]byte, error) {
	var buf strings.Builder

	// Encode metadata section
	buf.WriteString("[metadata]\n")
	if r.Metadata.Name != "" {
		buf.WriteString(fmt.Sprintf("name = %q\n", r.Metadata.Name))
	}
	if r.Metadata.Description != "" {
		buf.WriteString(fmt.Sprintf("description = %q\n", r.Metadata.Description))
	}
	if r.Metadata.Homepage != "" {
		buf.WriteString(fmt.Sprintf("homepage = %q\n", r.Metadata.Homepage))
	}
	if r.Metadata.Type != "" {
		buf.WriteString(fmt.Sprintf("type = %q\n", r.Metadata.Type))
	}
	if r.Metadata.VersionFormat != "" {
		buf.WriteString(fmt.Sprintf("version_format = %q\n", r.Metadata.VersionFormat))
	}
	buf.WriteString("\n")

	// Encode version section
	buf.WriteString("[version]\n")
	if r.Version.Source != "" {
		buf.WriteString(fmt.Sprintf("source = %q\n", r.Version.Source))
	}
	if r.Version.GitHubRepo != "" {
		buf.WriteString(fmt.Sprintf("github_repo = %q\n", r.Version.GitHubRepo))
	}
	if r.Version.TagPrefix != "" {
		buf.WriteString(fmt.Sprintf("tag_prefix = %q\n", r.Version.TagPrefix))
	}
	if r.Version.Module != "" {
		buf.WriteString(fmt.Sprintf("module = %q\n", r.Version.Module))
	}
	if r.Version.Formula != "" {
		buf.WriteString(fmt.Sprintf("formula = %q\n", r.Version.Formula))
	}
	buf.WriteString("\n")

	// Encode resources - each resource as [[resources]]
	for _, res := range r.Resources {
		buf.WriteString("[[resources]]\n")
		buf.WriteString(fmt.Sprintf("name = %q\n", res.Name))
		buf.WriteString(fmt.Sprintf("url = %q\n", res.URL))
		if res.Checksum != "" {
			buf.WriteString(fmt.Sprintf("checksum = %q\n", res.Checksum))
		}
		buf.WriteString(fmt.Sprintf("dest = %q\n", res.Dest))
		buf.WriteString("\n")
	}

	// Encode patches - each patch as [[patches]]
	for _, patch := range r.Patches {
		buf.WriteString("[[patches]]\n")
		if patch.URL != "" {
			buf.WriteString(fmt.Sprintf("url = %q\n", patch.URL))
		}
		if patch.Data != "" {
			// Use triple-quoted string for multiline patch data
			buf.WriteString(fmt.Sprintf("data = %q\n", patch.Data))
		}
		if patch.Checksum != "" {
			buf.WriteString(fmt.Sprintf("checksum = %q\n", patch.Checksum))
		}
		if patch.Strip != 0 {
			buf.WriteString(fmt.Sprintf("strip = %d\n", patch.Strip))
		}
		if patch.Subdir != "" {
			buf.WriteString(fmt.Sprintf("subdir = %q\n", patch.Subdir))
		}
		buf.WriteString("\n")
	}

	// Encode steps - each step as [[steps]] with flattened params
	for _, step := range r.Steps {
		buf.WriteString("[[steps]]\n")
		stepMap := step.ToMap()
		enc := toml.NewEncoder(&buf)
		if err := enc.Encode(stepMap); err != nil {
			return nil, fmt.Errorf("failed to encode step: %w", err)
		}
		buf.WriteString("\n")
	}

	// Encode verify section (omit entirely for library recipes with nil Verify)
	if r.Verify != nil {
		buf.WriteString("[verify]\n")
		if r.Verify.Command != "" {
			buf.WriteString(fmt.Sprintf("command = %q\n", r.Verify.Command))
		}
		if r.Verify.Pattern != "" {
			buf.WriteString(fmt.Sprintf("pattern = %q\n", r.Verify.Pattern))
		}
		if len(r.Verify.Patterns) > 0 {
			buf.WriteString("patterns = [")
			for i, p := range r.Verify.Patterns {
				if i > 0 {
					buf.WriteString(", ")
				}
				buf.WriteString(fmt.Sprintf("%q", p))
			}
			buf.WriteString("]\n")
		}
		// Array-of-tables must follow the [verify] key-values. Dropping
		// these would hand the container a recipe whose additional
		// checks silently vanished.
		for _, a := range r.Verify.Additional {
			buf.WriteString("\n[[verify.additional]]\n")
			buf.WriteString(fmt.Sprintf("command = %q\n", a.Command))
			buf.WriteString(fmt.Sprintf("pattern = %q\n", a.Pattern))
		}
	}

	return []byte(buf.String()), nil
}

// MetadataSection contains recipe metadata
type MetadataSection struct {
	Name                     string   `toml:"name"`
	Description              string   `toml:"description"`
	Homepage                 string   `toml:"homepage"`
	VersionFormat            string   `toml:"version_format"`
	RequiresSudo             bool     `toml:"requires_sudo"`
	Dependencies             []string `toml:"dependencies"`               // Install-time dependencies (replaces implicit)
	RuntimeDependencies      []string `toml:"runtime_dependencies"`       // Runtime dependencies (replaces implicit)
	ExtraDependencies        []string `toml:"extra_dependencies"`         // Additional install-time dependencies (extends implicit)
	ExtraRuntimeDependencies []string `toml:"extra_runtime_dependencies"` // Additional runtime dependencies (extends implicit)
	Tier                     int      `toml:"tier"`                       // Installation tier: 1=binary, 2=package manager, 3=nix
	Type                     string   `toml:"type"`                       // Recipe type: "tool" (default) or "library"
	LLMValidation            string   `toml:"llm_validation,omitempty"`   // LLM validation status: "skipped" or empty
	Curated                  bool     `toml:"curated,omitempty"`          // True for handcrafted recipes in ci.curated
	Binaries                 []string `toml:"binaries,omitempty"`         // Explicit binary dest paths (each prefixed with bin/). Read by Recipe.ExtractBinaries and ExtractBinariesFromPlan when the recipe's actions don't decompose to install_binaries (homebrew, pipx_install).
	// Satisfies maps an ecosystem (homebrew, npm, pypi, ...) to the list
	// of package names this recipe satisfies in that ecosystem. The
	// reserved key "aliases" (see AliasesKey) is special: it lists
	// virtual aliases that may be claimed by multiple recipes; the
	// install command's picker engages when a typed alias resolves to
	// two or more satisfying recipes.
	Satisfies map[string][]string `toml:"satisfies,omitempty"` // Ecosystem name mappings + reserved "aliases" key

	// Platform constraints (optional, defaults provide universal support)
	SupportedOS          []string `toml:"supported_os,omitempty"`          // Allowed OS values (default: all OS)
	SupportedArch        []string `toml:"supported_arch,omitempty"`        // Allowed architecture values (default: all arch)
	SupportedLibc        []string `toml:"supported_libc,omitempty"`        // Allowed libc types: "glibc", "musl" (default: all)
	UnsupportedPlatforms []string `toml:"unsupported_platforms,omitempty"` // Platform exceptions in "os/arch" format (default: empty)
	UnsupportedReason    string   `toml:"unsupported_reason,omitempty"`    // Explanation for platform constraints

	// Notice is text tsuku prints after a successful install of this tool,
	// on platforms its when clause matches. Optional.
	Notice *RecipeNotice `toml:"notice,omitempty"`
}

// RecipeNotice is something a person must know about the install that just
// finished, printed as the last block of a successful `tsuku install <tool>`.
//
// It is printed only for the tool named on the command line (never for a
// dependency), only when the install actually ran (not when the tool was
// already installed or the install failed), and not under --quiet.
type RecipeNotice struct {
	Text string      `toml:"text"`
	When *WhenClause `toml:"when,omitempty"`
}

// UnmarshalTOML decodes a [metadata.notice] table. The when clause goes
// through the same parser as a step's, so it accepts the same shapes.
func (n *RecipeNotice) UnmarshalTOML(data interface{}) error {
	m, ok := data.(map[string]interface{})
	if !ok {
		return fmt.Errorf("metadata.notice must be a table")
	}
	if text, ok := m["text"]; ok {
		str, ok := text.(string)
		if !ok {
			return fmt.Errorf("metadata.notice.text must be a string")
		}
		n.Text = str
	}
	if whenRaw, ok := m["when"]; ok {
		whenData, ok := whenRaw.(map[string]interface{})
		if !ok {
			return fmt.Errorf("metadata.notice.when must be a table")
		}
		when, err := parseWhenClause(whenData)
		if err != nil {
			return fmt.Errorf("metadata.notice.when: %w", err)
		}
		n.When = when
	}
	return nil
}

// AppliesTo reports whether the notice should be shown on the given target.
// A nil notice never applies; a notice without a when clause applies
// everywhere.
func (n *RecipeNotice) AppliesTo(target Matchable) bool {
	if n == nil {
		return false
	}
	return n.When.Matches(target)
}

// DisplayText returns the notice text as it should be written to a terminal:
// exactly as the recipe wrote it, with no template expansion, except that
// control characters are removed so a recipe can't move the cursor, clear the
// screen or otherwise rewrite the terminal. Newline and tab are kept; a
// carriage return is dropped, so CRLF line endings become LF. Leading and
// trailing blank lines are trimmed.
func (n *RecipeNotice) DisplayText() string {
	if n == nil {
		return ""
	}
	return strings.Trim(stripControlChars(n.Text), "\n")
}

// stripControlChars removes C0 controls other than newline and tab, DEL, and
// C1 controls (U+0080-U+009F, which some terminals read as CSI and friends).
func stripControlChars(s string) string {
	return strings.Map(func(r rune) rune {
		switch {
		case r == '\n' || r == '\t':
			return r
		case r < 0x20, r == 0x7f, r >= 0x80 && r <= 0x9f:
			return -1
		}
		return r
	}, s)
}

// VersionSection specifies how to resolve versions
type VersionSection struct {
	Source     string `toml:"source"`      // e.g., "nodejs_dist", "github_releases", "npm_registry", "homebrew", "cask", "tap"
	GitHubRepo string `toml:"github_repo"` // e.g., "rust-lang/rust" - use GitHub for version detection only
	TagPrefix  string `toml:"tag_prefix"`  // e.g., "ruby-" - filter tags by prefix and strip it from version
	Module     string `toml:"module"`      // Go module path for goproxy version resolution (when different from install path)
	Formula    string `toml:"formula"`     // Homebrew formula name for version resolution (e.g., "libyaml")
	Cask       string `toml:"cask"`        // Homebrew Cask name for macOS application version resolution (e.g., "iterm2")
	Tap        string `toml:"tap"`         // Homebrew tap for third-party formula resolution (e.g., "hashicorp/tap")

	// Fossil-specific fields (used by fossil_archive action)
	FossilRepo       string `toml:"fossil_repo"`       // Full URL to Fossil repository (e.g., "https://sqlite.org/src")
	ProjectName      string `toml:"project_name"`      // Project name for tarball filename (e.g., "sqlite")
	VersionSeparator string `toml:"version_separator"` // Separator in version numbers for tag conversion (e.g., "-" converts 9.0.0 to 9-0-0)
	TimelineTag      string `toml:"timeline_tag"`      // Tag filter for timeline URL (default: "release")

	// http_json source fields. Required when source = "http_json".
	// URL is the HTTPS endpoint serving the manifest JSON.
	// VersionPath is a small path expression (dotted access plus [N]
	// array indexing) that locates the version field in the response.
	// See docs/designs/DESIGN-http-json-version-source.md.
	URL         string `toml:"url,omitempty"`
	VersionPath string `toml:"version_path,omitempty"`

	// StableQualifiers names hyphenated suffixes that the upstream uses as
	// stable release qualifiers rather than prereleases (e.g., ["release",
	// "final"] for projects that tag stable releases as 1.0.0-RELEASE).
	// When unset, the version provider uses DefaultStableQualifiers.
	// When set, this list replaces the default — it does not extend it.
	StableQualifiers []string `toml:"stable_qualifiers,omitempty"`
}

// Matchable provides platform dimension accessors for matching.
// Both the lightweight MatchTarget (for recipe evaluation) and
// the runtime platform.Target implement this interface.
type Matchable interface {
	OS() string
	Arch() string
	LinuxFamily() string
	Libc() string
	GPU() string
}

// MatchTarget is a lightweight struct for platform matching in recipe evaluation.
// Use NewMatchTarget() to construct instances.
type MatchTarget struct {
	os          string
	arch        string
	linuxFamily string
	libc        string
	gpu         string
}

// NewMatchTarget creates a MatchTarget for platform matching.
func NewMatchTarget(os, arch, linuxFamily, libc, gpu string) MatchTarget {
	return MatchTarget{
		os:          os,
		arch:        arch,
		linuxFamily: linuxFamily,
		libc:        libc,
		gpu:         gpu,
	}
}

// OS returns the operating system.
func (m MatchTarget) OS() string { return m.os }

// Arch returns the architecture.
func (m MatchTarget) Arch() string { return m.arch }

// LinuxFamily returns the Linux distribution family.
func (m MatchTarget) LinuxFamily() string { return m.linuxFamily }

// Libc returns the C library implementation.
func (m MatchTarget) Libc() string { return m.libc }

// GPU returns the GPU vendor.
func (m MatchTarget) GPU() string { return m.gpu }

// WhenClause represents platform and runtime conditions for conditional step execution.
// Supports platform tuples ("os/arch"), OS arrays, and package manager filtering.
//
// Matching semantics:
//   - Empty clause (all fields zero) matches all platforms
//   - Platform array: exact platform tuple match ("darwin/arm64")
//   - OS array: matches any architecture on the specified OS
//   - Platform and OS are mutually exclusive (validation enforces this)
//   - PackageManager is evaluated at runtime (if present, others must pass AND pm must match)
type WhenClause struct {
	Platform       []string `toml:"platform,omitempty"`        // Platform tuples: ["darwin/arm64", "linux/amd64"]
	OS             []string `toml:"os,omitempty"`              // OS-only: ["darwin", "linux"] (any arch)
	Arch           string   `toml:"arch,omitempty"`            // Architecture filter: "amd64", "arm64"
	LinuxFamily    string   `toml:"linux_family,omitempty"`    // Linux family filter: "debian", "rhel", etc.
	PackageManager string   `toml:"package_manager,omitempty"` // Runtime check (brew, apt, etc.)
	Libc           []string `toml:"libc,omitempty"`            // Libc filter: ["glibc"], ["musl"], or both
	GPU            []string `toml:"gpu,omitempty"`             // GPU vendor filter: ["nvidia"], ["amd", "intel"], etc.
}

// IsEmpty returns true if the when clause has no conditions (matches all platforms).
func (w *WhenClause) IsEmpty() bool {
	return w == nil ||
		(len(w.Platform) == 0 && len(w.OS) == 0 &&
			w.Arch == "" && w.LinuxFamily == "" && w.PackageManager == "" &&
			len(w.Libc) == 0 && len(w.GPU) == 0)
}

// Matches returns true if the when clause conditions are satisfied for the given target.
// Empty clause matches all platforms. Checks platform array first, then OS array, then
// individual dimension filters (Arch, LinuxFamily).
func (w *WhenClause) Matches(target Matchable) bool {
	if w.IsEmpty() {
		return true // No conditions = match all platforms
	}

	os := target.OS()
	arch := target.Arch()
	linuxFamily := target.LinuxFamily()

	// Check platform tuples first (exact match)
	if len(w.Platform) > 0 {
		tuple := fmt.Sprintf("%s/%s", os, arch)
		for _, p := range w.Platform {
			if p == tuple {
				return true
			}
		}
		return false // Had platform conditions but didn't match
	}

	// Check OS array
	if len(w.OS) > 0 {
		osMatch := false
		for _, o := range w.OS {
			if o == os {
				osMatch = true
				break
			}
		}
		if !osMatch {
			return false // Had OS conditions but didn't match
		}
	}

	// Check Arch filter
	if w.Arch != "" && w.Arch != arch {
		return false
	}

	// Check LinuxFamily filter
	if w.LinuxFamily != "" && w.LinuxFamily != linuxFamily {
		return false
	}

	// Check Libc filter (only applicable on Linux)
	if len(w.Libc) > 0 && os == "linux" {
		libc := target.Libc()
		libcMatch := false
		for _, l := range w.Libc {
			if l == libc {
				libcMatch = true
				break
			}
		}
		if !libcMatch {
			return false
		}
	}

	// Check GPU filter
	if len(w.GPU) > 0 {
		gpu := target.GPU()
		gpuMatch := false
		for _, g := range w.GPU {
			if g == gpu {
				gpuMatch = true
				break
			}
		}
		if !gpuMatch {
			return false
		}
	}

	return true
}

// Step represents a single action step
// We use interface{} for the full step data and extract fields manually
type Step struct {
	Action string
	// Phase names a lifecycle phase: "install", "post-install", "pre-remove",
	// "pre-update". Leave it empty unless the action needs overriding -- the
	// action picks its own default (see executor.StepPhase).
	Phase        string
	When         *WhenClause
	Note         string
	Description  string
	Params       map[string]interface{}
	Dependencies []string // Step-level dependencies, only resolved if this step matches target

	// Pre-computed during loading - never nil after construction via NewStep
	analysis *StepAnalysis
}

// Analysis returns the pre-computed step analysis.
// Never returns nil for steps constructed via NewStep or after SetAnalysis.
func (s *Step) Analysis() *StepAnalysis {
	return s.analysis
}

// SetAnalysis sets the step's pre-computed analysis.
// Used by the loader after TOML unmarshaling completes.
func (s *Step) SetAnalysis(analysis *StepAnalysis) {
	s.analysis = analysis
}

// NewStep creates a Step with pre-computed analysis.
// Returns error if:
//   - Action is unknown (lookup returns known=false)
//   - Constraint conflicts detected (OS, Arch, or LinuxFamily mismatch)
func NewStep(action string, when *WhenClause, note, description string,
	params map[string]interface{}, lookup ConstraintLookup) (*Step, error) {
	analysis, err := ComputeAnalysis(action, when, params, lookup)
	if err != nil {
		return nil, err
	}
	return &Step{
		Action:      action,
		When:        when,
		Note:        note,
		Description: description,
		Params:      params,
		analysis:    analysis,
	}, nil
}

// parseWhenClause builds a WhenClause from a decoded TOML table. The list
// fields (platform, os, libc, gpu) accept either a single string or an array
// of strings. A step's `when` and a notice's `when` both go through here, so
// the two accept the same shapes.
func parseWhenClause(whenData map[string]interface{}) (*WhenClause, error) {
	w := &WhenClause{}

	stringList := func(key string) []string {
		switch v := whenData[key].(type) {
		case []interface{}:
			out := make([]string, 0, len(v))
			for _, item := range v {
				if str, ok := item.(string); ok {
					out = append(out, str)
				}
			}
			return out
		case string:
			// Single string value, convert to array
			return []string{v}
		}
		return nil
	}

	w.Platform = stringList("platform")
	w.OS = stringList("os")
	w.Libc = stringList("libc")
	w.GPU = stringList("gpu")

	if pm, ok := whenData["package_manager"].(string); ok {
		w.PackageManager = pm
	}
	if arch, ok := whenData["arch"].(string); ok {
		w.Arch = arch
	}
	if linuxFamily, ok := whenData["linux_family"].(string); ok {
		w.LinuxFamily = linuxFamily
	}

	// Validate mutual exclusivity
	if len(w.Platform) > 0 && len(w.OS) > 0 {
		return nil, fmt.Errorf("when clause cannot have both 'platform' and 'os' fields")
	}

	return w, nil
}

// UnmarshalTOML implements custom TOML unmarshaling for Step
func (s *Step) UnmarshalTOML(data interface{}) error {
	// data is a map[string]interface{} containing all the step fields
	stepMap, ok := data.(map[string]interface{})
	if !ok {
		return fmt.Errorf("step must be a map")
	}

	// Extract known fields
	if action, ok := stepMap["action"].(string); ok {
		s.Action = action
	}

	// Parse when clause
	if whenData, ok := stepMap["when"].(map[string]interface{}); ok {
		when, err := parseWhenClause(whenData)
		if err != nil {
			return err
		}
		s.When = when
	}

	if phase, ok := stepMap["phase"].(string); ok {
		s.Phase = phase
	}

	if note, ok := stepMap["note"].(string); ok {
		s.Note = note
	}

	if desc, ok := stepMap["description"].(string); ok {
		s.Description = desc
	}

	// Parse step-level dependencies array
	if depsData, ok := stepMap["dependencies"]; ok {
		switch v := depsData.(type) {
		case []interface{}:
			s.Dependencies = make([]string, 0, len(v))
			for _, item := range v {
				if str, ok := item.(string); ok {
					s.Dependencies = append(s.Dependencies, str)
				}
			}
		case string:
			// Single string value, convert to array
			s.Dependencies = []string{v}
		}
	}

	// All other fields go into Params
	s.Params = make(map[string]interface{})
	for k, v := range stepMap {
		if k != "action" && k != "phase" && k != "when" && k != "note" && k != "description" && k != "dependencies" {
			s.Params[k] = v
		}
	}

	return nil
}

// ToMap converts a Step to a flat map representation for TOML encoding.
// This reconstructs the flat map structure that the TOML encoder expects.
func (s Step) ToMap() map[string]interface{} {
	result := make(map[string]interface{})

	// Add action (required)
	result["action"] = s.Action

	// Add optional fields if set
	if s.Phase != "" {
		result["phase"] = s.Phase
	}
	if s.Note != "" {
		result["note"] = s.Note
	}
	if s.Description != "" {
		result["description"] = s.Description
	}
	if s.When != nil && !s.When.IsEmpty() {
		whenMap := make(map[string]interface{})
		if len(s.When.Platform) > 0 {
			whenMap["platform"] = s.When.Platform
		}
		if len(s.When.OS) > 0 {
			whenMap["os"] = s.When.OS
		}
		if s.When.Arch != "" {
			whenMap["arch"] = s.When.Arch
		}
		if s.When.LinuxFamily != "" {
			whenMap["linux_family"] = s.When.LinuxFamily
		}
		if s.When.PackageManager != "" {
			whenMap["package_manager"] = s.When.PackageManager
		}
		if len(s.When.Libc) > 0 {
			whenMap["libc"] = s.When.Libc
		}
		if len(s.When.GPU) > 0 {
			whenMap["gpu"] = s.When.GPU
		}
		result["when"] = whenMap
	}

	// Add step-level dependencies if set
	if len(s.Dependencies) > 0 {
		result["dependencies"] = s.Dependencies
	}

	// Add all params
	for k, v := range s.Params {
		result[k] = v
	}

	return result
}

// Recipe types
const (
	// RecipeTypeTool is the default type for recipes that install tools
	RecipeTypeTool = "tool"
	// RecipeTypeLibrary is for recipes that install shared libraries
	RecipeTypeLibrary = "library"
)

// Constraint represents platform requirements for a step.
// Answers: "where can this step run?"
// nil constraint means unconstrained (runs anywhere).
type Constraint struct {
	OS          string // e.g., "linux", "darwin", or empty (any)
	Arch        string // e.g., "amd64", "arm64", or empty (any)
	LinuxFamily string // e.g., "debian", or empty (any linux)
	GPU         string // e.g., "nvidia", "amd", or empty (any GPU)
	Libc        string // e.g., "glibc", "musl", or empty (any libc)
}

// Clone returns a copy of the constraint, or an empty constraint if c is nil.
// Nil-safe: can be called on a nil receiver (idiomatic Go pattern).
func (c *Constraint) Clone() *Constraint {
	if c == nil {
		return &Constraint{}
	}
	return &Constraint{
		OS:          c.OS,
		Arch:        c.Arch,
		LinuxFamily: c.LinuxFamily,
		GPU:         c.GPU,
		Libc:        c.Libc,
	}
}

// Validate returns an error if the constraint contains invalid combinations.
// Invalid state: LinuxFamily or Libc set when OS is not "linux" (or empty).
func (c *Constraint) Validate() error {
	if c == nil {
		return nil
	}
	// LinuxFamily is only valid when OS is empty (implies linux) or OS is "linux"
	if c.LinuxFamily != "" && c.OS != "" && c.OS != "linux" {
		return fmt.Errorf("linux_family %q is only valid with os=\"linux\", got os=%q", c.LinuxFamily, c.OS)
	}
	// Libc is only valid when OS is empty (implies linux) or OS is "linux"
	if c.Libc != "" && c.OS != "" && c.OS != "linux" {
		return fmt.Errorf("libc %q is only valid with os=\"linux\", got os=%q", c.Libc, c.OS)
	}
	return nil
}

// MergeWhenClause merges an explicit when clause with an implicit constraint.
// Returns the merged constraint, or error if any dimension conflicts.
// Used during step analysis to combine action constraints with explicit when clauses.
func MergeWhenClause(implicit *Constraint, when *WhenClause) (*Constraint, error) {
	result := implicit.Clone() // nil-safe from Clone()

	// If no when clause, just return the cloned implicit constraint
	if when == nil {
		return result, nil
	}

	// Check Platform array conflict (e.g., apt_install + when.platform: ["darwin/arm64"])
	// Platform entries are "os/arch" tuples that must be compatible with implicit OS
	if len(when.Platform) > 0 && result.OS != "" {
		compatible := false
		for _, p := range when.Platform {
			if os, _, _ := strings.Cut(p, "/"); os == result.OS {
				compatible = true
				break
			}
		}
		if !compatible {
			return nil, fmt.Errorf("platform conflict: action requires OS %q but when.platform specifies %v",
				result.OS, when.Platform)
		}
	}

	// Check OS conflict
	// Note: when.os = ["linux", "darwin"] (multi-OS) leaves result.OS empty
	// because we can't pick one. This is intentional - step runs on multiple OSes.
	if len(when.OS) > 0 {
		if result.OS != "" && !slices.Contains(when.OS, result.OS) {
			return nil, fmt.Errorf("OS conflict: action requires %q but when clause specifies %v",
				result.OS, when.OS)
		}
		if result.OS == "" && len(when.OS) == 1 {
			result.OS = when.OS[0]
		}
		// Multi-OS case: result.OS stays empty (unconstrained within the listed OSes)
	}

	// Check LinuxFamily conflict
	if when.LinuxFamily != "" {
		if result.LinuxFamily != "" && result.LinuxFamily != when.LinuxFamily {
			return nil, fmt.Errorf("linux_family conflict: action requires %q but when clause specifies %q",
				result.LinuxFamily, when.LinuxFamily)
		}
		result.LinuxFamily = when.LinuxFamily
	}

	// Check Arch conflict
	if when.Arch != "" {
		if result.Arch != "" && result.Arch != when.Arch {
			return nil, fmt.Errorf("arch conflict: action requires %q but when clause specifies %q",
				result.Arch, when.Arch)
		}
		result.Arch = when.Arch
	}

	// Propagate Libc filter (single value -> set constraint; multi-value -> leave empty)
	if len(when.Libc) == 1 {
		if result.Libc != "" && result.Libc != when.Libc[0] {
			return nil, fmt.Errorf("libc conflict: action requires %q but when clause specifies %q",
				result.Libc, when.Libc[0])
		}
		result.Libc = when.Libc[0]
	}

	// Propagate GPU filter (single value only, no conflict detection needed)
	if len(when.GPU) == 1 {
		result.GPU = when.GPU[0]
	}

	// Validate final constraint (catches invalid combinations like darwin+debian)
	if err := result.Validate(); err != nil {
		return nil, err
	}

	return result, nil
}

// StepAnalysis combines constraint with variation detection.
// Stored on Step after construction (pre-computed at load time).
type StepAnalysis struct {
	Constraint    *Constraint // nil means unconstrained (runs anywhere)
	FamilyVarying bool        // true if step uses {{linux_family}} interpolation
}

// knownVars lists interpolation variables that affect platform variance.
var knownVars = []string{"linux_family", "os", "arch"}

// interpolationPattern matches {{varname}} for known variables.
// Built dynamically from knownVars to ensure consistency.
var interpolationPattern = regexp.MustCompile(`\{\{(` + strings.Join(knownVars, "|") + `)\}\}`)

// detectInterpolatedVars scans for {{var}} patterns in any string value.
// Returns a map of variable names found (e.g., {"linux_family": true}).
// Generalized to support future variables like {{arch}}.
func detectInterpolatedVars(v interface{}) map[string]bool {
	result := make(map[string]bool)
	detectInterpolatedVarsInto(v, result)
	return result
}

// detectInterpolatedVarsInto recursively scans v for interpolated variables,
// adding found variables to the result map.
func detectInterpolatedVarsInto(v interface{}, result map[string]bool) {
	if v == nil {
		return
	}

	switch val := v.(type) {
	case string:
		matches := interpolationPattern.FindAllStringSubmatch(val, -1)
		for _, match := range matches {
			if len(match) > 1 {
				result[match[1]] = true
			}
		}
	case map[string]interface{}:
		for _, mapVal := range val {
			detectInterpolatedVarsInto(mapVal, result)
		}
	case []interface{}:
		for _, item := range val {
			detectInterpolatedVarsInto(item, result)
		}
	}
}

// Verification modes
const (
	// VerifyModeVersion verifies the exact version is installed (default)
	VerifyModeVersion = "version"
	// VerifyModeOutput matches a pattern in command output without version check
	VerifyModeOutput = "output"
)

// AliasesKey is the reserved key under [metadata.satisfies] that holds
// virtual aliases (multi-satisfier-eligible). Distinct from ecosystem
// keys (homebrew, npm, pypi, ...) which keep the existing 1:1 semantics.
const AliasesKey = "aliases"

// Version format transforms
const (
	// VersionFormatRaw leaves the version string unchanged (default)
	VersionFormatRaw = "raw"
	// VersionFormatSemver extracts X.Y.Z from any format
	VersionFormatSemver = "semver"
	// VersionFormatSemverFull extracts X.Y.Z[-pre][+build]
	VersionFormatSemverFull = "semver_full"
	// VersionFormatStripV removes leading "v" from the version
	VersionFormatStripV = "strip_v"
)

// VerifySection defines how to verify the installation.
//
// Pattern and Patterns are mutually exclusive: set one or the other.
// Pattern (single substring) covers the common case where one match
// confirms the install. Patterns (substring AND-list) is for tools
// whose `--version` output prints multiple independent identifying
// strings in non-adjacent positions — e.g., a vendor name on one line
// and the version on another — where one substring can't bind both.
type VerifySection struct {
	Command       string             `toml:"command"`
	Pattern       string             `toml:"pattern"`
	Patterns      []string           `toml:"patterns,omitempty"`
	Mode          string             `toml:"mode,omitempty"`
	VersionFormat string             `toml:"version_format,omitempty"`
	Reason        string             `toml:"reason,omitempty"`
	ExitCode      *int               `toml:"exit_code,omitempty"` // Expected exit code (default: 0)
	Additional    []AdditionalVerify `toml:"additional,omitempty"`
}

// AdditionalVerify is a secondary verification command, for tools that
// install several binaries and need each one checked. Entries are
// evaluated after the primary verify command passes, in declaration
// order; a primary failure short-circuits them so the reported error
// names the check that actually broke. (The sandbox runs every entry
// unconditionally and records the results — only the evaluation is
// gated.) An entry passes when its command exits 0 and Pattern appears
// in the combined output. {version} is substituted in both fields;
// {install_dir} is substituted in Command only, since the sandbox
// resolves it to a shell path that never appears in a tool's output.
// Unlike VerifySection there is no exit_code override — a check that
// exits non-zero fails verification. Library recipes cannot use this:
// their verification runs dlopen and dependency checks, not commands, so
// the validator rejects the field there rather than letting it be
// silently skipped.
type AdditionalVerify struct {
	Command string `toml:"command"`
	Pattern string `toml:"pattern"`
}

// Common action parameter structures
// These are used by multiple actions

// BinaryMapping maps source binary to destination
type BinaryMapping struct {
	Src  string `toml:"src"`
	Dest string `toml:"dest"`
}

// EnvVar represents an environment variable
type EnvVar struct {
	Name  string `toml:"name"`
	Value string `toml:"value"`
}

// Replacement represents a text replacement pattern
type Replacement struct {
	Pattern     string `toml:"pattern"`
	Replacement string `toml:"replacement"`
}

// ExtractBinaries extracts all binary names from a recipe
// by looking at metadata.binaries first, then action parameters (binaries, executables, etc.)
func (r *Recipe) ExtractBinaries() []string {
	// Check metadata.binaries first (explicit declaration for homebrew recipes)
	if len(r.Metadata.Binaries) > 0 {
		return r.Metadata.Binaries
	}

	var binaries []string
	seen := make(map[string]bool)

	for _, step := range r.Steps {
		// Only process binaries from actions that install binaries, not actions that modify them (like set_rpath, chmod)
		// Installation actions that provide binaries to be symlinked to $TSUKU_HOME/bin/:
		installActions := map[string]bool{
			"install_binaries": true,
			"download_archive": true,
			"github_archive":   true,
			"github_file":      true,
			"npm_install":      true,
			"gem_install":      true, // Uses 'executables' parameter, installs to bin/
			"cargo_install":    true, // Uses 'executables' parameter, installs to bin/
			"cargo_build":      true, // Uses 'executables' parameter, installs to bin/
			"configure_make":   true, // Uses 'executables' parameter
			"cmake_build":      true, // Uses 'executables' parameter
			"meson_build":      true, // Uses 'executables' parameter
			"app_bundle":       true, // Writes bin/<name> wrappers for 'binaries'
		}
		if !installActions[step.Action] {
			continue
		}

		// Check for 'binary' parameter (singular, used by github_file)
		if binaryRaw, ok := step.Params["binary"]; ok {
			if binaryStr, ok := binaryRaw.(string); ok {
				// Apply same logic as parseBinaries: simple strings go to bin/<basename>
				binaryName := filepath.Base(binaryStr)
				destPath := filepath.Join("bin", binaryName)
				if !seen[binaryName] {
					binaries = append(binaries, destPath)
					seen[binaryName] = true
				}
			}
		}

		// Check for 'outputs' parameter (preferred) or 'binaries' (deprecated)
		// Used by install_binaries action
		outputsRaw, hasOutputs := step.Params["outputs"]
		if !hasOutputs {
			outputsRaw = step.Params["binaries"]
		}
		if outputsRaw != nil {
			// Check install_mode to determine if we should add bin/ prefix
			installMode, _ := step.Params["install_mode"].(string)
			isDirectoryMode := (installMode == "directory" || installMode == "directory_wrapped")

			if outputsList, ok := outputsRaw.([]interface{}); ok {
				for _, b := range outputsList {
					var destPath string

					// Handle two formats:
					// 1. Simple string: behavior depends on install_mode
					// 2. Object: {src = "...", dest = "..."}
					if binStr, ok := b.(string); ok {
						if isDirectoryMode {
							// Directory mode: keep paths as-is (e.g., "zig", "cargo/bin/cargo")
							destPath = binStr
						} else {
							// Binaries mode: add bin/ prefix (e.g., "age" → "bin/age")
							basename := filepath.Base(binStr)
							destPath = filepath.Join("bin", basename)
						}
					} else if binMap, ok := b.(map[string]interface{}); ok {
						if dest, ok := binMap["dest"].(string); ok {
							destPath = dest
						}
					}

					if destPath != "" {
						// For deduplication, check using basename but store full path
						binaryName := filepath.Base(destPath)
						if !seen[binaryName] {
							binaries = append(binaries, destPath)
							seen[binaryName] = true
						}
					}
				}
			}
		}

		// Check for 'executables' parameter (used by npm_install, cargo_install, cargo_build, gem_install)
		if executablesRaw, ok := step.Params["executables"]; ok {
			if executablesList, ok := executablesRaw.([]interface{}); ok {
				for _, e := range executablesList {
					if exeStr, ok := e.(string); ok {
						binaryName := filepath.Base(exeStr)
						destPath := filepath.Join("bin", binaryName)
						if !seen[binaryName] {
							binaries = append(binaries, destPath)
							seen[binaryName] = true
						}
					}
				}
			}
		}
	}

	return binaries
}

// IsLibrary returns true if this recipe is a library (type = "library")
func (r *Recipe) IsLibrary() bool {
	return r.Metadata.Type == RecipeTypeLibrary
}

// HasChecksumVerification returns true if any download step includes checksum verification.
// ChecksumVerification describes how a recipe's downloads are verified.
type ChecksumVerification int

const (
	// ChecksumNone means the recipe has unverified generic downloads.
	ChecksumNone ChecksumVerification = iota
	// ChecksumDynamic means downloads are GitHub-bound and checksums are
	// computed during plan generation.
	ChecksumDynamic
	// ChecksumEcosystem means an ecosystem package manager handles verification.
	ChecksumEcosystem
	// ChecksumStatic means explicit checksums are declared in the recipe.
	ChecksumStatic
)

// ecosystemActions are actions whose underlying package manager verifies
// integrity (pip hashes, cargo checksums, npm integrity, etc.).
var ecosystemActions = map[string]bool{
	"homebrew":      true,
	"pipx_install":  true,
	"pip_exec":      true,
	"cargo_install": true,
	"cargo_build":   true,
	"gem_install":   true,
	"npm_install":   true,
	"go_install":    true,
	"nix_install":   true,
	"cpan_install":  true,
}

// githubBoundActions download from a specific GitHub repo's releases and
// compute checksums dynamically during plan generation.
var githubBoundActions = map[string]bool{
	"github_archive": true,
	"github_file":    true,
}

// genericDownloadActions fetch from arbitrary URLs. Without explicit
// checksums they rely on dynamic computation during plan generation.
var genericDownloadActions = map[string]bool{
	"download":         true,
	"download_archive": true,
}

// GetChecksumVerification returns the verification level for this recipe.
// It returns the lowest level across all download steps: if any step has
// no verification, the overall level is ChecksumNone.
func (r *Recipe) GetChecksumVerification() ChecksumVerification {
	level := ChecksumVerification(-1) // unset sentinel

	for _, step := range r.Steps {
		var stepLevel ChecksumVerification

		switch {
		case ecosystemActions[step.Action]:
			stepLevel = ChecksumEcosystem

		case githubBoundActions[step.Action]:
			if hasStaticChecksum(step) {
				stepLevel = ChecksumStatic
			} else {
				stepLevel = ChecksumDynamic
			}

		case genericDownloadActions[step.Action]:
			if hasStaticChecksum(step) {
				stepLevel = ChecksumStatic
			} else {
				stepLevel = ChecksumDynamic
			}

		default:
			// Non-download actions (extract, chmod, install_binaries, etc.)
			continue
		}

		if level == -1 || stepLevel < level {
			level = stepLevel
		}
	}

	// No download steps at all — nothing to verify.
	if level == -1 {
		return ChecksumStatic
	}
	return level
}

func hasStaticChecksum(step Step) bool {
	if _, ok := step.Params["checksum"]; ok {
		return true
	}
	if _, ok := step.Params["checksum_url"]; ok {
		return true
	}
	return false
}

// HasChecksumVerification reports whether the recipe has adequate integrity
// verification for its downloads. Ecosystem actions and GitHub-bound actions
// with dynamic checksums are considered verified.
func (r *Recipe) HasChecksumVerification() bool {
	return r.GetChecksumVerification() >= ChecksumDynamic
}

// SystemActionChecker is the interface that SystemAction implements.
// Defined here to avoid importing the actions package (circular dependency).
type SystemActionChecker interface {
	IsExternallyManaged() bool
}

// IsExternallyManagedFor returns true if all steps that apply to the given target
// delegate to external package managers (apt, brew, dnf, etc.).
//
// The actionLookup function should return the action implementation for a given
// action name, or nil if the action doesn't exist. Typically this is actions.Get.
//
// Returns true if:
//   - All applicable steps use actions that implement SystemAction with IsExternallyManaged() == true
//   - No steps apply to the target (empty recipe for this platform)
//
// Returns false if any applicable step:
//   - Uses an action that doesn't implement SystemAction (e.g., download, extract)
//   - Uses a SystemAction with IsExternallyManaged() == false (e.g., manual, require_command)
func (r *Recipe) IsExternallyManagedFor(target Matchable, actionLookup func(string) interface{}) bool {
	for _, step := range r.Steps {
		// Skip steps that don't apply to this target
		if step.When != nil && !step.When.Matches(target) {
			continue
		}

		// Look up the action
		action := actionLookup(step.Action)
		if action == nil {
			// Unknown action - conservatively assume not externally managed
			return false
		}

		// Check if action implements SystemAction with IsExternallyManaged
		sysAction, ok := action.(SystemActionChecker)
		if !ok {
			// Action doesn't implement SystemAction - not externally managed
			return false
		}

		if !sysAction.IsExternallyManaged() {
			return false
		}
	}

	// All applicable steps are externally managed (or no steps apply)
	return true
}

// WithVerify returns a shallow copy of the recipe with the given verify section.
// This is useful for modifying verification without mutating the original recipe.
func (r *Recipe) WithVerify(verify VerifySection) *Recipe {
	copy := *r
	copy.Verify = &verify
	return &copy
}
