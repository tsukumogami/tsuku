package builders

import (
	"errors"
	"fmt"
	"strings"
	"time"
)

// RateLimitError indicates the hourly LLM generation rate limit was exceeded.
// Implements ConfirmableError to allow users to bypass the limit with confirmation.
type RateLimitError struct {
	Limit      int           // Maximum generations per hour
	Count      int           // Current count in the last hour
	RetryAfter time.Duration // Time until next generation is allowed
	ConfigKey  string        // Config key to adjust limit
}

// Error implements the error interface.
func (e *RateLimitError) Error() string {
	return fmt.Sprintf("rate limit exceeded (%d generations per hour)", e.Limit)
}

// Suggestion returns actionable steps for the user.
func (e *RateLimitError) Suggestion() string {
	minutes := int(e.RetryAfter.Minutes())
	if minutes < 1 {
		minutes = 1
	}
	return fmt.Sprintf("Next generation available in: %d minutes\nTo adjust: tsuku config set %s <new-limit>", minutes, e.ConfigKey)
}

// ConfirmationPrompt implements ConfirmableError.
func (e *RateLimitError) ConfirmationPrompt() string {
	return "Rate limit exceeded. Continue anyway?"
}

// BudgetError indicates the daily LLM budget was exhausted.
// Implements ConfirmableError to allow users to bypass the limit with confirmation.
type BudgetError struct {
	Budget    float64 // Daily budget in USD
	Spent     float64 // Amount spent today in USD
	ConfigKey string  // Config key to adjust budget
}

// Error implements the error interface.
func (e *BudgetError) Error() string {
	return fmt.Sprintf("daily LLM budget exhausted ($%.2f spent today)", e.Spent)
}

// Suggestion returns actionable steps for the user.
func (e *BudgetError) Suggestion() string {
	return fmt.Sprintf("Budget resets at midnight UTC.\nTo adjust: tsuku config set %s <new-budget>", e.ConfigKey)
}

// ConfirmationPrompt implements ConfirmableError.
func (e *BudgetError) ConfirmationPrompt() string {
	return fmt.Sprintf("Daily budget exhausted ($%.2f spent). Continue anyway?", e.Spent)
}

// GitHubRateLimitError indicates GitHub API rate limit was exceeded.
type GitHubRateLimitError struct {
	RetryAfter    time.Duration // Time until rate limit resets
	Authenticated bool          // Whether request was authenticated
	Err           error         // Underlying error
}

// Error implements the error interface.
func (e *GitHubRateLimitError) Error() string {
	return "GitHub API rate limit exceeded"
}

// Unwrap returns the underlying error.
func (e *GitHubRateLimitError) Unwrap() error {
	return e.Err
}

// Suggestion returns actionable steps for the user.
func (e *GitHubRateLimitError) Suggestion() string {
	minutes := int(e.RetryAfter.Minutes())
	if minutes < 1 {
		minutes = 1
	}
	suggestion := fmt.Sprintf("Try again in: %d minutes", minutes)
	if !e.Authenticated {
		suggestion += "\nOr set GITHUB_TOKEN environment variable or add github_token to [secrets] in $TSUKU_HOME/config.toml for higher limits (5000 req/hour)"
	}
	return suggestion
}

// GitHubRepoNotFoundError indicates the requested GitHub repository was not found.
type GitHubRepoNotFoundError struct {
	Owner string
	Repo  string
	Err   error
}

// Error implements the error interface.
func (e *GitHubRepoNotFoundError) Error() string {
	return fmt.Sprintf("repository not found: %s/%s", e.Owner, e.Repo)
}

// Unwrap returns the underlying error.
func (e *GitHubRepoNotFoundError) Unwrap() error {
	return e.Err
}

// Suggestion returns actionable steps for the user.
func (e *GitHubRepoNotFoundError) Suggestion() string {
	return "Check spelling or verify the repository is public"
}

// LLMAuthError indicates LLM API authentication failed.
type LLMAuthError struct {
	Provider string // LLM provider name (e.g., "anthropic", "gemini")
	EnvVar   string // Environment variable for API key
	DocsURL  string // Documentation URL
	Err      error  // Underlying error
}

// Error implements the error interface.
func (e *LLMAuthError) Error() string {
	return fmt.Sprintf("LLM API authentication failed (%s)", e.Provider)
}

// Unwrap returns the underlying error.
func (e *LLMAuthError) Unwrap() error {
	return e.Err
}

// Suggestion returns actionable steps for the user.
func (e *LLMAuthError) Suggestion() string {
	return fmt.Sprintf("Verify %s is set correctly\nDocs: %s", e.EnvVar, e.DocsURL)
}

// DeterministicFailureCategory classifies why deterministic generation failed.
// Values match the category enum in failure-record.schema.json.
type DeterministicFailureCategory string

const (
	FailureCategoryNoBottles      DeterministicFailureCategory = "no_bottles"
	FailureCategoryMissingDep     DeterministicFailureCategory = "missing_dep"
	FailureCategoryBuildFromSrc   DeterministicFailureCategory = "build_from_source"
	FailureCategoryComplexArchive DeterministicFailureCategory = "complex_archive"
	FailureCategoryAPIError       DeterministicFailureCategory = "api_error"
	FailureCategoryValidation     DeterministicFailureCategory = "validation_failed"
)

// DeterministicFailedError indicates deterministic generation failed
// and LLM fallback was either unavailable or suppressed.
type DeterministicFailedError struct {
	Formula  string                       // Homebrew formula name
	Category DeterministicFailureCategory // Failure classification
	Message  string                       // Human-readable description (no internal paths)
	Err      error                        // Underlying error (for logging only)
}

// Error implements the error interface.
func (e *DeterministicFailedError) Error() string {
	return fmt.Sprintf("deterministic generation failed for %s: %s", e.Formula, e.Message)
}

// Unwrap returns the underlying error.
func (e *DeterministicFailedError) Unwrap() error {
	return e.Err
}

// DependencyLookupError indicates that looking up the recipes of a formula's
// dependencies failed, so nobody knows whether they exist. The formula isn't
// at fault: the same request can succeed later, and an LLM can't help.
type DependencyLookupError struct {
	Formula string   // Homebrew formula name
	Failed  []error  // One per failed lookup, each naming its dependency
	Missing []string // Dependencies that were looked up and have no recipe
}

// Error implements the error interface.
func (e *DependencyLookupError) Error() string {
	parts := make([]string, 0, len(e.Failed)+len(e.Missing))
	for _, err := range e.Failed {
		parts = append(parts, err.Error())
	}
	for _, name := range e.Missing {
		parts = append(parts, missingRecipeMessage(name))
	}
	return fmt.Sprintf("could not check the dependencies of %s: %s", e.Formula, strings.Join(parts, "; "))
}

// Unwrap returns the errors of the failed lookups.
func (e *DependencyLookupError) Unwrap() []error {
	return e.Failed
}

// Suggestion returns the first suggestion a failed lookup has.
func (e *DependencyLookupError) Suggestion() string {
	for _, err := range e.Failed {
		var suggester interface {
			error
			Suggestion() string
		}
		if errors.As(err, &suggester) {
			if suggestion := suggester.Suggestion(); suggestion != "" {
				return suggestion
			}
		}
	}
	return ""
}

// missingRecipeMessage names a dependency without a recipe in the format that
// the batch orchestrator's extractBlockedByFromOutput() reads.
func missingRecipeMessage(name string) string {
	return fmt.Sprintf("recipe %s not found in registry", name)
}

// SandboxError indicates recipe sandbox testing failed after repair attempts.
type SandboxError struct {
	Tool           string // Tool name being created
	RepairAttempts int    // Number of repair attempts made
	LastOutput     string // Last sandbox output (truncated)
	Err            error  // Underlying error
}

// Error implements the error interface.
func (e *SandboxError) Error() string {
	return fmt.Sprintf("recipe sandbox testing failed after %d repair attempts", e.RepairAttempts)
}

// Unwrap returns the underlying error.
func (e *SandboxError) Unwrap() error {
	return e.Err
}

// Suggestion returns actionable steps for the user.
func (e *SandboxError) Suggestion() string {
	return fmt.Sprintf("The generated recipe could not be automatically fixed.\n\nTo skip sandbox testing (use with caution):\n  tsuku create %s --from github:<owner>/<repo> --skip-sandbox\n\nTo report this issue:\n  https://github.com/tsukumogami/tsuku/issues/new", e.Tool)
}
