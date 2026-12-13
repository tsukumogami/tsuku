package main

import (
	"bytes"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/tsukumogami/tsuku/internal/config"
	"github.com/tsukumogami/tsuku/internal/distributed"
	"github.com/tsukumogami/tsuku/internal/recipe"
)

// These tests drive the real install path (installWithDependencies) offline:
// the recipes are cached on the package-level loader, have no [version]
// section so the version resolves to "dev", and their only step is a
// run_command that writes a binary. What they check is which installs queue a
// notice and what printInstallNotices writes for them.

const noticeTool = "noticetool"

// setupNoticeHome points TSUKU_HOME at a fresh directory, swaps in an empty
// loader, and pins the platform the notice's when clause is matched against.
func setupNoticeHome(t *testing.T, target recipe.Matchable) *config.Config {
	t.Helper()

	t.Setenv("TSUKU_HOME", t.TempDir())
	cfg, err := config.DefaultConfig()
	if err != nil {
		t.Fatalf("config.DefaultConfig() error = %v", err)
	}
	if err := cfg.EnsureDirectories(); err != nil {
		t.Fatalf("EnsureDirectories() error = %v", err)
	}

	origCtx := globalCtx
	t.Cleanup(func() { globalCtx = origCtx })
	globalCtx = lifecycleCtx()

	origLoader := loader
	t.Cleanup(func() { loader = origLoader })
	loader = recipe.NewLoader()

	origTarget := noticeTarget
	t.Cleanup(func() { noticeTarget = origTarget })
	noticeTarget = func() recipe.Matchable { return target }

	origQuiet := quietFlag
	t.Cleanup(func() { quietFlag = origQuiet })
	quietFlag = false

	origPrinted := installNoticePrinted
	t.Cleanup(func() { installNoticePrinted = origPrinted })

	return cfg
}

var (
	linuxTarget  = recipe.NewMatchTarget("linux", "amd64", "debian", "glibc", "")
	darwinTarget = recipe.NewMatchTarget("darwin", "arm64", "", "", "")
)

// noticeTestRecipe is an installable recipe whose step writes a binary, or
// fails when failing is set.
func noticeTestRecipe(name string, notice *recipe.RecipeNotice, deps []string, failing bool) *recipe.Recipe {
	cmd := "mkdir -p {install_dir}/bin && printf '#!/bin/sh\\necho ok\\n' > {install_dir}/bin/" + name +
		" && chmod 0755 {install_dir}/bin/" + name
	if failing {
		cmd = "exit 1"
	}
	return &recipe.Recipe{
		Metadata: recipe.MetadataSection{
			Name:         name,
			Binaries:     []string{"bin/" + name},
			Dependencies: deps,
			Notice:       notice,
		},
		Steps: []recipe.Step{
			{Action: "run_command", Params: map[string]any{"command": cmd}},
		},
		Verify: &recipe.VerifySection{Command: "true"},
	}
}

// installNamed runs the install the way the command does for a tool named on
// the command line, and returns what printInstallNotices writes afterwards.
func installNamed(t *testing.T, tool string) (string, error) {
	t.Helper()
	notices := &installNotices{}
	err := installWithDependencies(lifecycleCtx(), installArgs{
		Tool:       tool,
		IsExplicit: true,
		Reporter:   &countingReporter{},
		Notices:    notices,
	}, make(map[string]bool))
	var out bytes.Buffer
	printInstallNotices(&out, notices)
	return out.String(), err
}

func linuxNotice(text string) *recipe.RecipeNotice {
	return &recipe.RecipeNotice{Text: text, When: &recipe.WhenClause{OS: []string{"linux"}}}
}

func TestInstallNotice_PrintedAfterSuccessfulInstall(t *testing.T) {
	setupNoticeHome(t, linuxTarget)
	loader.CacheRecipe(noticeTool, noticeTestRecipe(noticeTool, linuxNotice("Runs without the sandbox here.\nUse the .deb instead."), nil, false))

	out, err := installNamed(t, noticeTool)
	if err != nil {
		t.Fatalf("install error = %v", err)
	}
	want := "\nNotice from " + noticeTool + ":\nRuns without the sandbox here.\nUse the .deb instead.\n"
	if out != want {
		t.Errorf("output = %q, want %q", out, want)
	}
}

func TestInstallNotice_EmptyWhenPrintsEverywhere(t *testing.T) {
	setupNoticeHome(t, darwinTarget)
	loader.CacheRecipe(noticeTool, noticeTestRecipe(noticeTool, &recipe.RecipeNotice{Text: "Everywhere."}, nil, false))

	out, err := installNamed(t, noticeTool)
	if err != nil {
		t.Fatalf("install error = %v", err)
	}
	if !strings.Contains(out, "Everywhere.") {
		t.Errorf("output = %q, want the notice", out)
	}
}

func TestInstallNotice_NotPrintedWhenPlatformDoesNotMatch(t *testing.T) {
	setupNoticeHome(t, darwinTarget)
	loader.CacheRecipe(noticeTool, noticeTestRecipe(noticeTool, linuxNotice("Linux only."), nil, false))

	out, err := installNamed(t, noticeTool)
	if err != nil {
		t.Fatalf("install error = %v", err)
	}
	if out != "" {
		t.Errorf("output = %q, want nothing on a platform the when clause excludes", out)
	}
}

func TestInstallNotice_PrintedWithYes(t *testing.T) {
	setupNoticeHome(t, linuxTarget)
	origYes := installYes
	t.Cleanup(func() { installYes = origYes })
	installYes = true
	loader.CacheRecipe(noticeTool, noticeTestRecipe(noticeTool, linuxNotice("Still shown with -y."), nil, false))

	out, err := installNamed(t, noticeTool)
	if err != nil {
		t.Fatalf("install error = %v", err)
	}
	if !strings.Contains(out, "Still shown with -y.") {
		t.Errorf("output = %q, want the notice under -y", out)
	}
}

func TestInstallNotice_NotPrintedWhenQuiet(t *testing.T) {
	setupNoticeHome(t, linuxTarget)
	loader.CacheRecipe(noticeTool, noticeTestRecipe(noticeTool, linuxNotice("Hidden by --quiet."), nil, false))
	quietFlag = true

	out, err := installNamed(t, noticeTool)
	if err != nil {
		t.Fatalf("install error = %v", err)
	}
	if out != "" {
		t.Errorf("output = %q, want nothing under --quiet", out)
	}
}

func TestInstallNotice_NotPrintedWhenInstallFails(t *testing.T) {
	setupNoticeHome(t, linuxTarget)
	loader.CacheRecipe(noticeTool, noticeTestRecipe(noticeTool, linuxNotice("Should not appear."), nil, true))

	out, err := installNamed(t, noticeTool)
	if err == nil {
		t.Fatal("expected the install to fail")
	}
	if !strings.Contains(err.Error(), "run_command") {
		t.Fatalf("install error = %v, want the step failure", err)
	}
	if out != "" {
		t.Errorf("output = %q, want nothing after a failed install", out)
	}
}

func TestInstallNotice_NotPrintedWhenAlreadyInstalled(t *testing.T) {
	setupNoticeHome(t, linuxTarget)
	loader.CacheRecipe(noticeTool, noticeTestRecipe(noticeTool, linuxNotice("First install only."), nil, false))

	out, err := installNamed(t, noticeTool)
	if err != nil {
		t.Fatalf("first install error = %v", err)
	}
	if !strings.Contains(out, "First install only.") {
		t.Fatalf("first install output = %q, want the notice", out)
	}

	out, err = installNamed(t, noticeTool)
	if err != nil {
		t.Fatalf("second install error = %v", err)
	}
	if out != "" {
		t.Errorf("second install output = %q, want nothing when the tool is already installed", out)
	}
}

func TestInstallNotice_OnlyForTheNamedTool(t *testing.T) {
	tests := []struct {
		name    string
		runtime bool
	}{
		{name: "install-time dependency", runtime: false},
		{name: "runtime dependency", runtime: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			setupNoticeHome(t, linuxTarget)
			const dep = "noticedep"
			loader.CacheRecipe(dep, noticeTestRecipe(dep, linuxNotice("From the dependency."), nil, false))
			parent := noticeTestRecipe(noticeTool, linuxNotice("From the named tool."), nil, false)
			if tt.runtime {
				parent.Metadata.RuntimeDependencies = []string{dep}
			} else {
				parent.Metadata.Dependencies = []string{dep}
			}
			loader.CacheRecipe(noticeTool, parent)

			out, err := installNamed(t, noticeTool)
			if err != nil {
				t.Fatalf("install error = %v", err)
			}
			if strings.Contains(out, "From the dependency.") || strings.Contains(out, "Notice from "+dep) {
				t.Errorf("output = %q, must not contain the dependency's notice", out)
			}
			if strings.Count(out, "Notice from ") != 1 || !strings.Contains(out, "From the named tool.") {
				t.Errorf("output = %q, want exactly the named tool's notice", out)
			}
		})
	}
}

func TestInstallNotice_ControlCharactersStripped(t *testing.T) {
	setupNoticeHome(t, linuxTarget)
	loader.CacheRecipe(noticeTool, noticeTestRecipe(noticeTool, linuxNotice("safe\x1b[2J text\r\n{version}"), nil, false))

	out, err := installNamed(t, noticeTool)
	if err != nil {
		t.Fatalf("install error = %v", err)
	}
	if strings.ContainsAny(out, "\x1b\r") {
		t.Errorf("output = %q, contains a control character", out)
	}
	if !strings.Contains(out, "safe[2J text\n{version}") {
		t.Errorf("output = %q, want the text as written minus control characters", out)
	}
}

func TestPrintInstallNotices_PrintsOnce(t *testing.T) {
	origQuiet := quietFlag
	t.Cleanup(func() { quietFlag = origQuiet })
	quietFlag = false
	origPrinted := installNoticePrinted
	t.Cleanup(func() { installNoticePrinted = origPrinted })
	installNoticePrinted = false

	n := &installNotices{entries: []installNotice{{tool: "a", text: "one"}, {tool: "b", text: "two"}}}
	var out bytes.Buffer
	printInstallNotices(&out, n)
	printInstallNotices(&out, n)
	want := "\nNotice from a:\none\n\nNotice from b:\ntwo\n"
	if out.String() != want {
		t.Errorf("output = %q, want %q", out.String(), want)
	}
	// The root command's post-run update summary reads this to stay quiet,
	// so the notice remains the last block.
	if !installNoticePrinted {
		t.Error("installNoticePrinted = false after printing a notice")
	}
	printInstallNotices(&out, nil) // nil collector is a no-op
}

// distributedNoticeRecipe is what a repository would ship at
// .tsuku-recipes/<name>.toml.
const distributedNoticeRecipe = `
[metadata]
name = "distnotice"
description = "A distributed recipe with a notice"
binaries = ["bin/distnotice"]

[metadata.notice]
text = "Notice text from a distributed recipe."
when = { os = ["linux"] }

[[steps]]
action = "run_command"
command = "mkdir -p {install_dir}/bin && printf '#!/bin/sh\\necho ok\\n' > {install_dir}/bin/distnotice && chmod 0755 {install_dir}/bin/distnotice"

[verify]
command = "true"
`

// TestInstallNotice_DistributedRecipe covers `tsuku install <owner>/<repo>`:
// the recipe is read through the distributed provider from its cached
// .tsuku-recipes/ bytes, loaded under its qualified name and cached under the
// bare name, as the install command does, then installed.
func TestInstallNotice_DistributedRecipe(t *testing.T) {
	cfg := setupNoticeHome(t, linuxTarget)

	const owner, repo, name = "acme", "tools", "distnotice"
	cache := distributed.NewCacheManager(filepath.Join(cfg.CacheDir, "distributed"), time.Hour)
	if err := cache.PutSourceMeta(owner, repo, &distributed.SourceMeta{
		Branch:    "main",
		Files:     map[string]string{name: "https://raw.githubusercontent.com/acme/tools/main/.tsuku-recipes/distnotice.toml"},
		FetchedAt: time.Now(),
	}); err != nil {
		t.Fatalf("PutSourceMeta: %v", err)
	}
	if err := cache.PutRecipe(owner, repo, name, []byte(distributedNoticeRecipe), &distributed.RecipeMeta{FetchedAt: time.Now()}); err != nil {
		t.Fatalf("PutRecipe: %v", err)
	}
	provider := distributed.NewDistributedRegistryProviderWithManifest(owner, repo, recipe.Manifest{Layout: "flat"}, distributed.NewGitHubClient(cache))
	loader.AddProvider(provider)

	r, err := loader.GetWithContext(globalCtx, owner+"/"+repo+":"+name, recipe.LoaderOptions{})
	if err != nil {
		t.Fatalf("loading distributed recipe: %v", err)
	}
	if r.Metadata.Notice == nil {
		t.Fatal("distributed recipe parsed without its notice")
	}
	loader.CacheRecipe(name, r)

	out, err := installNamed(t, name)
	if err != nil {
		t.Fatalf("install error = %v", err)
	}
	want := "\nNotice from " + name + ":\nNotice text from a distributed recipe.\n"
	if out != want {
		t.Errorf("output = %q, want %q", out, want)
	}
}
