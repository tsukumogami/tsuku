package main

import (
	"fmt"
	"io"
	"runtime"

	"github.com/tsukumogami/tsuku/internal/platform"
	"github.com/tsukumogami/tsuku/internal/recipe"
)

// installNotices collects the [metadata.notice] text of the tools a
// `tsuku install` invocation installed, so the command can print them after
// everything else it prints: the deferred PATH hint, the shell-integration tip
// and any warnings. A notice is the last thing the person reads.
//
// Only the command's own entry points create one and put it on installArgs.
// The dependency walk clears it on every sub-call, so a dependency's notice is
// never collected.
type installNotices struct {
	entries []installNotice
}

type installNotice struct {
	tool string
	text string
}

// noticeTarget returns the platform a notice's when clause is matched
// against. It is the host as detected, not --target-family: a notice talks
// about the machine the tool was just installed on. A var so tests can pin it.
var noticeTarget = func() recipe.Matchable {
	target, err := platform.DetectTarget()
	if err != nil {
		// Family detection failed; OS and architecture are still known.
		return platform.NewTarget(runtime.GOOS+"/"+runtime.GOARCH, "", platform.DetectLibc(), "")
	}
	return target
}

// add queues the recipe's notice for toolName when it has one that applies to
// this platform. Safe to call on a nil collector.
func (n *installNotices) add(toolName string, r *recipe.Recipe) {
	if n == nil || r == nil || r.Metadata.Notice == nil {
		return
	}
	if !r.Metadata.Notice.AppliesTo(noticeTarget()) {
		return
	}
	text := r.Metadata.Notice.DisplayText()
	if text == "" {
		return
	}
	n.entries = append(n.entries, installNotice{tool: toolName, text: text})
}

// printInstallNotices writes each queued notice under its own heading and
// empties the collector, so a second call prints nothing. Nothing is printed
// under --quiet.
func printInstallNotices(w io.Writer, n *installNotices) {
	if n == nil {
		return
	}
	entries := n.entries
	n.entries = nil
	if quietFlag {
		return
	}
	for _, e := range entries {
		fmt.Fprintf(w, "\nNotice from %s:\n%s\n", e.tool, e.text)
		installNoticePrinted = true
	}
}

// installNoticePrinted records that a notice was printed, so the root
// command's post-run update summary doesn't print after it.
var installNoticePrinted bool
