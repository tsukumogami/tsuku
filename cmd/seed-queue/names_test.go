package main

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/tsukumogami/tsuku/internal/batch"
	"github.com/tsukumogami/tsuku/internal/builders"
	"github.com/tsukumogami/tsuku/internal/seed"
)

func TestRefuseUnfitNames(t *testing.T) {
	summary := seed.NewSeedingSummary()
	packages := []seed.Package{{Name: "tool"}, {Name: "two words"}, {Name: "@scope/tool"}, {Name: "two words"}}

	kept := refuseUnfitNames(packages, "npm", summary)

	if len(kept) != 2 || kept[0].Name != "tool" || kept[1].Name != "@scope/tool" {
		t.Errorf("kept = %v, want tool and @scope/tool", kept)
	}
	if summary.NamesRefused != 1 {
		t.Errorf("NamesRefused = %d, want 1: a name counts once", summary.NamesRefused)
	}
	if len(summary.SourcesFailed) != 0 || len(summary.Errors) != 0 {
		t.Errorf("a refused name was recorded as a failure: %+v", summary)
	}
}

func TestExecute_SkipsQueueEntriesWithUnfitNames(t *testing.T) {
	dir := t.TempDir()
	t.Chdir(dir) // The run history goes to a path relative to the working directory.
	queuePath := filepath.Join(dir, "queue.json")
	old := time.Date(2026, 1, 2, 0, 0, 0, 0, time.UTC)
	entry := func(name, source string) batch.QueueEntry {
		return batch.QueueEntry{Name: name, Source: source, Priority: 3, Status: batch.StatusPending,
			Confidence: batch.ConfidenceAuto, DisambiguatedAt: &old}
	}
	refused := []batch.QueueEntry{entry("two words", "npm:tool"), entry("tool", "npm:two words")}
	writeQueue(t, queuePath, &batch.UnifiedQueue{SchemaVersion: 1,
		Entries: []batch.QueueEntry{refused[0], refused[1], entry("good", "npm:good")}})

	stdout := os.Stdout
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	os.Stdout = w
	code := execute(&config{source: "npm", queuePath: queuePath, freshness: 30, auditDir: filepath.Join(dir, "audit")})
	w.Close()
	os.Stdout = stdout

	if code != 0 {
		t.Errorf("exit code = %d, want 0", code)
	}
	var summary map[string]any
	if err := json.NewDecoder(r).Decode(&summary); err != nil {
		t.Fatal(err)
	}
	if summary["names_refused"] != 2.0 || summary["stale_refreshed"] != 1.0 {
		t.Errorf("names_refused = %v, stale_refreshed = %v, want 2 and 1", summary["names_refused"], summary["stale_refreshed"])
	}
	queue, err := batch.LoadUnifiedQueue(queuePath)
	if err != nil {
		t.Fatal(err)
	}
	if len(queue.Entries) != 3 || !reflect.DeepEqual(queue.Entries[:2], refused) {
		t.Errorf("a refused entry changed: %+v", queue.Entries)
	}
	history, err := os.ReadFile(filepath.Join(dir, seedingRunsPath))
	if err != nil || !strings.Contains(string(history), `"names_refused":2`) {
		t.Errorf("run history = %s, %v, want the count of refused names", history, err)
	}
}

// fakeProber finds every name under one fixed source, or none without one.
type fakeProber struct {
	builders.EcosystemProber
	source string
}

func (p fakeProber) Name() string { return "npm" }

func (p fakeProber) Probe(context.Context, string) (*builders.ProbeResult, error) {
	if p.source == "" {
		return nil, nil
	}
	return &builders.ProbeResult{Source: p.source, Downloads: 100000, VersionCount: 10, HasRepository: true}, nil
}

func TestMergeNewPackages(t *testing.T) {
	tap := seed.Package{Name: "user/tap/tool", Source: "homebrew:user/tap/tool"}
	unfit := seed.Package{Name: "tool", Source: "homebrew:two words"}
	resolver := func(source string) *seed.Disambiguator {
		return seed.NewDisambiguator([]builders.EcosystemProber{fakeProber{source: source}}, time.Second)
	}
	for _, tt := range []struct {
		name    string
		d       *seed.Disambiguator
		pkg     seed.Package
		source  string // of the added entry, empty if none is added
		refused int
	}{
		{"not disambiguated", nil, tap, "homebrew:user/tap/tool", 0},
		{"not disambiguated, unfit source", nil, unfit, "", 1},
		{"no other source found", resolver(""), tap, "homebrew:user/tap/tool", 0},
		{"no other source found, unfit source", resolver(""), unfit, "", 1},
		{"another source found", resolver("tool"), unfit, "npm:tool", 0},
		// The name fits the general pattern, but not npm's.
		{"another source found, unfit", resolver("Tool"), seed.Package{Name: "Tool", Source: "homebrew:tool"}, "", 1},
	} {
		t.Run(tt.name, func(t *testing.T) {
			queue := &batch.UnifiedQueue{}
			summary := seed.NewSeedingSummary()
			auditDir := filepath.Join(t.TempDir(), "audit")
			mergeNewPackages(context.Background(), &config{}, []seed.Package{tt.pkg}, "homebrew", queue,
				map[string]string{}, auditDir, tt.d, summary, time.Now())

			source := ""
			if len(queue.Entries) > 0 {
				source = queue.Entries[0].Source
			}
			if source != tt.source || summary.NamesRefused != tt.refused {
				t.Errorf("source = %q, refused = %d, want %q and %d", source, summary.NamesRefused, tt.source, tt.refused)
			}
			_, err := os.Stat(auditDir)
			if written := err == nil; written != (tt.source == "npm:tool") {
				t.Errorf("audit entry written = %v", written)
			}
		})
	}
}
