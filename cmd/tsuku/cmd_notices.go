package main

import (
	"fmt"
	"os"
	"strings"

	"github.com/spf13/cobra"
	"github.com/tsukumogami/tsuku/internal/config"
	"github.com/tsukumogami/tsuku/internal/notices"
)

var noticesCmd = &cobra.Command{
	Use:   "notices",
	Short: "Show recent update notices",
	Long: `Display recent auto-update results.

Shows tool name, attempted version, error message (if any), and timestamp for
each update result, followed by any warnings the update gave. Failure notices
persist until the tool is successfully updated.
Success notices are shown once and cleared after viewing. A tool that wasn't
updated because its recipe installs from another source now is listed with both
sources and the command to switch.`,
	Args: cobra.NoArgs,
	Run: func(cmd *cobra.Command, args []string) {
		cfg, err := config.DefaultConfig()
		if err != nil {
			fmt.Fprintf(os.Stderr, "Error loading config: %v\n", err)
			exitWithCode(ExitGeneral)
		}

		noticesDir := notices.NoticesDir(cfg.HomeDir)
		all, err := notices.ReadAllNotices(noticesDir)
		if err != nil {
			fmt.Fprintf(os.Stderr, "Error reading notices: %v\n", err)
			exitWithCode(ExitGeneral)
		}

		if len(all) == 0 {
			printInfo("No update notices.")
			return
		}

		// Tools that wait for a decision have their own text. They are neither
		// failed updates nor successful ones, and they stay until the source
		// is settled.
		all, undecided := splitSourceChanges(all)
		for i, n := range undecided {
			if i > 0 {
				fmt.Println()
			}
			fmt.Println(strings.Join(n.Messages, "\n"))
		}
		if len(all) == 0 {
			return
		}
		if len(undecided) > 0 {
			fmt.Println()
		}

		fmt.Printf("%-15s  %-15s  %-30s  %s\n", "TOOL", "VERSION", "ERROR", "TIMESTAMP")
		var failures, successes int
		for _, n := range all {
			errMsg := n.Error
			if len(errMsg) > 30 {
				errMsg = errMsg[:27] + "..."
			}
			fmt.Printf("%-15s  %-15s  %-30s  %s\n",
				n.Tool,
				n.AttemptedVersion,
				errMsg,
				n.Timestamp.Format("2006-01-02 15:04:05"),
			)
			if errMsg != n.Error {
				fmt.Printf("  Error: %s\n", n.Error)
			}
			if n.ActiveVersion != "" {
				fmt.Printf("  Active version: %s\n", n.ActiveVersion)
			}
			for _, msg := range n.MessageLines() {
				fmt.Printf("  Warning: %s\n", msg)
			}
			switch {
			case n.Error != "":
				failures++
			case n.AttemptedVersion != "":
				// Without a version the notice holds only warnings.
				successes++
			}
		}

		switch {
		case failures > 0 && successes > 0:
			printInfof("\n%d failure(s), %d success(es). Failed updates were auto-rolled back. Success entries cleared after viewing.\n", failures, successes)
		case failures > 0:
			printInfof("\n%d failure(s). Failed updates were auto-rolled back.\n", failures)
		case successes > 0:
			printInfof("\n%d success(es). Cleared after viewing.\n", successes)
		}

		// Success notices are shown once; delete them after display.
		for _, n := range all {
			if n.Error == "" {
				_ = notices.RemoveNotice(noticesDir, n.Tool)
			}
		}
	},
}

// splitSourceChanges takes the notices about changed sources out of the rest.
func splitSourceChanges(all []notices.Notice) (rest, changed []notices.Notice) {
	for _, n := range all {
		if n.Kind == notices.KindSourceChanged {
			changed = append(changed, n)
		} else {
			rest = append(rest, n)
		}
	}
	return rest, changed
}

func init() {
	rootCmd.AddCommand(noticesCmd)
}
