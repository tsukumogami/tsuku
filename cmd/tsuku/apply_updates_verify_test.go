package main

import (
	"os"
	"path/filepath"
	"testing"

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
