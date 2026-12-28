package main

import (
	"errors"
	"fmt"
	"io/fs"

	"github.com/tsukumogami/tsuku/internal/install"
)

// failedVerification is the error of an installation whose new version failed
// its verification. The text begins with what became of the version, because a
// stored notice may cut off the end of a long verification error.
type failedVerification struct {
	tool, version string
	after         install.StepBackResult
	stepBackErr   error // why going back failed
	err           error
}

// stepBackFrom goes back to the version before the one that failed its
// verification, and returns the error to report.
func stepBackFrom(snapshot *install.ToolSnapshot, tool, version string, err error) error {
	after, stepBackErr := snapshot.StepBack(version)
	return &failedVerification{tool: tool, version: version, after: after, stepBackErr: stepBackErr, err: err}
}

func (e *failedVerification) Error() string {
	remove := fmt.Sprintf("'tsuku remove %s@%s' removes it", e.tool, e.version)
	outcome := fmt.Sprintf("%s %s failed its verification", e.tool, e.version)
	switch {
	case e.stepBackErr != nil && e.after.Active == "":
		outcome += fmt.Sprintf("; no version is active now (tsuku couldn't go back: %v)", e.stepBackErr)
	// Rollback can't help if the old version's folder is gone.
	case e.stepBackErr != nil && e.after.Active == e.version && !errors.Is(e.stepBackErr, fs.ErrNotExist):
		outcome += fmt.Sprintf("; %s is active now, and 'tsuku rollback %s' switches back (tsuku couldn't go back: %v)",
			e.after.Active, e.tool, e.stepBackErr)
	case e.stepBackErr != nil:
		outcome += fmt.Sprintf("; %s is active now (tsuku couldn't go back: %v)", e.after.Active, e.stepBackErr)
	case e.after.Removed:
		outcome += fmt.Sprintf(" and was removed; %s is active again", e.after.Active)
	case e.after.InUse:
		outcome += fmt.Sprintf("; %s is active again and %s stays installed, because another tool seems to use it",
			e.after.Active, e.version)
	case e.after.Active != e.version:
		outcome += fmt.Sprintf("; %s is active again and %s is still installed (%s)", e.after.Active, e.version, remove)
	default:
		outcome += fmt.Sprintf(" and is still installed and active (%s)", remove)
	}
	return outcome + ": " + e.err.Error()
}

func (e *failedVerification) Unwrap() error { return e.err }
