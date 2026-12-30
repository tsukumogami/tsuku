package main

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/ProtonMail/gopenpgp/v2/crypto"
	"github.com/tsukumogami/tsuku/internal/executor"
	"github.com/tsukumogami/tsuku/internal/install"
	"github.com/tsukumogami/tsuku/internal/recipe"
	"github.com/tsukumogami/tsuku/internal/toolsource"
	"github.com/tsukumogami/tsuku/internal/validate"
)

// installedWithDep installs tools while dep's recipe can be loaded.
func installedWithDep(t *testing.T, tools ...string) installRun {
	t.Helper()
	origFresh, origReinstall, origAll := installFresh, installReinstall, updateAll
	t.Cleanup(func() { installFresh, installReinstall, updateAll = origFresh, origReinstall, origAll })
	dep := &mockProvider{source: recipe.SourceRegistry, recipes: map[string][]byte{"dep": madeupTOML("dep")}}
	run := runInstallCommand(t, tools, localRecipes(), dep)
	if run.exited {
		t.Fatalf("first install: exited with code %d, stderr = %q", run.exit, run.stderr)
	}
	return run
}

// madeupTOML is the recipe of a tool that installs an empty folder.
func madeupTOML(name string) []byte {
	return []byte("[metadata]\nname = \"" + name + "\"\ndescription = \"test tool\"\n\n[[steps]]\naction = \"run_command\"\ncommand = \"mkdir -p {install_dir}/bin\"\n\n[verify]\ncommand = \"true\"\n")
}

// storedPlan returns the plan stored for tool, which has no version.
func (r installRun) storedPlan(t *testing.T, tool string) *install.Plan {
	t.Helper()
	plan, err := install.New(r.cfg).GetState().GetCachedPlan(tool, "dev")
	if err != nil || plan == nil {
		t.Fatalf("stored plan of %s = %v, error = %v", tool, plan, err)
	}
	return plan
}

// runOn runs `tsuku install <args>` or `tsuku update <args>`.
func runOn(t *testing.T, command string, args ...string) commandOutcome {
	t.Helper()
	return runCommandOutcome(t, func() error {
		if command == "update" {
			updateCmd.Run(updateCmd, args)
		} else {
			installCmd.Run(installCmd, args)
		}
		return nil
	})
}

// An installed tool needs no plan when there is nothing to install, so the
// recipe of its dependency isn't missed. Somebody who asks for the installation
// to run again gets the error, and keeps what is there.
func TestInstalledTool_DependencyRecipeLoadFailure(t *testing.T) {
	causes := map[string]func(*testing.T) recipe.RecipeProvider{
		"http 503": func(t *testing.T) recipe.RecipeProvider {
			return registryAnswering(t, http.StatusServiceUnavailable)
		},
		"unreadable recipe": func(*testing.T) recipe.RecipeProvider { return damagedRecipe() },
	}
	commands := []struct {
		name, command    string
		reinstall, fresh bool
		exit             int
	}{
		{"install", "install", false, false, 0},
		{"update", "update", false, false, 0},
		{"install --reinstall", "install", true, false, ExitDependencyFailed},
		{"install --fresh", "install", false, true, ExitDependencyFailed},
	}
	for cause, source := range causes {
		for _, tool := range []string{"direct", "nested", "declared"} {
			t.Run(cause+"/"+tool, func(t *testing.T) {
				run := installedWithDep(t, tool)
				before := run.storedPlan(t, tool)
				if len(before.Dependencies) != 1 {
					t.Fatalf("stored dependencies = %+v, want one", before.Dependencies)
				}
				for _, c := range commands {
					loader = recipe.NewLoader(localRecipes(), source(t))
					installReinstall, installFresh = c.reinstall, c.fresh
					out := runOn(t, c.command, tool)
					if out.exit != c.exit {
						t.Errorf("%s: exit code %d, want %d, stderr = %q", c.name, out.exit, c.exit, out.stderr)
					}
					const kept = "@dev stays as it is."
					want := 0
					if c.exit != 0 {
						want = 1
						if !strings.Contains(out.stderr, `"dep"`) {
							t.Errorf("%s: stderr = %q, want the dependency", c.name, out.stderr)
						}
					}
					if got := strings.Count(out.stderr, tool+kept); got != want {
						t.Errorf("%s: stderr = %q, want %q %d times", c.name, out.stderr, kept, want)
					}
					if strings.Contains(out.stderr, "couldn't check") {
						t.Errorf("%s: stderr = %q, but the source is the same", c.name, out.stderr)
					}
					after := run.storedPlan(t, tool)
					if !after.GeneratedAt.Equal(before.GeneratedAt) || len(after.Dependencies) != 1 {
						t.Errorf("%s: the stored plan was replaced", c.name)
					}
				}
			})
		}
	}
}

// The stored plan has everything for a dependency whose recipe is gone, so
// --reinstall uses it again. Only --fresh asks for a new one.
func TestReinstall_DependencyWithoutRecipe(t *testing.T) {
	for _, tool := range []string{"direct", "nested", "declared"} {
		t.Run(tool, func(t *testing.T) {
			run := installedWithDep(t, tool)
			before := run.storedPlan(t, tool)
			program := filepath.Join(run.cfg.ToolDir(tool, "dev"), "bin", tool)
			original, err := os.ReadFile(program)
			if err != nil {
				t.Fatal(err)
			}
			for _, fresh := range []bool{false, true} {
				if err := os.WriteFile(program, []byte("edited"), 0o755); err != nil {
					t.Fatal(err)
				}
				loader = recipe.NewLoader(localRecipes(), registryAnswering(t, http.StatusNotFound))
				installReinstall, installFresh = true, fresh
				if out := runOn(t, "install", tool); out.exit != 0 {
					t.Errorf("fresh = %v: exit code %d, stderr = %q", fresh, out.exit, out.stderr)
				}
				if got, err := os.ReadFile(program); err != nil || !bytes.Equal(got, original) {
					t.Errorf("fresh = %v: program = %q, error = %v, want it installed again", fresh, got, err)
				}
				after := run.storedPlan(t, tool)
				if replaced := !after.GeneratedAt.Equal(before.GeneratedAt); replaced != fresh {
					t.Errorf("fresh = %v: stored plan replaced = %v", fresh, replaced)
				}
			}
		})
	}
}

// The recipe of a runtime dependency is read before the plan, so an installed
// tool needs it too.
func TestInstalledTool_RuntimeDependencyRecipeLoadFailure(t *testing.T) {
	installedWithDep(t, "runtime")
	for command, exit := range map[string]int{"install": ExitDependencyFailed, "update": ExitInstallFailed} {
		loader = recipe.NewLoader(localRecipes(), registryAnswering(t, http.StatusServiceUnavailable))
		out := runOn(t, command, "runtime")
		if out.exit != exit || !strings.Contains(out.stderr, `"dep"`) {
			t.Errorf("%s: exit code %d, stderr = %q, want %d and the dependency", command, out.exit, out.stderr, exit)
		}
	}
}

func TestUpdateAll_DependencyRecipeLoadFailure(t *testing.T) {
	run := installedWithDep(t, "direct", "nested")
	// A hidden tool isn't updated, so what is left are the two that need dep.
	if err := install.New(run.cfg).GetState().UpdateTool("dep", func(ts *install.ToolState) {
		ts.IsHidden = true
	}); err != nil {
		t.Fatal(err)
	}
	loader = recipe.NewLoader(localRecipes(), registryAnswering(t, http.StatusServiceUnavailable))
	updateAll = true
	out := runOn(t, "update")
	for _, tool := range []string{"direct", "nested"} {
		if !strings.Contains(out.stderr, tool+" is already at the latest version (dev).") {
			t.Errorf("stderr = %q, want %s to be up to date", out.stderr, tool)
		}
	}
	if out.exit != 0 || strings.Contains(out.stdout+out.stderr, "failed") {
		t.Errorf("exit code %d, stdout = %q, stderr = %q, want no failure", out.exit, out.stdout, out.stderr)
	}
}

// A tool that isn't installed yet needs the whole plan, even if the dependency
// it names itself is there.
func TestInstall_InstalledDependencyWithRecipeLoadFailure(t *testing.T) {
	run := installedWithDep(t, "mid")
	loader = recipe.NewLoader(localRecipes(), registryAnswering(t, http.StatusServiceUnavailable))
	out := runOn(t, "install", "nested")
	if out.exit != ExitDependencyFailed || !strings.Contains(out.stderr, `"dep"`) {
		t.Errorf("exit code %d, want %d, stderr = %q", out.exit, ExitDependencyFailed, out.stderr)
	}
	if strings.Contains(out.stderr, "stays as it is") {
		t.Errorf("stderr = %q, but nested isn't installed", out.stderr)
	}
	if run.installed(t, "nested") || !run.installed(t, "mid") {
		t.Error("want mid to stay installed and nested not to be recorded")
	}
}

// The version that was looked up decides, together with everything else that
// keeps an install from ending at "already installed".
func TestInstall_VersionOnDiskAndDependencyRecipeLoadFailure(t *testing.T) {
	for _, tt := range []struct {
		name, version string
		setup         func(*bgUpdate)
		stops         bool
		inactive      string
	}{
		{"active version", "1.0.0", nil, false, ""},
		{"other version on disk", "2.0.0", func(b *bgUpdate) {
			b.alsoInstalled("2.0.0")
		}, false, "2.0.0"},
		{"version not installed", "3.0.0", nil, true, ""},
		{"dev is active", "1.0.0", func(b *bgUpdate) {
			b.alsoInstalled("dev")
			if err := os.MkdirAll(filepath.Join(b.cfg.ToolDir(bgTool, "dev"), "bin"), 0o755); err != nil {
				b.t.Fatal(err)
			}
			b.setToolState(func(ts *install.ToolState) { ts.ActiveVersion = "dev" })
		}, true, ""},
		{"hidden", "1.0.0", func(b *bgUpdate) {
			b.setToolState(func(ts *install.ToolState) { ts.IsHidden = true })
		}, true, ""},
	} {
		t.Run(tt.name, func(t *testing.T) {
			b := newBgUpdate(t)
			noNetwork(t)
			if tt.setup != nil {
				tt.setup(b)
			}
			loader = recipe.NewLoader(registryAnswering(t, http.StatusServiceUnavailable))
			r := bgRecipe(bgSource)
			r.Steps[0].Params["dependencies"] = []any{"dep"}
			loader.CacheRecipe(bgTool, r)
			before := b.toolState()

			var inactive string
			err := b.installByHand(installArgs{ReqVersion: tt.version, VersionConstraint: tt.version, Inactive: &inactive})
			if (err != nil) != tt.stops {
				t.Errorf("error = %v, want one: %v", err, tt.stops)
			}
			if err != nil && !strings.Contains(err.Error(), `recipe of dependency "dep" could not be loaded`) {
				t.Errorf("error = %q, want the dependency", err)
			}
			if inactive != tt.inactive {
				t.Errorf("reported as installed but not active: %q, want %q", inactive, tt.inactive)
			}
			after := b.toolState()
			if after.ActiveVersion != before.ActiveVersion || len(after.Versions) != len(before.Versions) {
				t.Errorf("state = %+v, want %+v", after, before)
			}
		})
	}
}

// The recipe's source is compared as well. If it can't be, only the active
// version is known to be what was asked for.
func TestInstall_SourceAndDependencyRecipeLoadFailure(t *testing.T) {
	command := install.PlanStep{Action: "run_command", Params: map[string]any{"command": "echo an earlier command"}}
	system := install.PlanStep{Action: "require_command", Params: map[string]any{"command": "earlier"}}
	for _, tt := range []struct {
		name, version string
		was           install.PlanStep
		verdict       toolsource.Verdict
		stops         bool
	}{
		{"can't be compared, active version", "1.0.0", command, toolsource.Unknown, false},
		{"can't be compared, other version", "2.0.0", command, toolsource.Unknown, true},
		{"changed, active version", "1.0.0", system, toolsource.Changed, true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			b := newBgUpdate(t)
			noNetwork(t)
			b.alsoInstalled("2.0.0")
			b.setToolState(func(ts *install.ToolState) {
				v := ts.Versions["1.0.0"]
				v.Plan = &install.Plan{StorageVersion: install.PlanStorageVersion, Tool: bgTool, Version: "1.0.0", Steps: []install.PlanStep{tt.was}}
				ts.Versions["1.0.0"] = v
			})
			loader = recipe.NewLoader(registryAnswering(t, http.StatusServiceUnavailable))
			r := bgRecipe(bgSource)
			r.Steps[0].Params["dependencies"] = []any{"dep"}
			loader.CacheRecipe(bgTool, r)
			if got := toolsource.CompareRecipe(bgTool, b.toolState(), r).Verdict; got != tt.verdict {
				t.Fatalf("verdict = %v, want %v", got, tt.verdict)
			}

			err := b.installByHand(installArgs{ReqVersion: tt.version, VersionConstraint: tt.version, MaySwitchSource: true})
			if tt.stops != (err != nil) || err != nil && !strings.Contains(err.Error(), `"dep"`) {
				t.Errorf("error = %v, want one that names dep: %v", err, tt.stops)
			}
			if got := b.active(bgTool); got != "1.0.0" {
				t.Errorf("active version = %s, want 1.0.0", got)
			}
		})
	}
}

// The recipe's command was edited since the install, so its source can't be
// compared. The person is told so, and nothing is installed or stored.
func TestInstalledTool_UnknownSourceAndDependencyRecipeLoadFailure(t *testing.T) {
	const line = "couldn't check whether the recipe for direct still installs from the same source"
	for _, command := range []string{"install", "update"} {
		t.Run(command, func(t *testing.T) {
			run := installedWithDep(t, "direct")
			before := run.storedPlan(t, "direct")
			bin := filepath.Join(run.cfg.ToolDir("direct", "dev"), "bin", "direct")
			fileBefore, err := os.Stat(bin)
			if err != nil {
				t.Fatal(err)
			}

			edited := localRecipes().(*mockProvider)
			edited.recipes["direct"] = bytes.ReplaceAll(edited.recipes["direct"], []byte("echo ok"), []byte("echo edited"))
			loader = recipe.NewLoader(edited, registryAnswering(t, http.StatusServiceUnavailable))
			out := runOn(t, command, "direct")
			if out.exit != 0 {
				t.Errorf("exit code %d, stderr = %q", out.exit, out.stderr)
			}
			if got := strings.Count(out.stderr, line+"\n"); got != 1 {
				t.Errorf("stderr = %q, want %q once", out.stderr, line)
			}

			if after := run.storedPlan(t, "direct"); !after.GeneratedAt.Equal(before.GeneratedAt) {
				t.Error("the stored plan was replaced")
			}
			fileAfter, err := os.Stat(bin)
			if err != nil {
				t.Fatal(err)
			}
			if !os.SameFile(fileBefore, fileAfter) || !fileAfter.ModTime().Equal(fileBefore.ModTime()) {
				t.Error("the tool was installed again")
			}
		})
	}
}

// planHost serves what a plan is made from and counts the requests for the
// tool's file.
type planHost struct {
	files map[string][]byte // by path; any other is 404
	asked atomic.Int32
	url   string // of the tool's file, for version 1.0.0
}

func newPlanHost(t *testing.T) *planHost {
	t.Helper()
	h := &planHost{files: map[string][]byte{}}
	serve := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/tool-1.0.0.bin" {
			h.asked.Add(1)
		}
		if content, ok := h.files[r.URL.Path]; ok {
			_, _ = w.Write(content)
			return
		}
		http.NotFound(w, r)
	})
	host := httptest.NewTLSServer(serve)
	t.Cleanup(host.Close)
	h.url = host.URL + "/tool-1.0.0.bin"
	orig := newPreDownloader
	t.Cleanup(func() { newPreDownloader = orig })
	newPreDownloader = func() *validate.PreDownloader { return orig().WithHTTPClient(host.Client()) }
	return h
}

// withStoredPlan records a plan for the installed version 1.0.0 that downloads
// url and has dep as a dependency.
func (b *bgUpdate) withStoredPlan(url string, format int) {
	b.t.Helper()
	b.setToolState(func(ts *install.ToolState) {
		v := ts.Versions["1.0.0"]
		v.Plan = &install.Plan{
			StorageVersion: install.PlanStorageVersion, FormatVersion: format,
			Tool: bgTool, Version: "1.0.0", Platform: install.PlanPlatform{OS: runtime.GOOS, Arch: runtime.GOARCH},
			RecipeSource: "stored",
			Steps:        []install.PlanStep{{Action: "download_file", URL: url, Params: map[string]any{"url": url}}},
			Dependencies: []install.PlanDependency{{Tool: "dep", Version: "dev"}},
		}
		ts.Versions["1.0.0"] = v
	})
}

func (b *bgUpdate) wantStoredPlan() {
	b.t.Helper()
	plan := b.toolState().Versions["1.0.0"].Plan
	if plan == nil || plan.RecipeSource != "stored" || len(plan.Dependencies) != 1 {
		b.t.Errorf("stored plan = %+v, want it unchanged", plan)
	}
}

// useRecipe registers a recipe that downloads with params and has dep as a
// dependency, whose own recipe comes from registry.
func (b *bgUpdate) useRecipe(registry recipe.RecipeProvider, params map[string]any) {
	loader = recipe.NewLoader(registry)
	r := bgRecipe(bgSource)
	r.Steps[0].Params["dependencies"] = []any{"dep"}
	r.Steps = append([]recipe.Step{{Action: "download", Params: params}}, r.Steps...)
	loader.CacheRecipe(bgTool, r)
}

func registryWithDep() recipe.RecipeProvider {
	return &mockProvider{source: recipe.SourceRegistry, recipes: map[string][]byte{"dep": madeupTOML("dep")}}
}

// Making a plan downloads the tool's file when the download cache lacks it. An
// installed version gets no new plan, so nobody asks for the file.
func TestInstall_InstalledVersionDownloadsNothing(t *testing.T) {
	origFresh := installFresh
	t.Cleanup(func() { installFresh = origFresh })
	for _, tt := range []struct {
		name             string
		down             bool // the registry
		format           int  // of the stored plan
		url              string
		reinstall, fresh bool
		stops, asks      bool
	}{
		{name: "registry down", down: true, format: executor.PlanFormatVersion},
		{name: "stored plan can't be used", format: executor.PlanFormatVersion - 1},
		{name: "registry down, --reinstall", down: true, format: executor.PlanFormatVersion, reinstall: true, stops: true, asks: true},
		{name: "stored plan can't be used, --reinstall", format: executor.PlanFormatVersion - 1, reinstall: true, stops: true, asks: true},
		{name: "--fresh", format: executor.PlanFormatVersion, fresh: true, stops: true, asks: true},
		{name: "address from the version lookup", down: true, format: executor.PlanFormatVersion, url: "{version.url}", stops: true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			b := newBgUpdate(t)
			noNetwork(t)
			host := newPlanHost(t) // doesn't have the file
			installFresh = tt.fresh
			b.withStoredPlan(host.url, tt.format)
			registry := registryWithDep()
			if tt.down {
				registry = registryAnswering(t, http.StatusServiceUnavailable)
			}
			url := tt.url
			if url == "" {
				url = strings.Replace(host.url, "1.0.0", "{version}", 1)
			}
			b.useRecipe(registry, map[string]any{"url": url})

			err := b.installByHand(installArgs{ReqVersion: "1.0.0", VersionConstraint: "1.0.0", Reinstall: tt.reinstall})
			if (err != nil) != tt.stops {
				t.Errorf("error = %v, want one: %v", err, tt.stops)
			}
			if got := host.asked.Load(); (got != 0) != tt.asks {
				t.Errorf("the file was asked for %d times, want that: %v (error = %v)", got, tt.asks, err)
			}
			b.wantStoredPlan()
		})
	}
}

// --reinstall makes the plan anew when the stored one doesn't show the
// signature the recipe names. Only a file that fits it gets installed.
func TestReinstall_SignatureNamedByTheRecipe(t *testing.T) {
	key, err := crypto.GenerateKey("Test", "test@example.com", "x25519", 0)
	if err != nil {
		t.Fatal(err)
	}
	public, err := key.GetArmoredPublicKey()
	if err != nil {
		t.Fatal(err)
	}
	ring, err := crypto.NewKeyRing(key)
	if err != nil {
		t.Fatal(err)
	}
	sig, err := ring.SignDetached(crypto.NewPlainMessageFromString("the tool"))
	if err != nil {
		t.Fatal(err)
	}

	for _, tt := range []struct {
		name, file   string
		unsigned     bool // the signature can't be fetched
		registryDown bool
		want         string // in the error; empty for none
	}{
		{name: "fits", file: "the tool"},
		{name: "doesn't fit", file: "another file", want: "doesn't match its signature"},
		{name: "can't be fetched", file: "the tool", unsigned: true, want: "failed to fetch the signature"},
		{name: "registry down", file: "the tool", registryDown: true, want: `"dep"`},
	} {
		t.Run(tt.name, func(t *testing.T) {
			b := newBgUpdate(t)
			noNetwork(t)
			host := newPlanHost(t)
			host.files["/tool-1.0.0.bin"] = []byte(tt.file)
			signing := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch {
				case r.URL.Path == "/key.asc":
					_, _ = w.Write([]byte(public))
				case r.URL.Path == "/tool.sig" && !tt.unsigned:
					_, _ = w.Write(sig.GetBinary())
				default:
					http.NotFound(w, r)
				}
			}))
			t.Cleanup(signing.Close)
			b.withStoredPlan(host.url, executor.PlanFormatVersion)
			registry := registryWithDep()
			if tt.registryDown {
				registry = registryAnswering(t, http.StatusServiceUnavailable)
			}
			b.useRecipe(registry, map[string]any{
				"url":                       strings.Replace(host.url, "1.0.0", "{version}", 1),
				"signature_url":             signing.URL + "/tool.sig",
				"signature_key_url":         signing.URL + "/key.asc",
				"signature_key_fingerprint": strings.ToUpper(key.GetFingerprint()),
			})
			// A cache that others can write to isn't used, and the install would
			// fetch the file a second time.
			if err := os.Chmod(b.cfg.DownloadCacheDir, 0o700); err != nil {
				t.Fatal(err)
			}
			marker := filepath.Join(b.cfg.ToolDir(bgTool, "1.0.0"), "installed-before")
			if err := os.WriteFile(marker, nil, 0o644); err != nil {
				t.Fatal(err)
			}

			err := b.installByHand(installArgs{ReqVersion: "1.0.0", VersionConstraint: "1.0.0", Reinstall: true})
			_, statErr := os.Stat(marker)
			if tt.want == "" {
				if err != nil {
					t.Fatalf("error = %v", err)
				}
				if statErr == nil {
					t.Error("the tool wasn't installed again")
				}
				var named string
				for _, step := range b.toolState().Versions["1.0.0"].Plan.Steps {
					if fingerprint, ok := step.Params["signature_key_fingerprint"].(string); ok {
						named = fingerprint
					}
				}
				if !strings.EqualFold(named, key.GetFingerprint()) {
					t.Errorf("the stored plan names the key %q, want %q", named, key.GetFingerprint())
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Errorf("error = %v, want %q", err, tt.want)
			}
			if statErr != nil {
				t.Errorf("the installed files were touched: %v", statErr)
			}
			b.wantStoredPlan()
		})
	}
}

// Without a version there is nothing to compare with what is installed.
func TestInstall_VersionLookupFailureStays(t *testing.T) {
	b := newBgUpdate(t)
	noNetwork(t)
	loader = recipe.NewLoader(registryAnswering(t, http.StatusServiceUnavailable))
	r := bgRecipe(bgSource)
	r.Steps[0].Params["dependencies"] = []any{"dep"}
	loader.CacheRecipe(bgTool, r)
	err := b.installByHand(installArgs{})
	if err == nil || !strings.Contains(err.Error(), "version resolution failed") {
		t.Errorf("error = %v, want the failed version lookup", err)
	}
	if state := b.toolState(); state.ActiveVersion != "1.0.0" || len(state.Versions) != 1 {
		t.Errorf("state = %+v, want only 1.0.0, and active", state)
	}
}
