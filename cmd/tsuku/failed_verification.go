package main

import (
	"context"
	"fmt"
	"time"

	"github.com/tsukumogami/tsuku/internal/install"
)

// failedVerification is the error of an installation whose new version failed
// its verification. A stored notice may cut off the end of a long text, so the
// text begins with what became of the version. The verification's own error
// comes next, and why going back failed comes last.
type failedVerification struct {
	tool, version string
	canceled      bool // the run was canceled, which says nothing about the version
	after         install.StepBackResult
	stepBackErr   error // why going back failed
	err           error
}

// cancelGrace is how long a failed verification waits for a cancellation that
// is still on its way.
var cancelGrace = 100 * time.Millisecond

// canceledMeanwhile reports whether ctx is canceled, now or within cancelGrace.
// Ctrl-C in a terminal reaches the verification command and tsuku at the same
// time, so the command can end before tsuku's signal handler has canceled ctx.
func canceledMeanwhile(ctx context.Context) bool {
	select {
	case <-ctx.Done():
		return true
	case <-time.After(cancelGrace):
		return ctx.Err() != nil
	}
}

// stepBackFrom goes back to the version before the one that failed its
// verification, and returns the error to report.
func stepBackFrom(snapshot *install.ToolSnapshot, tool, version string, canceled bool, err error) error {
	after, stepBackErr := snapshot.StepBack(version)
	return &failedVerification{
		tool: tool, version: version, canceled: canceled, after: after, stepBackErr: stepBackErr, err: err,
	}
}

func (e *failedVerification) Error() string {
	remove := fmt.Sprintf("'tsuku remove %s@%s' removes it", e.tool, e.version)
	outcome, and := fmt.Sprintf("%s %s failed its verification", e.tool, e.version), " and"
	if e.canceled {
		outcome, and = fmt.Sprintf("%s %s couldn't be verified because the run was canceled", e.tool, e.version), ", and"
	}
	switch {
	case e.stepBackErr != nil && e.after.Active == "":
		outcome += "; tsuku couldn't go back, and no version is active now"
	case e.stepBackErr != nil:
		outcome += fmt.Sprintf("; tsuku couldn't go back, and %s is active now", e.after.Active)
		if e.after.CanRollBack {
			outcome += fmt.Sprintf(" ('tsuku rollback %s' switches back)", e.tool)
		}
	case e.after.Removed:
		outcome += fmt.Sprintf("%s was removed; %s is active again", and, e.after.Active)
	case e.after.InUse:
		outcome += fmt.Sprintf("; %s is active again and %s stays installed, because another tool seems to use it",
			e.after.Active, e.version)
	case e.after.Active != e.version:
		outcome += fmt.Sprintf("; %s is active again and %s is still installed (%s)", e.after.Active, e.version, remove)
	default:
		outcome += fmt.Sprintf("%s is still installed and active (%s)", and, remove)
	}
	outcome += ": " + e.err.Error()
	if e.stepBackErr != nil {
		outcome += fmt.Sprintf(" (going back failed: %v)", e.stepBackErr)
	}
	return outcome
}

func (e *failedVerification) Unwrap() error { return e.err }
