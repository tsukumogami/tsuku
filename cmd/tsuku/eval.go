package main

import (
	"bufio"
	"errors"
	"fmt"
	"os"
	"runtime"
	"strings"

	"github.com/spf13/cobra"
	"github.com/tsukumogami/tsuku/internal/actions"
	"github.com/tsukumogami/tsuku/internal/config"
	"github.com/tsukumogami/tsuku/internal/executor"
	"github.com/tsukumogami/tsuku/internal/installevents"
	"github.com/tsukumogami/tsuku/internal/recipe"
	"github.com/tsukumogami/tsuku/internal/validate"
)

// Platform flag validation whitelists per DESIGN-deterministic-resolution.md
// Uses tsuku's supported platforms as the source of truth
var validOSValues = makeSet(recipe.TsukuSupportedOS())
var validArchValues = makeSet(recipe.TsukuSupportedArch())

// makeSet converts a slice to a map[string]bool for O(1) lookups
func makeSet(items []string) map[string]bool {
	set := make(map[string]bool, len(items))
	for _, item := range items {
		set[item] = true
	}
	return set
}

var evalOS string
var evalArch string
var evalLinuxFamily string
var evalInstallDeps bool
var evalRecipePath string
var evalVersion string
var evalPinFrom string
var evalRequireEmbedded bool
var evalNoRuntimeDeps bool

var evalCmd = &cobra.Command{
	Use:   "eval <tool>[@version]",
	Short: "Generate an installation plan for a tool",
	Long: `Generate a deterministic installation plan for a tool and output it as JSON.

The plan captures fully-resolved URLs, computed checksums, and all steps
needed to reproduce the installation. This enables:
  - Recipe testing via JSON comparison
  - Audit trails of what would be downloaded
  - Cross-platform plan generation

By default, plans are generated for the current platform. Use --os and --arch
to generate plans for other platforms.

Some tools require dependencies at eval time (e.g., npm packages need nodejs
to generate package-lock.json). If these dependencies are missing, you will
be prompted to install them. Use --install-deps to auto-install.

The plan also holds what the tool needs when it runs, so that a program
installed from it with 'tsuku install --plan' starts. Use --no-runtime-deps to
leave that out. Golden files are made that way.

Use --recipe to evaluate a local recipe file:
  tsuku eval --recipe ./my-recipe.toml
  tsuku eval --recipe /path/to/recipe.toml --os darwin --arch arm64

Use --version with --recipe to evaluate at a specific version:
  tsuku eval --recipe ./my-recipe.toml --version v1.2.0
  tsuku eval --recipe /path/to/recipe.toml --version v1.2.0 --os darwin --arch arm64

Use --pin-from to enable constrained evaluation for golden file validation:
  tsuku eval httpie@3.2.4 --no-runtime-deps --pin-from testdata/golden/plans/h/httpie/v3.2.4-darwin-arm64.json
  This extracts version constraints from the golden file and uses them during
  evaluation to produce deterministic output matching the golden file.

Examples:
  tsuku eval kubectl
  tsuku eval kubectl@v1.29.0
  tsuku eval ripgrep --os linux --arch arm64
  tsuku eval cmake --os linux --linux-family rhel
  tsuku eval netlify-cli --install-deps
  tsuku eval --recipe ./my-recipe.toml --os darwin --arch arm64
  tsuku eval --recipe ./my-recipe.toml --version v1.2.0
  tsuku eval black@26.1a1 --no-runtime-deps --pin-from testdata/golden/plans/b/black/v26.1a1-darwin-amd64.json`,
	Args: cobra.MaximumNArgs(1),
	Run:  runEval,
}

func init() {
	evalCmd.Flags().StringVar(&evalOS, "os", "", "Target operating system (linux, darwin)")
	evalCmd.Flags().StringVar(&evalArch, "arch", "", "Target architecture (amd64, arm64)")
	evalCmd.Flags().StringVar(&evalLinuxFamily, "linux-family", "", "Target Linux distribution family (debian, rhel, arch, alpine, suse)")
	evalCmd.Flags().BoolVar(&evalInstallDeps, "install-deps", false, "Auto-install eval-time dependencies")
	evalCmd.Flags().StringVar(&evalRecipePath, "recipe", "", "Path to a local recipe file (for testing)")
	evalCmd.Flags().StringVar(&evalVersion, "version", "", "Version to use (only with --recipe)")
	evalCmd.Flags().StringVar(&evalPinFrom, "pin-from", "", "Path to golden file for constrained evaluation")
	evalCmd.Flags().BoolVar(&evalRequireEmbedded, "require-embedded", false, "Require action dependencies to resolve from embedded registry")
	evalCmd.Flags().BoolVar(&evalNoRuntimeDeps, "no-runtime-deps", false, "Leave runtime dependencies out of the plan, as in golden files")
}

// ValidateOS validates an OS value against the whitelist.
// Returns an error if the value is invalid.
func ValidateOS(os string) error {
	if os == "" {
		return nil // Empty is valid (uses runtime default)
	}
	if !validOSValues[os] {
		return fmt.Errorf("invalid OS value %q: must be one of linux, darwin", os)
	}
	return nil
}

// ValidateArch validates an architecture value against the whitelist.
// Returns an error if the value is invalid.
func ValidateArch(arch string) error {
	if arch == "" {
		return nil // Empty is valid (uses runtime default)
	}
	if !validArchValues[arch] {
		return fmt.Errorf("invalid arch value %q: must be one of amd64, arm64", arch)
	}
	return nil
}

// ValidateLinuxFamily validates a Linux family value against the supported list.
// Returns an error if the value is invalid.
func ValidateLinuxFamily(family string) error {
	if family == "" {
		return nil // Empty is valid (uses auto-detection)
	}
	validFamilies := map[string]bool{
		"debian": true,
		"rhel":   true,
		"arch":   true,
		"alpine": true,
		"suse":   true,
	}
	if !validFamilies[family] {
		return fmt.Errorf("invalid linux-family value %q: must be one of debian, rhel, arch, alpine, suse", family)
	}
	return nil
}

func runEval(cmd *cobra.Command, args []string) {
	// Validate platform flags early
	if err := ValidateOS(evalOS); err != nil {
		fmt.Fprintf(os.Stderr, "Error: %v\n", err)
		exitWithCode(ExitUsage)
	}
	if err := ValidateArch(evalArch); err != nil {
		fmt.Fprintf(os.Stderr, "Error: %v\n", err)
		exitWithCode(ExitUsage)
	}
	if err := ValidateLinuxFamily(evalLinuxFamily); err != nil {
		fmt.Fprintf(os.Stderr, "Error: %v\n", err)
		exitWithCode(ExitUsage)
	}

	// Validate mutually exclusive options
	if evalRecipePath != "" && len(args) > 0 {
		printError(fmt.Errorf("cannot specify both --recipe and a tool name"))
		exitWithCode(ExitUsage)
	}
	if evalRecipePath == "" && len(args) == 0 {
		printError(fmt.Errorf("requires either a tool name or --recipe flag"))
		exitWithCode(ExitUsage)
	}
	if evalVersion != "" && evalRecipePath == "" {
		printError(fmt.Errorf("--version flag requires --recipe flag"))
		exitWithCode(ExitUsage)
	}

	var r *recipe.Recipe
	var recipeSource string
	var reqVersion string

	if evalRecipePath != "" {
		// Recipe file mode: load from local file using shared function
		var err error
		r, err = loadLocalRecipe(evalRecipePath)
		if err != nil {
			printError(fmt.Errorf("failed to load recipe: %w", err))
			exitWithCode(ExitGeneral)
		}
		recipeSource = evalRecipePath // Use file path as source identifier
		reqVersion = evalVersion      // Use version from --version flag
	} else {
		// Registry mode: existing behavior
		toolName := args[0]
		if strings.Contains(toolName, "@") {
			parts := strings.SplitN(toolName, "@", 2)
			toolName = parts[0]
			reqVersion = parts[1]
		}

		// Convert "latest" to empty for resolution
		if reqVersion == "latest" {
			reqVersion = ""
		}

		var err error
		r, err = loader.Get(toolName, recipe.LoaderOptions{})
		stopAtRecipeFailure(toolName, err)
		if err != nil {
			printError(err)
			fmt.Fprintf(os.Stderr, "\nTo create a recipe from a package ecosystem:\n")
			fmt.Fprintf(os.Stderr, "  tsuku create %s --from <ecosystem>\n", toolName)
			fmt.Fprintf(os.Stderr, "\nAvailable ecosystems: crates.io, rubygems, pypi, npm\n")
			exitWithCode(ExitRecipeNotFound)
		}
		recipeSource = "registry"
	}

	// Resolve target platform (use flags or fall back to runtime)
	targetOS := evalOS
	if targetOS == "" {
		targetOS = runtime.GOOS
	}
	targetArch := evalArch
	if targetArch == "" {
		targetArch = runtime.GOARCH
	}

	libc := targetLibc(targetOS, evalLinuxFamily)
	if !r.SupportsPlatformWithLibc(targetOS, targetArch, libc) {
		printError(r.NewUnsupportedPlatformErrorFor(targetOS, targetArch, libc))
		exitWithCode(ExitGeneral)
	}
	if err := refuseRetiredDependency(r, recipe.LoaderOptions{RequireEmbedded: evalRequireEmbedded}, targetOS, targetArch, libc); err != nil {
		printError(err)
		exitWithCode(ExitGeneral)
	}

	// Load config to get cache directory
	cfg, err := config.DefaultConfig()
	if err != nil {
		fmt.Fprintf(os.Stderr, "Error: failed to load config: %v\n", err)
		exitWithCode(ExitGeneral)
	}

	// Create executor
	var exec *executor.Executor
	if reqVersion != "" {
		exec, err = executor.NewWithVersion(r, reqVersion)
	} else {
		exec, err = executor.New(r)
	}
	if err != nil {
		fmt.Fprintf(os.Stderr, "Error: failed to create executor: %v\n", err)
		exitWithCode(ExitGeneral)
	}
	defer exec.Cleanup()
	exec.SetKeyCacheDir(cfg.KeyCacheDir)

	// Create downloader for checksum computation
	// This ensures `tsuku eval <tool> | tsuku install --plan -` is equivalent to `tsuku install <tool>`
	predownloader := validate.NewPreDownloader()
	downloader := validate.NewPreDownloaderAdapter(predownloader)

	// Create download cache for persisting downloads
	// Uses the standard cache directory so downloads can be reused by install --plan
	downloadCache := actions.NewDownloadCache(cfg.DownloadCacheDir)

	// Load constraints if --pin-from is specified
	var constraints *actions.EvalConstraints
	if evalPinFrom != "" {
		var err error
		constraints, err = executor.ExtractConstraints(evalPinFrom)
		if err != nil {
			fmt.Fprintf(os.Stderr, "Error: failed to extract constraints from %s: %v\n", evalPinFrom, err)
			exitWithCode(ExitGeneral)
		}
	}

	// Configure plan generation
	// When --pin-from is specified with --version, pin the top-level version
	// to bypass version provider API calls. Golden file validation provides
	// the exact version, so external resolution is unnecessary and fragile
	// (e.g., Homebrew API may no longer list the pinned version as stable).
	var pinnedVersion string
	if evalPinFrom != "" && reqVersion != "" {
		pinnedVersion = reqVersion
	}

	planCfg := executor.PlanConfig{
		OS:                 evalOS,
		Arch:               evalArch,
		LinuxFamily:        evalLinuxFamily,
		RecipeSource:       recipeSource,
		Downloader:         downloader,
		DownloadCache:      downloadCache,
		AutoAcceptEvalDeps: evalInstallDeps,
		RecipeLoader:       loader,
		Constraints:        constraints,
		PinnedVersion:      pinnedVersion,
		RequireEmbedded:    evalRequireEmbedded,
		IncludeRuntimeDeps: !evalNoRuntimeDeps,
		OmitSharedDeps:     evalNoRuntimeDeps, // golden files have none
		OnWarning: func(action, message string) {
			// Output warnings to stderr so they don't mix with JSON
			fmt.Fprintf(os.Stderr, "Warning: %s\n", message)
		},
		OnEvalDepsNeeded: func(deps []string, autoAccept bool) error {
			return installEvalDeps(deps, autoAccept)
		},
	}

	// Generate plan (downloads files to compute checksums and caches them)
	plan, err := exec.GeneratePlan(globalCtx, planCfg)
	if err != nil {
		fmt.Fprintf(os.Stderr, "Error: failed to generate plan: %v\n", explainDependencyFailure(err))
		if hint := runtimeDepsHint(err); hint != "" {
			fmt.Fprintln(os.Stderr, hint)
		}
		exitWithCode(ExitGeneral)
	}

	// Output JSON to stdout
	printJSON(plan)
}

// runtimeDepsHint names the flag that leaves out a runtime dependency no plan
// could be made for, or returns "" when err is about something else.
func runtimeDepsHint(err error) string {
	var depErr *executor.RuntimeDependencyError
	if !errors.As(err, &depErr) {
		return ""
	}
	return fmt.Sprintf("%s needs %s only at run time. Use --no-runtime-deps for a plan without runtime dependencies; %s may not start until %s is there.",
		depErr.Of, depErr.Name, depErr.Of, depErr.Name)
}

// installEvalDeps prompts the user to install eval-time dependencies.
// If autoAccept is true, dependencies are installed without prompting.
func installEvalDeps(deps []string, autoAccept bool) error {
	if !autoAccept {
		fmt.Fprintf(os.Stderr, "The following tools are required for evaluation:\n")
		for _, dep := range deps {
			fmt.Fprintf(os.Stderr, "  - %s\n", dep)
		}
		fmt.Fprintf(os.Stderr, "\nInstall now? [y/N]: ")

		reader := bufio.NewReader(os.Stdin)
		answer, err := reader.ReadString('\n')
		if err != nil {
			return fmt.Errorf("failed to read input: %w", err)
		}
		answer = strings.TrimSpace(strings.ToLower(answer))
		if answer != "y" && answer != "yes" {
			return fmt.Errorf("user declined to install dependencies")
		}
	} else {
		fmt.Fprintf(os.Stderr, "Installing eval-time dependencies: %v\n", deps)
	}

	// Install each dependency
	for _, dep := range deps {
		fmt.Fprintf(os.Stderr, "Installing %s...\n", dep)
		if err := runInstallTool(dep); err != nil {
			return fmt.Errorf("failed to install %s: %w", dep, err)
		}
		fmt.Fprintf(os.Stderr, "Installed %s\n", dep)
	}
	return nil
}

// runInstallTool installs a tool using the existing install infrastructure.
// It redirects stdout to stderr to avoid corrupting plan JSON output.
func runInstallTool(toolName string) error {
	// Redirect stdout to stderr during installation to prevent
	// install progress from corrupting the plan JSON on stdout
	origStdout := os.Stdout
	os.Stdout = os.Stderr
	defer func() { os.Stdout = origStdout }()

	// Use the same install mechanism as the install command
	// Pass nil for telemetry client since this is an internal operation
	return runInstall(installevents.WithSource(globalCtx, installevents.SourceManual), installArgs{
		Tool:         toolName,
		AsDependency: true,
	})
}
