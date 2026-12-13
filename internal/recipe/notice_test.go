package recipe

import (
	"strings"
	"testing"

	"github.com/BurntSushi/toml"
)

// noticeRecipe is a valid recipe with the given extra TOML placed after the
// [metadata] keys, so a test can add a [metadata.notice] table to it.
func noticeRecipe(extra string) string {
	return `
[metadata]
name = "test-tool"
description = "A test tool"
` + extra + `

[version]
source = "github_releases"
github_repo = "test/test"

[[steps]]
action = "download"
url = "https://example.com/{version}/test.tar.gz"

[[steps]]
action = "extract"
archive = "test.tar.gz"

[verify]
command = "test --version"
pattern = "{version}"
`
}

func TestNotice_AbsentParsesAsNil(t *testing.T) {
	result := ValidateBytes([]byte(noticeRecipe("")))
	if !result.Valid {
		t.Fatalf("recipe without notice should be valid, got errors: %v", result.Errors)
	}
	if result.Recipe.Metadata.Notice != nil {
		t.Errorf("Notice = %+v, want nil", result.Recipe.Metadata.Notice)
	}
}

func TestNotice_Parse(t *testing.T) {
	tests := []struct {
		name     string
		extra    string
		wantText string
		wantOS   []string
		wantPlat []string
		wantWhen bool
	}{
		{
			name:     "text only",
			extra:    "\n[metadata.notice]\ntext = \"Read this.\"\n",
			wantText: "Read this.",
		},
		{
			name:     "os as array",
			extra:    "\n[metadata.notice]\ntext = \"Linux only.\"\nwhen = { os = [\"linux\"] }\n",
			wantText: "Linux only.",
			wantOS:   []string{"linux"},
			wantWhen: true,
		},
		{
			name:     "os as string",
			extra:    "\n[metadata.notice]\ntext = \"Linux only.\"\n\n[metadata.notice.when]\nos = \"linux\"\n",
			wantText: "Linux only.",
			wantOS:   []string{"linux"},
			wantWhen: true,
		},
		{
			name:     "platform tuple",
			extra:    "\n[metadata.notice]\ntext = \"x\"\nwhen = { platform = [\"linux/amd64\"] }\n",
			wantText: "x",
			wantPlat: []string{"linux/amd64"},
			wantWhen: true,
		},
		{
			name:     "multi-line text kept as written",
			extra:    "\n[metadata.notice]\ntext = \"\"\"\nLine one {version}.\n\tLine two.\n\"\"\"\n",
			wantText: "Line one {version}.\n\tLine two.\n",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result := ValidateBytes([]byte(noticeRecipe(tt.extra)))
			if !result.Valid {
				t.Fatalf("expected valid recipe, got errors: %v", result.Errors)
			}
			n := result.Recipe.Metadata.Notice
			if n == nil {
				t.Fatal("Notice is nil")
			}
			if n.Text != tt.wantText {
				t.Errorf("Text = %q, want %q", n.Text, tt.wantText)
			}
			if (n.When != nil) != tt.wantWhen {
				t.Fatalf("When = %+v, want present=%v", n.When, tt.wantWhen)
			}
			if n.When != nil {
				if strings.Join(n.When.OS, ",") != strings.Join(tt.wantOS, ",") {
					t.Errorf("When.OS = %v, want %v", n.When.OS, tt.wantOS)
				}
				if strings.Join(n.When.Platform, ",") != strings.Join(tt.wantPlat, ",") {
					t.Errorf("When.Platform = %v, want %v", n.When.Platform, tt.wantPlat)
				}
			}
		})
	}
}

func TestNotice_ParseErrors(t *testing.T) {
	tests := []struct {
		name    string
		extra   string
		wantErr string
	}{
		{
			name:    "platform and os together",
			extra:   "\n[metadata.notice]\ntext = \"x\"\nwhen = { os = [\"linux\"], platform = [\"linux/amd64\"] }\n",
			wantErr: "cannot have both 'platform' and 'os'",
		},
		{
			name:    "text not a string",
			extra:   "\n[metadata.notice]\ntext = 3\n",
			wantErr: "metadata.notice.text must be a string",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var r Recipe
			err := toml.Unmarshal([]byte(noticeRecipe(tt.extra)), &r)
			if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
				t.Errorf("Unmarshal error = %v, want one containing %q", err, tt.wantErr)
			}
		})
	}
}

func TestNotice_Validation(t *testing.T) {
	tests := []struct {
		name      string
		extra     string
		wantField string
	}{
		{name: "empty text", extra: "\n[metadata.notice]\ntext = \"\"\n", wantField: "metadata.notice.text"},
		{name: "missing text", extra: "\n[metadata.notice]\nwhen = { os = [\"linux\"] }\n", wantField: "metadata.notice.text"},
		{name: "whitespace-only text", extra: "\n[metadata.notice]\ntext = \"  \\n\\t \"\n", wantField: "metadata.notice.text"},
		{name: "package_manager in when", extra: "\n[metadata.notice]\ntext = \"x\"\nwhen = { package_manager = \"apt\" }\n", wantField: "metadata.notice.when.package_manager"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result := ValidateBytes([]byte(noticeRecipe(tt.extra)))
			if result.Valid {
				t.Fatal("expected validation to fail")
			}
			found := false
			for _, e := range result.Errors {
				if e.Field == tt.wantField {
					found = true
				}
			}
			if !found {
				t.Errorf("errors = %v, want one for field %q", result.Errors, tt.wantField)
			}
		})
	}
}

func TestNotice_AppliesTo(t *testing.T) {
	linux := NewMatchTarget("linux", "amd64", "debian", "glibc", "")
	darwin := NewMatchTarget("darwin", "arm64", "", "", "")

	tests := []struct {
		name   string
		notice *RecipeNotice
		target Matchable
		want   bool
	}{
		{name: "nil notice", notice: nil, target: linux, want: false},
		{name: "no when matches everywhere", notice: &RecipeNotice{Text: "x"}, target: darwin, want: true},
		{name: "empty when matches everywhere", notice: &RecipeNotice{Text: "x", When: &WhenClause{}}, target: darwin, want: true},
		{name: "os match", notice: &RecipeNotice{Text: "x", When: &WhenClause{OS: []string{"linux"}}}, target: linux, want: true},
		{name: "os no match", notice: &RecipeNotice{Text: "x", When: &WhenClause{OS: []string{"linux"}}}, target: darwin, want: false},
		{name: "platform no match", notice: &RecipeNotice{Text: "x", When: &WhenClause{Platform: []string{"linux/arm64"}}}, target: linux, want: false},
		{name: "family match", notice: &RecipeNotice{Text: "x", When: &WhenClause{OS: []string{"linux"}, LinuxFamily: "debian"}}, target: linux, want: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := tt.notice.AppliesTo(tt.target); got != tt.want {
				t.Errorf("AppliesTo() = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestNotice_DisplayText(t *testing.T) {
	tests := []struct {
		name string
		text string
		want string
	}{
		{name: "plain", text: "Hello.", want: "Hello."},
		{name: "no template expansion", text: "Run {install_dir}/bin/x for {version}", want: "Run {install_dir}/bin/x for {version}"},
		{name: "keeps newline and tab", text: "a\n\tb", want: "a\n\tb"},
		{name: "trims surrounding blank lines", text: "\n\nbody\n\n", want: "body"},
		{name: "strips ESC sequences", text: "a\x1b[2Jb\x1b]0;title\x07c", want: "a[2Jb]0;titlec"},
		{name: "strips CR so CRLF becomes LF", text: "one\r\ntwo\r", want: "one\ntwo"},
		{name: "strips other C0, DEL and C1", text: "a\x00b\x08c\x7fd\u009be\u0085f", want: "abcdef"},
		{name: "keeps non-ASCII text", text: "café — ok", want: "café — ok"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			n := &RecipeNotice{Text: tt.text}
			if got := n.DisplayText(); got != tt.want {
				t.Errorf("DisplayText() = %q, want %q", got, tt.want)
			}
		})
	}
}
