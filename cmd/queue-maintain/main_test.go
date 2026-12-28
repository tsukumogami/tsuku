package main

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/tsukumogami/tsuku/internal/batch"
)

func TestMaintain_NamedDependencies(t *testing.T) {
	const (
		lib        = "[metadata]\nname = \"lib\"\n"
		treeSitter = "[metadata]\nname = \"tree-sitter\"\n\n[metadata.satisfies]\nhomebrew = [\"tree-sitter@0.25\"]\n"
		openssl    = "[metadata]\nname = \"openssl\"\n\n[metadata.satisfies]\nhomebrew = [\"openssl@3\"]\naliases = [\"ssl\"]\n"
	)
	tests := []struct {
		name     string
		status   string // the entry's status before
		blockers string // the names in its failure record
		registry map[string]string
		embedded map[string]string
		others   []batch.QueueEntry
		want     string
	}{
		{
			name: "all solved, one in the queue and one in the checkout", status: batch.StatusPending,
			blockers: `"lib","zlib"`, registry: map[string]string{"lib": lib},
			others: []batch.QueueEntry{{Name: "zlib", Source: "homebrew:zlib", Priority: 1, Status: batch.StatusSuccess}},
			want:   batch.StatusFailed,
		},
		{
			name: "one of two solved", status: batch.StatusPending,
			blockers: `"lib","zlib"`, registry: map[string]string{"lib": lib},
			want: batch.StatusBlocked,
		},
		{
			name: "blocked earlier, one of two solved", status: batch.StatusBlocked,
			blockers: `"lib","zlib"`, registry: map[string]string{"lib": lib},
			want: batch.StatusBlocked,
		},
		{
			name: "blocked earlier, freed by the checkout", status: batch.StatusBlocked,
			blockers: `"lib"`, registry: map[string]string{"lib": lib},
			want: batch.StatusPending,
		},
		{
			name: "blocked earlier, recipe can't be read", status: batch.StatusBlocked,
			blockers: `"lib"`, registry: map[string]string{"lib": "[metadata\n", "other": "[metadata]\nname = \"other\"\n"},
			want: batch.StatusBlocked,
		},
		{
			name: "found by file name, not by the name inside", status: batch.StatusBlocked,
			blockers: `"lib"`, registry: map[string]string{"other": lib},
			want: batch.StatusBlocked,
		},
		{
			// The queue says success for the name because tree-sitter covers it,
			// but a batch run doesn't find it and names it again.
			name: "marked and not freed in the same run", status: batch.StatusPending,
			blockers: `"tree-sitter@0.25"`, registry: map[string]string{"tree-sitter": treeSitter},
			others: []batch.QueueEntry{{Name: "tree-sitter@0.25", Source: "homebrew:tree-sitter@0.25", Priority: 1, Status: batch.StatusPending}},
			want:   batch.StatusFailed,
		},
		{
			name: "covered by a registry recipe the batch doesn't find", status: batch.StatusBlocked,
			blockers: `"tree-sitter@0.25"`, registry: map[string]string{"tree-sitter": treeSitter},
			want: batch.StatusBlocked,
		},
		{
			name: "covered by an embedded recipe", status: batch.StatusBlocked,
			blockers: `"openssl@3"`, embedded: map[string]string{"openssl": openssl},
			want: batch.StatusPending,
		},
		{
			name: "only an alias", status: batch.StatusBlocked,
			blockers: `"ssl"`, embedded: map[string]string{"openssl": openssl},
			want: batch.StatusBlocked,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			opts := options{failuresDir: t.TempDir(), recipesDir: t.TempDir(), embeddedDir: t.TempDir()}
			write := func(dir, name, content string) {
				t.Helper()
				if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0644); err != nil {
					t.Fatal(err)
				}
			}
			for name, content := range tt.registry {
				write(opts.recipesDir, name+".toml", content)
			}
			for name, content := range tt.embedded {
				write(opts.embeddedDir, name+".toml", content)
			}
			write(opts.failuresDir, "homebrew.jsonl", `{"schema_version":1,"ecosystem":"homebrew","failures":[`+
				`{"package_id":"homebrew:app","category":"missing_dep","blocked_by":[`+tt.blockers+`]}]}`+"\n")

			app := batch.QueueEntry{Name: "app", Source: "homebrew:app", Priority: 1, Status: tt.status}
			if tt.status == batch.StatusBlocked {
				app.FailureCount = 1 // the record is counted already
			}
			queue := &batch.UnifiedQueue{SchemaVersion: 1, Entries: append([]batch.QueueEntry{app}, tt.others...)}

			start := time.Now()
			if _, err := maintain(queue, opts); err != nil {
				t.Fatal(err)
			}
			for _, e := range queue.Entries {
				if e.Name != "app" {
					continue
				}
				if e.Status != tt.want {
					t.Errorf("status = %q, want %q", e.Status, tt.want)
				}
				if tt.want == batch.StatusFailed && (e.NextRetryAt == nil || e.NextRetryAt.Before(start.Add(59*time.Minute))) {
					t.Errorf("next retry at %v, want the usual delay", e.NextRetryAt)
				}
			}
		})
	}
}
