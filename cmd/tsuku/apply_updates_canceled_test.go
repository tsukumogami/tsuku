package main

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/tsukumogami/tsuku/internal/install"
	"github.com/tsukumogami/tsuku/internal/installevents"
	"github.com/tsukumogami/tsuku/internal/notices"
	"github.com/tsukumogami/tsuku/internal/recipe"
	"github.com/tsukumogami/tsuku/internal/updates"
)

// addPending makes version 1.0.0 of another tool active, with an update to
// 2.0.0 waiting that runs the given step.
func (b *bgUpdate) addPending(tool, step string) {
	b.t.Helper()
	bin := filepath.Join(b.cfg.ToolDir(tool, "1.0.0"), "bin")
	if err := os.MkdirAll(bin, 0o755); err != nil {
		b.t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(bin, tool), []byte("#!/bin/sh\n"), 0o755); err != nil {
		b.t.Fatal(err)
	}
	err := install.New(b.cfg).GetState().UpdateTool(tool, func(ts *install.ToolState) {
		ts.ActiveVersion = "1.0.0"
		ts.Versions = map[string]install.VersionState{"1.0.0": {Binaries: []string{"bin/" + tool}}}
	})
	if err != nil {
		b.t.Fatal(err)
	}
	b.setStep(tool, step)
	cacheDir := updates.CacheDir(b.cfg.HomeDir)
	if err := os.MkdirAll(cacheDir, 0o755); err != nil {
		b.t.Fatal(err)
	}
	err = updates.WriteEntry(cacheDir, &updates.UpdateCheckEntry{
		Tool:            tool,
		ActiveVersion:   "1.0.0",
		LatestWithinPin: "2.0.0",
		CheckedAt:       time.Now(),
		ExpiresAt:       time.Now().Add(time.Hour),
	})
	if err != nil {
		b.t.Fatal(err)
	}
}

func (b *bgUpdate) setStep(tool, step string) {
	loader.CacheRecipe(tool, &recipe.Recipe{
		Metadata: recipe.MetadataSection{Name: tool, Binaries: []string{"bin/" + tool}},
		Version:  bgSource,
		Steps:    []recipe.Step{{Action: "run_command", Params: map[string]any{"command": step}}},
		Verify:   &recipe.VerifySection{Command: "true"},
	})
}

func (b *bgUpdate) notice(tool string) *notices.Notice {
	b.t.Helper()
	n, err := notices.ReadNotice(notices.NoticesDir(b.cfg.HomeDir), tool)
	if err != nil {
		b.t.Fatal(err)
	}
	return n
}

func (b *bgUpdate) waiting(tool string) bool {
	b.t.Helper()
	e, err := updates.ReadEntry(updates.CacheDir(b.cfg.HomeDir), tool)
	if err != nil {
		b.t.Fatal(err)
	}
	return e != nil
}

func (b *bgUpdate) active(tool string) string {
	b.t.Helper()
	ts, err := install.New(b.cfg).GetState().GetToolState(tool)
	if err != nil || ts == nil {
		b.t.Fatalf("state of %s: %+v, %v", tool, ts, err)
	}
	return ts.ActiveVersion
}

func (b *bgUpdate) applyUpdates() {
	b.t.Helper()
	if got := runCommandOutcome(b.t, func() error { return applyUpdatesCmd.RunE(applyUpdatesCmd, nil) }); got.err != nil {
		b.t.Fatalf("apply-updates: %v", got.err)
	}
}

// stepFor is goodStep for another tool than bgTool.
func stepFor(tool string) string { return strings.ReplaceAll(goodStep, bgTool, tool) }

// The run is canceled while the third of five tools is being installed. A
// cancellation says nothing about a tool, so the third one and those after it
// are left as they were, and the next run updates them.
func TestApplyUpdates_CanceledRunLeavesTheRestWaiting(t *testing.T) {
	b := newBgUpdate(t)
	const fails, works, interrupted, waits, failedBefore = "a-fails", "b-works", "c-interrupted", "d-waits", "e-failed-before"
	started := filepath.Join(b.cfg.HomeDir, "started")
	b.addPending(fails, "exit 3")
	b.addPending(works, stepFor(works))
	b.addPending(interrupted, "touch "+started+" && exec sleep 60")
	b.addPending(waits, stepFor(waits))
	b.addPending(failedBefore, stepFor(failedBefore))
	err := notices.WriteNotice(notices.NoticesDir(b.cfg.HomeDir), &notices.Notice{
		Tool: failedBefore, AttemptedVersion: "1.5.0", Error: "no such asset", ConsecutiveFailures: 2,
	})
	if err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithCancel(globalCtx)
	defer cancel()
	globalCtx = ctx
	go func() {
		for ctx.Err() == nil {
			if _, err := os.Stat(started); err == nil {
				cancel()
			}
			time.Sleep(10 * time.Millisecond)
		}
	}()
	b.applyUpdates()
	if _, err := os.Stat(started); err != nil {
		t.Fatalf("the update to interrupt never started: %v", err)
	}

	for _, tool := range []string{interrupted, waits} {
		if n := b.notice(tool); n != nil {
			t.Errorf("the run was canceled and %s gets a failure notice: %+v", tool, n)
		}
	}
	if n := b.notice(failedBefore); n == nil || n.AttemptedVersion != "1.5.0" || n.ConsecutiveFailures != 2 || len(n.Messages) != 0 {
		t.Errorf("the notice from before the canceled run changed: %+v", n)
	}
	for _, tool := range []string{interrupted, waits, failedBefore} {
		if !b.waiting(tool) {
			t.Errorf("the entry of %s is gone, so the next run doesn't try it again", tool)
		}
		if v := b.active(tool); v != "1.0.0" {
			t.Errorf("%s %s is active after the canceled run, want 1.0.0", tool, v)
		}
	}
	if n := b.notice(fails); n == nil || !strings.Contains(n.Error, "exit status 3") || n.ConsecutiveFailures != 1 {
		t.Errorf("the failure before the cancellation is stored as %+v", n)
	}
	if n := b.notice(works); n == nil || n.Error != "" {
		t.Errorf("the success before the cancellation is stored as %+v", n)
	}
	for _, tool := range []string{fails, works} {
		if b.waiting(tool) {
			t.Errorf("%s was tried before the cancellation and still waits", tool)
		}
	}

	globalCtx = lifecycleCtx()
	b.setStep(interrupted, stepFor(interrupted))
	b.applyUpdates()
	for _, tool := range []string{interrupted, waits, failedBefore} {
		if n := b.notice(tool); n == nil || n.Error != "" || b.active(tool) != "2.0.0" {
			t.Errorf("the next run didn't update %s: notice %+v, active %s", tool, n, b.active(tool))
		}
	}
}

// install.Manager and its dependencies report failures of their own, also when
// it was the cancellation that ended them.
func TestNewInstallBus_CanceledRunStoresNoFailure(t *testing.T) {
	failures := map[string]installevents.Event{
		bgTool:       installevents.UpdateFailed{Tool: bgTool, AttemptedVersion: "2.0.0", Err: context.Canceled, Source: installevents.SourceAuto, Timestamp: time.Now()},
		"dep":        installevents.InstallFailed{Tool: "dep", AttemptedVersion: "2.0.0", Err: context.Canceled, Source: installevents.SourceAuto, Timestamp: time.Now()},
		"lib--thing": installevents.LibraryInstallFailed{Library: "thing", AttemptedVersion: "2.0.0", Err: context.Canceled, Source: installevents.SourceAuto, Timestamp: time.Now()},
	}
	for _, canceled := range []bool{false, true} {
		b := newBgUpdate(t)
		ctx, cancel := context.WithCancel(installevents.WithSource(context.Background(), installevents.SourceAuto))
		defer cancel()
		bus, finish := newInstallBus(ctx, b.cfg, nil, bgTool)
		if canceled {
			cancel()
		}
		for name, event := range failures {
			bus.Publish(event)
			if stored := b.notice(name) != nil; stored == canceled {
				t.Errorf("canceled = %v: %T stored a notice = %v", canceled, event, stored)
			}
		}
		// What was installed all the same is still told.
		bus.Publish(installevents.Installed{Tool: "other", Version: "2.0.0", Source: installevents.SourceAuto, Timestamp: time.Now()})
		if b.notice("other") == nil {
			t.Errorf("canceled = %v: an installed dependency left no notice", canceled)
		}
		_ = finish(errors.New("canceled"))
	}
}
