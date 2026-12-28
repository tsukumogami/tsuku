package main

import (
	"testing"

	"github.com/tsukumogami/tsuku/internal/install"
	"github.com/tsukumogami/tsuku/internal/notices"
)

// A notice goes with the version it's about.
func TestRemove_ForgetsTheFailure(t *testing.T) {
	for name, tc := range map[string]struct {
		arg       string
		attempted string // the version the notice is about
		only      bool   // 2.0.0 is the only version
		stays     bool
	}{
		"only version by name":        {arg: "madeup@2.0.0", attempted: "2.0.0", only: true},
		"only version, other failed":  {arg: "madeup@2.0.0", attempted: "3.0.0", only: true},
		"all versions":                {arg: "madeup", attempted: "3.0.0"},
		"the version that failed":     {arg: "madeup@2.0.0", attempted: "2.0.0"},
		"another version than failed": {arg: "madeup@2.0.0", attempted: "3.0.0", stays: true},
	} {
		t.Run(name, func(t *testing.T) {
			b := newBgUpdate(t)
			b.setToolState(func(ts *install.ToolState) {
				ts.Versions["2.0.0"] = install.VersionState{Binaries: []string{"bin/" + bgTool}}
				ts.ActiveVersion = "2.0.0"
				if tc.only {
					delete(ts.Versions, "1.0.0")
				}
			})
			err := notices.WriteNotice(notices.NoticesDir(b.cfg.HomeDir), &notices.Notice{
				Tool: bgTool, AttemptedVersion: tc.attempted, Verb: notices.VerbUpdate, Error: "wrong library",
			})
			if err != nil {
				t.Fatal(err)
			}

			got := runCommandOutcome(t, func() error {
				removeCmd.Run(removeCmd, []string{tc.arg})
				return nil
			})
			if got.exited {
				t.Fatalf("remove ended with exit code %d: %s", got.exit, got.stderr)
			}
			if n := b.notice(bgTool); (n != nil) != tc.stays {
				t.Errorf("notice after the removal = %+v, want it to stay: %v", n, tc.stays)
			}
		})
	}
}
