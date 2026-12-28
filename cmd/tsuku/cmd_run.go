package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"syscall"

	"github.com/spf13/cobra"
	"golang.org/x/term"

	"github.com/tsukumogami/tsuku/internal/autoinstall"
	"github.com/tsukumogami/tsuku/internal/config"
	"github.com/tsukumogami/tsuku/internal/index"
	"github.com/tsukumogami/tsuku/internal/install"
	"github.com/tsukumogami/tsuku/internal/installevents"
	"github.com/tsukumogami/tsuku/internal/notices"
	"github.com/tsukumogami/tsuku/internal/project"
	"github.com/tsukumogami/tsuku/internal/recipe"
	"github.com/tsukumogami/tsuku/internal/toolsource"
	"github.com/tsukumogami/tsuku/internal/updates"
	"github.com/tsukumogami/tsuku/internal/userconfig"
)

var runModeFlag string

var runCmd = &cobra.Command{
	Use:   "run <command> [args...]",
	Short: "Run a command, installing it first if needed",
	Long: `Run a command, installing it first if needed.

Looks up the command in the binary index. If the tool is not installed,
tsuku installs it according to the consent mode and then hands off
execution via process replacement. The tool's exit code propagates directly.

Use -- to separate tsuku flags from the target command's flags:
  tsuku run jq -- --arg foo bar

Project configuration:
  When a .tsuku.toml file exists in the current directory (or a parent),
  tsuku run checks it for the tool being executed. If the tool is declared
  and you have not chosen a consent mode yourself, the project-pinned
  version is installed without a prompt: with nothing else to go on, the
  declaration is taken as consent.

  A mode you set is honored as given. Declaring a tool does not override a
  --mode flag, a TSUKU_AUTO_INSTALL_MODE value or an auto_install_mode
  config key -- including suggest, which installs nothing.

  Tools not declared in .tsuku.toml fall through to the normal consent mode.

Consent modes:
  suggest   Print install instructions and exit (no install)
  confirm   Prompt before installing (default, requires a terminal)
  auto      Install without prompting (requires opt-in)

Every install tsuku run performs is recorded in $TSUKU_HOME/audit.log,
whichever mode governed it, along with where that mode came from. Installs
started any other way, and dependencies pulled in by one, are not recorded.

Mode resolution order:
  1. --mode flag
  2. TSUKU_AUTO_INSTALL_MODE environment variable
  3. auto_install_mode config key ($TSUKU_HOME/config.toml)
  4. Default: confirm -- raised to auto for a tool .tsuku.toml declares

  The declaration acts on the default only, which is why it is step 4 and
  not step 1. A mode set at steps 1 through 3 reaches the install unchanged,
  with one exception: TSUKU_AUTO_INSTALL_MODE=auto is honored only when
  auto_install_mode is already auto, so the environment alone cannot raise
  the mode. Without that, the run falls back to confirm.

  A raised mode can still be lowered back to confirm before installing:
  permissive permissions on config.toml, a recipe without checksums, or
  several recipes providing the command each do so, and each says which one
  it was.

Exit codes:
  0   Command executed successfully
  1   No match found or other error
  10  The project declares more than one recipe providing the command
  11  Binary index not built
  12  Confirm mode requires a terminal
  13  User declined installation
  14  Forbidden (e.g., running as root)
  17  The tool's recipe installs from another source now, and the installed
      version can't be used here. Nothing was installed or run.

tsuku run never replaces an installed tool with one from another source. It
runs the installed version if that fits the project file, and says so once.`,
	Args:                  cobra.MinimumNArgs(1),
	DisableFlagParsing:    false,
	DisableFlagsInUseLine: true,
	Run: func(cmd *cobra.Command, args []string) {
		command := args[0]
		commandArgs := args[1:]

		cfg, err := config.DefaultConfig()
		if err != nil {
			fmt.Fprintf(os.Stderr, "Failed to load config: %v\n", err)
			exitWithCode(ExitGeneral)
		}

		userCfg, err := userconfig.Load()
		if err != nil {
			fmt.Fprintf(os.Stderr, "Failed to load user config: %v\n", err)
			exitWithCode(ExitGeneral)
		}

		// Trigger background update check (best-effort)
		updates.CheckAndSpawnUpdateCheck(cfg, userCfg)

		mode, modeOrigin, err := resolveMode(runModeFlag, userCfg)
		if err != nil {
			fmt.Fprintf(os.Stderr, "tsuku run: %v\n", err)
			exitWithCode(ExitUsage)
		}

		cwd, _ := os.Getwd()
		wiring := newRunWiring(cfg, cwd)

		runner := autoinstall.NewRunner(cfg, os.Stdout, os.Stderr)
		runner.Lookup = wiring.lookup
		// The terminal is an input to the check rather than the site of it.
		// The check itself is inside Run, below the declaration lookup and the
		// gates, which is the only place it can ask whether *this* command
		// needs a prompt; here it could only ask whether the configuration
		// declared anything at all.
		runner.IsTerminal = func() bool { return term.IsTerminal(int(os.Stdin.Fd())) }
		runner.SourceRegistered = sourceRegisteredIn(userCfg)
		(&runInstaller{cfg: cfg, command: command}).attach(runner)
		runner.Exec = func(binary string, execArgs []string, env []string) error {
			return syscall.Exec(binary, execArgs, env)
		}
		runner.RecipeHasVerification = func(recipeName string) bool {
			r, loadErr := loader.Get(recipeName, recipe.LoaderOptions{})
			if loadErr != nil {
				return false
			}
			return r.HasChecksumVerification()
		}

		runErr := runner.Run(globalCtx, command, commandArgs, mode, modeOrigin, wiring.resolver)
		if runErr == nil {
			return
		}

		// The refusal for a project that declares two providers of one
		// command. The runner has printed it already, the way it prints
		// suggest mode's instructions, so this case adds only the exit code --
		// printing here too would put the one-line Error() under the message.
		//
		// ExitAmbiguous is the code the install path uses for a name it cannot
		// narrow to one recipe, which is the same condition arriving by
		// another route, so a script that already distinguishes it needs no
		// new handling.
		var ambiguous *autoinstall.AmbiguousDeclarationError
		var held *toolsource.Held

		switch {
		case errors.As(runErr, &held):
			// The installer has printed why.
			exitWithCode(ExitSourceChanged)
		case errors.As(runErr, &ambiguous):
			exitWithCode(ExitAmbiguous)
		case errors.Is(runErr, autoinstall.ErrIndexNotBuilt):
			exitWithCode(ExitIndexNotBuilt)
		case errors.Is(runErr, autoinstall.ErrForbidden):
			fmt.Fprintf(os.Stderr, "tsuku run: %v\n", runErr)
			exitWithCode(ExitForbidden)
		case errors.Is(runErr, autoinstall.ErrNotInteractive):
			// The runner has printed the message, so this case adds only the
			// code -- the same ExitNotInteractive the check exited with when
			// it lived here, which is what keeps a script that already
			// distinguishes 12 working across the move.
			exitWithCode(ExitNotInteractive)
		case errors.Is(runErr, autoinstall.ErrUserDeclined):
			exitWithCode(ExitUserDeclined)
		case errors.Is(runErr, autoinstall.ErrSuggestOnly):
			exitWithCode(ExitGeneral)
		case errors.Is(runErr, autoinstall.ErrNoMatch):
			exitWithCode(ExitGeneral)
		default:
			fmt.Fprintf(os.Stderr, "tsuku run: %v\n", runErr)
			exitWithCode(ExitGeneral)
		}
	},
}

// runWiring is everything `tsuku run` builds between the working directory and
// the runner: the project configuration discovered by walking up from cwd, the
// declaration resolver over it, and the lookup the runner resolves commands
// with.
//
// It is a named function rather than four lines inside the command because the
// properties that can go wrong here live in the joining and in neither package
// it joins -- whether the resolver the runner is handed is the one built from
// the discovered file, and whether the index is opened once per run or twice.
// Inline, the only way to exercise those was to run the command, which ends in
// exitWithCode or syscall.Exec and so cannot be driven in process. A test that
// reconstructed the same four lines would pass while this function was wrong,
// which is the whole reason it is a function.
type runWiring struct {
	resolver *project.Resolver
	lookup   autoinstall.LookupFunc
}

// newRunWiring discovers the project configuration from cwd and builds what
// the runner needs from it. A config that fails to load is treated as no
// config: the run continues under the consent mode alone.
func newRunWiring(cfg *config.Config, cwd string) runWiring {
	// The load error stays discarded: this path falls back to a non-project
	// install when there is no usable config. The diagnostics do not -- a
	// declaration refused at parse time has to be visible from every command
	// that reads the file, and this route previously said nothing at all.
	//
	// This call arrived on main inline in the RunE body. It belongs here now
	// because that body's project wiring was extracted into this function, and
	// splitting the two would leave the diagnostics reporting on one path and
	// the resolver on another.
	projectCfg, _ := loadProjectConfigReporting(cwd)
	return runWiring{
		resolver: project.NewResolver(projectCfg),
		lookup: func(ctx context.Context, command string) ([]index.BinaryMatch, error) {
			return binaryCommandLookup(ctx, cfg, command)
		},
	}
}

// runInstaller wraps the existing install pipeline for use by autoinstall.Runner.
type runInstaller struct {
	cfg     *config.Config
	command string
}

// attach makes the runner ask i before it runs or installs a tool.
func (i *runInstaller) attach(runner *autoinstall.Runner) {
	runner.BeforeInstall = i.checkSource
	runner.BeforeDeclared = i.checkDeclared
	runner.Installer = i
}

func (i *runInstaller) Install(ctx context.Context, recipeName, version string) error {
	// `tsuku run` triggers auto-installation when the project config (or the
	// user-elected consent mode) approves it. Tag every event published by
	// the install pipeline with SourceProjectAuto.
	//
	// Nobody asked for another source here, not even by answering the prompt,
	// which doesn't mention one. So MaySwitchSource stays unset.
	err := runInstall(installevents.WithSource(ctx, installevents.SourceProjectAuto), installArgs{
		Tool:              recipeName,
		ReqVersion:        version,
		VersionConstraint: version,
		IsExplicit:        true,
	})
	// checkSource has met every change the recipe itself shows. This one
	// showed only in the plan.
	var held *toolsource.Held
	if !errors.As(err, &held) {
		return err
	}
	mgr := install.New(i.cfg)
	ts, stateErr := mgr.GetToolState(recipeName)
	if stateErr != nil || ts == nil {
		return err
	}
	return i.keepSource(mgr, ts, held, version)
}

// checkSource looks at a tool's source before tsuku run asks or installs
// anything. It returns nil when the install may go on.
func (i *runInstaller) checkSource(ctx context.Context, recipeName, version string) error {
	mgr := install.New(i.cfg)
	state, err := mgr.GetState().Load()
	if err != nil {
		return fmt.Errorf("failed to read the installed tools: %w", err)
	}
	installed, ok := state.Installed[recipeName]
	if !ok {
		return refuseRetired(recipeName)
	}
	ts := &installed
	if _, err := os.Stat(i.cfg.ToolDir(recipeName, ts.ActiveVersion)); err != nil {
		return refuseRetired(recipeName) // no longer there, so there is nothing to replace
	}
	// The recipe comes from where the tool's recipe came from, for the install
	// that may follow as well.
	r, err := loadRecipeForTool(ctx, recipeName, state, i.cfg)
	if err != nil {
		return nil // the install reports it
	}
	loader.CacheRecipe(recipeName, r)
	if err := noUpdatesFor(recipeName, r); err != nil {
		if i.canRun(ts, version) == "" {
			return autoinstall.ErrUseInstalled
		}
		return err
	}
	// Once the change has been found, a command that can run needs no lookup of
	// the new source's versions. The background check may have been first.
	change := toolsource.CompareRecipe(recipeName, ts, r)
	if change.Stops() && ts.ReportedSourceChange == change.Key() && i.canRun(ts, version) == "" {
		for _, line := range updates.TakeUnseenSourceChange(notices.NoticesDir(i.cfg.HomeDir), recipeName) {
			printStderrf("%s", line)
		}
		return autoinstall.ErrUseInstalled
	}
	if held := toolsource.Check(ctx, recipeName, ts, r, version); held != nil {
		return i.keepSource(mgr, ts, held, version)
	}
	return nil
}

// refuseRetired returns the refusal when the recipe is retired, so that nobody
// is asked about an install that can't happen. A recipe that can't be loaded is
// left to the install, which reports it.
func refuseRetired(recipeName string) error {
	r, err := loader.Get(recipeName, recipe.LoaderOptions{})
	if err != nil {
		return nil
	}
	return r.RetiredError()
}

// checkDeclared looks at a declared version that is on disk but isn't active.
// If it was installed after the active one and comes from another source, the
// person went back from it, and running it would be a switch.
func (i *runInstaller) checkDeclared(recipeName, version string) error {
	mgr := install.New(i.cfg)
	ts, err := mgr.GetToolState(recipeName)
	if err != nil {
		return fmt.Errorf("failed to read the installed tools: %w", err)
	}
	if ts == nil || ts.ActiveVersion == version {
		return nil
	}
	declared, ok := ts.Versions[version]
	if !ok || !declared.InstalledAt.After(ts.Versions[ts.ActiveVersion].InstalledAt) {
		return nil
	}
	change := toolsource.ComparePlan(recipeName, ts, declared.Plan)
	if !change.Stops() {
		return nil
	}
	if change.Verdict == toolsource.Unknown {
		printStderrf("tsuku can't tell whether %s %s comes from the same source as the active version.", recipeName, version)
	} else {
		printStderrf("%s %s comes from a different source than the active version.", recipeName, version)
	}
	printStderrf("  active:   %s from %s", ts.ActiveVersion, change.Was)
	printStderrf("  declared: %s from %s", version, change.Now)
	printStderrf("To switch, run: tsuku activate %s %s", recipeName, version)
	printStderrf("To keep %s, change the version in .tsuku.toml. Nothing was run.", ts.ActiveVersion)
	return &toolsource.Held{Comparison: change, Offered: version}
}

// keepSource decides what happens with a tool that may not be replaced. If its
// active version can run the command, that version is used, and the person is
// told once per change. Otherwise the run ends.
func (i *runInstaller) keepSource(mgr *install.Manager, ts *install.ToolState, held *toolsource.Held, version string) error {
	problem := i.canRun(ts, version)
	if problem == "" {
		if updates.TellSourceChange(mgr, notices.NoticesDir(i.cfg.HomeDir), held) {
			logHeld(printStderrf, held)
		}
		return autoinstall.ErrUseInstalled
	}
	if install.PinLevelFromRequested(version) == install.PinExact {
		held.Pin = version // no other version ends the refusal
	}
	logHeld(printStderrf, held)
	printStderrf("%s Nothing was run.", problem)
	return held
}

// canRun says why the active version can't run the command for a project that
// declares version, or "" if it can.
//
// A channel such as @lts can't be compared with a version number. The active
// version fits if it was installed for the same channel.
func (i *runInstaller) canRun(ts *install.ToolState, version string) string {
	active := ts.ActiveVersion
	// A version lookup takes "v1.2.3" for 1.2.3 as well.
	number := version
	if len(version) > 1 && version[0] == 'v' && version[1] >= '0' && version[1] <= '9' {
		number = version[1:]
	}
	if !install.VersionMatchesPin(active, number) && ts.Versions[active].Requested != version {
		return fmt.Sprintf("The project declares version %s, and %s is installed.", version, active)
	}
	// The command there can belong to another tool. A version without a list
	// of its commands can't tell.
	binaries := ts.Versions[active].Binaries
	own := len(binaries) == 0 || slices.ContainsFunc(binaries, func(b string) bool { return filepath.Base(b) == i.command })
	if _, err := os.Stat(filepath.Join(i.cfg.CurrentDir, i.command)); err != nil || !own {
		return fmt.Sprintf("The installed version %s has no command %s.", active, i.command)
	}
	return ""
}

// resolveMode applies the four-step priority chain to determine the active
// consent mode: flag > env var > config > default (confirm).
//
// It returns the origin alongside the mode, because the mode alone does not
// say whether anyone chose it and the runner's project elevation turns on
// exactly that: only a mode nobody set is raised by a declaration. The origin
// is the highest-precedence source that supplied a value, which is this
// function's own step order.
//
// The env var escalation restriction prevents TSUKU_AUTO_INSTALL_MODE=auto
// from taking effect unless the config also has auto_install_mode = "auto".
// This blocks malicious .envrc files from silently enabling auto mode. Its
// output is an environment-origin confirm rather than a default one -- the
// environment did supply a value, and recording it as a default would hand the
// runner a mode a declaration could raise straight back to auto.
func resolveMode(flagMode string, cfg *userconfig.Config) (autoinstall.Mode, autoinstall.Origin, error) {
	// Step 1: explicit flag wins unconditionally.
	if flagMode != "" {
		m, ok := autoinstall.ParseMode(flagMode)
		if !ok {
			return 0, autoinstall.OriginUnset, fmt.Errorf("invalid mode %q: must be suggest, confirm, or auto", flagMode)
		}
		return m, autoinstall.OriginFlag, nil
	}

	// Step 2: environment variable.
	envMode := os.Getenv("TSUKU_AUTO_INSTALL_MODE")
	if envMode != "" {
		m, ok := autoinstall.ParseMode(envMode)
		if !ok {
			return 0, autoinstall.OriginUnset, fmt.Errorf("invalid TSUKU_AUTO_INSTALL_MODE %q: must be suggest, confirm, or auto", envMode)
		}

		// Escalation restriction: env var cannot escalate to auto unless
		// the persistent config also has auto_install_mode = "auto".
		if m == autoinstall.ModeAuto && cfg.AutoInstallMode != "auto" {
			return autoinstall.ModeConfirm, autoinstall.OriginEnvironment, nil
		}

		return m, autoinstall.OriginEnvironment, nil
	}

	// Step 3: config file value.
	if cfg.AutoInstallMode != "" {
		m, ok := autoinstall.ParseMode(cfg.AutoInstallMode)
		if !ok {
			return 0, autoinstall.OriginUnset, fmt.Errorf("invalid auto_install_mode config %q: must be suggest, confirm, or auto", cfg.AutoInstallMode)
		}
		return m, autoinstall.OriginConfig, nil
	}

	// Step 4: default.
	return autoinstall.ModeConfirm, autoinstall.OriginDefault, nil
}

func init() {
	runCmd.Flags().StringVar(&runModeFlag, "mode", "", "Consent mode: suggest, confirm, or auto")
}

// sourceRegisteredIn answers "has the user registered this source?" from the
// user config already loaded.
//
// From the configured registries rather than the loader's live provider list:
// providers are built at startup under a shared timeout and a failure only
// warns, so reading that list would make a registered source read as
// unregistered whenever its repository was briefly unreachable, and consent
// would depend on network conditions.
//
// The comparison is exact, and that is a decision rather than an accident.
// GitHub treats Owner/Repo and owner/repo as one repository, so matching
// case-insensitively is the tempting change -- and it is the wrong direction
// here: it would waive the prompt for a key the user's configuration does not
// contain. Exact matching fails closed, costing somebody who typed a different
// case a prompt they can answer. Normalizing both sides at the point sources
// are written would be the correct fix; folding case at the point they are
// compared is not.
//
// A named function rather than a closure at the call site because the exactness
// is the property worth testing, and a closure inside a cobra RunE cannot be
// reached by a test. TestWiredSourceRegisteredIsExact holds it.
func sourceRegisteredIn(userCfg *userconfig.Config) func(string) bool {
	return func(source string) bool {
		_, ok := userCfg.Registries[source]
		return ok
	}
}
