package updates

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/tsukumogami/tsuku/internal/config"
	"github.com/tsukumogami/tsuku/internal/install"
	"github.com/tsukumogami/tsuku/internal/notices"
	"github.com/tsukumogami/tsuku/internal/recipe"
	"github.com/tsukumogami/tsuku/internal/toolsource"
	"github.com/tsukumogami/tsuku/internal/userconfig"
)

// requiring is a recipe that needs nothing but a command of the system. Its
// source is that command, so two of them are two sources, and no lookup needs
// a network.
func requiring(command string) *recipe.Recipe {
	return &recipe.Recipe{Steps: []recipe.Step{
		{Action: "require_command", Params: map[string]any{"command": command}},
	}}
}

// movedHome has two tools installed from a command "old". state may leave out
// fields that later versions added.
func movedHome(t *testing.T) (*config.Config, *userconfig.Config) {
	t.Helper()
	dir := t.TempDir()
	const tool = `{"active_version":"1.0.0","is_explicit":true,"versions":{"1.0.0":{"requested":"","plan":` +
		`{"version":"1.0.0","steps":[{"action":"require_command","params":{"command":"old"}}]}}}}`
	state := `{"installed":{"moved":` + tool + `,"other":` + tool + `}}`
	if err := os.WriteFile(filepath.Join(dir, "state.json"), []byte(state), 0644); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"moved", "other"} {
		if err := os.MkdirAll(filepath.Join(dir, "tools", name+"-1.0.0"), 0755); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("TSUKU_AUTO_UPDATE", "")
	t.Setenv("TSUKU_NO_UPDATE_CHECK", "")
	t.Setenv("CI", "")
	return &config.Config{HomeDir: dir, ToolsDir: filepath.Join(dir, "tools")}, userconfig.DefaultConfig()
}

// check runs one background check with the given recipe for the moved tool,
// and returns its cache entry.
func check(t *testing.T, cfg *config.Config, userCfg *userconfig.Config, moved *recipe.Recipe) *UpdateCheckEntry {
	t.Helper()
	cacheDir := CacheDir(cfg.HomeDir)
	_ = os.RemoveAll(cacheDir)
	loader := &testRecipeLoader{recipes: map[string]*recipe.Recipe{"moved": moved, "other": requiring("old")}}
	if err := RunUpdateCheck(context.Background(), cfg, userCfg, loader, nil); err != nil {
		t.Fatal(err)
	}
	entry, err := ReadEntry(cacheDir, "moved")
	if err != nil || entry == nil {
		t.Fatalf("ReadEntry() = %v, %v", entry, err)
	}
	return entry
}

func TestRunUpdateCheck_TellsASourceChangeOnce(t *testing.T) {
	cfg, userCfg := movedHome(t)
	dir := notices.NoticesDir(cfg.HomeDir)
	told := func() bool {
		n, _ := notices.ReadNotice(dir, notices.SourceNoticePrefix+"moved")
		return n != nil && n.Kind == notices.KindSourceChanged
	}

	entry := check(t, cfg, userCfg, requiring("new"))
	if !entry.HeldBack || entry.Error != "" || IsPendingEntry(entry) {
		t.Errorf("entry = %+v, want one that is held back and no failure", entry)
	}
	if !told() {
		t.Fatal("the change wasn't told")
	}
	if n, _ := notices.ReadNotice(dir, notices.SourceNoticePrefix+"other"); n != nil {
		t.Error("a tool with an unchanged source got a notice")
	}

	// The same change again, after the person has read the notice.
	_ = notices.RemoveNotice(dir, notices.SourceNoticePrefix+"moved")
	check(t, cfg, userCfg, requiring("new"))
	if told() {
		t.Error("the same change was told a second time")
	}

	// Another change is told again.
	check(t, cfg, userCfg, requiring("third"))
	if !told() {
		t.Error("another change wasn't told")
	}

	// The recipe goes back to the recorded source.
	if entry := check(t, cfg, userCfg, requiring("old")); entry.HeldBack {
		t.Error("still held back although the source is the recorded one")
	}
	if told() {
		t.Error("the notice stayed after the source came back")
	}
	check(t, cfg, userCfg, requiring("third"))
	if !told() {
		t.Error("the change wasn't told anew after it came back")
	}
}

// An entry written before the source changed is stopped by the install. The
// other tools are still updated, and nothing is rolled back.
func TestMaybeAutoApply_HeldUpdate(t *testing.T) {
	cfg, userCfg := movedHome(t)
	cacheDir := CacheDir(cfg.HomeDir)
	if err := os.MkdirAll(cacheDir, 0755); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"moved", "other"} {
		if err := WriteEntry(cacheDir, &UpdateCheckEntry{
			Tool: name, ActiveVersion: "1.0.0", LatestWithinPin: "2.0.0", LatestOverall: "2.0.0",
			CheckedAt: time.Now(), ExpiresAt: time.Now().Add(time.Hour),
		}); err != nil {
			t.Fatal(err)
		}
	}

	var installed []string
	results := MaybeAutoApply(cfg, userCfg, nil, func(tool, version, _ string) error {
		if tool == "moved" {
			state, err := install.New(cfg).GetToolState(tool)
			if err != nil {
				return err
			}
			return toolsource.Check(context.Background(), tool, state, requiring("new"), "")
		}
		installed = append(installed, tool)
		return nil
	}, nil)

	if len(installed) != 1 || installed[0] != "other" {
		t.Errorf("installed = %v, want the other tool", installed)
	}
	if len(results) != 1 || results[0].Tool != "other" {
		t.Errorf("results = %+v, want one for the other tool", results)
	}
	n, _ := notices.ReadNotice(notices.NoticesDir(cfg.HomeDir), notices.SourceNoticePrefix+"moved")
	if n == nil || n.Kind != notices.KindSourceChanged || n.Error != "" {
		t.Errorf("notice = %+v, want one about the source", n)
	}
	if n, _ := notices.ReadNotice(notices.NoticesDir(cfg.HomeDir), "moved"); n != nil {
		t.Errorf("notice = %+v, want none about a failure", n)
	}
	if entry, _ := ReadEntry(cacheDir, "moved"); entry != nil {
		t.Error("the entry stayed, so every run would try again")
	}
}

func TestDisplayNotifications_SourceChange(t *testing.T) {
	cfg, userCfg := movedHome(t)
	check(t, cfg, userCfg, requiring("new"))
	off := false
	userCfg.Updates.AutoApply = &off
	clearSuppressEnv(t)
	mockTTY(t, true)

	output := string(captureStderr(t, func() { DisplayNotifications(cfg, userCfg, false, nil) }))
	for _, want := range []string{
		"moved now comes from a different source and wasn't updated.",
		"installed: 1.0.0 from this system (old)",
		"To switch, run: tsuku install moved",
	} {
		if !strings.Contains(output, want) {
			t.Errorf("output lacks %q:\n%s", want, output)
		}
	}
	if strings.Contains(output, "available") || strings.Contains(output, "failed") {
		t.Errorf("a held update is offered or reported as failed:\n%s", output)
	}

	// Shown once.
	if again := captureStderr(t, func() { DisplayNotifications(cfg, userCfg, false, nil) }); bytes.Contains(again, []byte("different source")) {
		t.Errorf("the notice was shown a second time:\n%s", again)
	}
}

// Older versions of tsuku read the same state file, and a file they wrote lacks
// the field.
func TestReportedSourceChange_IsOptional(t *testing.T) {
	var ts install.ToolState
	if err := json.Unmarshal([]byte(`{"active_version":"1.0.0"}`), &ts); err != nil || ts.ReportedSourceChange != "" {
		t.Errorf("a state without the field: %+v, %v", ts, err)
	}
	data, err := json.Marshal(ts)
	if err != nil || strings.Contains(string(data), "reported_source_change") {
		t.Errorf("an empty field is written: %s, %v", data, err)
	}
}

// A tool whose source can't be told is held back only when there is a version
// to decide about.
func TestCheckTool_UnknownSource(t *testing.T) {
	state := &install.State{Installed: map[string]install.ToolState{"moved": {
		ActiveVersion: "1.0.0",
		// A stored plan that says nothing.
		Versions: map[string]install.VersionState{"1.0.0": {Plan: &install.Plan{}}},
	}}}
	for latest, want := range map[string]bool{"": false, "1.0.0": false, "2.0.0": true} {
		entry := &UpdateCheckEntry{Tool: "moved", ActiveVersion: "1.0.0", LatestWithinPin: latest, recipe: requiring("new")}
		compareSource(entry, state)
		if entry.HeldBack != want {
			t.Errorf("latest %q: held back = %v, want %v", latest, entry.HeldBack, want)
		}
	}
}
