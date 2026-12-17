package main

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/tsukumogami/tsuku/internal/executor"
	"github.com/tsukumogami/tsuku/internal/recipe"
)

// A recipe whose binary only a Linux step installs, as bunki's launcher is.
const linuxOnlyBinaryRecipe = `
[metadata]
name = "desktop-app"
description = "A desktop app with a Linux-only launcher"

[version]
source = "github_releases"
github_repo = "owner/desktop-app"

[[steps]]
action = "github_archive"
repo = "owner/desktop-app"
asset_pattern = "desktop-app-{version}-linux-x64.tar.gz"
binaries = ["desktop-app-launcher"]
when = { os = ["linux"] }

[[steps]]
action = "app_bundle"
app_name = "DesktopApp.app"
when = { os = ["darwin"] }

[verify]
command = "desktop-app-launcher --version"
`

func TestInstallBinaries_LinuxOnlyBinary(t *testing.T) {
	path := filepath.Join(t.TempDir(), "desktop-app.toml")
	if err := os.WriteFile(path, []byte(linuxOnlyBinaryRecipe), 0o644); err != nil {
		t.Fatalf("write recipe: %v", err)
	}
	r, err := recipe.ParseFile(path)
	if err != nil {
		t.Fatalf("parse recipe: %v", err)
	}

	darwinPlan := &executor.InstallationPlan{Platform: executor.Platform{OS: "darwin", Arch: "arm64"}}
	if got := installBinaries(r, darwinPlan); len(got) != 0 {
		t.Errorf("installBinaries(darwin plan) = %q, want none: only a linux step installs desktop-app-launcher", got)
	}

	linuxPlan := &executor.InstallationPlan{Platform: executor.Platform{OS: "linux", Arch: "amd64"}}
	got := installBinaries(r, linuxPlan)
	if len(got) != 1 || got[0] != "bin/desktop-app-launcher" {
		t.Errorf("installBinaries(linux plan) = %q, want [bin/desktop-app-launcher]", got)
	}
}

func TestPlanTarget_UsesPlanPlatform(t *testing.T) {
	target := planTarget(executor.Platform{OS: "darwin", Arch: "arm64"})
	if target.Platform != "darwin/arm64" {
		t.Errorf("planTarget platform = %q, want darwin/arm64", target.Platform)
	}
	if target.LinuxFamily() != "" || target.Libc() != "" {
		t.Errorf("planTarget(darwin) family=%q libc=%q, want both empty", target.LinuxFamily(), target.Libc())
	}

	linux := planTarget(executor.Platform{OS: "linux", Arch: "amd64", LinuxFamily: "alpine"})
	if linux.LinuxFamily() != "alpine" || linux.Libc() != "musl" {
		t.Errorf("planTarget(linux alpine) family=%q libc=%q, want alpine and musl", linux.LinuxFamily(), linux.Libc())
	}
}
