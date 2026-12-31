package main

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/tsukumogami/tsuku/internal/executor"
	"github.com/tsukumogami/tsuku/internal/platform"
	"github.com/tsukumogami/tsuku/internal/recipe"
)

func TestEvalTargetLibc(t *testing.T) {
	oldOS, oldArch, oldFamily := evalOS, evalArch, evalLinuxFamily
	t.Cleanup(func() { evalOS, evalArch, evalLinuxFamily = oldOS, oldArch, oldFamily })

	hostLibc := platform.DetectLibc()
	for _, tt := range []struct {
		name, os, arch, family string
		allowed, excluded      []string
		refusedLibc            string
	}{
		{"glibc only on Alpine", "linux", "amd64", "alpine", []string{"glibc"}, nil, "musl"},
		{"glibc only on Debian", "linux", "amd64", "debian", []string{"glibc"}, nil, ""},
		{"excluded tuple", "linux", "arm64", "alpine", nil, []string{"linux/arm64/musl"}, "musl"},
		{"other architecture", "linux", "amd64", "alpine", nil, []string{"linux/arm64/musl"}, ""},
		{"no family", "linux", "amd64", "", nil, []string{"linux/amd64/" + hostLibc}, hostLibc},
		{"macOS ignores libc", "darwin", "arm64", "", []string{"musl"}, nil, ""},
	} {
		t.Run(tt.name, func(t *testing.T) {
			newBgUpdate(t)
			noNetwork(t)
			r := bgRecipe(recipe.VersionSection{})
			r.Metadata.SupportedLibc = tt.allowed
			r.Metadata.UnsupportedPlatforms = tt.excluded
			loader.CacheRecipe(bgTool, r)
			evalOS, evalArch, evalLinuxFamily = tt.os, tt.arch, tt.family

			got := runCommandOutcome(t, func() error { evalCmd.Run(evalCmd, []string{bgTool}); return nil })
			if tt.refusedLibc != "" {
				want := "is not available for " + tt.os + "/" + tt.arch + " (" + tt.refusedLibc + ")"
				if got.exit != ExitGeneral || got.stdout != "" || !strings.Contains(got.stderr, want) {
					t.Errorf("expected refusal with %q and no plan, got exit %d, stderr %q, stdout %q", want, got.exit, got.stderr, got.stdout)
				}
				return
			}
			var plan executor.InstallationPlan
			if got.exited || json.Unmarshal([]byte(got.stdout), &plan) != nil || plan.Tool != bgTool || len(plan.Steps) == 0 {
				t.Errorf("expected a plan, got exit %d, stderr %q, stdout %q", got.exit, got.stderr, got.stdout)
			}
		})
	}
}

func TestValidateOS(t *testing.T) {
	tests := []struct {
		name    string
		os      string
		wantErr bool
	}{
		{"empty is valid", "", false},
		{"linux is valid", "linux", false},
		{"darwin is valid", "darwin", false},
		{"windows rejected", "windows", true},
		{"freebsd rejected", "freebsd", true},
		{"invalid os rejected", "invalid", true},
		{"ubuntu rejected", "ubuntu", true},
		{"macos rejected", "macos", true},
		{"win rejected", "win", true},
		{"path traversal rejected", "../etc", true},
		{"slash rejected", "linux/amd64", true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := ValidateOS(tt.os)
			if (err != nil) != tt.wantErr {
				t.Errorf("ValidateOS(%q) error = %v, wantErr %v", tt.os, err, tt.wantErr)
			}
		})
	}
}

func TestValidateArch(t *testing.T) {
	tests := []struct {
		name    string
		arch    string
		wantErr bool
	}{
		{"empty is valid", "", false},
		{"amd64 is valid", "amd64", false},
		{"arm64 is valid", "arm64", false},
		{"386 rejected", "386", true},
		{"arm rejected", "arm", true},
		{"invalid arch rejected", "invalid", true},
		{"x86_64 rejected", "x86_64", true},
		{"x64 rejected", "x64", true},
		{"i386 rejected", "i386", true},
		{"path traversal rejected", "../bin", true},
		{"slash rejected", "amd64/linux", true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := ValidateArch(tt.arch)
			if (err != nil) != tt.wantErr {
				t.Errorf("ValidateArch(%q) error = %v, wantErr %v", tt.arch, err, tt.wantErr)
			}
		})
	}
}
