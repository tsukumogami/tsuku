package recipe

import (
	"sort"
	"testing"
)

func TestRecipeFamilyPolicy_String(t *testing.T) {
	tests := []struct {
		policy RecipeFamilyPolicy
		want   string
	}{
		{FamilyNone, "FamilyNone"},
		{FamilyAgnostic, "FamilyAgnostic"},
		{FamilyVarying, "FamilyVarying"},
		{FamilySpecific, "FamilySpecific"},
		{FamilyMixed, "FamilyMixed"},
		{RecipeFamilyPolicy(99), "RecipeFamilyPolicy(99)"},
	}

	for _, tt := range tests {
		t.Run(tt.want, func(t *testing.T) {
			if got := tt.policy.String(); got != tt.want {
				t.Errorf("String() = %q, want %q", got, tt.want)
			}
		})
	}
}

// Helper to create a recipe with steps that have pre-set analysis
func makeRecipeWithAnalysis(steps []stepWithAnalysis) *Recipe {
	recipe := &Recipe{
		Metadata: MetadataSection{Name: "test"},
		Verify:   &VerifySection{Command: "test --version"},
	}
	for _, s := range steps {
		step := Step{
			Action: s.action,
			When:   s.when,
			Params: s.params,
		}
		step.SetAnalysis(s.analysis)
		recipe.Steps = append(recipe.Steps, step)
	}
	return recipe
}

type stepWithAnalysis struct {
	action   string
	when     *WhenClause
	params   map[string]interface{}
	analysis *StepAnalysis
}

func TestAnalyzeRecipe_FamilyNone(t *testing.T) {
	// Darwin-only recipe (when.os: darwin)
	recipe := makeRecipeWithAnalysis([]stepWithAnalysis{
		{
			action:   "download",
			analysis: &StepAnalysis{Constraint: &Constraint{OS: "darwin"}},
		},
	})

	analysis := AnalyzeRecipe(recipe)

	if analysis.Policy != FamilyNone {
		t.Errorf("expected FamilyNone, got %s", analysis.Policy)
	}
	if !analysis.SupportsDarwin {
		t.Error("expected SupportsDarwin=true")
	}
	if len(analysis.FamiliesUsed) != 0 {
		t.Errorf("expected empty FamiliesUsed, got %v", analysis.FamiliesUsed)
	}
}

func TestAnalyzeRecipe_FamilyAgnostic(t *testing.T) {
	// Recipe with download action, no family refs
	recipe := makeRecipeWithAnalysis([]stepWithAnalysis{
		{
			action:   "download",
			analysis: &StepAnalysis{Constraint: nil, FamilyVarying: false},
		},
	})

	analysis := AnalyzeRecipe(recipe)

	if analysis.Policy != FamilyAgnostic {
		t.Errorf("expected FamilyAgnostic, got %s", analysis.Policy)
	}
	if !analysis.SupportsDarwin {
		t.Error("expected SupportsDarwin=true for unconstrained step")
	}
}

func TestAnalyzeRecipe_FamilyVarying(t *testing.T) {
	// Recipe with {{linux_family}} in URL template
	recipe := makeRecipeWithAnalysis([]stepWithAnalysis{
		{
			action: "download",
			params: map[string]interface{}{
				"url": "https://example.com/{{linux_family}}/tool.tar.gz",
			},
			analysis: &StepAnalysis{Constraint: nil, FamilyVarying: true},
		},
	})

	analysis := AnalyzeRecipe(recipe)

	if analysis.Policy != FamilyVarying {
		t.Errorf("expected FamilyVarying, got %s", analysis.Policy)
	}
}

func TestAnalyzeRecipe_FamilySpecific_Single(t *testing.T) {
	// Recipe with only apt_install
	recipe := makeRecipeWithAnalysis([]stepWithAnalysis{
		{
			action:   "apt_install",
			analysis: &StepAnalysis{Constraint: &Constraint{OS: "linux", LinuxFamily: "debian"}},
		},
	})

	analysis := AnalyzeRecipe(recipe)

	if analysis.Policy != FamilySpecific {
		t.Errorf("expected FamilySpecific, got %s", analysis.Policy)
	}
	if !analysis.FamiliesUsed["debian"] {
		t.Error("expected debian in FamiliesUsed")
	}
	if len(analysis.FamiliesUsed) != 1 {
		t.Errorf("expected 1 family, got %d", len(analysis.FamiliesUsed))
	}
	// apt_install is linux-only, so no darwin
	if analysis.SupportsDarwin {
		t.Error("expected SupportsDarwin=false for linux-only step")
	}
}

func TestAnalyzeRecipe_FamilySpecific_Multi(t *testing.T) {
	// Recipe with apt_install + dnf_install
	recipe := makeRecipeWithAnalysis([]stepWithAnalysis{
		{
			action:   "apt_install",
			analysis: &StepAnalysis{Constraint: &Constraint{OS: "linux", LinuxFamily: "debian"}},
		},
		{
			action:   "dnf_install",
			analysis: &StepAnalysis{Constraint: &Constraint{OS: "linux", LinuxFamily: "rhel"}},
		},
	})

	analysis := AnalyzeRecipe(recipe)

	if analysis.Policy != FamilySpecific {
		t.Errorf("expected FamilySpecific, got %s", analysis.Policy)
	}
	if !analysis.FamiliesUsed["debian"] {
		t.Error("expected debian in FamiliesUsed")
	}
	if !analysis.FamiliesUsed["rhel"] {
		t.Error("expected rhel in FamiliesUsed")
	}
	if len(analysis.FamiliesUsed) != 2 {
		t.Errorf("expected 2 families, got %d", len(analysis.FamiliesUsed))
	}
}

func TestAnalyzeRecipe_FamilyMixed(t *testing.T) {
	// Recipe with download + apt_install
	recipe := makeRecipeWithAnalysis([]stepWithAnalysis{
		{
			action:   "download",
			analysis: &StepAnalysis{Constraint: nil, FamilyVarying: false},
		},
		{
			action:   "apt_install",
			analysis: &StepAnalysis{Constraint: &Constraint{OS: "linux", LinuxFamily: "debian"}},
		},
	})

	analysis := AnalyzeRecipe(recipe)

	if analysis.Policy != FamilyMixed {
		t.Errorf("expected FamilyMixed, got %s", analysis.Policy)
	}
	if !analysis.FamiliesUsed["debian"] {
		t.Error("expected debian in FamiliesUsed")
	}
}

func TestAnalyzeRecipe_ConstrainedPlusVarying(t *testing.T) {
	// Step with both family constraint AND {{linux_family}} interpolation
	// This step only runs on debian but uses interpolation
	recipe := makeRecipeWithAnalysis([]stepWithAnalysis{
		{
			action: "download",
			params: map[string]interface{}{
				"url": "https://example.com/{{linux_family}}-tool.tar.gz",
			},
			analysis: &StepAnalysis{
				Constraint:    &Constraint{LinuxFamily: "debian"},
				FamilyVarying: true,
			},
		},
	})

	analysis := AnalyzeRecipe(recipe)

	// Should be FamilySpecific because the interpolation is constrained to debian
	if analysis.Policy != FamilySpecific {
		t.Errorf("expected FamilySpecific for constrained+varying, got %s", analysis.Policy)
	}
	if !analysis.FamiliesUsed["debian"] {
		t.Error("expected debian in FamiliesUsed")
	}
	if len(analysis.FamiliesUsed) != 1 {
		t.Errorf("expected 1 family (not all families), got %d", len(analysis.FamiliesUsed))
	}
}

func TestAnalyzeRecipe_LinuxOnlyStep(t *testing.T) {
	// Step with when.os: linux (no family constraint)
	recipe := makeRecipeWithAnalysis([]stepWithAnalysis{
		{
			action:   "download",
			analysis: &StepAnalysis{Constraint: &Constraint{OS: "linux"}},
		},
	})

	analysis := AnalyzeRecipe(recipe)

	if analysis.Policy != FamilyAgnostic {
		t.Errorf("expected FamilyAgnostic, got %s", analysis.Policy)
	}
	if analysis.SupportsDarwin {
		t.Error("expected SupportsDarwin=false for linux-only step")
	}
}

func TestAnalyzeRecipe_NilAnalysis(t *testing.T) {
	// Recipe with step that has nil analysis (backward compat)
	recipe := &Recipe{
		Metadata: MetadataSection{Name: "test"},
		Steps: []Step{
			{Action: "download"},
		},
		Verify: &VerifySection{Command: "test --version"},
	}

	analysis := AnalyzeRecipe(recipe)

	// Should treat as unconstrained
	if analysis.Policy != FamilyAgnostic {
		t.Errorf("expected FamilyAgnostic for nil analysis, got %s", analysis.Policy)
	}
	if !analysis.SupportsDarwin {
		t.Error("expected SupportsDarwin=true for nil analysis")
	}
}

func TestSupportedPlatforms_FamilyNone(t *testing.T) {
	// Darwin-only recipe
	recipe := makeRecipeWithAnalysis([]stepWithAnalysis{
		{
			action:   "brew_install",
			analysis: &StepAnalysis{Constraint: &Constraint{OS: "darwin"}},
		},
	})

	platforms := SupportedPlatforms(recipe)

	// Should only have darwin platforms
	if len(platforms) != 2 {
		t.Errorf("expected 2 platforms, got %d", len(platforms))
	}
	for _, p := range platforms {
		if p.OS != "darwin" {
			t.Errorf("expected only darwin platforms, got %s", p.OS)
		}
		if p.LinuxFamily != "" {
			t.Errorf("expected no LinuxFamily for darwin, got %s", p.LinuxFamily)
		}
	}
}

func TestSupportedPlatforms_FamilyAgnostic(t *testing.T) {
	// Generic recipe
	recipe := makeRecipeWithAnalysis([]stepWithAnalysis{
		{
			action:   "download",
			analysis: &StepAnalysis{Constraint: nil},
		},
	})

	platforms := SupportedPlatforms(recipe)

	// Should have darwin + generic linux (4 total)
	if len(platforms) != 4 {
		t.Errorf("expected 4 platforms, got %d", len(platforms))
	}

	// Check no linux_family is set
	for _, p := range platforms {
		if p.OS == "linux" && p.LinuxFamily != "" {
			t.Errorf("expected no LinuxFamily for FamilyAgnostic, got %s", p.LinuxFamily)
		}
	}
}

func TestSupportedPlatforms_FamilyVarying(t *testing.T) {
	// Recipe with {{linux_family}} interpolation
	recipe := makeRecipeWithAnalysis([]stepWithAnalysis{
		{
			action:   "download",
			analysis: &StepAnalysis{Constraint: nil, FamilyVarying: true},
		},
	})

	platforms := SupportedPlatforms(recipe)

	// Should have darwin (2) + all linux families (5 * 2 = 10) = 12
	expectedCount := 2 + len(AllLinuxFamilies)*2
	if len(platforms) != expectedCount {
		t.Errorf("expected %d platforms, got %d", expectedCount, len(platforms))
	}

	// Verify all families are present
	familiesFound := make(map[string]bool)
	for _, p := range platforms {
		if p.OS == "linux" && p.LinuxFamily != "" {
			familiesFound[p.LinuxFamily] = true
		}
	}
	for _, family := range AllLinuxFamilies {
		if !familiesFound[family] {
			t.Errorf("expected family %s to be present", family)
		}
	}
}

func TestSupportedPlatforms_FamilySpecific(t *testing.T) {
	// apt_install only
	recipe := makeRecipeWithAnalysis([]stepWithAnalysis{
		{
			action:   "apt_install",
			analysis: &StepAnalysis{Constraint: &Constraint{OS: "linux", LinuxFamily: "debian"}},
		},
	})

	platforms := SupportedPlatforms(recipe)

	// Should have only debian linux (2 arches) = 2
	if len(platforms) != 2 {
		t.Errorf("expected 2 platforms, got %d", len(platforms))
	}

	for _, p := range platforms {
		if p.OS != "linux" {
			t.Errorf("expected only linux platforms, got %s", p.OS)
		}
		if p.LinuxFamily != "debian" {
			t.Errorf("expected LinuxFamily=debian, got %s", p.LinuxFamily)
		}
	}
}

func TestSupportedPlatforms_FamilyMixed(t *testing.T) {
	// download + apt_install
	recipe := makeRecipeWithAnalysis([]stepWithAnalysis{
		{
			action:   "download",
			analysis: &StepAnalysis{Constraint: nil},
		},
		{
			action:   "apt_install",
			analysis: &StepAnalysis{Constraint: &Constraint{OS: "linux", LinuxFamily: "debian"}},
		},
	})

	platforms := SupportedPlatforms(recipe)

	// Should have darwin (2) + all linux families (5 * 2 = 10) = 12
	expectedCount := 2 + len(AllLinuxFamilies)*2
	if len(platforms) != expectedCount {
		t.Errorf("expected %d platforms, got %d", expectedCount, len(platforms))
	}
}

func TestSupportedPlatforms_Architectures(t *testing.T) {
	// Verify both amd64 and arm64 are included
	recipe := makeRecipeWithAnalysis([]stepWithAnalysis{
		{
			action:   "download",
			analysis: &StepAnalysis{Constraint: nil},
		},
	})

	platforms := SupportedPlatforms(recipe)

	archCounts := make(map[string]int)
	for _, p := range platforms {
		archCounts[p.Arch]++
	}

	if archCounts["amd64"] == 0 {
		t.Error("expected amd64 architecture")
	}
	if archCounts["arm64"] == 0 {
		t.Error("expected arm64 architecture")
	}
}

func TestAllLinuxFamilies(t *testing.T) {
	// Verify the expected families are present
	expected := []string{"debian", "rhel", "arch", "alpine", "suse"}

	if len(AllLinuxFamilies) != len(expected) {
		t.Errorf("expected %d families, got %d", len(expected), len(AllLinuxFamilies))
	}

	// Sort for comparison
	sortedExpected := make([]string, len(expected))
	copy(sortedExpected, expected)
	sort.Strings(sortedExpected)

	sortedActual := make([]string, len(AllLinuxFamilies))
	copy(sortedActual, AllLinuxFamilies)
	sort.Strings(sortedActual)

	for i := range sortedExpected {
		if sortedExpected[i] != sortedActual[i] {
			t.Errorf("family mismatch at %d: expected %s, got %s", i, sortedExpected[i], sortedActual[i])
		}
	}
}

func TestAnalyzeRecipe_EmptyRecipe(t *testing.T) {
	// Recipe with no steps
	recipe := &Recipe{
		Metadata: MetadataSection{Name: "empty"},
		Steps:    []Step{},
		Verify:   &VerifySection{Command: "test --version"},
	}

	analysis := AnalyzeRecipe(recipe)

	// Empty recipe has no Linux or Darwin steps
	if analysis.Policy != FamilyNone {
		t.Errorf("expected FamilyNone for empty recipe, got %s", analysis.Policy)
	}
	if analysis.SupportsDarwin {
		t.Error("expected SupportsDarwin=false for empty recipe")
	}
}

func TestSupportedPlatforms_EmptyRecipe(t *testing.T) {
	recipe := &Recipe{
		Metadata: MetadataSection{Name: "empty"},
		Steps:    []Step{},
		Verify:   &VerifySection{Command: "test --version"},
	}

	platforms := SupportedPlatforms(recipe)

	if len(platforms) != 0 {
		t.Errorf("expected 0 platforms for empty recipe, got %d", len(platforms))
	}
}

func TestSupportedPlatforms_SupportedOSLinuxOnly(t *testing.T) {
	// Recipe with steps that support both darwin and linux,
	// but metadata restricts to linux only
	recipe := makeRecipeWithAnalysis([]stepWithAnalysis{
		{
			action:   "download",
			analysis: &StepAnalysis{Constraint: nil}, // Supports both OS
		},
	})
	recipe.Metadata.SupportedOS = []string{"linux"}

	platforms := SupportedPlatforms(recipe)

	// Should only have linux platforms (2 arches), no darwin
	if len(platforms) != 2 {
		t.Errorf("expected 2 platforms, got %d", len(platforms))
	}

	for _, p := range platforms {
		if p.OS != "linux" {
			t.Errorf("expected only linux platforms, got %s", p.OS)
		}
	}
}

func TestSupportedPlatforms_SupportedOSDarwinOnly(t *testing.T) {
	// Recipe with steps that support both darwin and linux,
	// but metadata restricts to darwin only
	recipe := makeRecipeWithAnalysis([]stepWithAnalysis{
		{
			action:   "download",
			analysis: &StepAnalysis{Constraint: nil}, // Supports both OS
		},
	})
	recipe.Metadata.SupportedOS = []string{"darwin"}

	platforms := SupportedPlatforms(recipe)

	// Should only have darwin platforms (2 arches)
	if len(platforms) != 2 {
		t.Errorf("expected 2 platforms, got %d", len(platforms))
	}

	for _, p := range platforms {
		if p.OS != "darwin" {
			t.Errorf("expected only darwin platforms, got %s", p.OS)
		}
	}
}

func TestSupportedPlatforms_SupportedArchAmd64Only(t *testing.T) {
	// Recipe restricted to amd64 only
	recipe := makeRecipeWithAnalysis([]stepWithAnalysis{
		{
			action:   "download",
			analysis: &StepAnalysis{Constraint: nil}, // Supports both OS
		},
	})
	recipe.Metadata.SupportedArch = []string{"amd64"}

	platforms := SupportedPlatforms(recipe)

	// Should have darwin/amd64 + linux/amd64 = 2 platforms
	if len(platforms) != 2 {
		t.Errorf("expected 2 platforms, got %d", len(platforms))
	}

	for _, p := range platforms {
		if p.Arch != "amd64" {
			t.Errorf("expected only amd64 arch, got %s", p.Arch)
		}
	}
}

func TestSupportedPlatforms_UnsupportedPlatforms(t *testing.T) {
	// Recipe that excludes darwin/arm64
	recipe := makeRecipeWithAnalysis([]stepWithAnalysis{
		{
			action:   "download",
			analysis: &StepAnalysis{Constraint: nil}, // Supports both OS
		},
	})
	recipe.Metadata.UnsupportedPlatforms = []string{"darwin/arm64"}

	platforms := SupportedPlatforms(recipe)

	// Should have darwin/amd64 + linux/amd64 + linux/arm64 = 3 platforms
	if len(platforms) != 3 {
		t.Errorf("expected 3 platforms, got %d", len(platforms))
	}

	// Verify darwin/arm64 is excluded
	for _, p := range platforms {
		if p.OS == "darwin" && p.Arch == "arm64" {
			t.Error("darwin/arm64 should be excluded")
		}
	}
}

func TestAnalyzeRecipe_LibcMuslOnly(t *testing.T) {
	// Recipe with only musl-constrained steps -> FamilySpecific with alpine
	recipe := makeRecipeWithAnalysis([]stepWithAnalysis{
		{
			action:   "download",
			analysis: &StepAnalysis{Constraint: &Constraint{OS: "linux", Libc: "musl"}},
		},
	})

	analysis := AnalyzeRecipe(recipe)

	if analysis.Policy != FamilySpecific {
		t.Errorf("expected FamilySpecific, got %s", analysis.Policy)
	}
	if !analysis.FamiliesUsed["alpine"] {
		t.Error("expected alpine in FamiliesUsed")
	}
	if len(analysis.FamiliesUsed) != 1 {
		t.Errorf("expected 1 family, got %d: %v", len(analysis.FamiliesUsed), analysis.FamiliesUsed)
	}
}

func TestAnalyzeRecipe_LibcGlibcOnly(t *testing.T) {
	// Recipe with only glibc-constrained steps -> FamilySpecific with debian/rhel/arch/suse
	recipe := makeRecipeWithAnalysis([]stepWithAnalysis{
		{
			action:   "download",
			analysis: &StepAnalysis{Constraint: &Constraint{OS: "linux", Libc: "glibc"}},
		},
	})

	analysis := AnalyzeRecipe(recipe)

	if analysis.Policy != FamilySpecific {
		t.Errorf("expected FamilySpecific, got %s", analysis.Policy)
	}
	for _, f := range []string{"debian", "rhel", "arch", "suse"} {
		if !analysis.FamiliesUsed[f] {
			t.Errorf("expected %s in FamiliesUsed", f)
		}
	}
	if analysis.FamiliesUsed["alpine"] {
		t.Error("alpine should not be in FamiliesUsed for glibc-only")
	}
	if len(analysis.FamiliesUsed) != 4 {
		t.Errorf("expected 4 families, got %d: %v", len(analysis.FamiliesUsed), analysis.FamiliesUsed)
	}
}

func TestAnalyzeRecipe_LibcBothSplit(t *testing.T) {
	// Recipe with separate glibc and musl steps -> FamilySpecific with all 5 families
	recipe := makeRecipeWithAnalysis([]stepWithAnalysis{
		{
			action:   "download",
			analysis: &StepAnalysis{Constraint: &Constraint{OS: "linux", Libc: "glibc"}},
		},
		{
			action:   "download",
			analysis: &StepAnalysis{Constraint: &Constraint{OS: "linux", Libc: "musl"}},
		},
	})

	analysis := AnalyzeRecipe(recipe)

	if analysis.Policy != FamilySpecific {
		t.Errorf("expected FamilySpecific, got %s", analysis.Policy)
	}
	for _, f := range AllLinuxFamilies {
		if !analysis.FamiliesUsed[f] {
			t.Errorf("expected %s in FamiliesUsed", f)
		}
	}
	if len(analysis.FamiliesUsed) != len(AllLinuxFamilies) {
		t.Errorf("expected %d families, got %d", len(AllLinuxFamilies), len(analysis.FamiliesUsed))
	}
}

func TestAnalyzeRecipe_LibcMixedWithUnconstrained(t *testing.T) {
	// Recipe with libc-constrained + unconstrained steps -> FamilyMixed
	recipe := makeRecipeWithAnalysis([]stepWithAnalysis{
		{
			action:   "download",
			analysis: &StepAnalysis{Constraint: &Constraint{OS: "linux", Libc: "musl"}},
		},
		{
			action:   "download",
			analysis: &StepAnalysis{Constraint: nil, FamilyVarying: false},
		},
	})

	analysis := AnalyzeRecipe(recipe)

	if analysis.Policy != FamilyMixed {
		t.Errorf("expected FamilyMixed, got %s", analysis.Policy)
	}
	if !analysis.FamiliesUsed["alpine"] {
		t.Error("expected alpine in FamiliesUsed")
	}
}

func TestSupportedPlatforms_LibcConstraints(t *testing.T) {
	// Golden plan scripts pass each of these platforms to tsuku eval.
	r := makeRecipeWithAnalysis([]stepWithAnalysis{
		{analysis: &StepAnalysis{Constraint: &Constraint{OS: "linux", LinuxFamily: "alpine"}}},
		{analysis: &StepAnalysis{Constraint: &Constraint{OS: "linux", LinuxFamily: "debian"}}},
	})
	r.Metadata.UnsupportedPlatforms = []string{"linux/arm64/musl"}
	got := SupportedPlatforms(r)
	if len(got) != 3 {
		t.Errorf("want both Debian architectures and Alpine amd64, got %v", got)
	}
	for _, p := range got {
		if p.LinuxFamily == "alpine" && p.Arch == "arm64" {
			t.Errorf("excluded platform %v listed", p)
		}
	}

	r.Steps = append(r.Steps, Step{Action: "download"})
	r.Metadata.SupportedLibc = []string{"glibc"}
	got = SupportedPlatforms(r)
	if len(got) != 2+2*len(FamiliesForLibc("glibc")) {
		t.Errorf("want macOS and all glibc families, got %v", got)
	}
	for _, p := range got {
		if p.LinuxFamily == "alpine" {
			t.Errorf("glibc-only recipe lists %v", p)
		}
	}

	// With just an Alpine step left, jq '.supported_platforms[]' needs an empty array.
	r.Steps = r.Steps[:1]
	if got := SupportedPlatforms(r); got == nil || len(got) != 0 {
		t.Errorf("want an empty platform array, got %#v", got)
	}
}

func TestSupportedPlatforms_LibcMuslOnly(t *testing.T) {
	// Only musl steps -> only alpine platforms
	recipe := makeRecipeWithAnalysis([]stepWithAnalysis{
		{
			action:   "download",
			analysis: &StepAnalysis{Constraint: &Constraint{OS: "linux", Libc: "musl"}},
		},
	})

	platforms := SupportedPlatforms(recipe)

	// Should have only alpine/amd64 + alpine/arm64 = 2
	if len(platforms) != 2 {
		t.Errorf("expected 2 platforms, got %d: %v", len(platforms), platforms)
	}
	for _, p := range platforms {
		if p.OS != "linux" {
			t.Errorf("expected linux, got %s", p.OS)
		}
		if p.LinuxFamily != "alpine" {
			t.Errorf("expected LinuxFamily=alpine, got %s", p.LinuxFamily)
		}
	}
}

func TestAnalyzeRecipe_LibcWithLinuxFamilyPreference(t *testing.T) {
	// Step with both LinuxFamily and Libc set -- LinuxFamily takes precedence
	recipe := makeRecipeWithAnalysis([]stepWithAnalysis{
		{
			action:   "download",
			analysis: &StepAnalysis{Constraint: &Constraint{OS: "linux", LinuxFamily: "alpine", Libc: "musl"}},
		},
	})

	analysis := AnalyzeRecipe(recipe)

	// LinuxFamily branch runs first, so FamilySpecific with only alpine
	if analysis.Policy != FamilySpecific {
		t.Errorf("expected FamilySpecific, got %s", analysis.Policy)
	}
	if !analysis.FamiliesUsed["alpine"] {
		t.Error("expected alpine in FamiliesUsed")
	}
	if len(analysis.FamiliesUsed) != 1 {
		t.Errorf("expected 1 family, got %d", len(analysis.FamiliesUsed))
	}
}

func TestFamiliesForLibc(t *testing.T) {
	musl := FamiliesForLibc("musl")
	if len(musl) != 1 || musl[0] != "alpine" {
		t.Errorf("FamiliesForLibc(musl) = %v, want [alpine]", musl)
	}

	glibc := FamiliesForLibc("glibc")
	expected := map[string]bool{"debian": true, "rhel": true, "arch": true, "suse": true}
	if len(glibc) != len(expected) {
		t.Errorf("FamiliesForLibc(glibc) has %d families, want %d", len(glibc), len(expected))
	}
	for _, f := range glibc {
		if !expected[f] {
			t.Errorf("unexpected family %q in FamiliesForLibc(glibc)", f)
		}
	}
}

func TestSupportedPlatforms_FamilyVaryingWithSupportedOSLinux(t *testing.T) {
	// Recipe with family-varying steps but linux-only metadata
	recipe := makeRecipeWithAnalysis([]stepWithAnalysis{
		{
			action:   "download",
			analysis: &StepAnalysis{Constraint: nil, FamilyVarying: true},
		},
	})
	recipe.Metadata.SupportedOS = []string{"linux"}

	platforms := SupportedPlatforms(recipe)

	// Should have all linux families (5 * 2 = 10), no darwin
	expectedCount := len(AllLinuxFamilies) * 2
	if len(platforms) != expectedCount {
		t.Errorf("expected %d platforms, got %d", expectedCount, len(platforms))
	}

	for _, p := range platforms {
		if p.OS != "linux" {
			t.Errorf("expected only linux platforms, got %s", p.OS)
		}
	}
}
