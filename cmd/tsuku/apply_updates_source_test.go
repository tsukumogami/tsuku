package main

import (
	"strings"
	"testing"

	"github.com/tsukumogami/tsuku/internal/install"
	"github.com/tsukumogami/tsuku/internal/recipe"
)

// A stopped update is one that tsuku didn't make because the recipe installs
// from another source now. These tests run it and a failed update for the same
// tool, one after the other, before the user has seen either.

const (
	stoppedText = bgTool + " now comes from a different source and wasn't updated."
	failedText  = "Update failed: " + bgTool + " -> 2.0.0"
)

// fromCommand is a recipe whose source is a command of the system.
func fromCommand(source, step string) *recipe.Recipe {
	return &recipe.Recipe{
		Metadata: recipe.MetadataSection{Name: bgTool, Binaries: []string{"bin/" + bgTool}},
		Version:  bgSource,
		Steps: []recipe.Step{
			{Action: "require_command", Params: map[string]any{"command": source}},
			{Action: "run_command", Params: map[string]any{"command": step}},
		},
		Verify: &recipe.VerifySection{Command: "true"},
	}
}

// newSourcedUpdate is newBgUpdate with a version 1.0.0 that came from "sh".
func newSourcedUpdate(t *testing.T) *bgUpdate {
	t.Helper()
	b := newBgUpdate(t)
	err := install.New(b.cfg).GetState().UpdateTool(bgTool, func(ts *install.ToolState) {
		v := ts.Versions["1.0.0"]
		v.Plan = &install.Plan{Version: "1.0.0", Steps: []install.PlanStep{
			{Action: "require_command", Params: map[string]any{"command": "sh"}},
		}}
		ts.Versions["1.0.0"] = v
	})
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func (b *bgUpdate) stopped() { b.t.Helper(); b.runRecipe(fromCommand("ls", goodStep)) }
func (b *bgUpdate) failed()  { b.t.Helper(); b.runRecipe(fromCommand("sh", "exit 3")) }

func (b *bgUpdate) wantNone(where, got string, unwanted ...string) {
	b.t.Helper()
	for _, u := range unwanted {
		if strings.Contains(got, u) {
			b.t.Errorf("%s shows %q:\n%s", where, u, got)
		}
	}
}

func TestApplyUpdates_StoppedIsNeitherFailedNorApplied(t *testing.T) {
	b := newSourcedUpdate(t)
	b.stopped()

	next, list := b.nextCommand(), b.noticesCommand()
	b.wantAll("the next command", next, stoppedText, "installed: 1.0.0", "tsuku install "+bgTool)
	b.wantAll("tsuku notices", list, stoppedText)
	for where, got := range map[string]string{"the next command": next, "tsuku notices": list} {
		b.wantNone(where, got, "failed", "failure", "applied", "success", bgTool+" -> ", "updated to", "still active", "rolled back")
	}
	if again := b.nextCommand(); again != "" {
		t.Errorf("the message was shown a second time:\n%s", again)
	}
	b.wantAll("tsuku notices, run again", b.noticesCommand(), stoppedText)
}

func TestApplyUpdates_StoppedAndFailedBothStay(t *testing.T) {
	cases := []struct {
		name string
		runs func(*bgUpdate)
	}{
		{"failed, then stopped", func(b *bgUpdate) { b.failed(); b.stopped() }},
		{"stopped, then failed", func(b *bgUpdate) { b.stopped(); b.failed() }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			b := newSourcedUpdate(t)
			tc.runs(b)

			next, list := b.nextCommand(), b.noticesCommand()
			b.wantAll("the next command", next, stoppedText, failedText, "exit status 3", "1.0.0 is still active")
			b.wantAll("tsuku notices", list, stoppedText, "2.0.0", "exit status 3", "1 failure(s)")
			b.wantNone("the next command", next, "Background updates applied")
			b.wantNone("tsuku notices", list, "success")
			if n := b.stored(); n.Error == "" || n.ConsecutiveFailures != 1 {
				t.Errorf("stored notice = %+v, want one failure with its error", n)
			}
			if again := b.nextCommand(); again != "" {
				t.Errorf("a message was shown a second time:\n%s", again)
			}
		})
	}
}

// Once the tool is updated, neither message is true any more.
func TestApplyUpdates_SuccessSettlesBoth(t *testing.T) {
	b := newSourcedUpdate(t)
	b.failed()
	b.stopped()
	b.runRecipe(fromCommand("sh", goodStep))

	next := b.nextCommand()
	b.wantAll("the next command", next, "Background updates applied", bgTool+" -> 2.0.0")
	b.wantNone("the next command", next, stoppedText, failedText)
	b.wantNone("tsuku notices", b.noticesCommand(), stoppedText, "failure")
}
