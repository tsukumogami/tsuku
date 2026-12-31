package main

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/spf13/cobra"

	"github.com/tsukumogami/tsuku/internal/config"
	"github.com/tsukumogami/tsuku/internal/discover"
	"github.com/tsukumogami/tsuku/internal/executor"
	"github.com/tsukumogami/tsuku/internal/installevents"
	"github.com/tsukumogami/tsuku/internal/recipe"
	"github.com/tsukumogami/tsuku/internal/registry"
	"github.com/tsukumogami/tsuku/internal/telemetry"
	"github.com/tsukumogami/tsuku/internal/tui"
)

var installDryRun bool
var installForce bool
var installFresh bool
var installJSON bool
var installPlanPath string
var installSandbox bool
var installRecipePath string
var installTargetFamily string
var installRequireEmbedded bool
var installFrom string
var installDeterministicOnly bool
var installSearchProvider string
var installEnv []string
var installSkipSecurity bool
var installYes bool
var installNoShellInit bool
var installReinstall bool

var installCmd = &cobra.Command{
	Use:   "install [tool]...",
	Short: "Install a development tool",
	Long: `Install a development tool from the recipe registry.
You can specify a version using the @ syntax.

With no arguments, installs all tools declared in the nearest .tsuku.toml
project configuration file. Use 'tsuku init' to create one.

Examples:
  tsuku install kubectl
  tsuku install kubectl@v1.29.0
  tsuku install terraform@latest

Repair an install that is already present:
  tsuku install kubectl --reinstall
  tsuku install kubectl@v1.29.0 --reinstall

Project install (batch from .tsuku.toml):
  tsuku install                    # install all project tools
  tsuku install --yes              # skip confirmation prompt
  tsuku install --dry-run          # preview without installing

Install from a distributed recipe source:
  tsuku install myorg/recipes
  tsuku install myorg/recipes:mytool
  tsuku install myorg/recipes@v1.0.0
  tsuku install myorg/recipes:mytool@v1.0.0

Generate a recipe from a specific source and install:
  tsuku install jq --from homebrew:jq
  tsuku install gh --from github:cli/cli

Install from a pre-computed plan:
  tsuku install --plan plan.json
  tsuku eval rg | tsuku install --plan -

Test installation in a sandbox container:
  tsuku install kubectl --sandbox
  tsuku install --recipe ./my-recipe.toml --sandbox
  tsuku eval rg | tsuku install --plan - --sandbox

Exit codes for project install:
  0   All tools installed successfully
  6   All tools failed to install
  15  Some tools failed (partial success)`,
	Args: cobra.ArbitraryArgs, // Allow zero args when --plan or --recipe is used
	Run: func(cmd *cobra.Command, args []string) {
		// Project install: no tool args means batch-install from .tsuku.toml
		if len(args) == 0 && installPlanPath == "" && installRecipePath == "" && installFrom == "" && !installSandbox {
			runProjectInstall(cmd)
			return
		}

		// Sandbox installation mode
		if installSandbox {
			// Validate: cannot specify multiple tools with --sandbox
			if len(args) > 1 {
				printError(fmt.Errorf("cannot specify multiple tools with --sandbox flag"))
				exitWithCode(ExitUsage)
			}

			// Dry-run is not supported with --sandbox
			if installDryRun {
				printError(fmt.Errorf("--dry-run is not supported with --sandbox"))
				exitWithCode(ExitUsage)
			}

			// Determine tool name
			var toolName string
			if len(args) == 1 {
				toolName = args[0]
			}

			// Require either tool name, --plan, or --recipe
			if toolName == "" && installPlanPath == "" && installRecipePath == "" {
				printError(fmt.Errorf("--sandbox requires a tool name, --plan, or --recipe"))
				exitWithCode(ExitUsage)
			}

			if err := runSandboxInstall(toolName, installPlanPath, installRecipePath, installTargetFamily); err != nil {
				handleInstallError(err)
			}
			return
		}

		// Recipe-based installation (without sandbox) - load recipe and convert to plan
		if installRecipePath != "" {
			// Validate: cannot specify multiple tools with --recipe
			if len(args) > 1 {
				printError(fmt.Errorf("cannot specify multiple tools with --recipe flag"))
				exitWithCode(ExitUsage)
			}

			// Dry-run is not supported with --recipe (plan will be generated)
			if installDryRun {
				printError(fmt.Errorf("--dry-run is not supported with --recipe"))
				exitWithCode(ExitUsage)
			}

			// Tool name is optional - defaults to recipe's tool name
			var toolName string
			if len(args) == 1 {
				toolName = args[0]
			}

			if err := runRecipeBasedInstall(installRecipePath, toolName); err != nil {
				handleInstallError(err)
			}
			return
		}

		// Plan-based installation takes a different path
		if installPlanPath != "" {
			// Validate: cannot specify multiple tools with --plan
			if len(args) > 1 {
				printError(fmt.Errorf("cannot specify multiple tools with --plan flag"))
				exitWithCode(ExitUsage)
			}

			// Dry-run is not supported with --plan (plan already exists)
			if installDryRun {
				printError(fmt.Errorf("--dry-run is not supported with --plan (plan already exists)"))
				exitWithCode(ExitUsage)
			}

			// Tool name is optional - defaults to plan's tool name
			var toolName string
			if len(args) == 1 {
				toolName = args[0]
			}

			if err := runPlanBasedInstall(installPlanPath, toolName); err != nil {
				handleInstallError(err)
			}
			return
		}

		// --from flag: generate recipe via create pipeline, then install
		if installFrom != "" {
			if len(args) != 1 {
				printError(fmt.Errorf("--from requires exactly one tool name"))
				exitWithCode(ExitUsage)
			}

			// Dry-run is not supported with --from (the recipe would be written)
			if installDryRun {
				printError(fmt.Errorf("--dry-run is not supported with --from"))
				exitWithCode(ExitUsage)
			}
			toolName := args[0]

			// Forward to create pipeline by setting its package-level flags
			createFrom = installFrom
			createAutoApprove = installForce
			createDeterministicOnly = installDeterministicOnly
			createForce = true // skip the duplicate check
			createKeepExisting = !installForce

			if !createRecipe(toolName) {
				exitWithCode(ExitUserDeclined)
			}

			// Now install the generated recipe.
			telemetryClient := telemetry.NewClient()
			telemetry.ShowNoticeIfNeeded()
			if err := runInstall(installevents.WithSource(globalCtx, installevents.SourceManual), installArgs{
				Tool:            toolName,
				IsExplicit:      true,
				MaySwitchSource: true,
				TelemetryClient: telemetryClient,
			}); err != nil {
				handleInstallError(err)
			}
			clearAndRecordInstallSuccess(toolName)
			return
		}

		// Normal installation: require at least one tool.
		// (No-args project install is handled at the top of Run.)
		if len(args) == 0 {
			printError(fmt.Errorf("requires at least 1 arg(s), only received 0"))
			exitWithCode(ExitUsage)
		}

		// Initialize telemetry
		telemetryClient := telemetry.NewClient()
		telemetry.ShowNoticeIfNeeded()

		// Recipe notices of the tools installed below, printed after
		// everything else this command prints. Only tools named here, from
		// the registry or a distributed source, collect one: --from,
		// --recipe, --plan and discovery install recipes tsuku generated or
		// that the person supplied, and update or project installs aren't
		// the person asking for this tool by name.
		notices := &installNotices{}
		failInstall := func(err error) {
			// Tools named earlier on the same command line did install, and
			// the error exits, so their notices print now or never.
			printInstallNotices(os.Stderr, notices)
			handleInstallError(err)
		}

		for _, arg := range args {
			toolName := arg
			versionConstraint := ""

			// Check for distributed name format (owner/repo, owner/repo:recipe, etc.)
			if dArgs := parseDistributedName(arg); dArgs != nil {
				// Distributed install path
				versionConstraint = dArgs.Version
				resolveVersion := versionConstraint
				if resolveVersion == "latest" {
					resolveVersion = ""
				}

				// Load system config once for all distributed operations
				sysCfg, cfgErr := config.DefaultConfig()
				if cfgErr != nil {
					printError(fmt.Errorf("failed to load config: %w", cfgErr))
					exitWithCode(ExitGeneral)
				}

				// Source handling must run before GetWithContext because it
				// dynamically registers the provider that qualified name
				// routing depends on. That is also why the --dry-run branch
				// below stays where it is rather than moving above this:
				// runDryRun resolves the qualified name through that provider,
				// so the provider has to exist by the time it runs. What a dry
				// run changes is which primitives are composed here, not where
				// the branch sits.
				sourceErr := error(nil)
				if installDryRun {
					sourceErr = prepareDistributedSourceForPreview(dArgs.Source, sysCfg)
				} else {
					sourceErr = ensureDistributedSource(dArgs.Source, installYes || installForce, sysCfg)
				}
				if sourceErr != nil {
					printError(sourceErr)
					exitWithCode(ExitGeneral)
				}

				// Check for source collision (same tool name from a different source)
				if err := checkSourceCollision(dArgs.RecipeName, dArgs.Source, installForce, sysCfg); err != nil {
					printError(err)
					exitWithCode(ExitGeneral)
				}

				// Build the qualified name for the loader (owner/repo:recipe)
				qualifiedName := dArgs.Source + ":" + dArgs.RecipeName

				if installDryRun {
					if err := runDryRun(qualifiedName, resolveVersion); err != nil {
						printError(err)
						exitWithCode(ExitInstallFailed)
					}
					continue
				}

				// Fetch recipe bytes for hash computation before install
				recipeBytes, bytesErr := fetchRecipeBytes(dArgs.Source, dArgs.RecipeName)

				// Load recipe using qualified name to route through the distributed provider
				r, loadErr := loader.GetWithContext(globalCtx, qualifiedName, recipe.LoaderOptions{})
				if err := namedRecipeFailure(qualifiedName, loadErr); err != nil {
					failInstall(err)
				}
				if loadErr != nil {
					printError(fmt.Errorf("recipe %q not found in %s: %w", dArgs.RecipeName, dArgs.Source, loadErr))
					exitWithCode(ExitRecipeNotFound)
				}

				// Cache the recipe under the bare name so dependency resolution
				// in installWithDependencies can find it during the install flow.
				loader.CacheRecipe(dArgs.RecipeName, r)

				if err := runInstall(installevents.WithSource(globalCtx, installevents.SourceManual), installArgs{
					Tool:              dArgs.RecipeName,
					ReqVersion:        resolveVersion,
					VersionConstraint: versionConstraint,
					IsExplicit:        true,
					MaySwitchSource:   true,
					TelemetryClient:   telemetryClient,
					Notices:           notices,
				}); err != nil {
					failInstall(err)
				}
				clearAndRecordInstallSuccess(dArgs.RecipeName)

				// Record source and recipe hash on the tool state.
				// This runs after the install's own state write (which sets Source
				// from the provider). The RecipeHash is only available here since
				// the install flow doesn't know about recipe bytes.
				var recipeHash string
				if bytesErr == nil && recipeBytes != nil {
					recipeHash = computeRecipeHash(recipeBytes)
				}
				if err := recordDistributedSource(dArgs.RecipeName, dArgs.Source, recipeHash, sysCfg); err != nil {
					printInfof("Warning: failed to record source for %s: %v\n", dArgs.RecipeName, err)
				}
				continue
			}

			if strings.Contains(arg, "@") {
				parts := strings.SplitN(arg, "@", 2)
				toolName = parts[0]
				versionConstraint = parts[1]
			}

			// Convert "latest" to empty for resolution, but keep original constraint for telemetry
			resolveVersion := versionConstraint
			if resolveVersion == "latest" {
				resolveVersion = ""
			}

			if installDryRun {
				if err := runDryRun(toolName, resolveVersion); err != nil {
					printError(err)
					exitWithCode(ExitInstallFailed)
				}
				continue
			}

			// No source is asked for a name that no recipe can have.
			if !canNameRecipe(toolName) {
				printInstallNotices(os.Stderr, notices)
				printError(&discover.NotFoundError{Tool: toolName})
				exitWithCode(ExitRecipeNotFound)
			}

			// Check if a recipe exists. If not, consult the alias index
			// (multi-satisfier picker), then fall through to discovery if
			// nothing matches. This three-stage check matches the resolution
			// truth table in PRD-multi-satisfier-picker.md (R3):
			//   - direct file match    -> recipe found, install proceeds
			//   - alias single hit     -> rewrite toolName, install
			//   - alias multi hit      -> picker (TTY) or error (-y/no-TTY)
			//   - no match anywhere    -> existing discovery fallback
			//
			// Only a recipe that really wasn't found goes past the first
			// stage. After any other error a recipe with this exact name may
			// exist, and it would win over an alias.
			_, recipeErr := loader.Get(toolName, recipe.LoaderOptions{})
			if recipeErr != nil && !recipe.IsNotFound(recipeErr) {
				failInstall(newRecipeLoadError(toolName, recipeErr))
			}
			if recipeErr != nil {
				satisfiers, _ := loader.LookupAllSatisfiers(toolName)
				switch {
				case len(satisfiers) == 0:
					if result := searchOtherSources(toolName); result != nil {
						continue
					}
				case len(satisfiers) == 1:
					// Single-satisfier alias: rewrite toolName transparently.
					// The user typed `java`; we install `openjdk` (or whichever
					// recipe satisfies the alias). No prompt, no error.
					toolName = satisfiers[0]
				default:
					// Multi-satisfier alias: branch by mode.
					chosen, resolveErr := resolveMultiSatisfier(toolName, satisfiers)
					if resolveErr != nil {
						if errors.Is(resolveErr, tui.ErrCanceled) {
							fmt.Fprintln(os.Stderr, "Canceled.")
							exitWithCode(ExitCancelled)
						}
						handleAmbiguousAliasError(toolName, satisfiers)
					}
					toolName = chosen
				}

				// The recipe the alias stands for can fail to load as well.
				if len(satisfiers) > 0 {
					if _, err := loader.Get(toolName, recipe.LoaderOptions{}); err != nil && !recipe.IsNotFound(err) {
						failInstall(newRecipeLoadError(toolName, err))
					}
				}
			}

			if err := runInstall(installevents.WithSource(globalCtx, installevents.SourceManual), installArgs{
				Tool:              toolName,
				ReqVersion:        resolveVersion,
				VersionConstraint: versionConstraint,
				IsExplicit:        true,
				MaySwitchSource:   true,
				TelemetryClient:   telemetryClient,
				Notices:           notices,
			}); err != nil {
				failInstall(err)
			}
			clearAndRecordInstallSuccess(toolName)
		}

		// Recommend shell integration for timely update checks (R5)
		suggestShellIntegration()

		// Recipe notices go last, so they are the final block of output.
		printInstallNotices(os.Stderr, notices)
	},
}

func init() {
	installCmd.Flags().BoolVar(&installDryRun, "dry-run", false, "Show what would be installed without making changes")
	// Not "proceed without prompts": it never skipped the install confirmation,
	// and it no longer approves registering a source that only a project
	// .tsuku.toml named. Use --yes to answer consent questions.
	installCmd.Flags().BoolVar(&installForce, "force", false,
		"Skip security warnings and replace a tool installed from another source; with --from, also replace an existing local recipe")
	installCmd.Flags().BoolVar(&installFresh, "fresh", false, "Make a new plan from the current recipe instead of using the stored one; for an installed version, use it with --reinstall")
	installCmd.Flags().BoolVar(&installReinstall, "reinstall", false, "Re-run the installation even if the version is already installed, replacing the files on disk; a tool's stored plan is used unless you add --fresh")
	installCmd.Flags().BoolVar(&installJSON, "json", false, "Emit structured JSON error output on failure")
	installCmd.Flags().StringVar(&installPlanPath, "plan", "", "Install from a pre-computed plan file (use '-' for stdin)")
	installCmd.Flags().BoolVar(&installSandbox, "sandbox", false, "Run installation in an isolated container for testing")
	installCmd.Flags().StringVar(&installRecipePath, "recipe", "", "Path to a local recipe file (for testing)")
	installCmd.Flags().StringVar(&installTargetFamily, "target-family", "", "Override detected linux_family (debian, rhel, arch, alpine, suse)")
	installCmd.Flags().BoolVar(&installRequireEmbedded, "require-embedded", false, "Require action dependencies to resolve from embedded registry")
	installCmd.Flags().StringVar(&installFrom, "from", "", "Source override: builder:source (e.g., github:cli/cli, homebrew:jq), or recipe name to disambiguate a multi-satisfier alias (e.g., temurin)")
	installCmd.Flags().StringVar(&installPick, "pick", "", "Test-only: pre-resolve a multi-satisfier alias to the named recipe without rendering the picker")
	_ = installCmd.Flags().MarkHidden("pick")
	installCmd.Flags().BoolVar(&installDeterministicOnly, "deterministic-only", false, "Skip LLM fallback; fail if deterministic generation fails")
	installCmd.Flags().StringVar(&installSearchProvider, "search-provider", "", "Search provider for LLM discovery: ddg, tavily, or brave")
	installCmd.Flags().StringArrayVar(&installEnv, "env", nil, "Pass environment variable to sandbox container (KEY=VALUE or KEY)")
	installCmd.Flags().BoolVarP(&installYes, "yes", "y", false, "Skip confirmation prompts (e.g., unregistered source approval)")
	installCmd.Flags().BoolVar(&installNoShellInit, "no-shell-init", false, "Skip shell integration setup (shell.d files)")
	installCmd.Flags().BoolVar(&installSkipSecurity, "dangerously-suppress-security", false, "Skip cache directory security checks (symlink/permissions). CI only.")
	_ = installCmd.Flags().MarkHidden("dangerously-suppress-security")
}

// isInteractive returns true if stdin is connected to a terminal.
// Uses term.IsTerminal for a proper ioctl check — the previous
// ModeCharDevice check incorrectly returned true for /dev/null.
// isToolPathConfigured reports whether the user's PATH already contains
// either $TSUKU_HOME/tools/current or $TSUKU_HOME/bin, indicating that
// shell integration (via `tsuku hook install` or `eval $(tsuku shellenv)`)
// is already set up.
func isToolPathConfigured(cfg *config.Config) bool {
	candidates := []string{
		cfg.CurrentDir,
		filepath.Join(cfg.HomeDir, "bin"),
	}
	pathEntries := filepath.SplitList(os.Getenv("PATH"))
	for _, candidate := range candidates {
		absCandidate, err := filepath.Abs(candidate)
		if err != nil {
			continue
		}
		for _, entry := range pathEntries {
			absEntry, _ := filepath.Abs(entry)
			if absEntry == absCandidate {
				return true
			}
		}
	}
	return false
}

// suggestShellIntegration prints a one-time hint when shell integration
// isn't set up. Only prints in interactive (TTY) mode and not in quiet/CI contexts.
func suggestShellIntegration() {
	if quietFlag {
		return
	}

	cfg, err := config.DefaultConfig()
	if err != nil {
		return
	}

	if isToolPathConfigured(cfg) {
		return
	}

	fmt.Fprintf(os.Stderr, "\nTip: enable shell integration for automatic update checks:\n")
	fmt.Fprintf(os.Stderr, "  eval $(tsuku shellenv)\n\n")
}

// runDryRun shows what would be installed without making changes
func runDryRun(toolName, reqVersion string) error {
	// Load recipe
	r, err := loader.Get(toolName, recipe.LoaderOptions{})
	if loadErr := namedRecipeFailure(toolName, err); loadErr != nil {
		return loadErr
	}
	if err != nil {
		return fmt.Errorf("recipe not found: %w", err)
	}

	// Check platform support before installation
	if !r.SupportsPlatformRuntime() {
		return r.NewUnsupportedPlatformError()
	}

	// Create executor
	var exec *executor.Executor
	if reqVersion != "" {
		exec, err = executor.NewWithVersion(r, reqVersion)
	} else {
		exec, err = executor.New(r)
	}
	if err != nil {
		return fmt.Errorf("failed to create executor: %w", err)
	}
	defer exec.Cleanup()

	// Run dry-run with cancellable context
	return exec.DryRun(globalCtx)
}

// runRecipeBasedInstall loads a recipe from a file and installs it
func runRecipeBasedInstall(recipePath, toolName string) error {
	// Load recipe from file
	r, err := recipe.ParseFile(recipePath)
	if err != nil {
		return fmt.Errorf("failed to load recipe from %s: %w", recipePath, err)
	}

	// Use recipe's name if tool name not provided
	if toolName == "" {
		toolName = r.Metadata.Name
	}

	// Initialize telemetry
	telemetryClient := telemetry.NewClient()
	telemetry.ShowNoticeIfNeeded()

	// Cache the recipe in the loader so normal installation flow can find it
	loader.CacheRecipe(toolName, r)

	// Use the normal installation flow with the cached recipe
	if err := runInstall(installevents.WithSource(globalCtx, installevents.SourceManual), installArgs{
		Tool:            toolName,
		IsExplicit:      true,
		MaySwitchSource: true,
		TelemetryClient: telemetryClient,
	}); err != nil {
		return err
	}

	return nil
}

// classifyInstallError maps an install error to the appropriate exit code and
// subcategory string. The subcategory provides specific detail for downstream
// consumers (batch orchestrator, dashboard) without parsing error message text.
// It checks the dependency wrapper string before using typed error unwrapping,
// because a dependency failure wrapping a RegistryError should be classified
// as a dependency error (exit 8), not by the inner error's type (exit 3).
func classifyInstallError(err error) (int, string) {
	// Dependency wrapper check FIRST -- a dependency failure wrapping
	// a RegistryError should be classified as dependency, not by the
	// inner error type.
	if cause := dependencyRecipeFailure(err); cause != nil {
		return ExitDependencyFailed, recipeFailureSubcategory(cause) // 8
	}
	var missing *missingDependencyError
	if errors.As(err, &missing) || strings.Contains(err.Error(), "failed to install dependency") {
		return ExitDependencyFailed, "" // 8
	}
	var regErr *registry.RegistryError
	if errors.As(err, &regErr) {
		return classifyRegistryError(regErr)
	}
	return ExitInstallFailed, "" // 6
}

// classifyRegistryError maps the type of a registry error to an exit code and
// subcategory.
func classifyRegistryError(regErr *registry.RegistryError) (int, string) {
	switch regErr.Type {
	case registry.ErrTypeNotFound:
		return ExitRecipeNotFound, "" // 3
	case registry.ErrTypeTimeout:
		return ExitNetwork, "timeout" // 5
	case registry.ErrTypeDNS:
		return ExitNetwork, "dns_error" // 5
	case registry.ErrTypeTLS:
		return ExitNetwork, "tls_error" // 5
	case registry.ErrTypeConnection:
		return ExitNetwork, "connection_error" // 5
	case registry.ErrTypeNetwork:
		return ExitNetwork, "" // 5
	}
	return ExitInstallFailed, "" // 6
}

// installError is the structured JSON error response emitted by tsuku install --json.
type installError struct {
	Status         string   `json:"status"`
	Category       string   `json:"category"`
	Subcategory    string   `json:"subcategory,omitempty"`
	Message        string   `json:"message"`
	MissingRecipes []string `json:"missing_recipes"`
	ExitCode       int      `json:"install_exit_code"`
}

// categoryFromExitCode maps an exit code to its category string for the CLI's
// --json error output. These categories are user-facing and describe what went
// wrong from the end user's perspective (e.g., "network_error", "install_failed").
//
// NOTE: A separate categoryFromExitCode() exists in internal/batch/orchestrator.go
// with different category strings. That version maps exit codes to pipeline/dashboard
// categories (e.g., "api_error", "validation_failed") used for batch queue
// classification and the pipeline dashboard. The two functions intentionally diverge
// because CLI categories describe user-facing install outcomes while orchestrator
// categories drive pipeline retry logic and operator dashboards.
func categoryFromExitCode(code int) string {
	switch code {
	case ExitRecipeNotFound:
		return "recipe_not_found"
	case ExitNetwork:
		return "network_error"
	case ExitDependencyFailed:
		return "missing_dep"
	default:
		return "install_failed"
	}
}

// handleInstallError prints the error (as JSON if --json is set, otherwise
// human-readable to stderr) and exits with the classified exit code.
// Note: JSON output may include local file paths from error messages. Consumers
// that log or forward this output should treat it with the same care as any log
// data that may contain system paths.
func handleInstallError(err error) {
	code, subcategory := classifyInstallError(err)
	if installJSON {
		resp := installError{
			Status:         "error",
			Category:       categoryFromExitCode(code),
			Subcategory:    subcategory,
			Message:        err.Error(),
			MissingRecipes: extractMissingRecipes(err),
			ExitCode:       code,
		}
		printJSON(resp)
	} else {
		printError(err)
	}
	exitWithCode(code)
}

var reNotFoundInRegistry = regexp.MustCompile(`recipe (\S+) not found in registry`)

// ambiguousInstallError is the structured JSON error for AmbiguousMatchError.
type ambiguousInstallError struct {
	Status   string                  `json:"status"`
	Category string                  `json:"category"`
	Message  string                  `json:"message"`
	Tool     string                  `json:"tool"`
	Matches  []ambiguousInstallMatch `json:"matches"`
	ExitCode int                     `json:"exit_code"`
}

// ambiguousInstallMatch represents a single ecosystem match in JSON output.
type ambiguousInstallMatch struct {
	Builder string `json:"builder"`
	Source  string `json:"source"`
}

// handleAmbiguousInstallError handles AmbiguousMatchError with specific exit code and JSON output.
// This function does not return - it calls exitWithCode.
func handleAmbiguousInstallError(err *discover.AmbiguousMatchError) {
	if installJSON {
		matches := make([]ambiguousInstallMatch, len(err.Matches))
		for i, m := range err.Matches {
			matches[i] = ambiguousInstallMatch{
				Builder: m.Builder,
				Source:  m.Source,
			}
		}
		resp := ambiguousInstallError{
			Status:   "error",
			Category: "ambiguous",
			Message:  fmt.Sprintf("Multiple sources found for %q. Use --from to specify.", err.Tool),
			Tool:     err.Tool,
			Matches:  matches,
			ExitCode: ExitAmbiguous,
		}
		printJSON(resp)
	} else {
		// Print the formatted error message directly to preserve multi-line output
		fmt.Fprintln(os.Stderr, "Error:", err.Error())
	}
	exitWithCode(ExitAmbiguous)
}

// extractMissingRecipes returns the name of the dependency that has no recipe,
// or else the names in "recipe X not found in registry" patterns in the error's
// text. Results are deduplicated and capped at 100 items.
func extractMissingRecipes(err error) []string {
	var missing *missingDependencyError
	if errors.As(err, &missing) {
		return []string{missing.name}
	}
	matches := reNotFoundInRegistry.FindAllStringSubmatch(err.Error(), -1)
	if len(matches) == 0 {
		return []string{}
	}
	seen := make(map[string]bool)
	var names []string
	for _, m := range matches {
		name := m[1]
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

// searchOtherSources is the seam tests replace to observe a search in other
// package sources without running one.
var searchOtherSources = tryDiscoveryFallback

// tryDiscoveryFallback runs the discovery resolver chain for a tool with no recipe.
// On success, it forwards to the create pipeline to generate a recipe and install.
// Returns the discovery result on success (install completed), nil on failure.
func tryDiscoveryFallback(toolName string) *discover.DiscoveryResult {
	result, err := runDiscoveryWithOptions(toolName, installSearchProvider)
	if err != nil {
		// Handle AmbiguousMatchError with specific exit code and JSON output
		var ambigErr *discover.AmbiguousMatchError
		if errors.As(err, &ambigErr) {
			handleAmbiguousInstallError(ambigErr)
		}

		var notFound *discover.NotFoundError
		if errors.As(err, &notFound) {
			printError(notFound)
		} else {
			printError(fmt.Errorf("discovery failed for '%s': %w", toolName, err))
		}
		exitWithCode(ExitRecipeNotFound)
	}

	// Discovery found the tool — show which stage resolved it
	fmt.Fprintf(os.Stderr, "Discovered: %s\n", result.Reason)

	// Forward to create pipeline, then install the generated recipe
	fromArg := result.Builder + ":" + result.Source
	createFrom = fromArg
	createAutoApprove = installForce
	createDeterministicOnly = installDeterministicOnly
	createForce = true // skip the duplicate check
	createKeepExisting = true
	if !createRecipe(toolName) {
		exitWithCode(ExitUserDeclined)
	}

	telemetryClient := telemetry.NewClient()
	telemetry.ShowNoticeIfNeeded()
	if err := runInstall(installevents.WithSource(globalCtx, installevents.SourceManual), installArgs{
		Tool:            toolName,
		IsExplicit:      true,
		MaySwitchSource: true,
		TelemetryClient: telemetryClient,
	}); err != nil {
		handleInstallError(err)
	}
	return result
}
