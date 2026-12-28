package batch

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const queueFile = "../../data/queues/priority-queue.json"

func TestCheckName(t *testing.T) {
	fits := map[string][]string{
		"npm":       {"prettier", "@scope/tool", "lodash.merge", "a_b", strings.Repeat("a", 214)},
		"crates.io": {"ripgrep", "cargo-edit", "Inflector", "a_b"},
		"cargo":     {"ripgrep"},
		"rubygems":  {"rails", "Ascii85", "a.b_c-d"},
		"pypi":      {"black", "zope.interface", "Flask", "2to3"},
		"homebrew":  {"gtk+", "openssl@3", "7zip", "user/tap/tool"},
		"cpan":      {"Perl-Critic"},
		"other":     {"some-tool", "Tool_1.2"},
		"":          {"some-tool"},
	}
	for ecosystem, names := range fits {
		for _, name := range names {
			if err := CheckName(ecosystem, name); err != nil {
				t.Errorf("CheckName(%q, %q) = %v, want nil", ecosystem, name, err)
			}
		}
	}

	// An ecosystem without a pattern of its own is held to the general one.
	for _, ecosystem := range []string{"npm", "crates.io", "cargo", "rubygems", "pypi", "homebrew", "cpan", "other", ""} {
		for _, name := range []string{"", "two words", "-tool", ".tool", "a..b", "a/b", "tool\n", "tøøl", strings.Repeat("a", 215)} {
			if err := CheckName(ecosystem, name); err == nil {
				t.Errorf("CheckName(%q, %q) = nil, want an error", ecosystem, name)
			}
		}
	}

	unfit := map[string][]string{
		"npm":       {"@scope", "@scope/", "@a/b/c", "Prettier"},
		"crates.io": {"a.b", "1tool"},
		"cargo":     {"a.b"},
		"rubygems":  {"@scope/tool", "a+b"},
		"pypi":      {"tool-", "a+b"},
		"homebrew":  {"user/tool", "a/b/c/d", "Tool"},
		"other":     {"@scope/tool", "user/tap/tool"},
	}
	for ecosystem, names := range unfit {
		for _, name := range names {
			if err := CheckName(ecosystem, name); err == nil {
				t.Errorf("CheckName(%q, %q) = nil, want an error", ecosystem, name)
			}
		}
	}
}

func TestCheckSource(t *testing.T) {
	for _, source := range []string{
		"homebrew:openssl@3", "npm:@scope/tool", "crates.io:bindgen-cli", "github:user/repo.js", "github:user/.github",
		"go:example.com/user/module/cmd/tool", "other:some-tool",
	} {
		if err := CheckSource(source); err != nil {
			t.Errorf("CheckSource(%q) = %v, want nil", source, err)
		}
	}
	for _, source := range []string{
		"", "tool", ":tool", "npm:", "two words:tool", "crates.io:two words", "other:two words",
		"github:user", "github:user/repo/more", "github:user/two words", "go:module", "go:example.com//module",
	} {
		if err := CheckSource(source); err == nil {
			t.Errorf("CheckSource(%q) = nil, want an error", source)
		}
	}
}

func TestCheckNames_NameFromAnotherRegistryThanTheSource(t *testing.T) {
	entry := QueueEntry{Name: "@scope/tool", Source: "github:user/tool"}
	if err := entry.CheckNames(); err != nil {
		t.Errorf("CheckNames() = %v, want nil", err)
	}
	entry = QueueEntry{Name: "tool", Source: "npm:two words"}
	if err := entry.CheckNames(); err == nil {
		t.Error("CheckNames() = nil for a source that doesn't fit, want an error")
	}
	entry = QueueEntry{Name: "two words", Source: "npm:tool"}
	if err := entry.CheckNames(); err == nil {
		t.Error("CheckNames() = nil for a name that doesn't fit, want an error")
	}
}

func TestCheckNames_WholeQueue(t *testing.T) {
	queue, err := LoadUnifiedQueue(queueFile)
	if err != nil {
		t.Fatal(err)
	}
	if len(queue.Entries) == 0 {
		t.Fatalf("no entries in %s", queueFile)
	}
	for _, entry := range queue.Entries {
		if err := entry.CheckNames(); err != nil {
			t.Errorf("%s: %v", entry.Name, err)
		}
		if _, err := recipeOutputPath("recipes", entry.Name); err != nil {
			t.Errorf("%s: %v", entry.Name, err)
		}
	}
}

func TestPathInside(t *testing.T) {
	for _, dir := range []string{"out", "./out", "../out", t.TempDir()} {
		want := filepath.Join(dir, "a", "tool.toml")
		if got, err := PathInside(dir, "a", "tool.toml"); err != nil || got != want {
			t.Errorf("PathInside(%q) = %q, %v, want %q", dir, got, err, want)
		}
		for _, part := range []string{"", "..", "../other", "../out2/tool"} {
			if got, err := PathInside(dir, part); err == nil {
				t.Errorf("PathInside(%q, %q) = %q, want an error", dir, part, got)
			}
		}
	}
}

func TestRun_skipsNamesThatDontFit(t *testing.T) {
	dir := t.TempDir()
	bin := filepath.Join(dir, "tsuku")
	calls := filepath.Join(dir, "calls")
	script := "#!/bin/sh\necho \"$1 $2\" >> '" + calls + "'\n"
	if err := os.WriteFile(bin, []byte(script), 0755); err != nil {
		t.Fatal(err)
	}
	queue := &UnifiedQueue{SchemaVersion: 1, Entries: []QueueEntry{
		{Name: "two words", Source: "npm:tool", Priority: 1, Status: StatusPending, Confidence: ConfidenceAuto},
		{Name: "line\nbreak", Source: "npm:tool", Priority: 1, Status: StatusFailed, Confidence: ConfidenceAuto, FailureCount: 1},
		{Name: "tool", Source: "npm:two words", Priority: 1, Status: StatusPending, Confidence: ConfidenceAuto},
		{Name: "done tool", Source: "npm:tool", Priority: 1, Status: StatusSuccess, Confidence: ConfidenceAuto},
		{Name: "good-tool", Source: "npm:good-tool", Priority: 1, Status: StatusPending, Confidence: ConfidenceAuto},
	}}
	before := append([]QueueEntry(nil), queue.Entries...)

	var log strings.Builder
	orch := NewOrchestrator(Config{BatchSize: 1, MaxTier: 3, OutputDir: filepath.Join(dir, "recipes"), TsukuBin: bin}, queue)
	orch.log = &log
	result, err := orch.Run()
	if err != nil {
		t.Fatal(err)
	}

	if result.Total != 1 || result.Succeeded != 1 || result.Refused != 3 || len(result.Failures) != 0 {
		t.Errorf("total %d, succeeded %d, refused %d, %d failures; want 1, 1, 3, 0",
			result.Total, result.Succeeded, result.Refused, len(result.Failures))
	}
	for i := range before[:4] {
		if queue.Entries[i] != before[i] {
			t.Errorf("entry %q changed: %+v", before[i].Name, queue.Entries[i])
		}
	}
	data, err := os.ReadFile(calls)
	if err != nil {
		t.Fatal(err)
	}
	if got := string(data); !strings.HasPrefix(got, "create good-tool\n") || strings.Count(got, "create") != 1 {
		t.Errorf("calls = %q, want one create, for good-tool", got)
	}
	if got := log.String(); strings.Count(got, "\n") != 3 || !strings.Contains(got, `"line\nbreak"`) {
		t.Errorf("log = %q, want three lines with quoted names", got)
	}
	if !strings.Contains(result.Summary(), "3 queue entries were skipped") {
		t.Errorf("summary doesn't give the count:\n%s", result.Summary())
	}
}

func TestRun_onlyNamesThatDontFit(t *testing.T) {
	queue := &UnifiedQueue{Entries: []QueueEntry{
		{Name: "two words", Source: "npm:tool", Priority: 1, Status: StatusPending},
	}}
	orch := NewOrchestrator(Config{BatchSize: 1, MaxTier: 3, BreakerState: map[string]string{"npm": "half-open"},
		TsukuBin: filepath.Join(t.TempDir(), "missing")}, queue)
	orch.log = &strings.Builder{}
	result, err := orch.Run()
	if err != nil || result.Total != 0 || result.Refused != 1 {
		t.Errorf("Run() = %+v, %v, want nothing processed and one refused", result, err)
	}
}

func TestBootstrap_leavesOutNamesThatDontFit(t *testing.T) {
	dir := t.TempDir()
	cfg := BootstrapConfig{
		RecipesDir:   filepath.Join(dir, "recipes"),
		CuratedPath:  filepath.Join(dir, "curated.jsonl"),
		HomebrewPath: filepath.Join(dir, "homebrew.json"),
		OutputPath:   filepath.Join(dir, "queue.json"),
	}
	writeFile(t, filepath.Join(cfg.RecipesDir, "g", "good.toml"),
		"[metadata]\nname = \"good\"\n[[steps]]\naction = \"homebrew\"\nformula = \"good\"\n")
	writeFile(t, filepath.Join(cfg.RecipesDir, "b", "bad.toml"),
		"[metadata]\nname = \"bad\"\n[[steps]]\naction = \"homebrew\"\nformula = \"two words\"\n")
	writeFile(t, cfg.CuratedPath, `{"disambiguations":[{"tool":"tool","selected":"npm:two words"},{"tool":"other","selected":"npm:other"}]}`)
	writeFile(t, cfg.HomebrewPath, `{"packages":[{"name":"two words"},{"name":"tool"},{"name":"bad"},{"name":"last"}]}`)

	result, err := Bootstrap(cfg)
	if err != nil {
		t.Fatal(err)
	}
	// "tool" and "bad" aren't taken from the Homebrew list instead.
	if result.RefusedEntries != 3 || result.TotalEntries != 3 {
		t.Errorf("%d entries refused, %d in total, want 3 and 3", result.RefusedEntries, result.TotalEntries)
	}
	for _, name := range []string{"good", "other", "last"} {
		if entryByName(readQueue(t, cfg.OutputPath).Entries, name) == nil {
			t.Errorf("%s is missing from the queue", name)
		}
	}
}
