package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"

	"github.com/spf13/cobra"
	"github.com/tsukumogami/tsuku/internal/config"
	"github.com/tsukumogami/tsuku/internal/executor"
	"github.com/tsukumogami/tsuku/internal/install"
	"github.com/tsukumogami/tsuku/internal/recipe"
	"github.com/tsukumogami/tsuku/internal/toolsource"
	"github.com/tsukumogami/tsuku/internal/updates"
	"github.com/tsukumogami/tsuku/internal/version"
)

// newVersionResolver is a variable so that tests can point it at a local
// stand-in for the package registries.
var newVersionResolver = func() *version.Resolver { return version.New() }

// uncheckedTool is an installed tool for which 'tsuku outdated' couldn't find
// out whether a newer version exists.
type uncheckedTool struct {
	Name   string `json:"name"`
	Reason string `json:"reason"`
}

var outdatedCmd = &cobra.Command{
	Use:   "outdated",
	Short: "Check for outdated tools",
	Long: `Check for newer versions of installed tools.

A tool is listed when its active version has an update. Older versions
installed beside it aren't checked.

Tools that couldn't be checked are named on stderr with the reason, and with
--json in "unchecked" too. The exit code stays 0. Tools pinned to an exact
version are left out.`,
	Run: func(cmd *cobra.Command, args []string) {
		jsonOutput, _ := cmd.Flags().GetBool("json")

		cfg, err := config.DefaultConfig()
		if err != nil {
			fmt.Fprintf(os.Stderr, "Error loading config: %v\n", err)
			exitWithCode(ExitGeneral)
		}

		mgr := install.New(cfg)
		tools, err := mgr.List()
		if err != nil {
			fmt.Fprintf(os.Stderr, "Error listing tools: %v\n", err)
			exitWithCode(ExitGeneral)
		}

		if len(tools) == 0 {
			if jsonOutput {
				type outdatedOutput struct {
					Updates []struct{} `json:"updates"`
				}
				printJSON(outdatedOutput{Updates: []struct{}{}})
				return
			}
			printInfo("No tools installed.")
			return
		}

		// Load state to access each tool's recorded source
		state, stateErr := mgr.GetState().Load()
		if stateErr != nil {
			fmt.Fprintf(os.Stderr, "Error loading state: %v\n", stateErr)
			exitWithCode(ExitGeneral)
		}

		if !jsonOutput {
			printInfo("Checking for updates...")
		}
		res := newVersionResolver()
		factory := version.NewProviderFactory()
		ctx := context.Background()

		type updateInfo struct {
			Name          string `json:"name"`
			Current       string `json:"current"`
			Latest        string `json:"latest"`
			LatestOverall string `json:"latest_overall,omitempty"`

			// HeldBack is true when 'tsuku update' leaves this tool alone,
			// because its recipe installs from another source now.
			HeldBack        bool   `json:"held_back,omitempty"`
			InstalledSource string `json:"installed_source,omitempty"`
			RecipeSource    string `json:"recipe_source,omitempty"`
		}
		var toolUpdates []updateInfo
		var heldTools []*toolsource.Held

		// Without an active version, a tool gets here once per installed version,
		// and is reported once. List sorts by name, so these follow each other.
		var unchecked []uncheckedTool
		couldNotCheck := func(name string, err error) {
			if n := len(unchecked); n == 0 || unchecked[n-1].Name != name {
				unchecked = append(unchecked, uncheckedTool{Name: name, Reason: err.Error()})
			}
		}

		hasActive := make(map[string]bool)
		for _, tool := range tools {
			if tool.IsActive {
				hasActive[tool.Name] = true
			}
		}

		for _, tool := range tools {
			// List returns one entry per installed version. An update replaces
			// the active one, so that's the one to check.
			if !tool.IsActive && hasActive[tool.Name] {
				continue
			}

			// Skip exact-pinned tools (they can't update by definition),
			// unless a "dev" was installed in place of the version they name.
			var requested string
			if ts, ok := state.Installed[tool.Name]; ok {
				if vs, vok := ts.Versions[ts.ActiveVersion]; vok {
					requested = vs.Requested
				}
			}
			exact := install.PinLevelFromRequested(requested) == install.PinExact
			if exact && tool.Version != executor.DevVersion {
				continue
			}

			if !tool.IsActive {
				couldNotCheck(tool.Name, errors.New("none of its versions on disk is active"))
				continue
			}

			// Load recipe using source-directed loading
			r, err := loadRecipeForTool(ctx, tool.Name, state, cfg)
			if err != nil {
				couldNotCheck(tool.Name, err)
				continue
			}

			if err := noUpdatesFor(tool.Name, r); err != nil {
				if !jsonOutput {
					printInfof("%v\n", err)
				}
				continue
			}

			// A tool whose source changed isn't an ordinary update: the
			// version its recipe offers belongs to another program.
			if held := heldUpdate(ctx, tool.Name, state, r); held != nil {
				heldTools = append(heldTools, held)
				continue
			}

			// Create provider via ProviderFactory (covers all provider types)
			provider, err := factory.ProviderFromRecipe(res, r)
			if err != nil {
				couldNotCheck(tool.Name, err)
				continue
			}

			// Check latest version within pin boundary
			if !jsonOutput {
				printInfof("Checking %s...\n", tool.Name)
			}
			latest, err := version.ResolveWithinBoundary(ctx, provider, requested)
			if err != nil {
				couldNotCheck(tool.Name, err)
				continue
			}

			// Resolve latest overall (regardless of pin)
			var overallVersion string
			if requested != "" {
				overall, err := provider.ResolveLatest(ctx)
				if err != nil {
					couldNotCheck(tool.Name, fmt.Errorf("latest version regardless of the pin to %s: %w", requested, err))
				} else if overall.Version != latest.Version {
					overallVersion = overall.Version
				}
			}

			if latest.Version != tool.Version || overallVersion != "" {
				info := updateInfo{
					Name:    tool.Name,
					Current: tool.Version,
					Latest:  latest.Version,
				}
				// Only include overall if it differs from within-pin
				if overallVersion != "" && overallVersion != latest.Version {
					info.LatestOverall = overallVersion
				}
				toolUpdates = append(toolUpdates, info)
			}
		}

		// Check for tsuku self-update from cache
		var selfUpdate *updateInfo
		cacheDir := updates.CacheDir(cfg.HomeDir)
		if selfEntry, err := updates.ReadEntry(cacheDir, updates.SelfToolName); err == nil && selfEntry != nil {
			if selfEntry.LatestOverall != "" && selfEntry.LatestOverall != selfEntry.ActiveVersion {
				selfUpdate = &updateInfo{
					Name:    updates.SelfToolName,
					Current: selfEntry.ActiveVersion,
					Latest:  selfEntry.LatestOverall,
				}
			}
		}

		// JSON output mode
		if jsonOutput {
			type outdatedOutput struct {
				Updates   []updateInfo    `json:"updates"`
				Unchecked []uncheckedTool `json:"unchecked,omitempty"`
				Self      *updateInfo     `json:"self,omitempty"`
			}
			for _, h := range heldTools {
				info := updateInfo{Name: h.Tool, Current: h.Installed, Latest: h.Offered, HeldBack: true}
				if h.Verdict == toolsource.Changed {
					info.InstalledSource, info.RecipeSource = h.Was.String(), h.Now.String()
				}
				toolUpdates = append(toolUpdates, info)
			}
			output := outdatedOutput{Updates: toolUpdates, Unchecked: unchecked, Self: selfUpdate}
			if output.Updates == nil {
				output.Updates = []updateInfo{}
			}
			printJSON(output)
			printUnchecked(unchecked)
			return
		}

		// Last, so that the table doesn't push it off the screen.
		defer printUnchecked(unchecked)

		printInfo()
		if len(toolUpdates) == 0 && len(heldTools) == 0 && selfUpdate == nil {
			if len(unchecked) == 0 {
				printInfo("All tools are up to date!")
			} else {
				printInfo("No updates found, but not every tool could be checked.")
			}
			return
		}

		if len(toolUpdates) > 0 {
			// Check if any tool has an overall version to show
			hasOverall := false
			for _, u := range toolUpdates {
				if u.LatestOverall != "" {
					hasOverall = true
					break
				}
			}

			if hasOverall {
				fmt.Printf("%-15s  %-15s  %-15s  %-15s\n", "TOOL", "CURRENT", "LATEST", "OVERALL")
				for _, u := range toolUpdates {
					fmt.Printf("%-15s  %-15s  %-15s  %-15s\n", u.Name, u.Current, u.Latest, u.LatestOverall)
				}
			} else {
				fmt.Printf("%-15s  %-15s  %-15s\n", "TOOL", "CURRENT", "LATEST")
				for _, u := range toolUpdates {
					fmt.Printf("%-15s  %-15s  %-15s\n", u.Name, u.Current, u.Latest)
				}
			}
			printInfo("\nTo update, run: tsuku update <tool> or tsuku update --all")
		}

		for i, h := range heldTools {
			if i > 0 || len(toolUpdates) > 0 {
				fmt.Println()
			}
			fmt.Println(strings.Join(h.Lines(), "\n"))
		}

		if selfUpdate != nil {
			if len(toolUpdates) > 0 || len(heldTools) > 0 {
				printInfo()
			}
			fmt.Fprintf(os.Stderr, "tsuku %s available (current: %s)\n", selfUpdate.Latest, selfUpdate.Current)
			fmt.Fprintf(os.Stderr, "  Run 'tsuku self-update' to update, or it will auto-update in the background.\n")
		}
	},
}

// printUnchecked names the tools that couldn't be checked on stderr, one per
// line with the reason.
func printUnchecked(unchecked []uncheckedTool) {
	if len(unchecked) == 0 {
		return
	}
	fmt.Fprintln(os.Stderr, "Couldn't check for updates:")
	for _, u := range unchecked {
		fmt.Fprintf(os.Stderr, "  %s: %s\n", u.Name, strings.ReplaceAll(u.Reason, "\n", "\n    "))
	}
}

// loadRecipeForTool loads a recipe using source-directed loading when the tool
// has a distributed source. For central/local/embedded/empty sources, it falls
// back to the normal loader chain.
//
// If a distributed source is unreachable, the function falls back to the normal
// loader chain and logs a warning rather than failing fatally.
func loadRecipeForTool(ctx context.Context, toolName string, state *install.State, cfg *config.Config) (*recipe.Recipe, error) {
	source := ""
	if state != nil {
		if ts, ok := state.Installed[toolName]; ok {
			source = ts.Source
		}
	}

	// Empty source defaults to central -- use normal chain
	if source == "" || !isDistributedSource(source) {
		return loader.Get(toolName, recipe.LoaderOptions{})
	}

	// Ensure the distributed provider is registered
	if err := addDistributedProvider(source, cfg); err != nil {
		fmt.Fprintf(os.Stderr, "Warning: could not reach source %q for %s, falling back to default chain: %v\n", source, toolName, err)
		return loader.Get(toolName, recipe.LoaderOptions{})
	}

	// Fetch from the recorded source
	data, err := loader.GetFromSource(ctx, toolName, source)
	if err != nil {
		fmt.Fprintf(os.Stderr, "Warning: could not load %s from %s, falling back to default chain: %v\n", toolName, source, err)
		return loader.Get(toolName, recipe.LoaderOptions{})
	}

	// Parse the raw bytes into a Recipe
	r, err := loader.ParseAndCache(ctx, toolName, data)
	if err != nil {
		return nil, &recipe.ParseError{Recipe: toolName, Source: recipe.RecipeSource(source), Err: errors.Unwrap(err)}
	}
	return r, nil
}

func init() {
	outdatedCmd.Flags().Bool("json", false, "Output in JSON format")
}
