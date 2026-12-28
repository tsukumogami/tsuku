package seed

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/tsukumogami/tsuku/internal/batch"
)

// A scoped npm name puts the audit entry in a subdirectory the audit root does
// not contain. Before the fix every scoped package failed with
// "no such file or directory" (tsukumogami/tsuku#2609).
func TestWriteAuditEntryCreatesScopeDirectory(t *testing.T) {
	dir := t.TempDir()
	entry := AuditEntry{
		DisambiguationRecord: batch.DisambiguationRecord{Tool: "@inquirer/core"},
		DisambiguatedAt:      time.Now(),
		SeedingRun:           time.Now(),
	}

	if err := WriteAuditEntry(dir, entry); err != nil {
		t.Fatalf("WriteAuditEntry for a scoped name: %v", err)
	}
	want := filepath.Join(dir, "@inquirer", "core.json")
	if _, err := os.Stat(want); err != nil {
		t.Fatalf("expected audit entry at %s: %v", want, err)
	}
}

// An entry outside the audit directory is neither written nor read.
func TestAuditEntryOutsideTheDirectory(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "audit")
	entry := AuditEntry{
		DisambiguationRecord: batch.DisambiguationRecord{Tool: "../other"},
		DisambiguatedAt:      time.Now(),
		SeedingRun:           time.Now(),
	}

	if err := WriteAuditEntry(dir, entry); err == nil {
		t.Fatal("WriteAuditEntry() = nil, want an error")
	}
	other := filepath.Join(root, "other.json")
	if _, err := os.Stat(other); !os.IsNotExist(err) {
		t.Fatal("an entry was written for a refused name")
	}

	if err := os.WriteFile(other, []byte("{}"), 0644); err != nil {
		t.Fatal(err)
	}
	if got, err := ReadAuditEntry(dir, "../other"); err == nil {
		t.Errorf("ReadAuditEntry() = %+v, want an error", got)
	}
}
