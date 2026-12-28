package main

import (
	"fmt"
	"os"

	"github.com/spf13/cobra"
	"github.com/tsukumogami/tsuku/internal/config"
	"github.com/tsukumogami/tsuku/internal/install"
	"github.com/tsukumogami/tsuku/internal/installevents"
	"github.com/tsukumogami/tsuku/internal/telemetry"
)

var rollbackCmd = &cobra.Command{
	Use:   "rollback <tool>",
	Short: "Revert a tool to its previous version",
	Long: `Revert a tool to the version that was active before the most recent update.

Rollback is one level deep: it switches to the immediately preceding version.
For deeper rollback, use 'tsuku install <tool>@<version>'.

Rollback does not change the version pin (Requested field). The version rolled
back from stays installed, so auto-update doesn't switch to it again, but it
still applies a newer version that fits the pin. This is intentional: rollback
is a temporary fix for a broken release, not a permanent pin change.`,
	Args: cobra.ExactArgs(1),
	Run: func(cmd *cobra.Command, args []string) {
		toolName := args[0]

		cfg, err := config.DefaultConfig()
		if err != nil {
			fmt.Fprintf(os.Stderr, "Error loading config: %v\n", err)
			exitWithCode(ExitGeneral)
		}

		tc := telemetry.NewClient()
		bus := newEventBus(cfg, tc)
		mgr := install.New(cfg, install.WithEventBus(bus))
		state, err := mgr.GetState().Load()
		if err != nil {
			fmt.Fprintf(os.Stderr, "Error loading state: %v\n", err)
			exitWithCode(ExitGeneral)
		}

		ts, ok := state.Installed[toolName]
		if !ok {
			fmt.Fprintf(os.Stderr, "Error: %s is not installed\n", toolName)
			exitWithCode(ExitGeneral)
		}

		if ts.PreviousVersion == "" {
			fmt.Fprintf(os.Stderr, "Error: no previous version to roll back to for %s\n", toolName)
			exitWithCode(ExitGeneral)
		}

		// Verify previous version directory exists
		toolDir := cfg.ToolDir(toolName, ts.PreviousVersion)
		if _, err := os.Stat(toolDir); os.IsNotExist(err) {
			fmt.Fprintf(os.Stderr, "Error: previous version directory not found: %s\n", toolDir)
			fmt.Fprintf(os.Stderr, "The previous version (%s) may have been garbage collected.\n", ts.PreviousVersion)
			fmt.Fprintf(os.Stderr, "Use 'tsuku install %s@%s' to install it explicitly.\n", toolName, ts.PreviousVersion)
			exitWithCode(ExitGeneral)
		}

		currentVersion := ts.ActiveVersion
		// Manager.Rollback publishes RolledBack (or RollbackFailed) on
		// the event bus; the telemetry subscriber translates that to
		// UpdateOutcomeRollback, and the notices subscriber writes a
		// "rolled back to V" notice. No direct calls needed here.
		ctx := installevents.WithSource(globalCtx, installevents.SourceManual)
		if err := mgr.Rollback(ctx, toolName, ts.PreviousVersion); err != nil {
			fmt.Fprintf(os.Stderr, "Error rolling back %s: %v\n", toolName, err)
			exitWithCode(ExitGeneral)
		}

		printInfof("Rolled back %s from %s to %s\n", toolName, currentVersion, ts.PreviousVersion)
		printInfo("Note: auto-update still applies a newer version when there is one.")
		printInfo("To permanently pin a version, use: tsuku install " + toolName + "@" + ts.PreviousVersion)
	},
}

func init() {
	rootCmd.AddCommand(rollbackCmd)
}
