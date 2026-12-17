package executor

import (
	"testing"

	"github.com/tsukumogami/tsuku/internal/platform"
	"github.com/tsukumogami/tsuku/internal/recipe"
)

func TestFilterStepsByTarget(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name     string
		steps    []recipe.Step
		target   platform.Target
		wantLen  int
		wantActs []string // expected action names in order
	}{
		{
			name:     "empty steps returns empty",
			steps:    []recipe.Step{},
			target:   platform.NewTarget("linux/amd64", "debian", "glibc", ""),
			wantLen:  0,
			wantActs: nil,
		},
		{
			name: "steps with no constraints pass through",
			steps: []recipe.Step{
				{Action: "download_file", Params: map[string]interface{}{}},
				{Action: "extract", Params: map[string]interface{}{}},
			},
			target:   platform.NewTarget("linux/amd64", "debian", "glibc", ""),
			wantLen:  2,
			wantActs: []string{"download_file", "extract"},
		},
		{
			name: "apt_install filtered out for rhel target",
			steps: []recipe.Step{
				{Action: "apt_install", Params: map[string]interface{}{"packages": []interface{}{"curl"}}},
			},
			target:   platform.NewTarget("linux/amd64", "rhel", "glibc", ""),
			wantLen:  0,
			wantActs: nil,
		},
		{
			name: "brew_cask filtered out for linux/amd64 target",
			steps: []recipe.Step{
				{Action: "brew_cask", Params: map[string]interface{}{"packages": []interface{}{"docker"}}},
			},
			target:   platform.NewTarget("linux/amd64", "debian", "glibc", ""),
			wantLen:  0,
			wantActs: nil,
		},
		{
			name: "apt_install passes for debian target",
			steps: []recipe.Step{
				{Action: "apt_install", Params: map[string]interface{}{"packages": []interface{}{"curl"}}},
			},
			target:   platform.NewTarget("linux/amd64", "debian", "glibc", ""),
			wantLen:  1,
			wantActs: []string{"apt_install"},
		},
		{
			name: "brew_cask passes for darwin target",
			steps: []recipe.Step{
				{Action: "brew_cask", Params: map[string]interface{}{"packages": []interface{}{"docker"}}},
			},
			target:   platform.NewTarget("darwin/arm64", "", "", ""),
			wantLen:  1,
			wantActs: []string{"brew_cask"},
		},
		{
			name: "dnf_install passes for rhel target",
			steps: []recipe.Step{
				{Action: "dnf_install", Params: map[string]interface{}{"packages": []interface{}{"docker"}}},
			},
			target:   platform.NewTarget("linux/amd64", "rhel", "glibc", ""),
			wantLen:  1,
			wantActs: []string{"dnf_install"},
		},
		{
			name: "pacman_install filtered out for debian target",
			steps: []recipe.Step{
				{Action: "pacman_install", Params: map[string]interface{}{"packages": []interface{}{"curl"}}},
			},
			target:   platform.NewTarget("linux/amd64", "debian", "glibc", ""),
			wantLen:  0,
			wantActs: nil,
		},
		{
			name: "step with explicit when clause filtered correctly",
			steps: []recipe.Step{
				{
					Action: "download_file",
					When:   &recipe.WhenClause{OS: []string{"linux"}},
					Params: map[string]interface{}{},
				},
			},
			target:   platform.NewTarget("darwin/arm64", "", "", ""),
			wantLen:  0,
			wantActs: nil,
		},
		{
			name: "step with explicit when clause passes when matched",
			steps: []recipe.Step{
				{
					Action: "download_file",
					When:   &recipe.WhenClause{OS: []string{"linux"}},
					Params: map[string]interface{}{},
				},
			},
			target:   platform.NewTarget("linux/amd64", "debian", "glibc", ""),
			wantLen:  1,
			wantActs: []string{"download_file"},
		},
		{
			name: "mixed steps filtered correctly for debian target",
			steps: []recipe.Step{
				{Action: "apt_install", Params: map[string]interface{}{"packages": []interface{}{"curl"}}},
				{Action: "brew_cask", Params: map[string]interface{}{"packages": []interface{}{"docker"}}},
				{Action: "dnf_install", Params: map[string]interface{}{"packages": []interface{}{"docker"}}},
				{Action: "download_file", Params: map[string]interface{}{}},
			},
			target:   platform.NewTarget("linux/amd64", "debian", "glibc", ""),
			wantLen:  2,
			wantActs: []string{"apt_install", "download_file"},
		},
		{
			name: "mixed steps filtered correctly for darwin target",
			steps: []recipe.Step{
				{Action: "apt_install", Params: map[string]interface{}{"packages": []interface{}{"curl"}}},
				{Action: "brew_cask", Params: map[string]interface{}{"packages": []interface{}{"docker"}}},
				{Action: "brew_install", Params: map[string]interface{}{"packages": []interface{}{"wget"}}},
				{Action: "download_file", Params: map[string]interface{}{}},
			},
			target:   platform.NewTarget("darwin/arm64", "", "", ""),
			wantLen:  3,
			wantActs: []string{"brew_cask", "brew_install", "download_file"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got := FilterStepsByTarget(tt.steps, tt.target)
			if len(got) != tt.wantLen {
				t.Errorf("FilterStepsByTarget() returned %d steps, want %d", len(got), tt.wantLen)
			}
			if tt.wantActs != nil {
				for i, step := range got {
					if i >= len(tt.wantActs) {
						t.Errorf("unexpected step at index %d: %s", i, step.Action)
						continue
					}
					if step.Action != tt.wantActs[i] {
						t.Errorf("step[%d].Action = %s, want %s", i, step.Action, tt.wantActs[i])
					}
				}
			}
		})
	}
}

func TestStepMatchesTarget(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name   string
		step   recipe.Step
		target platform.Target
		want   bool
	}{
		{
			name:   "action without constraint matches any target",
			step:   recipe.Step{Action: "extract", Params: map[string]interface{}{}},
			target: platform.NewTarget("linux/amd64", "rhel", "glibc", ""),
			want:   true,
		},
		{
			name:   "apt_install matches debian",
			step:   recipe.Step{Action: "apt_install", Params: map[string]interface{}{"packages": []interface{}{"curl"}}},
			target: platform.NewTarget("linux/amd64", "debian", "glibc", ""),
			want:   true,
		},
		{
			name:   "apt_install does not match rhel",
			step:   recipe.Step{Action: "apt_install", Params: map[string]interface{}{"packages": []interface{}{"curl"}}},
			target: platform.NewTarget("linux/amd64", "rhel", "glibc", ""),
			want:   false,
		},
		{
			name:   "brew_install matches darwin",
			step:   recipe.Step{Action: "brew_install", Params: map[string]interface{}{"packages": []interface{}{"curl"}}},
			target: platform.NewTarget("darwin/arm64", "", "", ""),
			want:   true,
		},
		{
			name:   "brew_install does not match linux",
			step:   recipe.Step{Action: "brew_install", Params: map[string]interface{}{"packages": []interface{}{"curl"}}},
			target: platform.NewTarget("linux/amd64", "debian", "glibc", ""),
			want:   false,
		},
		{
			name: "when clause OS mismatch",
			step: recipe.Step{
				Action: "download_file",
				When:   &recipe.WhenClause{OS: []string{"darwin"}},
				Params: map[string]interface{}{},
			},
			target: platform.NewTarget("linux/amd64", "debian", "glibc", ""),
			want:   false,
		},
		{
			name: "when clause platform mismatch",
			step: recipe.Step{
				Action: "download_file",
				When:   &recipe.WhenClause{Platform: []string{"darwin/arm64"}},
				Params: map[string]interface{}{},
			},
			target: platform.NewTarget("linux/amd64", "debian", "glibc", ""),
			want:   false,
		},
		{
			name: "when clause platform match",
			step: recipe.Step{
				Action: "download_file",
				When:   &recipe.WhenClause{Platform: []string{"linux/amd64"}},
				Params: map[string]interface{}{},
			},
			target: platform.NewTarget("linux/amd64", "debian", "glibc", ""),
			want:   true,
		},
		{
			name: "implicit constraint passes but when clause fails",
			step: recipe.Step{
				Action: "apt_install",
				When:   &recipe.WhenClause{Platform: []string{"linux/arm64"}},
				Params: map[string]interface{}{"packages": []interface{}{"curl"}},
			},
			target: platform.NewTarget("linux/amd64", "debian", "glibc", ""),
			want:   false,
		},
		{
			name: "both implicit constraint and when clause pass",
			step: recipe.Step{
				Action: "apt_install",
				When:   &recipe.WhenClause{Platform: []string{"linux/amd64"}},
				Params: map[string]interface{}{"packages": []interface{}{"curl"}},
			},
			target: platform.NewTarget("linux/amd64", "debian", "glibc", ""),
			want:   true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got := stepMatchesTarget(tt.step, tt.target)
			if got != tt.want {
				t.Errorf("stepMatchesTarget() = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestFilterStepsByTarget_GPU(t *testing.T) {
	t.Parallel()

	steps := []recipe.Step{
		{
			Action: "chmod",
			When:   &recipe.WhenClause{GPU: []string{"nvidia"}},
			Params: map[string]interface{}{"path": "cuda-binary", "mode": "0755"},
		},
		{
			Action: "chmod",
			When:   &recipe.WhenClause{GPU: []string{"amd", "intel"}},
			Params: map[string]interface{}{"path": "vulkan-binary", "mode": "0755"},
		},
		{
			Action: "chmod",
			When:   &recipe.WhenClause{GPU: []string{"none"}},
			Params: map[string]interface{}{"path": "cpu-binary", "mode": "0755"},
		},
		{
			Action: "install_binaries",
			Params: map[string]interface{}{"files": []interface{}{"tool"}},
		},
	}

	tests := []struct {
		name     string
		target   platform.Target
		wantLen  int
		wantActs []string
	}{
		{
			name:     "nvidia GPU selects nvidia step plus unconditional",
			target:   platform.NewTarget("linux/amd64", "debian", "glibc", "nvidia"),
			wantLen:  2,
			wantActs: []string{"chmod", "install_binaries"},
		},
		{
			name:     "amd GPU selects amd/intel step plus unconditional",
			target:   platform.NewTarget("linux/amd64", "debian", "glibc", "amd"),
			wantLen:  2,
			wantActs: []string{"chmod", "install_binaries"},
		},
		{
			name:     "no GPU selects none step plus unconditional",
			target:   platform.NewTarget("linux/amd64", "debian", "glibc", "none"),
			wantLen:  2,
			wantActs: []string{"chmod", "install_binaries"},
		},
		{
			name:     "empty GPU string excludes all GPU-filtered steps",
			target:   platform.NewTarget("linux/amd64", "debian", "glibc", ""),
			wantLen:  1,
			wantActs: []string{"install_binaries"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got := FilterStepsByTarget(steps, tt.target)
			if len(got) != tt.wantLen {
				t.Errorf("FilterStepsByTarget() returned %d steps, want %d", len(got), tt.wantLen)
			}
			if tt.wantActs != nil {
				for i, step := range got {
					if i >= len(tt.wantActs) {
						break
					}
					if step.Action != tt.wantActs[i] {
						t.Errorf("step[%d].Action = %s, want %s", i, step.Action, tt.wantActs[i])
					}
				}
			}
		})
	}
}

// bunkiLikeRecipe mirrors a desktop app recipe: a Linux-only archive step
// installs a launcher binary, and a macOS-only app_bundle step installs the
// app with no binary of its own.
func bunkiLikeRecipe() *recipe.Recipe {
	return &recipe.Recipe{
		Metadata: recipe.MetadataSection{Name: "bunki"},
		Steps: []recipe.Step{
			{
				Action: "github_archive",
				When:   &recipe.WhenClause{OS: []string{"linux"}},
				Params: map[string]interface{}{
					"repo":     "tsukumogami/bunki",
					"binaries": []interface{}{"bunki-launcher"},
				},
			},
			{
				Action: "app_bundle",
				When:   &recipe.WhenClause{OS: []string{"darwin"}},
				Params: map[string]interface{}{"app_name": "bunki.app"},
			},
		},
	}
}

func TestBinariesForTarget_LinuxOnlyBinary(t *testing.T) {
	t.Parallel()

	r := bunkiLikeRecipe()

	darwin := BinariesForTarget(r, platform.NewTarget("darwin/arm64", "", "", "apple"))
	for _, b := range darwin {
		if b == "bunki-launcher" || b == "bin/bunki-launcher" {
			t.Errorf("BinariesForTarget(darwin) = %q, want no bunki-launcher: only a linux step installs it", darwin)
		}
	}

	linux := BinariesForTarget(r, platform.NewTarget("linux/amd64", "debian", "glibc", "none"))
	if len(linux) != 1 || linux[0] != "bin/bunki-launcher" {
		t.Errorf("BinariesForTarget(linux) = %q, want [bin/bunki-launcher]", linux)
	}

	if len(r.Steps) != 2 {
		t.Errorf("BinariesForTarget modified the recipe: %d steps, want 2", len(r.Steps))
	}
}

func TestBinariesForTarget_NoWhenClauses(t *testing.T) {
	t.Parallel()

	r := &recipe.Recipe{
		Metadata: recipe.MetadataSection{Name: "tool"},
		Steps: []recipe.Step{
			{Action: "cargo_install", Params: map[string]interface{}{
				"crate":       "tool",
				"executables": []interface{}{"tool", "tool-helper"},
			}},
		},
	}

	got := BinariesForTarget(r, platform.NewTarget("darwin/arm64", "", "", "apple"))
	want := r.ExtractBinaries()
	if len(got) != len(want) {
		t.Fatalf("BinariesForTarget = %q, want %q (same as ExtractBinaries)", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("BinariesForTarget[%d] = %q, want %q", i, got[i], want[i])
		}
	}
}

func TestBinariesForTarget_MetadataBinariesWin(t *testing.T) {
	t.Parallel()

	r := bunkiLikeRecipe()
	r.Metadata.Binaries = []string{"bin/declared"}

	got := BinariesForTarget(r, platform.NewTarget("darwin/arm64", "", "", "apple"))
	if len(got) != 1 || got[0] != "bin/declared" {
		t.Errorf("BinariesForTarget = %q, want [bin/declared] from metadata.binaries", got)
	}
}

func TestBinariesForTarget_NilRecipe(t *testing.T) {
	t.Parallel()

	if got := BinariesForTarget(nil, platform.NewTarget("linux/amd64", "", "", "")); got != nil {
		t.Errorf("BinariesForTarget(nil) = %q, want nil", got)
	}
}
