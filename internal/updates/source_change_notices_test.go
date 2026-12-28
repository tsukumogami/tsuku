package updates

import (
	"strings"
	"testing"
	"time"

	"github.com/tsukumogami/tsuku/internal/notices"
)

// The background check finds a change of source while the notice of a failed
// update is still waiting. The user has to see both.
func TestRunUpdateCheck_SourceChangeKeepsAFailedUpdate(t *testing.T) {
	cfg, userCfg := movedHome(t)
	dir := notices.NoticesDir(cfg.HomeDir)
	if err := notices.WriteNotice(dir, &notices.Notice{
		Tool: "moved", AttemptedVersion: "2.0.0", ActiveVersion: "1.0.0", Error: "no such asset",
		Verb: notices.VerbUpdate, Kind: notices.KindAutoApplyResult, ConsecutiveFailures: 2, Timestamp: time.Now(),
	}); err != nil {
		t.Fatal(err)
	}

	check(t, cfg, userCfg, requiring("new"))
	clearSuppressEnv(t)
	mockTTY(t, true)
	output := string(captureStderr(t, func() { DisplayNotifications(cfg, userCfg, false, nil) }))
	for _, want := range []string{
		"Update failed: moved -> 2.0.0: no such asset",
		"moved now comes from a different source and wasn't updated.",
	} {
		if !strings.Contains(output, want) {
			t.Errorf("output lacks %q:\n%s", want, output)
		}
	}

	// The source comes back. That settles the change and not the failure.
	check(t, cfg, userCfg, requiring("old"))
	all, err := notices.ReadAllNotices(dir)
	if err != nil {
		t.Fatal(err)
	}
	var left []notices.Notice
	for _, n := range all {
		if strings.HasSuffix(n.Tool, "moved") {
			left = append(left, n)
		}
	}
	if len(left) != 1 || left[0].Error != "no such asset" || left[0].ConsecutiveFailures != 2 {
		t.Errorf("notices = %+v, want only the failed update", left)
	}
}

// The notice names the version the new source offers. That must not make it
// read as an update to this version.
func TestDisplayNotifications_StoppedUpdateWithAnOfferedVersion(t *testing.T) {
	cfg, userCfg := movedHome(t)
	const text = "moved now comes from a different source and wasn't updated."
	if err := notices.WriteNotice(notices.NoticesDir(cfg.HomeDir), &notices.Notice{
		Tool: notices.SourceNoticePrefix + "moved", AttemptedVersion: "6.0.0",
		Kind: notices.KindSourceChanged, Messages: []string{text}, Timestamp: time.Now(),
	}); err != nil {
		t.Fatal(err)
	}
	clearSuppressEnv(t)
	mockTTY(t, true)
	output := string(captureStderr(t, func() { DisplayNotifications(cfg, userCfg, false, nil) }))
	if strings.TrimSpace(output) != text {
		t.Errorf("output = %q, want only %q", output, text)
	}
}
