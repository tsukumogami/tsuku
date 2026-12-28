package updates

import (
	"time"

	"github.com/tsukumogami/tsuku/internal/install"
	"github.com/tsukumogami/tsuku/internal/log"
	"github.com/tsukumogami/tsuku/internal/notices"
	"github.com/tsukumogami/tsuku/internal/toolsource"
)

// reportSourceChange writes a notice for a tool that wasn't updated because its
// source changed. It does so once per change: state remembers which change was
// told, because the notice file itself is replaced by the tool's next one.
func reportSourceChange(mgr *install.Manager, noticesDir string, held *toolsource.Held) {
	noteSourceChange(mgr, noticesDir, held, false)
}

// TellSourceChange reports whether the caller still has to print a change of
// source. If so, it keeps a notice that 'tsuku notices' lists and that isn't
// shown again by itself.
func TellSourceChange(mgr *install.Manager, noticesDir string, held *toolsource.Held) bool {
	return noteSourceChange(mgr, noticesDir, held, true)
}

// noteSourceChange writes the notice, unless this change was told before. It
// returns whether the change is new.
func noteSourceChange(mgr *install.Manager, noticesDir string, held *toolsource.Held, shown bool) bool {
	ts, err := mgr.GetState().GetToolState(held.Tool)
	if err != nil || ts == nil {
		return true
	}
	if ts.ReportedSourceChange == held.Key() {
		// The background check may have found it first, with nothing shown yet.
		return shown && len(TakeUnseenSourceChange(noticesDir, held.Tool)) > 0
	}
	if err := notices.WriteNotice(noticesDir, &notices.Notice{
		Tool:             held.Tool,
		AttemptedVersion: held.Offered,
		Kind:             notices.KindSourceChanged,
		Messages:         held.Lines(),
		Timestamp:        time.Now(),
		Shown:            shown,
	}); err != nil {
		log.Default().Debug("source change: write notice", "tool", held.Tool, "error", err)
		return true
	}
	setReportedSourceChange(mgr, held.Tool, held.Key())
	return true
}

// TakeUnseenSourceChange returns the lines of a change of source that was noted
// in the background and hasn't been shown yet, and marks it as shown.
func TakeUnseenSourceChange(noticesDir, tool string) []string {
	n, err := notices.ReadNotice(noticesDir, tool)
	if err != nil || n == nil || n.Kind != notices.KindSourceChanged || n.Shown {
		return nil
	}
	_ = notices.MarkShown(noticesDir, tool)
	return n.Messages
}

// ClearSourceChange forgets a reported change once the recipe installs from the
// recorded source again, so that the same change is told anew if it comes back.
// A switch to a version that is still on disk forgets it too.
func ClearSourceChange(mgr *install.Manager, noticesDir string, tool string) {
	ts, err := mgr.GetState().GetToolState(tool)
	if err != nil || ts == nil || ts.ReportedSourceChange == "" {
		return
	}
	if n, _ := notices.ReadNotice(noticesDir, tool); n != nil && n.Kind == notices.KindSourceChanged {
		_ = notices.RemoveNotice(noticesDir, tool)
	}
	setReportedSourceChange(mgr, tool, "")
}

func setReportedSourceChange(mgr *install.Manager, tool, key string) {
	if err := mgr.GetState().UpdateTool(tool, func(ts *install.ToolState) {
		ts.ReportedSourceChange = key
	}); err != nil {
		log.Default().Debug("source change: update state", "tool", tool, "error", err)
	}
}
