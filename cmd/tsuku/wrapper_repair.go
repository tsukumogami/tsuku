package main

import (
	"fmt"
	"os"

	"github.com/tsukumogami/tsuku/internal/config"
	"github.com/tsukumogami/tsuku/internal/install"
	"github.com/tsukumogami/tsuku/internal/selfexec"
)

// repairWrappers updates the wrappers that an earlier version wrote. It is
// called from the root command's PersistentPreRun, whatever the update settings
// are. Cobra doesn't call that for tsuku on its own, for --help and --version,
// or for an unknown command or flag.
//
// The commands left out run without a terminal, where the message would be
// lost. The next ordinary command does the work.
func repairWrappers(command string) {
	switch command {
	case "check-updates", "apply-updates", "__complete", "__completeNoDesc":
		return
	}
	// A test binary must not touch the user's own $TSUKU_HOME.
	if _, ok := selfexec.Binary(); !ok {
		return
	}
	if cfg, err := config.DefaultConfig(); err == nil {
		repairAndReport(cfg)
	}
}

// repairAndReport prints to stderr, because shells evaluate the standard output
// of `tsuku hook-env` and `tsuku shellenv`.
func repairAndReport(cfg *config.Config) {
	switch count := install.RepairWrappers(cfg); count {
	case 0:
	case 1:
		_, _ = fmt.Fprint(os.Stderr, "tsuku: updated 1 tool wrapper written by an earlier version\n")
	default:
		_, _ = fmt.Fprintf(os.Stderr, "tsuku: updated %d tool wrappers written by an earlier version\n", count)
	}
}
