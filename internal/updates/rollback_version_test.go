package updates

import (
	"os"
	"testing"
	"time"

	"github.com/tsukumogami/tsuku/internal/install"
)

// Another command can change the version to roll back to while the update runs.
// The cleanup has to go by what the state says then, not by what was active
// before the update.
func TestRollbackVersion_IsReadWhenOldVersionsAreDeleted(t *testing.T) {
	cfg, userCfg := setupBackgroundApplyTest(t, "aged")
	mgr := install.New(cfg)
	installFixture(t, mgr, cfg, "aged", "1.0.0", "0.8.0", "0.9.0", "1.0.0")

	results := MaybeAutoApply(cfg, userCfg, nil, func(tool, version, _ string) error {
		installFixture(t, mgr, cfg, tool, version, "0.8.0", "0.9.0", "1.0.0", version)
		long := time.Now().Add(-365 * 24 * time.Hour)
		for _, v := range []string{"0.8.0", "0.9.0", "1.0.0"} {
			if err := os.Chtimes(cfg.ToolDir(tool, v), long, long); err != nil {
				return err
			}
		}
		// 0.9.0 was activated just before the new version.
		return mgr.GetState().UpdateTool(tool, func(ts *install.ToolState) { ts.PreviousVersion = "0.9.0" })
	}, nil)
	if len(results) != 1 || results[0].Err != nil {
		t.Fatalf("results = %+v, want one successful update", results)
	}

	ts, err := mgr.GetState().GetToolState("aged")
	if err != nil || ts == nil {
		t.Fatalf("GetToolState() = %v, %v", ts, err)
	}
	if ts.PreviousVersion != "0.9.0" {
		t.Errorf("the state names %q as the version to roll back to, want 0.9.0", ts.PreviousVersion)
	}
	if _, ok := ts.Versions["0.9.0"]; !ok {
		t.Error("0.9.0 is gone from the state")
	}
	if _, err := os.Stat(cfg.ToolDir("aged", "0.9.0")); err != nil {
		t.Errorf("the folder of 0.9.0 was deleted, and that's the version to roll back to: %v", err)
	}
	if _, err := os.Stat(cfg.ToolDir("aged", "0.8.0")); !os.IsNotExist(err) {
		t.Errorf("0.8.0 is past the retention period and should be deleted: %v", err)
	}
}
