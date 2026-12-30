package batch

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"
	"unicode"
)

// ExitNetwork is the tsuku CLI exit code for transient network errors.
const ExitNetwork = 5

// MaxRetries is the number of retry attempts for transient failures.
const MaxRetries = 3

// MaxBackoff is the maximum backoff duration for exponential retry delays.
const MaxBackoff = 7 * 24 * time.Hour // 7 days

// createTimeout limits one run of tsuku create. Tests replace it.
var createTimeout = 10 * time.Minute

// defaultRateLimit is the sleep duration used for ecosystems not present in the
// ecosystemRateLimits map, ensuring safe defaults for new ecosystems.
const defaultRateLimit = 1 * time.Second

// ecosystemRateLimits defines the sleep duration between package generations
// per ecosystem, to respect API rate limits.
var ecosystemRateLimits = map[string]time.Duration{
	"homebrew": 1 * time.Second,
	"cargo":    1 * time.Second,
	"npm":      1 * time.Second,
	"pypi":     1 * time.Second,
	"go":       1 * time.Second,
	"rubygems": 6 * time.Second,
	"cpan":     1 * time.Second,
	"cask":     1 * time.Second,
	"github":   2 * time.Second,
}

// nowFunc is the time source used by the orchestrator. Tests replace it
// to control time-dependent behavior (backoff, retry windows).
var nowFunc = func() time.Time { return time.Now().UTC() }

// waitForRetry is a test seam for the pause before a failed request is repeated.
var waitForRetry = time.Sleep

// Config holds batch generation settings.
type Config struct {
	BatchSize   int
	MaxTier     int
	QueuePath   string
	OutputDir   string
	FailuresDir string

	// ControlFile is the path to batch-control.json (default: "batch-control.json").
	ControlFile string

	// BreakerState holds per-ecosystem circuit breaker state populated from
	// batch-control.json at startup. Values are "closed", "open", or "half-open".
	// Ecosystems not present are treated as closed.
	BreakerState map[string]string

	// FilterEcosystem, when set, restricts candidate selection to entries
	// matching this ecosystem. Used for manual dispatch debugging.
	FilterEcosystem string

	// ExcludedRecipes holds the names of recipes the validation doesn't
	// install. Nothing is created for them.
	ExcludedRecipes map[string]bool

	// TsukuBin overrides the tsuku binary path. If empty, "tsuku" is used
	// from PATH.
	TsukuBin string
}

// Orchestrator manages batch recipe generation using the unified queue.
type Orchestrator struct {
	cfg   Config
	queue *UnifiedQueue

	// refused holds the indices of entries whose name or source doesn't fit
	// its registry's pattern. They are skipped and stay in the queue as they are.
	refused map[int]bool

	// skipped holds the indices of entries that can't lead to a recipe: the
	// name can't be a recipe's file name, or the recipe is excluded from
	// validation. They stay in the queue as they are, too.
	skipped map[int]bool

	// log receives the refusals and the skips. Nil means stderr.
	log io.Writer
}

// NewOrchestrator creates an orchestrator with the given config and unified queue.
func NewOrchestrator(cfg Config, queue *UnifiedQueue) *Orchestrator {
	return &Orchestrator{cfg: cfg, queue: queue}
}

// Run processes pending entries from the unified queue. It selects eligible
// entries across all ecosystems, invokes tsuku create for each with per-entry
// rate limiting, and collects results. It installs nothing: a recipe counts as
// succeeded once it's created, and batch-generate.yml's validation jobs decide
// whether it goes further. Queue entries are updated in place with
// status changes, failure counts, and backoff timestamps.
func (o *Orchestrator) Run() (*BatchResult, error) {
	o.refuseUnfitNames()
	o.skipEntries()
	candidates := o.selectCandidates()
	if len(candidates) == 0 {
		return &BatchResult{
			BatchID:      generateBatchID(),
			Ecosystems:   map[string]int{},
			PerEcosystem: map[string]EcosystemResult{},
			Refused:      len(o.refused),
			Skipped:      len(o.skipped),
		}, nil
	}

	result := &BatchResult{
		BatchID:      generateBatchID(),
		Ecosystems:   map[string]int{},
		PerEcosystem: map[string]EcosystemResult{},
		Timestamp:    nowFunc(),
	}

	bin := o.cfg.TsukuBin
	if bin == "" {
		bin = "tsuku"
	}

	for i, idx := range candidates {
		pkg := &o.queue.Entries[idx]
		eco := pkg.Ecosystem()

		recipePath, err := recipeOutputPath(o.cfg.OutputDir, pkg.Name)
		if err != nil {
			o.refuse(idx, err)
			continue
		}

		// Per-entry rate limiting using the entry's ecosystem.
		rateLimit := ecosystemRateLimits[eco]
		if rateLimit == 0 {
			rateLimit = defaultRateLimit
		}
		if i > 0 {
			time.Sleep(rateLimit)
		}

		// Track ecosystem entry counts.
		result.Ecosystems[eco]++

		genResult := o.generate(bin, *pkg, recipePath)
		result.Total++

		ecoResult := result.PerEcosystem[eco]
		ecoResult.Total++

		if genResult.Err != nil {
			result.Failures = append(result.Failures, genResult.Failure)
			if len(genResult.Failure.BlockedBy) > 0 {
				result.Blocked++
				pkg.Status = StatusBlocked
			} else {
				result.Failed++
				ecoResult.Failed++
				o.recordFailure(idx)
			}
			result.PerEcosystem[eco] = ecoResult
			continue
		}

		result.Succeeded++
		ecoResult.Succeeded++
		result.PerEcosystem[eco] = ecoResult
		result.Recipes = append(result.Recipes, recipePath)
		o.recordSuccess(idx)
	}

	result.Refused = len(o.refused)
	result.Skipped = len(o.skipped)
	return result, nil
}

// refuseUnfitNames marks the entries waiting to be processed whose name or
// source doesn't fit its registry's pattern. It looks at the whole queue,
// whatever ecosystem or priority the run is limited to.
func (o *Orchestrator) refuseUnfitNames() {
	for i := range o.queue.Entries {
		entry := &o.queue.Entries[i]
		if entry.Status != StatusPending && entry.Status != StatusFailed {
			continue
		}
		if err := entry.CheckNames(); err != nil {
			o.refuse(i, err)
		}
	}
}

// skipEntries marks the entries waiting to be processed that can't lead to a
// recipe, and logs one line with their number.
func (o *Orchestrator) skipEntries() {
	o.skipped = make(map[int]bool)
	unfit, excluded := 0, 0
	for i, entry := range o.queue.Entries {
		if entry.Status != StatusPending && entry.Status != StatusFailed || o.refused[i] {
			continue
		}
		switch {
		case !IsRecipeFileName(entry.Name):
			unfit++
		case o.cfg.ExcludedRecipes[entry.Name]:
			excluded++
		default:
			continue
		}
		o.skipped[i] = true
	}
	if len(o.skipped) > 0 {
		fmt.Fprintf(o.logWriter(), "skipped %d entries: %d whose name can't be a recipe's file name, %d excluded from validation\n",
			len(o.skipped), unfit, excluded)
	}
}

func (o *Orchestrator) logWriter() io.Writer {
	if o.log == nil {
		return os.Stderr
	}
	return o.log
}

// refuse logs an entry and leaves it out of this run.
func (o *Orchestrator) refuse(idx int, reason error) {
	if o.refused == nil {
		o.refused = make(map[int]bool)
	}
	o.refused[idx] = true
	fmt.Fprintf(o.logWriter(), "refused %q: %v\n", o.queue.Entries[idx].Name, reason)
}

// SaveResults writes the batch result JSON, per-ecosystem failure records, and
// updates the queue file.
func (o *Orchestrator) SaveResults(result *BatchResult) error {
	if err := SaveUnifiedQueue(o.cfg.QueuePath, o.queue); err != nil {
		return fmt.Errorf("save queue: %w", err)
	}

	// Write batch results JSON for downstream consumption (workflow breaker updates, dashboard).
	resultsDir := filepath.Dir(o.cfg.QueuePath)
	resultsPath := filepath.Join(resultsDir, "batch-results.json")
	resultsData, err := json.MarshalIndent(result, "", "  ")
	if err != nil {
		return fmt.Errorf("marshal batch results: %w", err)
	}
	resultsData = append(resultsData, '\n')
	if err := os.WriteFile(resultsPath, resultsData, 0644); err != nil {
		return fmt.Errorf("write batch results: %w", err)
	}

	// Group failures by ecosystem and write separate failure files per ecosystem.
	if len(result.Failures) > 0 {
		grouped := make(map[string][]FailureRecord)
		for _, f := range result.Failures {
			eco := strings.SplitN(f.PackageID, ":", 2)[0]
			grouped[eco] = append(grouped[eco], f)
		}
		for eco, failures := range grouped {
			if err := WriteFailures(o.cfg.FailuresDir, eco, failures); err != nil {
				return fmt.Errorf("write failures for %s: %w", eco, err)
			}
		}
	}

	return nil
}

// selectCandidates returns indices into queue.Entries for entries that are
// eligible for processing: pending/failed status, within priority limit,
// not in a backoff window, not blocked by circuit breaker state, and neither
// refused nor skipped.
// When Config.FilterEcosystem is set, only entries matching that ecosystem
// are selected.
//
// For half-open ecosystems, probe selection uses special rules:
//   - Pending entries are preferred over failed entries (better health indicators)
//   - Backoff (NextRetryAt) is bypassed since the probe tests ecosystem health,
//     not entry readiness
//   - Priority filtering is skipped since any entry can serve as a health probe
//   - If no pending entries exist, the first failed entry is used as a fallback
func (o *Orchestrator) selectCandidates() []int {
	now := nowFunc()

	// Pass 1: one probe per half-open ecosystem. Probes are reserved before
	// any closed-ecosystem entry is taken, so a closed ecosystem whose
	// entries sit early in the queue cannot fill the batch and leave a
	// half-open ecosystem unprobed, which would keep its breaker half-open
	// indefinitely.
	probePending := make(map[string]int)  // eco -> first pending entry index
	probeFallback := make(map[string]int) // eco -> first failed entry index
	for i, entry := range o.queue.Entries {
		if entry.Status != StatusPending && entry.Status != StatusFailed {
			continue
		}
		if o.refused[i] || o.skipped[i] {
			continue
		}
		eco := entry.Ecosystem()
		if o.cfg.FilterEcosystem != "" && eco != o.cfg.FilterEcosystem {
			continue
		}
		if o.cfg.BreakerState[eco] != "half-open" {
			continue
		}
		if entry.Status == StatusPending {
			if _, has := probePending[eco]; !has {
				probePending[eco] = i
			}
		} else if _, has := probeFallback[eco]; !has {
			probeFallback[eco] = i
		}
	}
	var probes []int
	for eco, idx := range probeFallback {
		if _, has := probePending[eco]; !has {
			probes = append(probes, idx)
		}
	}
	for _, idx := range probePending {
		probes = append(probes, idx)
	}
	sort.Ints(probes)
	// With more half-open ecosystems than BatchSize, the probes nearest the
	// head of the queue run this time; the rest stay half-open until a later
	// run. The default batch size (10) exceeds the number of ecosystems.
	if len(probes) > o.cfg.BatchSize {
		probes = probes[:o.cfg.BatchSize]
	}

	// Pass 2: fill the remaining slots from closed ecosystems.
	candidates := probes
	for i, entry := range o.queue.Entries {
		if len(candidates) >= o.cfg.BatchSize {
			break
		}
		if entry.Status != StatusPending && entry.Status != StatusFailed {
			continue
		}
		if o.refused[i] || o.skipped[i] {
			continue
		}
		eco := entry.Ecosystem()
		if o.cfg.FilterEcosystem != "" && eco != o.cfg.FilterEcosystem {
			continue
		}
		state := o.cfg.BreakerState[eco]
		if state == "open" || state == "half-open" {
			continue
		}
		if entry.Priority > o.cfg.MaxTier {
			continue
		}
		if entry.NextRetryAt != nil && entry.NextRetryAt.After(now) {
			continue
		}
		candidates = append(candidates, i)
	}

	// Process in queue order.
	sort.Ints(candidates)
	return candidates
}

// recordFailure increments the failure count, sets the status to failed,
// and computes the next retry time using exponential backoff.
func (o *Orchestrator) recordFailure(idx int) {
	entry := &o.queue.Entries[idx]
	entry.FailureCount++
	entry.Status = StatusFailed
	entry.NextRetryAt = calculateNextRetryAt(entry.FailureCount, nowFunc())
}

// recordSuccess resets failure tracking and marks the entry as successful.
func (o *Orchestrator) recordSuccess(idx int) {
	entry := &o.queue.Entries[idx]
	entry.FailureCount = 0
	entry.NextRetryAt = nil
	entry.Status = StatusSuccess
}

// calculateNextRetryAt computes the backoff delay based on consecutive failures.
//
// Schedule:
//   - 1st failure (count=1): no delay, retry on next batch
//   - 2nd failure (count=2): now + 24 hours
//   - 3rd failure (count=3): now + 72 hours
//   - 4th+ failure: double previous delay, capped at 7 days
func calculateNextRetryAt(failureCount int, now time.Time) *time.Time {
	if failureCount <= 1 {
		return nil
	}

	var delay time.Duration
	switch failureCount {
	case 2:
		delay = 24 * time.Hour
	case 3:
		delay = 72 * time.Hour
	default:
		// 4th+: start from 72h and double for each additional failure.
		// count=4 -> 144h, count=5 -> 288h, etc., capped at MaxBackoff.
		delay = 72 * time.Hour
		for i := 3; i < failureCount; i++ {
			delay *= 2
			if delay > MaxBackoff {
				delay = MaxBackoff
				break
			}
		}
	}

	t := now.Add(delay)
	return &t
}

type generateResult struct {
	Err     error
	Failure FailureRecord
}

// generate invokes tsuku create for a single package with retry on network errors.
// It uses the entry's Source field directly for the --from flag.
func (o *Orchestrator) generate(bin string, pkg QueueEntry, recipePath string) generateResult {
	args := []string{
		"create", pkg.Name,
		"--from", pkg.Source,
		"--output", recipePath,
		"--yes",
		"--skip-sandbox",
		"--deterministic-only",
	}

	var lastErr error
	for attempt := 0; attempt <= MaxRetries; attempt++ {
		if attempt > 0 {
			delay := time.Duration(1<<uint(attempt-1)) * time.Second
			waitForRetry(delay)
		}

		ctx, cancel := context.WithTimeout(context.Background(), createTimeout)
		cmd := exec.CommandContext(ctx, bin, args...)
		cmd.WaitDelay = 5 * time.Second // a child may still hold the output open
		output, err := cmd.CombinedOutput()
		timedOut := ctx.Err() != nil
		cancel()
		// ErrWaitDelay: tsuku succeeded, and only a child kept the output open.
		if err == nil || errors.Is(err, exec.ErrWaitDelay) {
			return generateResult{}
		}

		if timedOut {
			os.Remove(recipePath) // it may be there already, or half written
			lastErr = fmt.Errorf("tsuku create %s: ran into the time limit of %s", pkg.Source, createTimeout)
			return generateResult{
				Err: lastErr,
				Failure: FailureRecord{
					PackageID: pkg.Source,
					Category:  "generation_failed",
					Message:   lastErr.Error(),
					Timestamp: nowFunc(),
				},
			}
		}

		exitCode := exitCodeFrom(err)
		lastErr = fmt.Errorf("tsuku create %s: exit %d: %s", pkg.Source, exitCode, truncateOutput(output))

		if exitCode != ExitNetwork {
			// Extract blocked_by from generate output when message indicates
			// missing dependencies. Uses the same regex as extractMissingRecipes
			// in cmd/tsuku/install.go.
			blockedBy := extractBlockedByFromOutput(output)
			category := categoryFromExitCode(exitCode)
			if len(blockedBy) > 0 && category == "install_failed" {
				category = "missing_dep"
			}
			return generateResult{
				Err: lastErr,
				Failure: FailureRecord{
					PackageID: pkg.Source,
					Category:  category,
					BlockedBy: blockedBy,
					Message:   truncateOutput(output),
					Timestamp: nowFunc(),
				},
			}
		}
	}

	return generateResult{
		Err: lastErr,
		Failure: FailureRecord{
			PackageID: pkg.Source,
			Category:  "network_error",
			Message:   fmt.Sprintf("failed after %d retries: %v", MaxRetries, lastErr),
			Timestamp: nowFunc(),
		},
	}
}

func generateBatchID() string {
	return nowFunc().Format("2006-01-02")
}

// recipeOutputPath computes the recipe file path: recipes/{first-letter}/{name}.toml.
// It returns an error if the path doesn't lie inside outputDir.
func recipeOutputPath(outputDir, name string) (string, error) {
	if name == "" {
		return filepath.Join(outputDir, "unknown.toml"), nil
	}
	first := string(unicode.ToLower(rune(name[0])))
	return PathInside(outputDir, first, name+".toml")
}

func exitCodeFrom(err error) int {
	if exitErr, ok := err.(*exec.ExitError); ok {
		return exitErr.ExitCode()
	}
	return 1
}

// categoryFromExitCode maps a tsuku CLI exit code to a canonical pipeline
// category string for batch queue classification and the pipeline dashboard.
// These categories drive retry logic, circuit breaker decisions, and the
// operator-facing dashboard (e.g., "network_error" triggers retries,
// "install_failed" counts toward the circuit breaker threshold).
//
// Canonical pipeline category taxonomy:
//   - recipe_not_found (exit 3): source package doesn't exist
//   - network_error    (exit 5): transient API/download failure
//   - install_failed   (exit 6): recipe generated but installation fails, or a
//     dependency's recipe couldn't be loaded for another reason than the network
//   - verify_failed    (exit 7): installs but binary doesn't work
//   - missing_dep      (exit 8): blocked on another recipe
//   - generation_failed (exit 9, default): recipe generation couldn't produce a result
//
// NOTE: A separate categoryFromExitCode() exists in cmd/tsuku/install.go with
// user-facing category strings for --json error output. The CLI's categories
// describe end-user install outcomes while these categories drive pipeline
// operations.
func categoryFromExitCode(code int) string {
	switch code {
	case 3: // ExitRecipeNotFound (from cmd/tsuku/exitcodes.go)
		return "recipe_not_found"
	case 5:
		return "network_error"
	case 6:
		return "install_failed"
	case 7:
		return "verify_failed"
	case 8:
		return "missing_dep"
	case 9:
		return "generation_failed"
	default:
		return "generation_failed"
	}
}

func truncateOutput(output []byte) string {
	s := strings.TrimSpace(string(output))
	if len(s) > 500 {
		return s[:500] + "..."
	}
	return s
}

// reNotFoundInRegistry matches "recipe X not found in registry" in command output.
// This is the same pattern as reNotFoundInRegistry in cmd/tsuku/install.go -- kept
// in sync manually because Go import rules prevent internal/ from importing cmd/.
var reNotFoundInRegistry = regexp.MustCompile(`recipe (\S+) not found in registry`)

// extractBlockedByFromOutput extracts dependency names from command output
// matching the "recipe X not found in registry" pattern. Results are
// deduplicated, validated (rejecting path-traversal characters), and capped
// at 100 items -- consistent with extractMissingRecipes in cmd/tsuku/install.go.
func extractBlockedByFromOutput(output []byte) []string {
	matches := reNotFoundInRegistry.FindAllSubmatch(output, -1)
	if len(matches) == 0 {
		return nil
	}
	seen := make(map[string]bool)
	var names []string
	for _, m := range matches {
		name := string(m[1])
		if !isValidDependencyName(name) {
			continue
		}
		if !seen[name] {
			seen[name] = true
			names = append(names, name)
		}
		if len(names) >= 100 {
			break
		}
	}
	return names
}

// isValidDependencyName rejects names containing path traversal or injection
// characters. These names appear in failure JSONL and queue entries, so we
// reject /, \, .., <, and > as a general safety measure.
func isValidDependencyName(name string) bool {
	if strings.Contains(name, "/") || strings.Contains(name, "\\") ||
		strings.Contains(name, "..") || strings.Contains(name, "<") ||
		strings.Contains(name, ">") {
		return false
	}
	return name != ""
}

// SetTsukuBin sets the path to the tsuku binary for testing.
func (o *Orchestrator) SetTsukuBin(path string) {
	o.cfg.TsukuBin = path
}

// EnsureOutputDir creates the output directory if needed.
func EnsureOutputDir(dir string) error {
	return os.MkdirAll(dir, 0755)
}
