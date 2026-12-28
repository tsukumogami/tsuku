// Package telemetry provides anonymous usage telemetry for tsuku.
package telemetry

import (
	"regexp"
	"runtime"
	"strings"

	"github.com/tsukumogami/tsuku/internal/buildinfo"
)

// Event represents a telemetry event sent to the backend.
type Event struct {
	Action            string `json:"action"`             // "install", "update", or "remove"
	Recipe            string `json:"recipe"`             // Recipe name (e.g., "nodejs")
	VersionConstraint string `json:"version_constraint"` // User's original constraint (e.g., "@LTS", ">=1.0", or empty)
	VersionResolved   string `json:"version_resolved"`   // Actual version installed/updated to
	VersionPrevious   string `json:"version_previous"`   // Previous version (for update/remove)
	OS                string `json:"os"`                 // Operating system ("linux", "darwin")
	Arch              string `json:"arch"`               // CPU architecture ("amd64", "arm64")
	TsukuVersion      string `json:"tsuku_version"`      // Version of tsuku CLI
	IsDependency      bool   `json:"is_dependency"`      // True if installed as a transitive dependency
	SchemaVersion     string `json:"schema_version"`     // Event schema version
}

const schemaVersion = "1"

// removed stands for a text that doesn't look like a tool name or a version. An
// event says no more about it. No recipe can have this name.
const removed = "(removed)"

const maxTextLength = 64

// The backend checks stored text with the same patterns, length limit and
// replacement text, in telemetry/src/index.ts. Change both.
var (
	namePattern = regexp.MustCompile(`^[A-Za-z0-9._-]+$`)
	// Also a constraint, such as "@LTS" or ">=1.0", and build data ("1.2.3+4").
	versionPattern = regexp.MustCompile(`^@?[<>=~^]{0,2}[A-Za-z0-9._-]+(\+[A-Za-z0-9._-]+)?$`)
)

// keep returns text as it is when it fits pattern, and removed otherwise. For a
// name, it's for callers that pass a recipe's or library's own name. A name that
// may be as it was typed goes through eventToolName.
func keep(text string, pattern *regexp.Regexp) string {
	if text == "" || len(text) <= maxTextLength && pattern.MatchString(text) {
		return text
	}
	return removed
}

// eventToolName returns what an event may say about the name given for a tool:
// a plain name as it is, and for owner/repo the last part, which is the name an
// install sends. Any other form is sent as removed. A first part with a dot is a
// host, not an owner.
func eventToolName(name string) string {
	owner, repo, ok := strings.Cut(name, "/")
	if ok && namePattern.MatchString(owner) && !strings.Contains(owner, ".") && repo != "" {
		name = repo
	}
	return keep(name, namePattern)
}

// newBaseEvent creates an event with common fields pre-filled.
func newBaseEvent() Event {
	return Event{
		OS:            runtime.GOOS,
		Arch:          runtime.GOARCH,
		TsukuVersion:  buildinfo.Version(),
		SchemaVersion: schemaVersion,
	}
}

// NewInstallEvent creates a telemetry event for an install action.
func NewInstallEvent(recipe, versionConstraint, versionResolved string, isDependency bool) Event {
	e := newBaseEvent()
	e.Action = "install"
	e.Recipe = keep(recipe, namePattern)
	e.VersionConstraint = keep(versionConstraint, versionPattern)
	e.VersionResolved = keep(versionResolved, versionPattern)
	e.IsDependency = isDependency
	return e
}

// NewUpdateEvent creates a telemetry event for an update action.
func NewUpdateEvent(recipe, versionPrevious, versionResolved string) Event {
	e := newBaseEvent()
	e.Action = "update"
	e.Recipe = keep(recipe, namePattern)
	e.VersionPrevious = keep(versionPrevious, versionPattern)
	e.VersionResolved = keep(versionResolved, versionPattern)
	return e
}

// NewRemoveEvent creates a telemetry event for a remove action.
func NewRemoveEvent(recipe, versionPrevious string) Event {
	e := newBaseEvent()
	e.Action = "remove"
	e.Recipe = keep(recipe, namePattern)
	e.VersionPrevious = keep(versionPrevious, versionPattern)
	return e
}

// LLMEvent represents a telemetry event for LLM operations.
type LLMEvent struct {
	Action        string `json:"action"`                   // Event type (e.g., "llm_generation_started")
	Provider      string `json:"provider,omitempty"`       // LLM provider name (e.g., "claude", "gemini")
	ToolName      string `json:"tool_name,omitempty"`      // Tool being generated
	Success       bool   `json:"success,omitempty"`        // Whether the operation succeeded
	DurationMs    int64  `json:"duration_ms,omitempty"`    // Duration in milliseconds
	Attempts      int    `json:"attempts,omitempty"`       // Total number of attempts
	AttemptNumber int    `json:"attempt_number,omitempty"` // Current attempt number
	ErrorCategory string `json:"error_category,omitempty"` // Category of error (for failures)
	Passed        bool   `json:"passed,omitempty"`         // Whether validation passed
	FromProvider  string `json:"from_provider,omitempty"`  // Provider failing over from
	ToProvider    string `json:"to_provider,omitempty"`    // Provider failing over to
	Reason        string `json:"reason,omitempty"`         // Reason for failover/trip
	Failures      int    `json:"failures,omitempty"`       // Number of failures (circuit breaker)
	OS            string `json:"os"`                       // Operating system
	Arch          string `json:"arch"`                     // CPU architecture
	TsukuVersion  string `json:"tsuku_version"`            // Version of tsuku CLI
	SchemaVersion string `json:"schema_version"`           // Event schema version
}

// llmSchemaVersion is the schema version for LLM events.
const llmSchemaVersion = "1"

// newBaseLLMEvent creates an LLMEvent with common fields pre-filled.
func newBaseLLMEvent() LLMEvent {
	return LLMEvent{
		OS:            runtime.GOOS,
		Arch:          runtime.GOARCH,
		TsukuVersion:  buildinfo.Version(),
		SchemaVersion: llmSchemaVersion,
	}
}

// NewLLMGenerationStartedEvent creates an event for when LLM generation begins.
// It sends no more than an install event does, so it takes neither the LLM
// provider nor the repository or formula the recipe is made from.
func NewLLMGenerationStartedEvent(toolName string) LLMEvent {
	e := newBaseLLMEvent()
	e.Action = "llm_generation_started"
	e.ToolName = eventToolName(toolName)
	return e
}

// NewLLMGenerationCompletedEvent creates an event for when LLM generation ends.
// Nothing sends it yet. It checks the name like the other events, so that a
// future caller can pass the name as it was typed.
func NewLLMGenerationCompletedEvent(provider, toolName string, success bool, durationMs int64, attempts int) LLMEvent {
	e := newBaseLLMEvent()
	e.Action = "llm_generation_completed"
	e.Provider = provider
	e.ToolName = eventToolName(toolName)
	e.Success = success
	e.DurationMs = durationMs
	e.Attempts = attempts
	return e
}

// NewLLMRepairAttemptEvent creates an event for when a repair attempt starts.
func NewLLMRepairAttemptEvent(provider string, attemptNumber int, errorCategory string) LLMEvent {
	e := newBaseLLMEvent()
	e.Action = "llm_repair_attempt"
	e.Provider = provider
	e.AttemptNumber = attemptNumber
	e.ErrorCategory = errorCategory
	return e
}

// NewLLMValidationResultEvent creates an event for when validation completes.
func NewLLMValidationResultEvent(passed bool, errorCategory string, attemptNumber int) LLMEvent {
	e := newBaseLLMEvent()
	e.Action = "llm_validation_result"
	e.Passed = passed
	e.ErrorCategory = errorCategory
	e.AttemptNumber = attemptNumber
	return e
}

// NewLLMCircuitBreakerTripEvent creates an event for when a circuit breaker trips.
func NewLLMCircuitBreakerTripEvent(provider string, failures int) LLMEvent {
	e := newBaseLLMEvent()
	e.Action = "llm_circuit_breaker_trip"
	e.Provider = provider
	e.Failures = failures
	return e
}

// DiscoveryEvent represents a telemetry event for discovery resolver operations.
type DiscoveryEvent struct {
	Action        string `json:"action"`                   // discovery_* action type
	ToolName      string `json:"tool_name"`                // Normalized tool name searched
	Confidence    string `json:"confidence,omitempty"`     // Winning stage: "registry", "ecosystem", "llm"
	Builder       string `json:"builder,omitempty"`        // Builder name (github, cargo, pip, etc.)
	Source        string `json:"source,omitempty"`         // Source identifier (e.g., "sharkdp/bat")
	MatchCount    int    `json:"match_count,omitempty"`    // Number of matches (disambiguation)
	ErrorCategory string `json:"error_category,omitempty"` // Error type on failure
	DurationMs    int64  `json:"duration_ms"`              // Total resolution time in milliseconds
	OS            string `json:"os"`                       // Operating system
	Arch          string `json:"arch"`                     // CPU architecture
	TsukuVersion  string `json:"tsuku_version"`            // Version of tsuku CLI
	SchemaVersion string `json:"schema_version"`           // Event schema version
	// LLM discovery metrics (only set for LLM discovery events)
	InputTokens  int     `json:"input_tokens,omitempty"`  // Total input tokens used
	OutputTokens int     `json:"output_tokens,omitempty"` // Total output tokens used
	Cost         float64 `json:"cost,omitempty"`          // Estimated cost in USD
	Provider     string  `json:"provider,omitempty"`      // LLM provider name (e.g., "claude", "gemini")
	Turns        int     `json:"turns,omitempty"`         // Number of LLM conversation turns
}

// discoverySchemaVersion is the schema version for discovery events.
const discoverySchemaVersion = "1"

// newBaseDiscoveryEvent creates a DiscoveryEvent with common fields pre-filled.
//
// No command sends these events yet, and they take the tool name and the source
// as given. Whoever sends them first has to check both here, as the other events
// do; the source can name a repository.
func newBaseDiscoveryEvent() DiscoveryEvent {
	return DiscoveryEvent{
		OS:            runtime.GOOS,
		Arch:          runtime.GOARCH,
		TsukuVersion:  buildinfo.Version(),
		SchemaVersion: discoverySchemaVersion,
	}
}

// NewDiscoveryRegistryHitEvent creates an event for a successful registry lookup.
func NewDiscoveryRegistryHitEvent(toolName, builder, source string, durationMs int64) DiscoveryEvent {
	e := newBaseDiscoveryEvent()
	e.Action = "discovery_registry_hit"
	e.ToolName = toolName
	e.Confidence = "registry"
	e.Builder = builder
	e.Source = source
	e.DurationMs = durationMs
	return e
}

// NewDiscoveryEcosystemHitEvent creates an event for a successful ecosystem probe.
func NewDiscoveryEcosystemHitEvent(toolName, builder, source string, durationMs int64) DiscoveryEvent {
	e := newBaseDiscoveryEvent()
	e.Action = "discovery_ecosystem_hit"
	e.ToolName = toolName
	e.Confidence = "ecosystem"
	e.Builder = builder
	e.Source = source
	e.DurationMs = durationMs
	return e
}

// NewDiscoveryLLMHitEvent creates an event for a successful LLM discovery.
func NewDiscoveryLLMHitEvent(toolName, builder, source string, durationMs int64) DiscoveryEvent {
	e := newBaseDiscoveryEvent()
	e.Action = "discovery_llm_hit"
	e.ToolName = toolName
	e.Confidence = "llm"
	e.Builder = builder
	e.Source = source
	e.DurationMs = durationMs
	return e
}

// NewDiscoveryLLMHitEventWithMetrics creates an event for a successful LLM discovery with cost metrics.
func NewDiscoveryLLMHitEventWithMetrics(toolName, builder, source string, durationMs int64, inputTokens, outputTokens int, cost float64, provider string, turns int) DiscoveryEvent {
	e := NewDiscoveryLLMHitEvent(toolName, builder, source, durationMs)
	e.InputTokens = inputTokens
	e.OutputTokens = outputTokens
	e.Cost = cost
	e.Provider = provider
	e.Turns = turns
	return e
}

// NewDiscoveryLLMRejectedEvent creates an event when LLM discovery found a result but user rejected it.
func NewDiscoveryLLMRejectedEvent(toolName string, durationMs int64) DiscoveryEvent {
	e := newBaseDiscoveryEvent()
	e.Action = "discovery_llm_rejected"
	e.ToolName = toolName
	e.Confidence = "llm"
	e.DurationMs = durationMs
	return e
}

// NewDiscoveryLLMBudgetExceededEvent creates an event when LLM discovery was skipped due to budget.
func NewDiscoveryLLMBudgetExceededEvent(toolName string, durationMs int64) DiscoveryEvent {
	e := newBaseDiscoveryEvent()
	e.Action = "discovery_llm_budget_exceeded"
	e.ToolName = toolName
	e.ErrorCategory = "budget_exceeded"
	e.DurationMs = durationMs
	return e
}

// NewDiscoveryNotFoundEvent creates an event when no stage found a match.
func NewDiscoveryNotFoundEvent(toolName string, durationMs int64) DiscoveryEvent {
	e := newBaseDiscoveryEvent()
	e.Action = "discovery_not_found"
	e.ToolName = toolName
	e.DurationMs = durationMs
	return e
}

// NewDiscoveryDisambiguationEvent creates an event when multiple matches were found.
func NewDiscoveryDisambiguationEvent(toolName, builder, source string, matchCount int, durationMs int64) DiscoveryEvent {
	e := newBaseDiscoveryEvent()
	e.Action = "discovery_disambiguation"
	e.ToolName = toolName
	e.Builder = builder
	e.Source = source
	e.MatchCount = matchCount
	e.DurationMs = durationMs
	return e
}

// NewDiscoveryErrorEvent creates an event when a resolver stage failed.
func NewDiscoveryErrorEvent(toolName, errorCategory string, durationMs int64) DiscoveryEvent {
	e := newBaseDiscoveryEvent()
	e.Action = "discovery_error"
	e.ToolName = toolName
	e.ErrorCategory = errorCategory
	e.DurationMs = durationMs
	return e
}

// VerifySelfRepairEvent represents a telemetry event for verification self-repair operations.
// This tracks when the deterministic self-repair mechanism successfully fixes verification
// failures without needing LLM fallback.
type VerifySelfRepairEvent struct {
	Action        string `json:"action"`         // Event type: "verify_self_repair"
	ToolName      string `json:"tool_name"`      // Name of the tool being repaired
	Method        string `json:"method"`         // Repair method: "output_detection", "fallback_help", "fallback_h"
	Success       bool   `json:"success"`        // Whether the repair produced a passing verification
	OS            string `json:"os"`             // Operating system
	Arch          string `json:"arch"`           // CPU architecture
	TsukuVersion  string `json:"tsuku_version"`  // Version of tsuku CLI
	SchemaVersion string `json:"schema_version"` // Event schema version
}

// verifySelfRepairSchemaVersion is the schema version for verify self-repair events.
const verifySelfRepairSchemaVersion = "1"

// newBaseVerifySelfRepairEvent creates a VerifySelfRepairEvent with common fields pre-filled.
func newBaseVerifySelfRepairEvent() VerifySelfRepairEvent {
	return VerifySelfRepairEvent{
		OS:            runtime.GOOS,
		Arch:          runtime.GOARCH,
		TsukuVersion:  buildinfo.Version(),
		SchemaVersion: verifySelfRepairSchemaVersion,
	}
}

// BinaryNameRepairEvent represents a telemetry event for binary name correction.
// This tracks when the orchestrator's correctBinaryNames() step corrects recipe
// executables using authoritative registry data from a BinaryNameProvider.
type BinaryNameRepairEvent struct {
	Action        string `json:"action"`         // Event type: "binary_name_repair"
	ToolName      string `json:"tool_name"`      // Name of the tool whose binaries were corrected
	Builder       string `json:"builder"`        // Builder that provided the authoritative names (e.g., "crates.io", "npm")
	Success       bool   `json:"success"`        // Whether the correction was applied (always true when emitted)
	OS            string `json:"os"`             // Operating system
	Arch          string `json:"arch"`           // CPU architecture
	TsukuVersion  string `json:"tsuku_version"`  // Version of tsuku CLI
	SchemaVersion string `json:"schema_version"` // Event schema version
}

// binaryNameRepairSchemaVersion is the schema version for binary name repair events.
const binaryNameRepairSchemaVersion = "1"

// newBaseBinaryNameRepairEvent creates a BinaryNameRepairEvent with common fields pre-filled.
func newBaseBinaryNameRepairEvent() BinaryNameRepairEvent {
	return BinaryNameRepairEvent{
		OS:            runtime.GOOS,
		Arch:          runtime.GOARCH,
		TsukuVersion:  buildinfo.Version(),
		SchemaVersion: binaryNameRepairSchemaVersion,
	}
}

// NewBinaryNameRepairEvent creates an event for a binary name repair operation.
func NewBinaryNameRepairEvent(toolName, builder string, success bool) BinaryNameRepairEvent {
	e := newBaseBinaryNameRepairEvent()
	e.Action = "binary_name_repair"
	e.ToolName = eventToolName(toolName)
	e.Builder = builder
	e.Success = success
	return e
}

// NewVerifySelfRepairEvent creates an event for a verification self-repair operation.
func NewVerifySelfRepairEvent(toolName, method string, success bool) VerifySelfRepairEvent {
	e := newBaseVerifySelfRepairEvent()
	e.Action = "verify_self_repair"
	e.ToolName = eventToolName(toolName)
	e.Method = method
	e.Success = success
	return e
}

// Update outcome error type taxonomy.
const (
	ErrorTypeDownloadFailed       = "download_failed"
	ErrorTypeChecksumFailed       = "checksum_failed"
	ErrorTypeExtractionFailed     = "extraction_failed"
	ErrorTypePermissionFailed     = "permission_failed"
	ErrorTypeSymlinkFailed        = "symlink_failed"
	ErrorTypeVerificationFailed   = "verification_failed"
	ErrorTypeStateFailed          = "state_failed"
	ErrorTypeVersionResolveFailed = "version_resolve_failed"
	ErrorTypeUnknown              = "unknown"
)

// UpdateOutcomeEvent represents a telemetry event for update outcomes.
type UpdateOutcomeEvent struct {
	Action          string `json:"action"`           // "update_outcome_success", "update_outcome_failure", "update_outcome_rollback"
	Recipe          string `json:"recipe"`           // Tool name
	VersionPrevious string `json:"version_previous"` // Version before update attempt
	VersionTarget   string `json:"version_target"`   // Version the update tried to reach
	Trigger         string `json:"trigger"`          // "auto" or "manual"
	ErrorType       string `json:"error_type"`       // Error taxonomy value; empty on success
	OS              string `json:"os"`
	Arch            string `json:"arch"`
	TsukuVersion    string `json:"tsuku_version"`
	SchemaVersion   string `json:"schema_version"`
}

const updateOutcomeSchemaVersion = "1"

func newBaseUpdateOutcomeEvent() UpdateOutcomeEvent {
	return UpdateOutcomeEvent{
		OS:            runtime.GOOS,
		Arch:          runtime.GOARCH,
		TsukuVersion:  buildinfo.Version(),
		SchemaVersion: updateOutcomeSchemaVersion,
	}
}

// NewUpdateOutcomeSuccessEvent creates an update outcome event for a successful update.
func NewUpdateOutcomeSuccessEvent(recipe, versionPrevious, versionTarget, trigger string) UpdateOutcomeEvent {
	e := newBaseUpdateOutcomeEvent()
	e.Action = "update_outcome_success"
	e.Recipe = keep(recipe, namePattern)
	e.VersionPrevious = keep(versionPrevious, versionPattern)
	e.VersionTarget = keep(versionTarget, versionPattern)
	e.Trigger = trigger
	return e
}

// NewUpdateOutcomeFailureEvent creates an update outcome event for a failed update.
func NewUpdateOutcomeFailureEvent(recipe, versionTarget, errorType, trigger string) UpdateOutcomeEvent {
	e := newBaseUpdateOutcomeEvent()
	e.Action = "update_outcome_failure"
	e.Recipe = keep(recipe, namePattern)
	e.VersionTarget = keep(versionTarget, versionPattern)
	e.ErrorType = errorType
	e.Trigger = trigger
	return e
}

// NewUpdateOutcomeRollbackEvent creates an update outcome event for a rollback.
func NewUpdateOutcomeRollbackEvent(recipe, versionPrevious, versionTarget, trigger string) UpdateOutcomeEvent {
	e := newBaseUpdateOutcomeEvent()
	e.Action = "update_outcome_rollback"
	e.Recipe = keep(recipe, namePattern)
	e.VersionPrevious = keep(versionPrevious, versionPattern)
	e.VersionTarget = keep(versionTarget, versionPattern)
	e.Trigger = trigger
	return e
}

// LibraryOutcomeEvent represents a telemetry event for library lifecycle
// outcomes. Libraries are tracked separately from tools (UpdateOutcomeEvent)
// because their lifecycle has different semantics — no Activate, no
// version-update path today — and analytics consumers benefit from a
// distinct Action namespace they can filter on without parsing.
type LibraryOutcomeEvent struct {
	Action        string `json:"action"`     // "library_install_outcome_success", "library_install_outcome_failure", "library_remove_outcome_success", "library_remove_outcome_failure"
	Library       string `json:"library"`    // Library name
	Version       string `json:"version"`    // Version installed or attempted
	Trigger       string `json:"trigger"`    // "auto", "manual", or "project-auto"
	ErrorType     string `json:"error_type"` // Error taxonomy value; empty on success
	OS            string `json:"os"`
	Arch          string `json:"arch"`
	TsukuVersion  string `json:"tsuku_version"`
	SchemaVersion string `json:"schema_version"`
}

const libraryOutcomeSchemaVersion = "1"

func newBaseLibraryOutcomeEvent() LibraryOutcomeEvent {
	return LibraryOutcomeEvent{
		OS:            runtime.GOOS,
		Arch:          runtime.GOARCH,
		TsukuVersion:  buildinfo.Version(),
		SchemaVersion: libraryOutcomeSchemaVersion,
	}
}

// NewLibraryInstallOutcomeSuccessEvent creates a library outcome event for
// a successful install. trigger is the Source value as a string ("manual",
// "auto", or "project-auto").
func NewLibraryInstallOutcomeSuccessEvent(library, version, trigger string) LibraryOutcomeEvent {
	e := newBaseLibraryOutcomeEvent()
	e.Action = "library_install_outcome_success"
	e.Library = keep(library, namePattern)
	e.Version = keep(version, versionPattern)
	e.Trigger = trigger
	return e
}

// NewLibraryInstallOutcomeFailureEvent creates a library outcome event for
// a failed install. errorType is a fixed taxonomy value from ClassifyError;
// raw error strings never cross the wire.
func NewLibraryInstallOutcomeFailureEvent(library, version, errorType, trigger string) LibraryOutcomeEvent {
	e := newBaseLibraryOutcomeEvent()
	e.Action = "library_install_outcome_failure"
	e.Library = keep(library, namePattern)
	e.Version = keep(version, versionPattern)
	e.ErrorType = errorType
	e.Trigger = trigger
	return e
}

// NewLibraryRemoveOutcomeSuccessEvent creates a library outcome event for
// a successful remove. Defined alongside the install variants so future
// library-remove flows have the constructor they need without an
// additional telemetry-schema commit.
func NewLibraryRemoveOutcomeSuccessEvent(library, version, trigger string) LibraryOutcomeEvent {
	e := newBaseLibraryOutcomeEvent()
	e.Action = "library_remove_outcome_success"
	e.Library = keep(library, namePattern)
	e.Version = keep(version, versionPattern)
	e.Trigger = trigger
	return e
}

// NewLibraryRemoveOutcomeFailureEvent creates a library outcome event for
// a failed remove. As with the success variant, defined now so the
// subscriber's type-switch compiles exhaustively over the library event
// vocabulary.
func NewLibraryRemoveOutcomeFailureEvent(library, version, errorType, trigger string) LibraryOutcomeEvent {
	e := newBaseLibraryOutcomeEvent()
	e.Action = "library_remove_outcome_failure"
	e.Library = keep(library, namePattern)
	e.Version = keep(version, versionPattern)
	e.ErrorType = errorType
	e.Trigger = trigger
	return e
}

// ClassifyError maps a Go error to one of the fixed error taxonomy values.
// It uses string matching on the error message. Raw error strings are never
// transmitted; only taxonomy values cross the wire.
func ClassifyError(err error) string {
	if err == nil {
		return ""
	}
	msg := err.Error()

	switch {
	case strings.Contains(msg, "checksum") || strings.Contains(msg, "sha256") || strings.Contains(msg, "signature"):
		return ErrorTypeChecksumFailed
	case strings.Contains(msg, "extract") || strings.Contains(msg, "untar") || strings.Contains(msg, "unzip") || strings.Contains(msg, "decompress"):
		return ErrorTypeExtractionFailed
	case strings.Contains(msg, "permission") || strings.Contains(msg, "chmod"):
		return ErrorTypePermissionFailed
	case strings.Contains(msg, "symlink"):
		return ErrorTypeSymlinkFailed
	case strings.Contains(msg, "verification") || strings.Contains(msg, "verify"):
		return ErrorTypeVerificationFailed
	case strings.Contains(msg, "state.json") || strings.Contains(msg, "state file"):
		return ErrorTypeStateFailed
	case strings.Contains(msg, "resolve") || strings.Contains(msg, "version provider") || strings.Contains(msg, "no matching version"):
		return ErrorTypeVersionResolveFailed
	case strings.Contains(msg, "download") || strings.Contains(msg, "HTTP") || strings.Contains(msg, "timeout") || strings.Contains(msg, "connection"):
		return ErrorTypeDownloadFailed
	default:
		return ErrorTypeUnknown
	}
}
