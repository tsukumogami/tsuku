package toolsource

import (
	"testing"

	"github.com/tsukumogami/tsuku/internal/install"
	"github.com/tsukumogami/tsuku/internal/platform"
	"github.com/tsukumogami/tsuku/internal/recipe"
)

var linuxTarget = platform.NewTarget("linux/amd64", "debian", "glibc", "")

func recipeOf(action string, params map[string]any) *recipe.Recipe {
	return &recipe.Recipe{Steps: []recipe.Step{{Action: action, Params: params}}}
}

func planOf(version, action string, params map[string]any) *install.Plan {
	return &install.Plan{Version: version, Steps: []install.PlanStep{{Action: action, Params: params}}}
}

func TestOfAddress(t *testing.T) {
	tests := []struct {
		address string
		want    string // empty when the address doesn't say
	}{
		{"https://github.com/acme/widget/releases/download/v1.0.0/widget.tar.gz", "GitHub (acme/widget)"},
		{"https://github.com/acme/widget/archive/v{version}.tar.gz", "GitHub (acme/widget)"},
		{"https://github.com/acme/widget.git/info", "GitHub (acme/widget)"},
		{"https://raw.githubusercontent.com/acme/widget/v1.0.0/widget.sh", "GitHub (acme/widget)"},
		{"https://GitHub.com/acme/widget/releases/x", "GitHub (acme/widget)"},
		{"https://gitlab.com/acme/widget/-/archive/v1/widget.tar.gz", "GitLab (acme/widget)"},
		{"https://gitlab.com/acme/tools/cli/widget/-/releases/v1/widget", "GitLab (acme/tools/cli/widget)"},
		// The address doesn't show the project, so the host counts.
		{"https://github.com/widget.tar.gz", "github.com"},
		{"https://gitlab.com/api/v4/projects/42/packages/generic/widget/1/widget", "gitlab.com"},
		{"https://example.com:8443/widget-{version}.tar.gz?token=x#frag", "example.com"},
		{"https://user@example.com/widget.tar.gz", "example.com"},
		{"https://EXAMPLE.com/widget.tar.gz", "example.com"},
		// Not known before the address is filled in.
		{"{version.url}", ""},
		{"https://{mirror}/widget.tar.gz", ""},
		{"https://github.com/{owner}/widget/releases/x", ""},
		{"https://ghcr.io/v2/homebrew/core/widget/blobs/sha256:abc", ""},
		{"widget.tar.gz", ""},
		{"", ""},
	}
	for _, tt := range tests {
		t.Run(tt.address, func(t *testing.T) {
			src, known := ofAddress(tt.address)
			if known != (tt.want != "") {
				t.Fatalf("known = %v, want %v (source %q)", known, tt.want != "", src)
			}
			if known && src.String() != tt.want {
				t.Errorf("source = %q, want %q", src, tt.want)
			}
		})
	}
}

func TestCompareRecipe(t *testing.T) {
	const (
		release = "https://github.com/acme/widget/releases/download/v1.0.0/widget.tar.gz"
		raw     = "https://raw.githubusercontent.com/acme/widget/v2.0.0/widget.sh"
	)
	address := func(url string) map[string]any { return map[string]any{"url": url} }

	tests := []struct {
		name   string
		plan   *install.Plan
		recipe *recipe.Recipe
		want   Verdict
	}{
		{"another registry, another program",
			planOf("1.0.0", "gem_exec", map[string]any{"gem": "widget"}),
			recipeOf("homebrew", map[string]any{"formula": "widget"}), Changed},
		{"another registry, same program",
			planOf("1.0.0", "download_file", address(release)),
			recipeOf("homebrew", map[string]any{"formula": "widget"}), Changed},
		{"another package in the same registry",
			planOf("1.0.0", "npm_exec", map[string]any{"package": "widget"}),
			recipeOf("npm_install", map[string]any{"package": "@acme/widget"}), Changed},
		{"same package, plan holds the primitive",
			planOf("1.0.0", "npm_exec", map[string]any{"package": "widget"}),
			recipeOf("npm_install", map[string]any{"package": "widget"}), Same},
		{"moved within the same project",
			planOf("1.0.0", "download_file", address(release)),
			recipeOf("download", address("https://github.com/acme/widget/archive/v{version}.tar.gz")), Same},
		{"moved to another project",
			planOf("1.0.0", "download_file", address(release)),
			recipeOf("download", address("https://github.com/other/widget/releases/download/v{version}/widget.tar.gz")), Changed},
		{"one kind of address replaced by the other, same project",
			planOf("1.0.0", "download_file", address(release)),
			recipeOf("download", address(raw)), Same},
		{"an address replaced by the release action, same project",
			planOf("1.0.0", "download_file", address(release)),
			recipeOf("github_archive", map[string]any{"repo": "Acme/Widget"}), Same},
		{"nested project on GitLab",
			planOf("1.0.0", "download_file", address("https://gitlab.com/acme/a/widget/-/archive/v1/widget.tar.gz")),
			recipeOf("download", address("https://gitlab.com/acme/b/widget/-/archive/v{version}/widget.tar.gz")), Changed},
		{"another file on the same host",
			planOf("1.0.0", "download_file", address("https://example.com/a/widget.tar.gz")),
			recipeOf("download", address("https://example.com/b/widget.tar.gz")), Same},
		{"another host",
			planOf("1.0.0", "download_file", address("https://example.com/widget.tar.gz")),
			recipeOf("download", address("https://example.org/widget.tar.gz")), Changed},
		{"same system package",
			planOf("1.0.0", "apt_install", map[string]any{"packages": []any{"widget"}}),
			recipeOf("apt_install", map[string]any{"packages": []any{"widget"}}), Same},
		{"another package manager",
			planOf("1.0.0", "apk_install", map[string]any{"packages": []any{"widget"}}),
			recipeOf("homebrew", map[string]any{"formula": "widget"}), Changed},
		{"PyPI spells a name in several ways",
			planOf("1.0.0", "pip_exec", map[string]any{"package": "Acme.Widget"}),
			recipeOf("pipx_install", map[string]any{"package": "acme-widget"}), Same},
		{"the recipe's own command, new version",
			planOf("1.0.0", "run_command", map[string]any{"command": "fetch 1.0.0"}),
			recipeOf("run_command", map[string]any{"command": "fetch {version}"}), Same},
		{"the recipe's own command was edited",
			planOf("1.0.0", "run_command", map[string]any{"command": "fetch 1.0.0"}),
			recipeOf("run_command", map[string]any{"command": "get {version}"}), Unknown},
		{"the plan names no source",
			planOf("1.0.0", "chmod", nil),
			recipeOf("homebrew", map[string]any{"formula": "widget"}), Unknown},
		{"the recipe names no source",
			planOf("1.0.0", "homebrew", map[string]any{"formula": "widget"}),
			recipeOf("chmod", nil), Unknown},
		{"the address comes from the version lookup",
			planOf("1.0.0", "download_file", address("https://example.com/widget.tar.gz")),
			recipeOf("download", address("{version.url}")), Deferred},
		{"no stored plan", nil,
			recipeOf("homebrew", map[string]any{"formula": "widget"}), NoRecord},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ts := &install.ToolState{
				ActiveVersion: "1.0.0",
				Versions:      map[string]install.VersionState{"1.0.0": {Plan: tt.plan}},
			}
			c := compareRecipe("widget", ts, tt.recipe, linuxTarget)
			if c.Verdict != tt.want {
				t.Errorf("verdict = %d, want %d (was %q, now %q)", c.Verdict, tt.want, c.Was, c.Now)
			}
		})
	}
}

// A tool that is hidden, or not installed at all, isn't asked about.
func TestCompareRecipe_NothingToAsk(t *testing.T) {
	other := recipeOf("homebrew", map[string]any{"formula": "widget"})
	hidden := &install.ToolState{
		ActiveVersion: "1.0.0",
		IsHidden:      true,
		Versions: map[string]install.VersionState{
			"1.0.0": {Plan: planOf("1.0.0", "gem_exec", map[string]any{"gem": "widget"})},
		},
	}
	for name, ts := range map[string]*install.ToolState{"hidden": hidden, "not installed": nil} {
		if c := compareRecipe("widget", ts, other, linuxTarget); c.Stops() {
			t.Errorf("%s: the comparison stops an update", name)
		}
	}
}

// ComparePlan decides what CompareRecipe had to leave open.
func TestComparePlan(t *testing.T) {
	ts := &install.ToolState{
		ActiveVersion: "1.0.0",
		Versions: map[string]install.VersionState{
			"1.0.0": {Plan: planOf("1.0.0", "download_file", map[string]any{"url": "https://example.com/widget-1.tar.gz"})},
		},
	}
	for address, want := range map[string]Verdict{
		"https://example.com/widget-2.tar.gz": Same,
		"https://example.org/widget-2.tar.gz": Changed,
	} {
		c := ComparePlan("widget", ts, planOf("2.0.0", "download_file", map[string]any{"url": address}))
		if c.Verdict != want {
			t.Errorf("%s: verdict = %d, want %d", address, c.Verdict, want)
		}
	}
}

func TestHeldLines(t *testing.T) {
	changed := &Held{
		Comparison: Comparison{
			Verdict: Changed, Tool: "widget", Installed: "0.6.0",
			Was: Set{{kindRubyGems, "widget"}}, Now: Set{{kindHomebrew, "widget"}},
		},
		Offered: "6.10.2",
	}
	want := []string{
		"widget now comes from a different source and wasn't updated.",
		"  installed: 0.6.0 from RubyGems (widget)",
		"  recipe:    6.10.2 from Homebrew (widget)",
		"To switch, run: tsuku install widget",
		"To keep 0.6.0, do nothing.",
	}
	assertLines(t, changed.Lines(), want)

	changed.Pin = "6"
	if got := changed.Lines()[3]; got != "To switch, run: tsuku install widget@6" {
		t.Errorf("a pinned tool's command = %q", got)
	}

	// tsuku install only names the package there, so it doesn't switch.
	changed.Now = Set{{kindApt, "widget"}, {kindSystem, "command widget"}}
	if got := changed.Lines()[3]; got != "To switch, install it with this system's package manager, then run: tsuku remove widget" {
		t.Errorf("a system package's advice = %q", got)
	}

	unknown := &Held{Comparison: Comparison{Verdict: Unknown, Tool: "widget", Installed: "1.0.0", unreadable: unreadablePlan}}
	assertLines(t, unknown.Lines(), []string{
		"widget wasn't updated: tsuku can't tell whether the recipe still installs the same program.",
		"  The plan stored with widget 1.0.0 doesn't show where it came from.",
		"To update it anyway, run: tsuku install widget",
		"To keep 1.0.0, do nothing.",
	})
	unknown.unreadable = unreadableRecipe
	if got := unknown.Lines()[1]; got != "  The recipe for widget doesn't show where the program comes from." {
		t.Errorf("an unreadable recipe is explained as %q", got)
	}
	unknown.unreadable = changedCommand
	if got := unknown.Lines()[1]; got != "  The recipe for widget installs it with a command of its own, and that command has changed." {
		t.Errorf("an edited command is explained as %q", got)
	}
}

func assertLines(t *testing.T, got, want []string) {
	t.Helper()
	if len(got) != len(want) {
		t.Fatalf("lines = %q, want %q", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("line %d = %q, want %q", i, got[i], want[i])
		}
	}
}
