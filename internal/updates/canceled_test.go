package updates

import (
	"fmt"
	"os"
	"testing"
	"time"

	"github.com/tsukumogami/tsuku/internal/install"
	"github.com/tsukumogami/tsuku/internal/installevents"
	"github.com/tsukumogami/tsuku/internal/notices"
	"github.com/tsukumogami/tsuku/internal/toolsource"
)

// Whatever else the error of a canceled install says, nothing is stored and the
// entry stays. The active version is the one the install left: only the install
// can bring an earlier one back with everything that belongs to it.
func TestMaybeAutoApply_CanceledInstall(t *testing.T) {
	for name, tc := range map[string]struct {
		install func(*install.Manager) InstallFunc
		active  string
	}{
		// The recipe couldn't be fetched any more, and another one with the
		// same name was compared.
		"source seems changed": {active: "1.0.0", install: func(*install.Manager) InstallFunc {
			return func(string, string, string) error {
				return fmt.Errorf("%w: %w", ErrCanceled, &toolsource.Held{Comparison: toolsource.Comparison{Verdict: toolsource.Changed, Tool: "moved"}})
			}
		}},
		"new version left active": {active: "2.0.0", install: func(mgr *install.Manager) InstallFunc {
			return func(tool, version, _ string) error {
				err := mgr.GetState().UpdateTool(tool, func(ts *install.ToolState) {
					ts.ActiveVersion = version
					ts.Versions[version] = install.VersionState{}
				})
				if err != nil {
					return err
				}
				return fmt.Errorf("%w: verification", ErrCanceled)
			}
		}},
	} {
		t.Run(name, func(t *testing.T) {
			cfg, userCfg := movedHome(t)
			cfg.CurrentDir = t.TempDir()
			cacheDir := CacheDir(cfg.HomeDir)
			if err := os.MkdirAll(cacheDir, 0755); err != nil {
				t.Fatal(err)
			}
			if err := WriteEntry(cacheDir, &UpdateCheckEntry{
				Tool: "moved", ActiveVersion: "1.0.0", LatestWithinPin: "2.0.0", LatestOverall: "2.0.0",
				CheckedAt: time.Now(), ExpiresAt: time.Now().Add(time.Hour),
			}); err != nil {
				t.Fatal(err)
			}
			mgr := install.New(cfg)
			bus := installevents.NewBus(nil)
			bus.Subscribe("notices", notices.NewSubscriber(notices.NoticesDir(cfg.HomeDir)))
			called := false
			installOnce := func(tool, version, constraint string) error {
				called = true
				return tc.install(mgr)(tool, version, constraint)
			}
			if results := MaybeAutoApply(cfg, userCfg, nil, installOnce, bus); len(results) != 0 {
				t.Errorf("results = %+v, want none", results)
			}
			if !called {
				t.Fatal("nothing was installed")
			}
			if stored, err := notices.ReadAllNotices(notices.NoticesDir(cfg.HomeDir)); err != nil || len(stored) != 0 {
				t.Errorf("notices = %+v, %v, want none", stored, err)
			}
			if entry, err := ReadEntry(cacheDir, "moved"); err != nil || entry == nil {
				t.Errorf("entry = %+v, %v, want it to stay", entry, err)
			}
			if ts, err := mgr.GetState().GetToolState("moved"); err != nil || ts.ActiveVersion != tc.active {
				t.Errorf("state = %+v, %v, want %s active", ts, err, tc.active)
			}
		})
	}
}
