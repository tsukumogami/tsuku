package main

import (
	"context"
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

var outdatedCmd = &cobra.Command{
	Use:   "outdated",
	Short: "Check for outdated tools",
	Long:  `Check for newer versions of installed tools.`,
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
		res := version.New()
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

		for _, tool := range tools {
			// A "dev" that isn't active any more has been replaced.
			if tool.Version == executor.DevVersion && !tool.IsActive {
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

			// Load recipe using source-directed loading
			r, err := loadRecipeForTool(ctx, tool.Name, state, cfg)
			if err != nil {
				continue
			}

			// A retired recipe has no update to offer, whatever its version
			// source still names.
			if r.Retired() {
				if !jsonOutput && tool.IsActive {
					printInfof("%s gets no more updates: %s\n", tool.Name, r.Metadata.UnsupportedReason)
				}
				continue
			}

			// A tool whose source changed isn't an ordinary update: the
			// version its recipe offers belongs to another program. It's
			// listed once, for its active version.
			if held := heldUpdate(ctx, tool.Name, state, r); held != nil {
				if tool.IsActive {
					heldTools = append(heldTools, held)
				}
				continue
			}

			// Create provider via ProviderFactory (covers all provider types)
			provider, err := factory.ProviderFromRecipe(res, r)
			if err != nil {
				continue
			}

			// Check latest version within pin boundary
			if !jsonOutput {
				printInfof("Checking %s...\n", tool.Name)
			}
			latest, err := version.ResolveWithinBoundary(ctx, provider, requested)
			if err != nil {
				continue
			}

			// Resolve latest overall (regardless of pin)
			var overallVersion string
			if requested != "" {
				overall, err := provider.ResolveLatest(ctx)
				if err == nil && overall.Version != latest.Version {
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
				Updates []updateInfo `json:"updates"`
				Self    *updateInfo  `json:"self,omitempty"`
			}
			for _, h := range heldTools {
				info := updateInfo{Name: h.Tool, Current: h.Installed, Latest: h.Offered, HeldBack: true}
				if h.Verdict == toolsource.Changed {
					info.InstalledSource, info.RecipeSource = h.Was.String(), h.Now.String()
				}
				toolUpdates = append(toolUpdates, info)
			}
			output := outdatedOutput{Updates: toolUpdates, Self: selfUpdate}
			if output.Updates == nil {
				output.Updates = []updateInfo{}
			}
			printJSON(output)
			return
		}

		printInfo()
		if len(toolUpdates) == 0 && len(heldTools) == 0 && selfUpdate == nil {
			printInfo("All tools are up to date!")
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
	return loader.ParseAndCache(ctx, toolName, data)
}

func init() {
	outdatedCmd.Flags().Bool("json", false, "Output in JSON format")
}
