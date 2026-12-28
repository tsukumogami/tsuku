package recipe

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestRetired(t *testing.T) {
	const reason = "Its project ended in March; use newtool instead."
	all := []string{"linux/amd64", "linux/arm64", "darwin/amd64", "darwin/arm64"}
	allLibcs := []string{"linux/amd64/glibc", "linux/amd64/musl", "linux/arm64/glibc", "linux/arm64/musl", "darwin/amd64", "darwin/arm64"}
	for _, tc := range []struct {
		name    string
		limits  MetadataSection
		retired bool
		valid   bool
	}{
		{"no system", MetadataSection{SupportedOS: []string{}, UnsupportedReason: reason}, true, true},
		{"no architecture", MetadataSection{SupportedArch: []string{}, UnsupportedReason: reason}, true, true},
		{"every platform listed", MetadataSection{UnsupportedPlatforms: all, UnsupportedReason: reason}, true, true},
		{"one system and its platforms listed", MetadataSection{SupportedOS: []string{"linux"}, UnsupportedPlatforms: all[:2], UnsupportedReason: reason}, true, true},
		{"no reason", MetadataSection{SupportedOS: []string{}}, false, false},
		{"one platform left", MetadataSection{UnsupportedPlatforms: all[1:], UnsupportedReason: reason}, false, true},
		{"a reason alone", MetadataSection{UnsupportedReason: reason}, false, true},
		// Only os/arch entries count, so this one keeps the warning.
		{"every libc listed", MetadataSection{UnsupportedPlatforms: allLibcs, UnsupportedReason: reason}, false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tc.limits.Name = "oldtool"
			r := &Recipe{Metadata: tc.limits, Steps: []Step{{
				Action: "download",
				Params: map[string]interface{}{"os_mapping": map[string]interface{}{"linux": "Linux"}},
			}}}
			if tc.name == "one platform left" {
				r.Steps = nil
			}
			if got := r.Retired(); got != tc.retired {
				t.Errorf("Retired() = %v, want %v", got, tc.retired)
			}
			_, err := r.ValidatePlatformConstraints()
			if valid := err == nil; valid != tc.valid {
				t.Errorf("ValidatePlatformConstraints() = %v, want valid: %v", err, tc.valid)
			}
			refusal := r.RetiredError()
			if (refusal != nil) != tc.retired {
				t.Fatalf("RetiredError() = %v, want an error: %v", refusal, tc.retired)
			}
			if !tc.retired {
				return
			}
			if got, want := refusal.Error(), "recipe 'oldtool' can't be installed anymore: "+reason; got != want {
				t.Errorf("RetiredError() = %q, want %q", got, want)
			}
			if r.SupportsPlatform(runtime.GOOS, runtime.GOARCH) {
				t.Error("the retired recipe supports this platform")
			}
			if errs := r.ValidateStepsAgainstPlatforms(); len(errs) != 0 {
				t.Errorf("its old steps are refused: %v", errs)
			}
			if got := r.FormatPlatformConstraints(); !strings.HasPrefix(got, "none") || !strings.Contains(got, reason) {
				t.Errorf("FormatPlatformConstraints() = %q", got)
			}
		})
	}
}

// A recipe file has to be able to say "no system at all" with an empty list.
func TestRetired_FromAFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "oldtool.toml")
	err := os.WriteFile(path, []byte(`
[metadata]
name = "oldtool"
description = "An old tool"
supported_os = []
unsupported_reason = "Its project ended in March."

[[steps]]
action = "homebrew"
formula = "oldtool"

[verify]
command = "oldtool --version"
`), 0o644)
	if err != nil {
		t.Fatal(err)
	}
	r, err := ParseFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !r.Retired() {
		t.Error("the recipe isn't retired")
	}
	if result := ValidateRecipe(r); !result.Valid {
		t.Errorf("the recipe isn't valid: %v", result.Errors)
	}
}
