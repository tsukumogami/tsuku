package updates

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/tsukumogami/tsuku/internal/install"
)

// When the state can't be read before the update, nobody knows by then which
// version `tsuku rollback` goes back to. The cleanup afterwards reads it from
// the state, and has to keep that version.
func TestRollbackVersion_SurvivesAnUnreadableStateBeforeTheUpdate(t *testing.T) {
	cfg, userCfg := setupBackgroundApplyTest(t, "aged")
	mgr := install.New(cfg)
	installFixture(t, mgr, cfg, "aged", "1.0.0", "0.9.0", "1.0.0")

	statePath := filepath.Join(cfg.HomeDir, "state.json")
	readable, err := os.ReadFile(statePath)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(statePath, []byte("{"), 0644); err != nil {
		t.Fatal(err)
	}

	results := MaybeAutoApply(cfg, userCfg, nil, func(tool, version, _ string) error {
		if _, err := mgr.GetState().GetToolState(tool); err == nil {
			t.Error("the state could be read before the update")
		}
		// It can be read again by the time the install runs.
		if err := os.WriteFile(statePath, readable, 0644); err != nil {
			return err
		}
		installFixture(t, mgr, cfg, tool, version, "0.9.0", "1.0.0", version)
		long := time.Now().Add(-365 * 24 * time.Hour)
		for _, v := range []string{"0.9.0", "1.0.0"} {
			if err := os.Chtimes(cfg.ToolDir(tool, v), long, long); err != nil {
				return err
			}
		}
		// An installation records the version that was active before it.
		return mgr.GetState().UpdateTool(tool, func(ts *install.ToolState) { ts.PreviousVersion = "1.0.0" })
	}, nil)
	if len(results) != 1 || results[0].Err != nil {
		t.Fatalf("results = %+v, want one successful update", results)
	}

	ts, err := mgr.GetState().GetToolState("aged")
	if err != nil || ts == nil {
		t.Fatalf("GetToolState() = %v, %v", ts, err)
	}
	if ts.PreviousVersion != "1.0.0" {
		t.Errorf("the state names %q as the version to roll back to, want 1.0.0", ts.PreviousVersion)
	}
	if _, ok := ts.Versions["1.0.0"]; !ok {
		t.Error("1.0.0 is gone from the state")
	}
	if _, err := os.Stat(cfg.ToolDir("aged", "1.0.0")); err != nil {
		t.Errorf("the folder of 1.0.0 was deleted, and that's the version to roll back to: %v", err)
	}
	if _, err := os.Stat(cfg.ToolDir("aged", "0.9.0")); !os.IsNotExist(err) {
		t.Errorf("0.9.0 is past the retention period and should be deleted: %v", err)
	}
}
