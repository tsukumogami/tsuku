package main

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/tsukumogami/tsuku/internal/config"
	"github.com/tsukumogami/tsuku/internal/installevents"
	"github.com/tsukumogami/tsuku/internal/notices"
)

// The manager reports a success before the new version is verified. Another
// command can run in between, and must not find it.
func TestApplyUpdates_NoSuccessBeforeTheVerification(t *testing.T) {
	for _, verdict := range []string{"true", "false"} {
		t.Run(verdict, func(t *testing.T) {
			b := newBgUpdate(t)
			notice := filepath.Join(notices.NoticesDir(b.cfg.HomeDir), bgTool+".json")
			ran := filepath.Join(b.cfg.HomeDir, "verified")
			early := filepath.Join(b.cfg.HomeDir, "early.json")
			b.run(goodStep, "touch "+ran+"; test -e "+notice+" && cp "+notice+" "+early+"; "+verdict)

			if _, err := os.Stat(ran); err != nil {
				t.Fatalf("the verify command didn't run: %v", err)
			}
			if data, err := os.ReadFile(early); err == nil {
				t.Errorf("there was a notice during the verification:\n%s", data)
			}
			if failed := b.stored().Error != ""; failed != (verdict == "false") {
				t.Errorf("stored notice = %+v after a verification that ends with %q", b.stored(), verdict)
			}
		})
	}
}

// A failed verification counts on from the failures before it.
func TestApplyUpdates_FailedVerificationIsCountedOn(t *testing.T) {
	b := newBgUpdate(t)
	b.run("exit 3", "true")
	b.run(goodStep, "false")
	if n := b.stored(); n.ConsecutiveFailures != 2 {
		t.Errorf("stored notice = %+v, want 2 failures", n)
	}
}

// Only the tool's own success waits for the end of its installation. What else
// happens on the way, such as the installation of a dependency, is passed on at
// once.
func TestNewInstallBus_HoldsOnlyTheToolsOwnSuccess(t *testing.T) {
	const dep = "dep"
	for _, tc := range []struct {
		name   string
		source installevents.Source
		err    error
		end    bool
	}{
		{"background success", installevents.SourceAuto, nil, true},
		{"background failure", installevents.SourceAuto, errors.New("verification failed"), false},
		{"foreground success", installevents.SourceProjectAuto, nil, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := &config.Config{HomeDir: t.TempDir()}
			stored := func(tool string) bool {
				n, err := notices.ReadNotice(notices.NoticesDir(cfg.HomeDir), tool)
				if err != nil {
					t.Fatal(err)
				}
				return n != nil
			}
			bus, finish := newInstallBus(installevents.WithSource(context.Background(), tc.source), cfg, nil, bgTool)
			for _, tool := range []string{dep, bgTool} {
				bus.Publish(installevents.Installed{Tool: tool, Version: "1.0.0", Source: tc.source, Timestamp: time.Now()})
			}
			if !stored(dep) {
				t.Error("the dependency's success was held")
			}
			if stored(bgTool) {
				t.Error("the tool's success was passed on before the end")
			}
			if err := finish(tc.err); !errors.Is(err, tc.err) {
				t.Errorf("finish(%v) = %v", tc.err, err)
			}
			if got := stored(bgTool); got != tc.end {
				t.Errorf("at the end: tool's notice stored = %v, want %v", got, tc.end)
			}
		})
	}
}
