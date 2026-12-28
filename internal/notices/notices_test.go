package notices

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

func TestWriteAndReadRoundTrip(t *testing.T) {
	dir := t.TempDir()
	notice := &Notice{
		Tool:             "node",
		AttemptedVersion: "20.18.2",
		Error:            "checksum mismatch",
		Timestamp:        time.Now().Truncate(time.Second),
		Shown:            false,
	}

	if err := WriteNotice(dir, notice); err != nil {
		t.Fatalf("WriteNotice: %v", err)
	}

	all, err := ReadAllNotices(dir)
	if err != nil {
		t.Fatalf("ReadAllNotices: %v", err)
	}
	if len(all) != 1 {
		t.Fatalf("got %d notices, want 1", len(all))
	}
	if all[0].Tool != "node" {
		t.Errorf("Tool = %q, want %q", all[0].Tool, "node")
	}
	if all[0].AttemptedVersion != "20.18.2" {
		t.Errorf("AttemptedVersion = %q, want %q", all[0].AttemptedVersion, "20.18.2")
	}
	if all[0].Error != "checksum mismatch" {
		t.Errorf("Error = %q, want %q", all[0].Error, "checksum mismatch")
	}
	if all[0].Shown {
		t.Error("Shown should be false")
	}
}

func TestReadAllSkipsCorruptAndNonJSON(t *testing.T) {
	dir := t.TempDir()

	// Valid notice
	if err := WriteNotice(dir, &Notice{
		Tool: "good", AttemptedVersion: "1.0", Error: "fail",
		Timestamp: time.Now(), Shown: false,
	}); err != nil {
		t.Fatal(err)
	}

	// Corrupt JSON
	if err := os.WriteFile(filepath.Join(dir, "bad.json"), []byte("not json{"), 0644); err != nil {
		t.Fatal(err)
	}

	// Non-JSON file
	if err := os.WriteFile(filepath.Join(dir, "readme.txt"), []byte("hello"), 0644); err != nil {
		t.Fatal(err)
	}

	// Dotfile
	if err := os.WriteFile(filepath.Join(dir, ".hidden"), nil, 0644); err != nil {
		t.Fatal(err)
	}

	all, err := ReadAllNotices(dir)
	if err != nil {
		t.Fatalf("ReadAllNotices: %v", err)
	}
	if len(all) != 1 {
		t.Errorf("got %d notices, want 1 (should skip corrupt/non-JSON/dotfiles)", len(all))
	}
}

func TestReadUnshownFilters(t *testing.T) {
	dir := t.TempDir()

	if err := WriteNotice(dir, &Notice{
		Tool: "shown-tool", AttemptedVersion: "1.0", Error: "fail",
		Timestamp: time.Now(), Shown: true,
	}); err != nil {
		t.Fatal(err)
	}

	if err := WriteNotice(dir, &Notice{
		Tool: "unshown-tool", AttemptedVersion: "2.0", Error: "fail",
		Timestamp: time.Now(), Shown: false,
	}); err != nil {
		t.Fatal(err)
	}

	unshown, err := ReadUnshownNotices(dir)
	if err != nil {
		t.Fatalf("ReadUnshownNotices: %v", err)
	}
	if len(unshown) != 1 {
		t.Fatalf("got %d unshown, want 1", len(unshown))
	}
	if unshown[0].Tool != "unshown-tool" {
		t.Errorf("Tool = %q, want %q", unshown[0].Tool, "unshown-tool")
	}
}

func TestMarkShown(t *testing.T) {
	dir := t.TempDir()

	if err := WriteNotice(dir, &Notice{
		Tool: "test-tool", AttemptedVersion: "1.0", Error: "fail",
		Timestamp: time.Now(), Shown: false,
	}); err != nil {
		t.Fatal(err)
	}

	if err := MarkShown(dir, "test-tool"); err != nil {
		t.Fatalf("MarkShown: %v", err)
	}

	all, err := ReadAllNotices(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(all) != 1 || !all[0].Shown {
		t.Error("notice should be marked as shown")
	}
}

func TestMarkShownNonExistent(t *testing.T) {
	dir := t.TempDir()
	// Should be a no-op, not an error
	if err := MarkShown(dir, "nonexistent"); err != nil {
		t.Fatalf("MarkShown on nonexistent should be nil: %v", err)
	}
}

func TestRemoveNotice(t *testing.T) {
	dir := t.TempDir()

	if err := WriteNotice(dir, &Notice{
		Tool: "to-remove", AttemptedVersion: "1.0", Error: "fail",
		Timestamp: time.Now(), Shown: false,
	}); err != nil {
		t.Fatal(err)
	}

	if err := RemoveNotice(dir, "to-remove"); err != nil {
		t.Fatalf("RemoveNotice: %v", err)
	}

	all, err := ReadAllNotices(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(all) != 0 {
		t.Error("notice should be gone after remove")
	}
}

func TestRemoveNoticeNonExistent(t *testing.T) {
	dir := t.TempDir()
	if err := RemoveNotice(dir, "nonexistent"); err != nil {
		t.Fatalf("RemoveNotice on nonexistent should be nil: %v", err)
	}
}

// RemoveNotice must reject the same path-traversal patterns WriteNotice
// rejects. Defense in depth against future call sites that might
// construct tool names from less-trusted input.
func TestRemoveNoticeRejectsPathTraversal(t *testing.T) {
	dir := t.TempDir()
	bad := []string{"..", "foo/bar", "foo\\bar"}
	for _, name := range bad {
		t.Run(name, func(t *testing.T) {
			if err := RemoveNotice(dir, name); err == nil {
				t.Errorf("RemoveNotice(%q) should reject the name, got nil error", name)
			}
		})
	}
}

func TestWriteOverwritesPrevious(t *testing.T) {
	dir := t.TempDir()

	if err := WriteNotice(dir, &Notice{
		Tool: "tool", AttemptedVersion: "1.0", Error: "first error",
		Timestamp: time.Now(), Shown: false,
	}); err != nil {
		t.Fatal(err)
	}

	if err := WriteNotice(dir, &Notice{
		Tool: "tool", AttemptedVersion: "2.0", Error: "second error",
		Timestamp: time.Now(), Shown: false,
	}); err != nil {
		t.Fatal(err)
	}

	all, err := ReadAllNotices(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(all) != 1 {
		t.Fatalf("got %d notices, want 1 (overwrite)", len(all))
	}
	if all[0].AttemptedVersion != "2.0" {
		t.Errorf("AttemptedVersion = %q, want %q (should be overwritten)", all[0].AttemptedVersion, "2.0")
	}
}

func TestReadAllMissingDir(t *testing.T) {
	all, err := ReadAllNotices("/nonexistent/path")
	if err != nil {
		t.Fatalf("should return nil for missing directory: %v", err)
	}
	if all != nil {
		t.Fatal("should return nil for missing directory")
	}
}

func TestWriteCreatesDirectory(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "nested", "dir")
	if err := WriteNotice(dir, &Notice{
		Tool: "tool", AttemptedVersion: "1.0", Error: "fail",
		Timestamp: time.Now(), Shown: false,
	}); err != nil {
		t.Fatalf("WriteNotice should create directory: %v", err)
	}

	all, err := ReadAllNotices(dir)
	if err != nil || len(all) != 1 {
		t.Fatal("should read notice after directory creation")
	}
}

func TestKindDeserializeMissing(t *testing.T) {
	// A JSON object with no "kind" key should produce Kind == "" (KindUpdateResult).
	data := `{"tool":"mytool","attempted_version":"1.0","error":"fail","timestamp":"2024-01-01T00:00:00Z","shown":false}`
	var n Notice
	if err := json.Unmarshal([]byte(data), &n); err != nil {
		t.Fatalf("Unmarshal: %v", err)
	}
	if n.Kind != KindUpdateResult {
		t.Errorf("Kind = %q, want %q (KindUpdateResult)", n.Kind, KindUpdateResult)
	}
}

func TestKindRoundTrip(t *testing.T) {
	// Marshal a Notice with Kind = KindAutoApplyResult, unmarshal, assert preserved.
	n := Notice{
		Tool:             "mytool",
		AttemptedVersion: "1.0",
		Error:            "fail",
		Timestamp:        time.Now().Truncate(time.Second),
		Kind:             KindAutoApplyResult,
	}
	data, err := json.Marshal(n)
	if err != nil {
		t.Fatalf("Marshal: %v", err)
	}
	var got Notice
	if err := json.Unmarshal(data, &got); err != nil {
		t.Fatalf("Unmarshal: %v", err)
	}
	if got.Kind != KindAutoApplyResult {
		t.Errorf("Kind = %q, want %q", got.Kind, KindAutoApplyResult)
	}
}

func TestKindOmitEmptyInJSON(t *testing.T) {
	// Marshal a Notice with Kind == "" and assert the JSON does not contain "kind".
	n := Notice{
		Tool:             "mytool",
		AttemptedVersion: "1.0",
		Error:            "fail",
		Timestamp:        time.Now().Truncate(time.Second),
		Kind:             KindUpdateResult,
	}
	data, err := json.Marshal(n)
	if err != nil {
		t.Fatalf("Marshal: %v", err)
	}
	if strings.Contains(string(data), "kind") {
		t.Errorf("JSON output should not contain \"kind\" when Kind is empty, got: %s", data)
	}
}

func TestMessagesDeserializeMissing(t *testing.T) {
	// A JSON object with no "messages" key should deserialize with Messages == nil.
	data := `{"tool":"mytool","attempted_version":"1.0","error":"fail","timestamp":"2024-01-01T00:00:00Z","shown":false}`
	var n Notice
	if err := json.Unmarshal([]byte(data), &n); err != nil {
		t.Fatalf("Unmarshal: %v", err)
	}
	if n.Messages != nil {
		t.Errorf("Messages = %v, want nil for JSON without messages field", n.Messages)
	}
}

func TestMessagesRoundTrip(t *testing.T) {
	dir := t.TempDir()
	notice := &Notice{
		Tool:             "mytool",
		AttemptedVersion: "1.0",
		Kind:             KindVersionFallback,
		Messages:         []string{"line one", "line two"},
		Timestamp:        time.Now().Truncate(time.Second),
	}
	if err := WriteNotice(dir, notice); err != nil {
		t.Fatalf("WriteNotice: %v", err)
	}
	all, err := ReadAllNotices(dir)
	if err != nil {
		t.Fatalf("ReadAllNotices: %v", err)
	}
	if len(all) != 1 {
		t.Fatalf("got %d notices, want 1", len(all))
	}
	if len(all[0].Messages) != 2 || all[0].Messages[0] != "line one" || all[0].Messages[1] != "line two" {
		t.Errorf("Messages = %v, want [line one line two]", all[0].Messages)
	}
}

func TestWriteNoticeRejectsPathTraversal(t *testing.T) {
	dir := t.TempDir()
	cases := []string{
		"..",
		"../etc",
		"foo/bar",
		"foo\\bar",
	}
	for _, tool := range cases {
		err := WriteNotice(dir, &Notice{Tool: tool, Timestamp: time.Now()})
		if err == nil {
			t.Errorf("WriteNotice(%q) should have returned error, got nil", tool)
		}
	}
}

// WriteNotice and RemoveNotice must accept the lib--<library> form so
// library lifecycle events can produce on-disk notices.
func TestNoticeName_AcceptsLibraryPrefix(t *testing.T) {
	dir := t.TempDir()
	if err := WriteNotice(dir, &Notice{
		Tool: "lib--libyaml", AttemptedVersion: "0.2.5",
		Verb: VerbInstall, Timestamp: time.Now(),
	}); err != nil {
		t.Fatalf("WriteNotice(lib--libyaml) returned %v, want nil", err)
	}
	got, err := ReadNotice(dir, "lib--libyaml")
	if err != nil || got == nil {
		t.Fatalf("ReadNotice(lib--libyaml) = (%v, %v), want non-nil notice", got, err)
	}
	if got.AttemptedVersion != "0.2.5" {
		t.Errorf("AttemptedVersion = %q, want 0.2.5", got.AttemptedVersion)
	}
	if err := RemoveNotice(dir, "lib--libyaml"); err != nil {
		t.Errorf("RemoveNotice(lib--libyaml) returned %v, want nil", err)
	}
}

// Notice names must not contain the "--" sequence outside the leading
// LibraryNoticePrefix. This defends against a future caller producing a
// name like "foo--bar" that would look like a library notice to the
// renderer.
func TestNoticeName_RejectsMidNameDoubleDash(t *testing.T) {
	dir := t.TempDir()
	cases := []string{
		"foo--bar",
		"my--tool",
		"lib--libyaml--evil",
	}
	for _, name := range cases {
		t.Run(name, func(t *testing.T) {
			err := WriteNotice(dir, &Notice{Tool: name, Timestamp: time.Now()})
			if err == nil {
				t.Errorf("WriteNotice(%q) should reject the name, got nil error", name)
			}
			if err := RemoveNotice(dir, name); err == nil {
				t.Errorf("RemoveNotice(%q) should reject the name, got nil error", name)
			}
		})
	}
}

// Empty names and the bare prefix must both be rejected.
func TestNoticeName_RejectsEmptyAndBarePrefix(t *testing.T) {
	dir := t.TempDir()
	cases := []string{"", "lib--"}
	for _, name := range cases {
		t.Run(name, func(t *testing.T) {
			if err := WriteNotice(dir, &Notice{Tool: name, Timestamp: time.Now()}); err == nil {
				t.Errorf("WriteNotice(%q) should reject, got nil", name)
			}
		})
	}
}

func TestReadAllSortedByTimestamp(t *testing.T) {
	dir := t.TempDir()
	now := time.Now()

	if err := WriteNotice(dir, &Notice{
		Tool: "newer", AttemptedVersion: "2.0", Error: "fail",
		Timestamp: now, Shown: false,
	}); err != nil {
		t.Fatal(err)
	}

	if err := WriteNotice(dir, &Notice{
		Tool: "older", AttemptedVersion: "1.0", Error: "fail",
		Timestamp: now.Add(-1 * time.Hour), Shown: false,
	}); err != nil {
		t.Fatal(err)
	}

	all, err := ReadAllNotices(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(all) != 2 {
		t.Fatalf("got %d, want 2", len(all))
	}
	if all[0].Tool != "older" {
		t.Errorf("first notice should be older, got %q", all[0].Tool)
	}
	if all[1].Tool != "newer" {
		t.Errorf("second notice should be newer, got %q", all[1].Tool)
	}
}

func TestAddMessages(t *testing.T) {
	started := time.Now()
	before, after := started.Add(-time.Minute), started.Add(time.Second)
	warnings := []string{"careful"}

	cases := []struct {
		name  string
		prior *Notice
		kind  string
		want  Notice
	}{
		{
			"the run's success keeps its version and verb",
			&Notice{AttemptedVersion: "2.0.0", Verb: VerbUpdate, Kind: KindAutoApplyResult, Timestamp: after},
			KindVersionFallback,
			Notice{AttemptedVersion: "2.0.0", Verb: VerbUpdate, Kind: KindVersionFallback},
		},
		{
			"a success shown meanwhile is shown again with its warning",
			&Notice{AttemptedVersion: "2.0.0", Verb: VerbUpdate, Kind: KindAutoApplyResult, Timestamp: after, Shown: true},
			KindAutoApplyResult,
			Notice{AttemptedVersion: "2.0.0", Verb: VerbUpdate, Kind: KindAutoApplyResult},
		},
		{
			"the run's failure keeps its error, count and kind",
			&Notice{AttemptedVersion: "2.0.0", ActiveVersion: "1.0.0", Error: "boom", Verb: VerbUpdate, ConsecutiveFailures: 4, Kind: KindAutoApplyResult, Timestamp: after},
			KindVersionFallback,
			Notice{AttemptedVersion: "2.0.0", ActiveVersion: "1.0.0", Error: "boom", Verb: VerbUpdate, ConsecutiveFailures: 4, Kind: KindAutoApplyResult},
		},
		{
			"an earlier failure isn't lost",
			&Notice{AttemptedVersion: "2.0.0", Error: "boom", ConsecutiveFailures: 1, Timestamp: before},
			KindAutoApplyResult,
			Notice{AttemptedVersion: "2.0.0", Error: "boom", ConsecutiveFailures: 1},
		},
		{
			"an earlier success isn't announced again",
			&Notice{AttemptedVersion: "1.0.0", Verb: VerbInstall, Timestamp: before, Shown: true},
			KindAutoApplyResult,
			Notice{Kind: KindAutoApplyResult},
		},
		{"no notice", nil, KindAutoApplyResult, Notice{Kind: KindAutoApplyResult}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			if tc.prior != nil {
				tc.prior.Tool = "tool"
				if err := WriteNotice(dir, tc.prior); err != nil {
					t.Fatal(err)
				}
			}
			if err := AddMessages(dir, "tool", tc.kind, warnings, started); err != nil {
				t.Fatal(err)
			}
			got, err := ReadNotice(dir, "tool")
			if err != nil || got == nil {
				t.Fatalf("ReadNotice() = %v, %v", got, err)
			}
			if got.Timestamp.IsZero() {
				t.Error("the notice has no timestamp")
			}
			want := tc.want
			want.Tool, want.Messages, want.Timestamp = "tool", warnings, got.Timestamp
			if !reflect.DeepEqual(*got, want) {
				t.Errorf("got  %+v\nwant %+v", *got, want)
			}
		})
	}
}
