package main

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/BurntSushi/toml"
	"github.com/spf13/cobra"
	"github.com/tsukumogami/tsuku/internal/builders"
	"github.com/tsukumogami/tsuku/internal/config"
	"github.com/tsukumogami/tsuku/internal/discover"
	"github.com/tsukumogami/tsuku/internal/install"
	"github.com/tsukumogami/tsuku/internal/installevents"
	"github.com/tsukumogami/tsuku/internal/llm"
	"github.com/tsukumogami/tsuku/internal/llm/addon"
	"github.com/tsukumogami/tsuku/internal/log"
	"github.com/tsukumogami/tsuku/internal/recipe"
	"github.com/tsukumogami/tsuku/internal/sandbox"
	"github.com/tsukumogami/tsuku/internal/search"
	"github.com/tsukumogami/tsuku/internal/toolchain"
	"github.com/tsukumogami/tsuku/internal/userconfig"
	"github.com/tsukumogami/tsuku/internal/validate"
)

const (
	// defaultLLMCostEstimate is the estimated cost per LLM generation in USD.
	// This is a conservative estimate based on typical token usage.
	defaultLLMCostEstimate = 0.10
)

// cliProgressReporter implements builders.ProgressReporter for CLI output.
type cliProgressReporter struct {
	out io.Writer
}

func (r *cliProgressReporter) OnStageStart(stage string) {
	_, _ = fmt.Fprintf(r.out, "%s... ", stage)
}

func (r *cliProgressReporter) OnStageDone(detail string) {
	if detail != "" {
		_, _ = fmt.Fprintf(r.out, "done (%s)\n", detail)
	} else {
		_, _ = fmt.Fprintln(r.out, "done")
	}
}

func (r *cliProgressReporter) OnStageFailed() {
	_, _ = fmt.Fprintln(r.out, "failed")
}

// discoveryStateTracker adapts StateManager and userconfig to the discover.LLMStateTracker interface.
type discoveryStateTracker struct {
	state  *install.StateManager
	config *userconfig.Config
}

// CanGenerate returns true if generation is allowed (budget not exceeded).
func (d *discoveryStateTracker) CanGenerate() bool {
	if d.state == nil || d.config == nil {
		return true
	}
	allowed, _ := d.state.CanGenerate(d.config.LLMHourlyRateLimit(), d.config.LLMDailyBudget())
	return allowed
}

// RecordGeneration records usage from a completed discovery session.
func (d *discoveryStateTracker) RecordGeneration(usage llm.Usage) {
	if d.state == nil {
		return
	}
	_ = d.state.RecordGeneration(usage.Cost())
}

var createCmd = &cobra.Command{
	Use:   "create <tool> --from <source>",
	Short: "Create a recipe from a package ecosystem, GitHub, or Homebrew",
	Long: `Create a recipe by querying a package ecosystem's metadata API, analyzing
GitHub release assets, or inspecting Homebrew bottles.

The generated recipe is written to $TSUKU_HOME/recipes/<tool>.toml and can be
inspected or edited before running 'tsuku install <tool>'.

Supported sources:
  crates.io           Rust crates from crates.io
  rubygems            Ruby gems from rubygems.org
  pypi                Python packages from pypi.org
  npm                 Node.js packages from npmjs.com
  go:module           Go modules from proxy.golang.org
  cpan                Perl distributions from metacpan.org
  github:owner/repo      GitHub releases (uses LLM to analyze assets)
  homebrew:formula       Homebrew formulas (uses LLM only as a fallback)
  homebrew:formula:source  Force source build even if bottles available
  cask:name              Homebrew Casks (macOS applications)

Examples:
  tsuku create ripgrep --from crates.io
  tsuku create bat --from crates.io --force
  tsuku create jekyll --from rubygems
  tsuku create ruff --from pypi
  tsuku create prettier --from npm
  tsuku create gh --from github:cli/cli
  tsuku create age --from github:FiloSottile/age
  tsuku create lazygit --from go:github.com/jesseduffield/lazygit
  tsuku create ack --from cpan
  tsuku create jq --from homebrew:jq
  tsuku create ripgrep --from homebrew:ripgrep
  tsuku create vscode --from cask:visual-studio-code
  tsuku create iterm2 --from cask:iterm2`,
	Args: cobra.ExactArgs(1),
	Run:  runCreate,
}

var (
	createFrom              string
	createForce             bool
	createAutoApprove       bool
	createSkipSandbox       bool
	createDeterministicOnly bool
	createOutput            string
	createSearchProvider    string

	// createKeepExisting makes runCreate stop at a different recipe file even
	// when createForce is set. tsuku install sets it: it needs createForce to
	// skip the duplicate check, not to replace a file.
	createKeepExisting bool
)

func init() {
	createCmd.Flags().StringVar(&createFrom, "from", "", "Source: ecosystem name or github:owner/repo (required)")
	createCmd.Flags().BoolVar(&createForce, "force", false, "Skip duplicate/satisfies checks and overwrite existing recipe")
	createCmd.Flags().BoolVar(&createAutoApprove, "yes", false, "Skip recipe preview confirmation")
	createCmd.Flags().BoolVar(&createSkipSandbox, "skip-sandbox", false, "Skip container sandbox testing (use when Docker is unavailable)")
	createCmd.Flags().BoolVar(&createDeterministicOnly, "deterministic-only", false, "Skip LLM fallback; exit with structured error if deterministic generation fails")
	createCmd.Flags().StringVar(&createOutput, "output", "", "Write recipe to this path instead of the default registry location")
	createCmd.Flags().StringVar(&createSearchProvider, "search-provider", "", "Search provider for LLM discovery: ddg, tavily, or brave")
}

// confirmSkipSandbox prompts the user to confirm skipping sandbox testing.
// Returns true if the user consents, false otherwise.
func confirmSkipSandbox() bool {
	// Check if running interactively
	if !isInteractive() {
		fmt.Fprintln(os.Stderr, "Error: --skip-sandbox requires interactive mode")
		fmt.Fprintln(os.Stderr, "Cannot prompt for consent when stdin is not a terminal")
		return false
	}

	fmt.Fprintln(os.Stderr, "WARNING: Skipping sandbox testing. The recipe has NOT been tested.")
	fmt.Fprintln(os.Stderr, "Risks: Binary path errors, missing extraction steps, failed verification")
	fmt.Fprint(os.Stderr, "Continue without sandbox testing? (y/N) ")

	reader := bufio.NewReader(os.Stdin)
	response, err := reader.ReadString('\n')
	if err != nil {
		return false
	}
	response = strings.TrimSpace(strings.ToLower(response))
	return response == "y" || response == "yes"
}

// confirmWithUser prompts the user with a message and waits for y/N response.
func confirmWithUser(prompt string) bool {
	return askYesNo(prompt)
}

// confirmLLMDiscovery prompts the user to confirm an LLM-discovered tool source.
// The --yes flag (createAutoApprove) skips confirmation but not verification.
// Forks never auto-select - they always require explicit confirmation.
func confirmLLMDiscovery(result *discover.DiscoveryResult) bool {
	// Display the discovery result with enhanced metadata
	fmt.Fprintln(os.Stderr, "")
	fmt.Fprintln(os.Stderr, "LLM Discovery Result:")
	fmt.Fprintf(os.Stderr, "  Source: %s:%s\n", result.Builder, result.Source)

	// Stars
	if result.Metadata.Stars > 0 {
		fmt.Fprintf(os.Stderr, "  Stars: %d\n", result.Metadata.Stars)
	}

	// Age: "X years ago (YYYY-MM-DD)" or "X days ago (YYYY-MM-DD)"
	if result.Metadata.AgeDays > 0 {
		ageStr := formatDaysAgo(result.Metadata.AgeDays)
		if result.Metadata.CreatedAt != "" {
			fmt.Fprintf(os.Stderr, "  Created: %s (%s)\n", ageStr, result.Metadata.CreatedAt)
		} else {
			fmt.Fprintf(os.Stderr, "  Created: %s\n", ageStr)
		}
	}

	// Last commit: relative time
	if result.Metadata.LastCommitDays > 0 {
		fmt.Fprintf(os.Stderr, "  Last commit: %s\n", formatDaysAgo(result.Metadata.LastCommitDays))
	}

	// Owner with type
	if result.Metadata.OwnerName != "" {
		if result.Metadata.OwnerType != "" {
			fmt.Fprintf(os.Stderr, "  Owner: %s (%s)\n", result.Metadata.OwnerName, result.Metadata.OwnerType)
		} else {
			fmt.Fprintf(os.Stderr, "  Owner: %s\n", result.Metadata.OwnerName)
		}
	}

	// Description
	if result.Metadata.Description != "" {
		fmt.Fprintf(os.Stderr, "  Description: %s\n", result.Metadata.Description)
	}

	// Verification skipped warning (rate limit)
	if result.Metadata.VerificationSkipped {
		fmt.Fprintln(os.Stderr, "")
		fmt.Fprintln(os.Stderr, "WARNING: GitHub API verification was SKIPPED.")
		if result.Metadata.VerificationWarning != "" {
			fmt.Fprintf(os.Stderr, "  Reason: %s\n", result.Metadata.VerificationWarning)
		}
		fmt.Fprintln(os.Stderr, "  Star count and other metadata could not be verified.")
		fmt.Fprintln(os.Stderr, "  Exercise extra caution when approving this source.")
	}

	// Fork warning (AC8)
	if result.Metadata.IsFork {
		fmt.Fprintln(os.Stderr, "")
		fmt.Fprintln(os.Stderr, "WARNING: This repository is a FORK.")
		if result.Metadata.ParentRepo != "" {
			fmt.Fprintf(os.Stderr, "  Original repository: %s\n", result.Metadata.ParentRepo)
			if result.Metadata.ParentStars > 0 {
				fmt.Fprintf(os.Stderr, "  Original stars: %d\n", result.Metadata.ParentStars)
			}
			// Suggest parent if it has significantly more stars
			if result.Metadata.ParentStars >= result.Metadata.Stars*10 {
				fmt.Fprintf(os.Stderr, "  Consider using the original repository instead.\n")
			}
		}
	}

	fmt.Fprintln(os.Stderr, "")
	fmt.Fprintln(os.Stderr, "WARNING: This source was found via LLM web search.")
	fmt.Fprintln(os.Stderr, "Please verify this is the correct tool before proceeding.")

	// Handle --yes flag (AC1, AC2, AC3)
	// Forks and unverified results never auto-select - require explicit confirmation
	if createAutoApprove && !result.Metadata.IsFork && !result.Metadata.VerificationSkipped {
		fmt.Fprintln(os.Stderr, "")
		fmt.Fprintln(os.Stderr, "Auto-approving LLM discovery result (--yes flag).")
		return true
	}

	// Check for interactive mode (AC4)
	if !isInteractive() {
		fmt.Fprintln(os.Stderr, "")
		if result.Metadata.VerificationSkipped {
			fmt.Fprintln(os.Stderr, "Error: Verification was skipped. Unverified results require explicit interactive confirmation.")
			fmt.Fprintln(os.Stderr, "Run interactively to approve, or use --from to specify the source directly.")
		} else if result.Metadata.IsFork {
			fmt.Fprintln(os.Stderr, "Error: Fork detected. Forks require explicit interactive confirmation.")
			fmt.Fprintln(os.Stderr, "Run interactively to approve, or use --from to specify the source directly.")
		} else {
			fmt.Fprintln(os.Stderr, "Error: LLM discovery requires confirmation.")
			fmt.Fprintln(os.Stderr, "Use --yes to approve, or run interactively.")
		}
		return false
	}

	return confirmWithUser("Use this source?")
}

// confirmDisambiguation prompts the user to select from multiple ecosystem matches.
// Returns the selected index (0-based) or an error if canceled.
// This callback is only registered when running interactively.
func confirmDisambiguation(matches []discover.ProbeMatch) (int, error) {
	fmt.Fprintln(os.Stderr, formatDisambiguationPrompt(matches))
	fmt.Fprint(os.Stderr, "Select source [1-", len(matches), ", Enter for 1, or 'q' to cancel]: ")

	reader := bufio.NewReader(os.Stdin)
	response, err := reader.ReadString('\n')
	if err != nil {
		return 0, fmt.Errorf("failed to read input: %w", err)
	}
	response = strings.TrimSpace(response)

	// Empty input = select first (recommended)
	if response == "" {
		return 0, nil
	}

	// 'q' or 'Q' = cancel
	if strings.ToLower(response) == "q" {
		return 0, fmt.Errorf("canceled by user")
	}

	// Parse number
	selection, err := strconv.Atoi(response)
	if err != nil {
		return 0, fmt.Errorf("invalid selection: %q", response)
	}

	// Convert to 0-based index and validate range
	if selection < 1 || selection > len(matches) {
		return 0, fmt.Errorf("selection out of range: %d (must be 1-%d)", selection, len(matches))
	}

	return selection - 1, nil
}

// formatDisambiguationPrompt formats the disambiguation prompt for display.
// This is separated for unit testing.
func formatDisambiguationPrompt(matches []discover.ProbeMatch) string {
	var sb strings.Builder
	sb.WriteString("\nMultiple sources found:\n")

	for i, m := range matches {
		// Number and source
		sb.WriteString(fmt.Sprintf("\n  %d. %s: %s", i+1, m.Builder, m.Source))
		if i == 0 {
			sb.WriteString(" (recommended)")
		}
		sb.WriteString("\n")

		// Metadata line
		var meta []string

		// Downloads
		if m.Downloads > 0 {
			meta = append(meta, fmt.Sprintf("Downloads: %s", formatDownloadCount(m.Downloads)))
		} else {
			meta = append(meta, "Downloads: N/A")
		}

		// Versions
		if m.VersionCount > 0 {
			meta = append(meta, fmt.Sprintf("Versions: %d", m.VersionCount))
		}

		// Repository
		if m.HasRepository {
			meta = append(meta, "Has repository")
		} else {
			meta = append(meta, "No repository")
		}

		sb.WriteString(fmt.Sprintf("     %s\n", strings.Join(meta, " | ")))
	}

	return sb.String()
}

// formatDownloadCount formats a download count for display (e.g., "45K", "1.2M").
func formatDownloadCount(count int) string {
	if count >= 1000000 {
		return fmt.Sprintf("%.1fM", float64(count)/1000000)
	} else if count >= 1000 {
		return fmt.Sprintf("%.1fK", float64(count)/1000)
	}
	return strconv.Itoa(count)
}

// formatDaysAgo converts a number of days to a human-readable relative time string.
func formatDaysAgo(days int) string {
	if days == 0 {
		return "today"
	} else if days == 1 {
		return "1 day ago"
	} else if days < 7 {
		return fmt.Sprintf("%d days ago", days)
	} else if days < 14 {
		return "1 week ago"
	} else if days < 30 {
		weeks := days / 7
		return fmt.Sprintf("%d weeks ago", weeks)
	} else if days < 60 {
		return "1 month ago"
	} else if days < 365 {
		months := days / 30
		return fmt.Sprintf("%d months ago", months)
	} else if days < 730 {
		return "1 year ago"
	}
	years := days / 365
	return fmt.Sprintf("%d years ago", years)
}

// offerToolchainInstall prompts the user to install a missing toolchain (or
// auto-installs with --yes). Returns true if the install succeeded.
func offerToolchainInstall(info *toolchain.Info, ecosystem string, autoApprove bool) bool {
	fmt.Fprintf(os.Stderr, "%s requires %s, which is not installed.\n", ecosystem, info.Name)

	if autoApprove {
		fmt.Fprintf(os.Stderr, "Installing %s (required toolchain)...\n", info.TsukuRecipe)
	} else {
		if !confirmWithUser(fmt.Sprintf("Install %s using tsuku?", info.TsukuRecipe)) {
			return false
		}
	}

	if err := runInstall(installevents.WithSource(globalCtx, installevents.SourceManual), installArgs{
		Tool:         info.TsukuRecipe,
		Parent:       "create",
		AsDependency: true,
	}); err != nil {
		fmt.Fprintf(os.Stderr, "Error: failed to install required toolchain '%s': %v\n", info.TsukuRecipe, err)
		return false
	}
	fmt.Fprintf(os.Stderr, "%s installed successfully.\n", info.TsukuRecipe)
	return true
}

// handleAmbiguousError handles AmbiguousMatchError with specific exit code.
// This function does not return - it calls exitWithCode.
func handleAmbiguousError(err *discover.AmbiguousMatchError) {
	// Print the formatted error message directly to preserve multi-line output
	fmt.Fprintln(os.Stderr, "Error:", err.Error())
	exitWithCode(ExitAmbiguous)
}

// parseFromFlag parses the --from flag value.
// Returns (builder, remainder).
// Splits on the first ":" - builder name before, remainder after.
// Examples:
//   - "homebrew:jq:source" → ("homebrew", "jq:source")
//   - "github:cli/cli" → ("github", "cli/cli")
//   - "crates.io" → ("crates.io", "")
func parseFromFlag(from string) (builder string, remainder string) {
	if idx := strings.Index(from, ":"); idx != -1 {
		return strings.ToLower(from[:idx]), from[idx+1:]
	}
	return strings.ToLower(from), ""
}

// normalizeEcosystem converts user-friendly ecosystem names to internal identifiers
func normalizeEcosystem(name string) string {
	// Map common variations to internal names
	normalized := strings.ToLower(name)
	switch normalized {
	case "crates.io", "crates_io", "crates", "cargo":
		return "crates.io"
	case "rubygems", "rubygems.org", "gems", "gem":
		return "rubygems"
	case "pypi", "pypi.org", "pip", "python":
		return "pypi"
	case "npm", "npmjs", "npmjs.com", "node", "nodejs":
		return "npm"
	case "go", "golang", "goproxy":
		return "go"
	case "cpan", "metacpan", "perl":
		return "cpan"
	default:
		return normalized
	}
}

// loaderRegistryChecker adapts a recipe.Loader to the builders.RegistryChecker
// interface. HasRecipe checks both direct recipe lookup and satisfies aliases
// (e.g., "openssl@3" resolves to the "openssl" recipe). A name that an alias
// covers counts as present even if looking up a recipe of that name failed.
type loaderRegistryChecker struct {
	loader *recipe.Loader
}

func (c *loaderRegistryChecker) HasRecipe(name string) (bool, error) {
	if c.loader == nil {
		return false, nil
	}
	_, err := c.loader.GetWithContext(context.Background(), name, recipe.LoaderOptions{})
	if err == nil {
		return true, nil
	}
	if _, found := c.loader.LookupSatisfies(name); found {
		return true, nil
	}
	if !recipe.IsNotFound(err) {
		return false, newRecipeLoadError(name, err)
	}
	return false, nil
}

// stopAtDependencyLookup ends the command if err is about a dependency whose
// recipe couldn't be loaded. The exit code is the one 'tsuku install' has when
// the recipe of the tool it's asked for can't be loaded for the same cause.
// With several causes, a network error decides, because repeating the command
// at once can help then.
func stopAtDependencyLookup(err error) {
	var lookupErr *builders.DependencyLookupError
	if !errors.As(err, &lookupErr) {
		return
	}
	printError(lookupErr)
	code := ExitInstallFailed
	for _, cause := range lookupErr.Failed {
		if causeCode, _ := classifyInstallError(cause); causeCode == ExitNetwork {
			code = ExitNetwork
		}
	}
	exitWithCode(code)
}

// checkExistingRecipe checks whether an existing recipe already covers the
// requested tool name. It uses the recipe loader (including the satisfies
// fallback) so that ecosystem aliases like "openssl@3" resolve to their
// canonical recipe. Returns (canonicalName, true) when a match is found,
// or ("", false) when no recipe covers the name.
func checkExistingRecipe(l *recipe.Loader, toolName string) (string, bool) {
	if l == nil {
		return "", false
	}
	r, err := l.GetWithContext(context.Background(), toolName, recipe.LoaderOptions{})
	if err != nil {
		return "", false
	}
	return r.Metadata.Name, true
}

func runCreate(cmd *cobra.Command, args []string) {
	createRecipe(args[0])
}

// createRecipe generates the recipe for toolName from the create flags. It
// returns false when the preview was canceled, and then no recipe was written.
// Any other failure ends the program.
func createRecipe(toolName string) bool {
	// Check whether a different recipe already covers this tool name via
	// its satisfies metadata. Only block when the canonical name differs
	// (e.g., "openssl@3" -> "openssl"). Exact name matches are allowed
	// so that `tsuku create <tool>` can regenerate an existing recipe.
	if !createForce {
		if canonicalName, found := checkExistingRecipe(loader, toolName); found && canonicalName != toolName {
			fmt.Fprintf(os.Stderr, "Error: recipe '%s' already satisfies '%s'. Use --force to create anyway.\n",
				canonicalName, toolName)
			exitWithCode(ExitGeneral)
		}
	}

	// Warn if skipping review
	if createAutoApprove {
		fmt.Fprintln(os.Stderr, "Warning: Skipping recipe review (--yes). The recipe will be installed without confirmation.")
	}

	// Initialize builder registry with all builders
	builderRegistry := builders.NewRegistry()
	builderRegistry.Register(builders.NewCargoBuilder(nil))
	builderRegistry.Register(builders.NewGemBuilder(nil))
	builderRegistry.Register(builders.NewPyPIBuilder(nil))
	builderRegistry.Register(builders.NewNpmBuilder(nil))
	builderRegistry.Register(builders.NewGoBuilder(nil))
	builderRegistry.Register(builders.NewCPANBuilder(nil))
	builderRegistry.Register(builders.NewGitHubReleaseBuilder())
	builderRegistry.Register(builders.NewHomebrewBuilder(
		builders.WithRegistryChecker(&loaderRegistryChecker{loader: loader}),
	))
	builderRegistry.Register(builders.NewCaskBuilder(nil))

	var builderName, sourceArg string
	if createFrom != "" {
		// Explicit --from flag: parse and normalize as before.
		builderName, sourceArg = parseFromFlag(createFrom)
		builderName = normalizeEcosystem(builderName)
	} else {
		// No --from flag: run discovery to find the builder and source.
		result, err := runDiscovery(toolName)
		if err != nil {
			// Handle AmbiguousMatchError with specific exit code and JSON output
			var ambigErr *discover.AmbiguousMatchError
			if errors.As(err, &ambigErr) {
				handleAmbiguousError(ambigErr)
			}
			printError(err)
			exitWithCode(ExitRecipeNotFound)
		}
		builderName = result.Builder
		sourceArg = result.Source
		fmt.Fprintf(os.Stderr, "Discovered: %s\n", result.Reason)
	}

	// Handle --skip-sandbox flag
	skipSandbox := false
	if createSkipSandbox {
		// --yes implies consent for skipping sandbox (needed for batch/CI)
		if !createAutoApprove {
			if !confirmSkipSandbox() {
				fmt.Fprintln(os.Stderr, "Aborted.")
				exitWithCode(ExitGeneral)
			}
		}
		skipSandbox = true
	}

	// Get the builder
	builder, ok := builderRegistry.Get(builderName)
	if !ok {
		fmt.Fprintf(os.Stderr, "Error: unknown source '%s'\n", builderName)
		fmt.Fprintf(os.Stderr, "\nAvailable sources:\n")
		for _, name := range builderRegistry.List() {
			fmt.Fprintf(os.Stderr, "  %s\n", name)
		}
		fmt.Fprintf(os.Stderr, "  github:owner/repo\n")
		fmt.Fprintf(os.Stderr, "  homebrew:formula\n")
		fmt.Fprintf(os.Stderr, "  cask:name\n")
		exitWithCode(ExitUsage)
	}

	// Guard: fail early if --deterministic-only is set and the builder needs LLM
	if createDeterministicOnly && builder.RequiresLLM() {
		source := sourceArg
		if source == "" {
			source = builderName
		}
		fmt.Fprintf(os.Stderr, "Error: '%s' resolved to %s (%s), which requires LLM for recipe generation.\n",
			toolName, builderName, source)
		fmt.Fprintln(os.Stderr, "Remove --deterministic-only or wait for a recipe to be contributed.")
		exitWithCode(ExitDeterministicFailed)
	}

	ctx := context.Background()

	// For LLM builders, load config and state tracker for session options
	var stateManager *install.StateManager
	var userCfg *userconfig.Config
	if builder.RequiresLLM() {
		// Load user config for LLM settings
		var err error
		userCfg, err = userconfig.Load()
		if err != nil {
			fmt.Fprintf(os.Stderr, "Warning: failed to load user config: %v\n", err)
			userCfg = userconfig.DefaultConfig()
		}

		// Initialize state manager for rate limit tracking
		cfg, err := config.DefaultConfig()
		if err != nil {
			fmt.Fprintf(os.Stderr, "Error getting config: %v\n", err)
			exitWithCode(ExitGeneral)
		}
		stateManager = install.NewStateManager(cfg)
	}

	// Build session options
	var progressReporter builders.ProgressReporter
	if !quietFlag {
		progressReporter = &cliProgressReporter{out: os.Stdout}
	}

	// When --yes is set, use AutoApprovePrompter to skip download confirmation
	// prompts. Otherwise the factory defaults to InteractivePrompter.
	var llmFactoryOptions []llm.FactoryOption
	if createAutoApprove {
		llmFactoryOptions = append(llmFactoryOptions, llm.WithPrompter(&addon.AutoApprovePrompter{}))
	}

	sessionOpts := &builders.SessionOptions{
		ProgressReporter:  progressReporter,
		LLMConfig:         userCfg,
		LLMStateTracker:   stateManager,
		DeterministicOnly: createDeterministicOnly,
		LLMFactoryOptions: llmFactoryOptions,
	}

	// Build request for use throughout
	buildReq := builders.BuildRequest{
		Package:   toolName,
		SourceArg: sourceArg,
	}

	// For ecosystem builders, check toolchain and package existence
	if !builder.RequiresLLM() {
		// Check toolchain availability before making API calls
		if err := toolchain.CheckAvailable(builderName); err != nil {
			info := toolchain.GetInfo(builderName)
			if info == nil || info.TsukuRecipe == "" {
				fmt.Fprintf(os.Stderr, "Error: %v\n", err)
				exitWithCode(ExitDependencyFailed)
			}
			if !offerToolchainInstall(info, builderName, createAutoApprove) {
				exitWithCode(ExitDependencyFailed)
			}
			// After install, add $TSUKU_HOME/tools/current to PATH so the
			// re-check and subsequent builder commands can find the new binary.
			cfg, cfgErr := config.DefaultConfig()
			if cfgErr == nil {
				os.Setenv("PATH", cfg.CurrentDir+string(filepath.ListSeparator)+os.Getenv("PATH"))
			}
			if err := toolchain.CheckAvailable(builderName); err != nil {
				fmt.Fprintf(os.Stderr, "Error: %s was installed but '%s' is still not on PATH.\n", info.TsukuRecipe, info.Binary)
				fmt.Fprintf(os.Stderr, "Try running: eval $(tsuku shellenv)\n")
				exitWithCode(ExitDependencyFailed)
			}
		}

		// Check if builder can handle this package
		canBuild, err := builder.CanBuild(ctx, buildReq)
		if err != nil {
			fmt.Fprintf(os.Stderr, "Error checking package: %v\n", err)
			exitWithCode(ExitNetwork)
		}
		if !canBuild {
			fmt.Fprintf(os.Stderr, "Error: package '%s' not found in %s\n", toolName, builderName)
			exitWithCode(ExitRecipeNotFound)
		}
	}

	// Build the recipe
	var sourceDisplay string
	if sourceArg != "" {
		sourceDisplay = fmt.Sprintf("%s:%s", builderName, sourceArg)
	} else {
		sourceDisplay = builderName
	}
	printInfof("Creating recipe for %s from %s...\n", toolName, sourceDisplay)

	// Get recipes directory early (needed for both paths)
	cfg, err := config.DefaultConfig()
	if err != nil {
		fmt.Fprintf(os.Stderr, "Error getting config: %v\n", err)
		exitWithCode(ExitGeneral)
	}

	effectiveSkipSandbox := skipSandbox

	// Create sandbox executor (if not skipping sandbox)
	var sandboxExec *sandbox.Executor
	if !effectiveSkipSandbox {
		// Ensure cache directories exist (needed for mounting into container)
		if err := cfg.EnsureDirectories(); err != nil {
			fmt.Fprintf(os.Stderr, "Error creating directories: %v\n", err)
			exitWithCode(ExitGeneral)
		}
		detector := validate.NewRuntimeDetector()
		sandboxExec = sandbox.NewExecutor(detector,
			sandbox.WithDownloadCacheDir(cfg.DownloadCacheDir),
			sandbox.WithCargoRegistryCacheDir(cfg.CargoRegistryCacheDir),
		)
	}

	// Create orchestrator for generate → sandbox → repair cycle
	orchestrator := builders.NewOrchestrator(
		builders.WithSandboxExecutor(sandboxExec),
		builders.WithOrchestratorConfig(builders.OrchestratorConfig{
			SkipSandbox:      effectiveSkipSandbox,
			MaxRepairs:       builders.DefaultMaxRepairs,
			ToolsDir:         cfg.ToolsDir,
			LibsDir:          cfg.LibsDir,
			DownloadCacheDir: cfg.DownloadCacheDir,
			OnEvalDepsNeeded: func(deps []string, autoAccept bool) error {
				return installEvalDeps(deps, autoAccept)
			},
			AutoAcceptEvalDeps: createAutoApprove,
			RecipeLoader:       loader,
		}),
	)

	// Generate recipe using orchestrator (handles sandbox validation and repair)
	orchResult, err := orchestrator.Create(ctx, builder, buildReq, sessionOpts)
	if err != nil {
		stopAtDependencyLookup(err)

		// Handle DeterministicFailedError
		var detErr *builders.DeterministicFailedError
		if errors.As(err, &detErr) {
			fmt.Fprintf(os.Stderr, "deterministic generation failed: [%s] %s\n",
				detErr.Category, detErr.Message)
			if detErr.Category == builders.FailureCategoryMissingDep {
				exitWithCode(ExitDependencyFailed)
			}
			exitWithCode(ExitDeterministicFailed)
		}

		// Handle ValidationFailedError with detailed output
		var valErr *builders.ValidationFailedError
		if errors.As(err, &valErr) {
			fmt.Fprintln(os.Stderr, "Error: recipe validation failed in sandbox")
			fmt.Fprintf(os.Stderr, "Exit code: %d\n", valErr.SandboxResult.ExitCode)
			if valErr.RepairAttempts > 0 {
				fmt.Fprintf(os.Stderr, "Repair attempts: %d\n", valErr.RepairAttempts)
			}
			if valErr.SandboxResult.Stderr != "" {
				fmt.Fprintln(os.Stderr, "\nError output:")
				fmt.Fprintln(os.Stderr, valErr.SandboxResult.Stderr)
			}
			if valErr.SandboxResult.Stdout != "" {
				fmt.Fprintln(os.Stderr, "\nContainer output:")
				fmt.Fprintln(os.Stderr, valErr.SandboxResult.Stdout)
			}
			exitWithCode(ExitGeneral)
		}

		// Check if this is a confirmable error (rate limit, budget exceeded)
		if confirmErr, ok := err.(builders.ConfirmableError); ok {
			fmt.Fprintf(os.Stderr, "Warning: %v\n", err)
			if confirmWithUser(confirmErr.ConfirmationPrompt()) {
				// Retry with ForceInit to bypass rate limit checks
				sessionOpts.ForceInit = true
				orchResult, err = orchestrator.Create(ctx, builder, buildReq, sessionOpts)
				if err != nil {
					stopAtDependencyLookup(err)
					fmt.Fprintf(os.Stderr, "Error: %v\n", explainDependencyFailure(err))
					exitWithCode(ExitDependencyFailed)
				}
			} else {
				exitWithCode(ExitGeneral)
			}
		} else {
			fmt.Fprintf(os.Stderr, "Error building recipe: %v\n", explainDependencyFailure(err))
			exitWithCode(ExitGeneral)
		}
	}

	result := orchResult.BuildResult

	// Add llm_validation metadata if sandbox testing was skipped
	// (cost recording is handled by builder internally)
	if orchResult.SandboxSkipped {
		result.Recipe.Metadata.LLMValidation = "skipped"
	}

	recipePath := filepath.Join(cfg.RecipesDir, toolName+".toml")
	if createOutput != "" {
		recipePath = createOutput
	}

	stopAtOtherRecipe := func() (unchanged bool) {
		if !createKeepExisting {
			return false
		}
		unchanged, err := matchesRecipeFile(result.Recipe, recipePath, toolName)
		if err != nil {
			printError(err)
			exitWithCode(ExitGeneral)
		}
		return unchanged
	}
	stopAtOtherRecipe()

	// Guard against overwriting an existing file at the output path.
	// The early loader check (above) catches recipes in the standard
	// locations (local, embedded, registry, satisfies). This additional
	// check is needed when --output points to a custom path outside the
	// loader's search directories.
	if _, err := os.Stat(recipePath); err == nil && !createForce {
		fmt.Fprintf(os.Stderr, "Error: recipe already exists at %s\n", recipePath)
		fmt.Fprintf(os.Stderr, "Use --force to overwrite\n")
		exitWithCode(ExitGeneral)
	}

	// For LLM builders, show preview and prompt for approval (unless --yes)
	if builder.RequiresLLM() && !createAutoApprove {
		fmt.Println() // Blank line after "Creating recipe..." message
		approved, err := previewRecipe(globalCtx, result.Recipe, result)
		if errors.Is(err, context.Canceled) {
			exitWithCode(ExitCancelled)
		}
		if err != nil {
			fmt.Fprintf(os.Stderr, "Error reading input: %v\n", err)
			exitWithCode(ExitGeneral)
		}
		if !approved {
			printInfo("Canceled.")
			return false
		}
	} else {
		// For ecosystem builders or when --yes is used, show warnings (printed to stderr)
		for _, warning := range result.Warnings {
			fmt.Fprintf(os.Stderr, "Warning: %s\n", warning)
		}
	}

	// Write the recipe. The preview may have waited for an answer for a while,
	// so look once more.
	if stopAtOtherRecipe() {
		printInfof("\nRecipe unchanged: %s\n", recipePath)
	} else {
		_, statErr := os.Lstat(recipePath)
		unchanged, _ := matchesRecipeFile(result.Recipe, recipePath, toolName)
		if err := recipe.WriteRecipe(result.Recipe, recipePath); err != nil {
			fmt.Fprintf(os.Stderr, "Error writing recipe: %v\n", err)
			exitWithCode(ExitGeneral)
		}
		if statErr == nil && !unchanged {
			fmt.Fprintf(os.Stderr, "Replaced the existing recipe %s\n", recipePath)
		}
		printInfof("\nRecipe created: %s\n", recipePath)
	}
	printInfof("Source: %s\n", result.Source)

	// Display cost for LLM builds
	if builder.RequiresLLM() && stateManager != nil && userCfg != nil {
		dailySpent := stateManager.DailySpent()
		dailyBudget := userCfg.LLMDailyBudget()

		if dailyBudget > 0 {
			// Show cost with budget context
			printInfof("Cost: ~$%.2f (today: $%.2f of $%.2f budget)\n",
				defaultLLMCostEstimate, dailySpent, dailyBudget)
		} else {
			// Unlimited budget - show without budget portion
			printInfof("Cost: ~$%.2f (today: $%.2f)\n",
				defaultLLMCostEstimate, dailySpent)
		}
	}

	// Show sandbox skipped warning
	if orchResult.SandboxSkipped {
		printInfo()
		fmt.Fprintln(os.Stderr, "WARNING: Recipe was NOT tested in a sandbox container.")
		fmt.Fprintln(os.Stderr, "The recipe may have errors. Review before installing.")
	}

	printInfo()
	printInfo("To install, run:")
	printInfof("  tsuku install %s\n", toolName)
	return true
}

// matchesRecipeFile reports whether the file at path, the place of a recipe
// that was just generated, already holds that recipe. Without a file it returns
// false. For any other content, a comment included, it returns an error that
// says how to go on. A link whose target is gone counts as other content.
func matchesRecipeFile(r *recipe.Recipe, path, toolName string) (bool, error) {
	if _, err := os.Lstat(path); errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	replace := fmt.Sprintf("tsuku create %s --from %s --force", toolName, createFrom)
	if createDeterministicOnly {
		replace += " --deterministic-only"
	}
	content, err := os.ReadFile(path)
	if err != nil {
		return false, fmt.Errorf("recipe already exists at %s, but can't be read: %w. To replace it, run '%s'", path, err, replace)
	}

	// llm_validation depends on whether a container runtime was available, so
	// it can differ between two runs of the same command.
	for _, validation := range []string{"", "skipped"} {
		variant := *r
		variant.Metadata.LLMValidation = validation
		generated, err := recipe.EncodeRecipe(&variant)
		if err != nil {
			return false, err
		}
		if bytes.Equal(content, generated) {
			return true, nil
		}
	}
	return false, fmt.Errorf("recipe already exists at %s and differs from the generated one. To install it, run 'tsuku install %s'. "+
		"To replace it first, run '%s'", path, toolName, replace)
}

// previewRecipe displays a recipe summary and prompts for user action.
// Returns true if the user approves installation, false if canceled, and
// ctx's error when ctx ends before the answer.
func previewRecipe(ctx context.Context, r *recipe.Recipe, result *builders.BuildResult) (bool, error) {
	fmt.Printf("Generated recipe for %s:\n\n", r.Metadata.Name)

	// Show downloads
	fmt.Println("  Downloads:")
	urls := extractDownloadURLs(r)
	if len(urls) == 0 {
		fmt.Println("    (none)")
	} else {
		for _, url := range urls {
			fmt.Printf("    - %s\n", url)
		}
	}
	fmt.Println()

	// Show actions
	fmt.Println("  Actions:")
	for i, step := range r.Steps {
		fmt.Printf("    %d. %s\n", i+1, describeStep(step))
	}
	fmt.Println()

	// Show verification
	if r.Verify != nil && r.Verify.Command != "" {
		fmt.Printf("  Verification: %s\n", r.Verify.Command)
		fmt.Println()
	}

	// Show LLM info if available
	if result.Provider != "" {
		fmt.Printf("  LLM: %s (cost: $%.4f)\n", result.Provider, result.Cost)
	}

	// Show repair attempts if any
	if result.RepairAttempts > 0 {
		fmt.Printf("  Note: Recipe required %d repair attempt(s)\n", result.RepairAttempts)
	}

	// Show sandbox status
	if result.SandboxSkipped {
		fmt.Println("  Warning: Sandbox testing was skipped")
	}

	// Show other warnings
	for _, warning := range result.Warnings {
		// Skip LLM usage warning as we show cost separately
		if !strings.HasPrefix(warning, "LLM usage:") {
			fmt.Printf("  Warning: %s\n", warning)
		}
	}
	fmt.Println()

	return promptForApproval(ctx, r)
}

// promptForApproval handles the interactive prompt loop.
// Returns true if user chooses to install, false if canceled, and ctx's error
// when ctx ends before the answer. The caller has to exit then: a goroutine may
// still be waiting for a line of stdin, and would take it from a later prompt.
func promptForApproval(ctx context.Context, r *recipe.Recipe) (bool, error) {
	reader := bufio.NewReader(os.Stdin)

	for {
		if err := ctx.Err(); err != nil {
			return false, err
		}
		fmt.Print("[v]iew full recipe, [i]nstall, [c]ancel? ")
		input, err := readLine(ctx, reader)
		if err != nil {
			return false, err
		}

		input = strings.TrimSpace(strings.ToLower(input))

		switch input {
		case "v", "view":
			// Show full TOML and re-prompt
			tomlStr, err := formatRecipeTOML(r)
			if err != nil {
				fmt.Fprintf(os.Stderr, "Error formatting recipe: %v\n", err)
			} else {
				fmt.Println()
				fmt.Println(tomlStr)
				fmt.Println()
			}
		case "i", "install":
			return true, nil
		case "c", "cancel", "n", "no", "":
			return false, nil
		default:
			fmt.Println("Invalid input. Please enter 'v', 'i', or 'c'.")
		}
	}
}

// readLine reads one line, and returns early with ctx's error when ctx ends.
func readLine(ctx context.Context, reader *bufio.Reader) (string, error) {
	type answer struct {
		line string
		err  error
	}
	answers := make(chan answer, 1)
	go func() {
		line, err := reader.ReadString('\n')
		answers <- answer{line, err}
	}()
	select {
	case <-ctx.Done():
		return "", ctx.Err()
	case a := <-answers:
		// Both can be ready, and an interrupt counts more than an answer.
		if err := ctx.Err(); err != nil {
			return "", err
		}
		return a.line, a.err
	}
}

// extractDownloadURLs returns download URLs from the recipe.
func extractDownloadURLs(r *recipe.Recipe) []string {
	var urls []string
	for _, step := range r.Steps {
		switch step.Action {
		case "github_archive", "github_file":
			if repo, ok := step.Params["repo"].(string); ok {
				if pattern, ok := step.Params["asset_pattern"].(string); ok {
					urls = append(urls, fmt.Sprintf("github.com/%s/releases/.../%s", repo, pattern))
				}
			}
		case "homebrew":
			if formula, ok := step.Params["formula"].(string); ok {
				urls = append(urls, fmt.Sprintf("ghcr.io/homebrew/core/%s:...", formula))
			}
		case "download", "download_archive":
			if url, ok := step.Params["url"].(string); ok {
				urls = append(urls, url)
			}
		}
	}
	return urls
}

// describeStep returns a human-readable description of a recipe step.
func describeStep(step recipe.Step) string {
	switch step.Action {
	case "github_archive":
		format := "tar.gz"
		if f, ok := step.Params["archive_format"].(string); ok {
			format = f
		}
		return fmt.Sprintf("Download and extract %s archive from GitHub", format)
	case "github_file":
		return "Download binary from GitHub releases"
	case "homebrew":
		if formula, ok := step.Params["formula"].(string); ok {
			return fmt.Sprintf("Download Homebrew bottle for %s", formula)
		}
		return "Download Homebrew bottle"
	case "download":
		return "Download file"
	case "download_archive":
		return "Download and extract archive"
	case "chmod":
		return "Set file permissions"
	case "npm_install":
		return "Install via npm"
	case "pip_install":
		return "Install via pip"
	case "gem_install":
		return "Install via gem"
	case "cargo_install":
		return "Install via cargo"
	case "run":
		if cmd, ok := step.Params["command"].(string); ok {
			// Truncate long commands
			if len(cmd) > 40 {
				cmd = cmd[:37] + "..."
			}
			return fmt.Sprintf("Run: %s", cmd)
		}
		return "Run command"
	default:
		if step.Description != "" {
			return step.Description
		}
		return step.Action
	}
}

// runDiscovery resolves a tool name to a builder and source using the
// discovery resolver chain. Currently only the registry lookup stage is
// active; ecosystem probe and LLM stages are stubs.
func runDiscovery(toolName string) (*discover.DiscoveryResult, error) {
	return runDiscoveryWithOptions(toolName, createSearchProvider)
}

// runDiscoveryWithOptions resolves a tool name with optional search provider override.
func runDiscoveryWithOptions(toolName string, searchProviderName string) (*discover.DiscoveryResult, error) {
	cfg, err := config.DefaultConfig()
	if err != nil {
		return nil, fmt.Errorf("load config: %w", err)
	}

	discoveryDir := filepath.Join(cfg.RegistryDir, "discovery")

	var stages []discover.Resolver

	// Load the full discovery registry for typosquat checking.
	// This is separate from the per-tool registry lookup stage.
	var discoveryRegistry *discover.DiscoveryRegistry
	if info, err := os.Stat(discoveryDir); err == nil && info.IsDir() {
		discoveryRegistry, _ = discover.LoadRegistryDir(discoveryDir)
	}

	// Stage 1: Registry lookup (if the directory exists).
	if info, err := os.Stat(discoveryDir); err == nil && info.IsDir() {
		lookup, err := discover.NewRegistryLookup(discoveryDir)
		if err == nil {
			stages = append(stages, lookup)
		}
	}

	// Stage 2: Ecosystem probe — queries package registries in parallel.
	var probers []builders.EcosystemProber
	for _, b := range []builders.SessionBuilder{
		builders.NewCargoBuilder(nil),
		builders.NewPyPIBuilder(nil),
		builders.NewNpmBuilder(nil),
		builders.NewGemBuilder(nil),
		builders.NewGoBuilder(nil),
		builders.NewCPANBuilder(nil),
		builders.NewCaskBuilder(nil),
		builders.NewHomebrewBuilder(
			builders.WithRegistryChecker(&loaderRegistryChecker{loader: loader}),
		),
	} {
		if p, ok := b.(builders.EcosystemProber); ok {
			probers = append(probers, p)
		}
	}
	// Configure ecosystem probe with optional disambiguation callback.
	// Only register callback when interactive and not auto-approving.
	// Without callback, close matches return AmbiguousMatchError for non-interactive handling.
	var ecosystemOpts []discover.EcosystemProbeOption
	if isInteractive() && !createAutoApprove {
		ecosystemOpts = append(ecosystemOpts, discover.WithConfirmDisambiguation(confirmDisambiguation))
	}
	stages = append(stages, discover.NewEcosystemProbe(probers, 3*time.Second, ecosystemOpts...))

	// Stage 3: LLM discovery — uses LLM with web search to find tool sources.
	// Configure search provider based on flag or environment variables.
	searchProvider, err := search.NewSearchProvider(searchProviderName)
	if err != nil {
		return nil, fmt.Errorf("search provider: %w", err)
	}

	// Load user config and state manager for LLM cost tracking
	userCfg, err := userconfig.Load()
	if err != nil {
		userCfg = userconfig.DefaultConfig()
	}
	stateManager := install.NewStateManager(cfg)
	stateTracker := &discoveryStateTracker{state: stateManager, config: userCfg}

	// Determine LLM availability for configuration-aware error messages
	llmAvail := discover.LLMAvailability{
		DeterministicOnly: createDeterministicOnly,
		HasAPIKey:         false, // Will be set to true if NewLLMDiscovery succeeds
	}

	// Forward --yes flag to LLM factory via discovery options so
	// addon/model download prompts are auto-approved.
	var discoveryLLMOpts []llm.FactoryOption
	if createAutoApprove {
		discoveryLLMOpts = append(discoveryLLMOpts, llm.WithPrompter(&addon.AutoApprovePrompter{}))
	}

	llmDiscovery, err := discover.NewLLMDiscovery(globalCtx,
		discover.WithConfirmFunc(confirmLLMDiscovery),
		discover.WithSearchProvider(searchProvider),
		discover.WithStateTracker(stateTracker),
		discover.WithConfig(userCfg),
		discover.WithLLMFactoryOptions(discoveryLLMOpts...),
	)
	if err != nil {
		// No LLM provider available - use disabled discovery
		stages = append(stages, discover.NewLLMDiscoveryDisabled())
	} else {
		stages = append(stages, llmDiscovery)
		llmAvail.HasAPIKey = true
	}

	chain := discover.NewChainResolver(stages...).
		WithLogger(log.Default()).
		WithLLMAvailability(llmAvail).
		WithRegistry(discoveryRegistry)
	return chain.Resolve(globalCtx, toolName)
}

// formatRecipeTOML returns the recipe as a TOML string.
func formatRecipeTOML(r *recipe.Recipe) (string, error) {
	// Use the same encoding structure as recipe.WriteRecipe
	type recipeForEncoding struct {
		Metadata recipe.MetadataSection   `toml:"metadata"`
		Version  recipe.VersionSection    `toml:"version"`
		Steps    []map[string]interface{} `toml:"steps"`
		Verify   *recipe.VerifySection    `toml:"verify,omitempty"`
	}

	steps := make([]map[string]interface{}, len(r.Steps))
	for i, step := range r.Steps {
		steps[i] = step.ToMap()
	}

	encodable := &recipeForEncoding{
		Metadata: r.Metadata,
		Version:  r.Version,
		Steps:    steps,
		Verify:   r.Verify,
	}

	var buf bytes.Buffer
	encoder := toml.NewEncoder(&buf)
	if err := encoder.Encode(encodable); err != nil {
		return "", err
	}
	return buf.String(), nil
}
