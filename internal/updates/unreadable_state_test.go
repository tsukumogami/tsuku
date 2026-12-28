package updates

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/tsukumogami/tsuku/internal/install"
)

// The state is read before the update to learn which version `tsuku rollback`
// goes back to. When that read fails, no old version may be deleted, since it
// could be that one.
func TestMaybeAutoApply_UnreadableStateKeepsOldVersions(t *testing.T) {
	for name, tc := range map[string]struct {
		unreadable bool
		kept       []string
		deleted    []string
	}{
		"unreadable before the update": {unreadable: true, kept: []string{"0.9.0", "1.0.0", "1.1.0"}},
		"readable":                     {kept: []string{"1.0.0", "1.1.0"}, deleted: []string{"0.9.0"}},
	} {
		t.Run(name, func(t *testing.T) {
			cfg, userCfg := setupBackgroundApplyTest(t, "aged")
			mgr := install.New(cfg)
			installFixture(t, mgr, cfg, "aged", "1.0.0", "0.9.0", "1.0.0")
			old := time.Now().Add(-365 * 24 * time.Hour)
			for _, v := range []string{"0.9.0", "1.0.0"} {
				if err := os.Chtimes(cfg.ToolDir("aged", v), old, old); err != nil {
					t.Fatal(err)
				}
			}

			statePath := filepath.Join(cfg.HomeDir, "state.json")
			readable, err := os.ReadFile(statePath)
			if err != nil {
				t.Fatal(err)
			}
			if tc.unreadable {
				if err := os.WriteFile(statePath, []byte("{"), 0644); err != nil {
					t.Fatal(err)
				}
			}

			// The state can be read again by the time the install runs.
			results := MaybeAutoApply(cfg, userCfg, nil, func(tool, version, _ string) error {
				if err := os.WriteFile(statePath, readable, 0644); err != nil {
					return err
				}
				installFixture(t, mgr, cfg, tool, version, "0.9.0", "1.0.0", version)
				return os.Chtimes(cfg.ToolDir(tool, "1.0.0"), old, old)
			}, nil)
			if len(results) != 1 || results[0].Err != nil {
				t.Fatalf("results = %+v, want one successful update", results)
			}

			ts, err := mgr.GetState().GetToolState("aged")
			if err != nil || ts == nil {
				t.Fatalf("GetToolState() = %v, %v", ts, err)
			}
			for _, v := range tc.kept {
				if _, err := os.Stat(cfg.ToolDir("aged", v)); err != nil {
					t.Errorf("version %s was deleted (state can't be read before the update: %v)", v, tc.unreadable)
				}
				if _, ok := ts.Versions[v]; !ok {
					t.Errorf("version %s is gone from the state", v)
				}
			}
			for _, v := range tc.deleted {
				if _, err := os.Stat(cfg.ToolDir("aged", v)); !os.IsNotExist(err) {
					t.Errorf("version %s is past the retention period and should be deleted", v)
				}
			}
		})
	}
}
