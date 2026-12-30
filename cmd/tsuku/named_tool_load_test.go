package main

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/spf13/cobra"

	"github.com/tsukumogami/tsuku/internal/distributed"
	"github.com/tsukumogami/tsuku/internal/install"
	"github.com/tsukumogami/tsuku/internal/project"
	"github.com/tsukumogami/tsuku/internal/recipe"
)

// thirdParty makes a recipe source answer as owner/repo.
type thirdParty struct{ recipe.RecipeProvider }

func (thirdParty) Source() recipe.RecipeSource { return "owner/repo" }

// failedLoads are the ways in which sometool's recipe can fail to load.
var failedLoads = []struct {
	name, verb, cause string
	code              int
	source            func(*testing.T) recipe.RecipeProvider
}{
	{"transport fault", "fetched", "connection refused", ExitNetwork, unreachableRegistry},
	{"http 503", "fetched", "HTTP 503", ExitNetwork, func(t *testing.T) recipe.RecipeProvider {
		return registryAnswering(t, http.StatusServiceUnavailable)
	}},
	{"unreadable recipe", "read", "failed to parse recipe", ExitInstallFailed, func(*testing.T) recipe.RecipeProvider {
		return &mockProvider{source: recipe.SourceRegistry, recipes: map[string][]byte{"sometool": []byte("[metadata\n")}}
	}},
}

// projectDir changes to a project that declares sometool from owner/repo.
func projectDir(t *testing.T) {
	t.Helper()
	home := t.TempDir()
	dir := filepath.Join(home, "project")
	if err := os.Mkdir(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	content := "[tools]\n\"owner/repo:sometool\" = \"1.0.0\"\n"
	if err := os.WriteFile(filepath.Join(dir, project.ConfigFileName), []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", home)
	chdir(t, dir)
}

func TestNamedTool_RecipeLoadFailure(t *testing.T) {
	const qualified = "owner/repo:sometool"
	commands := []struct {
		name        string
		cmd         *cobra.Command
		flags       map[string]string
		tool        string
		inProject   bool
		failureCode int    // 0: the code of the cause
		missing     string // what the command says when there's no such recipe
		missingCode int
	}{
		{name: "info", cmd: infoCmd, tool: "sometool",
			missing: "Tool 'sometool' not found in registry.", missingCode: ExitRecipeNotFound},
		{name: "check-deps", cmd: checkDepsCmd, tool: "sometool",
			missing: "Recipe 'sometool' not found in registry.", missingCode: ExitRecipeNotFound},
		{name: "verify-deps", cmd: verifyDepsCmd, tool: "sometool",
			missing: "Recipe 'sometool' not found in registry.", missingCode: ExitRecipeNotFound},
		{name: "versions", cmd: versionsCmd, tool: "sometool",
			missing: `recipe "sometool" not found in `, missingCode: ExitRecipeNotFound},
		{name: "eval", cmd: evalCmd, tool: "sometool",
			missing: "tsuku create sometool --from <ecosystem>", missingCode: ExitRecipeNotFound},
		{name: "verify", cmd: verifyCmd, tool: "sometool",
			missing: "Failed to load recipe: ", missingCode: ExitRecipeNotFound},
		{name: "install dry run", cmd: installCmd, flags: map[string]string{"dry-run": "true"}, tool: "sometool",
			failureCode: ExitInstallFailed, missing: "recipe not found: ", missingCode: ExitInstallFailed},
		{name: "install from another repository", cmd: installCmd, tool: qualified,
			missing: `recipe "sometool" not found in owner/repo: `, missingCode: ExitRecipeNotFound},
		{name: "install for a project", cmd: installCmd, flags: map[string]string{"yes": "true"}, tool: qualified,
			inProject: true, failureCode: ExitInstallFailed,
			missing: `recipe "sometool" not found in owner/repo: `, missingCode: ExitInstallFailed},
		{name: "dry run for a project", cmd: installCmd, flags: map[string]string{"dry-run": "true"}, tool: qualified,
			inProject: true, failureCode: ExitInstallFailed,
			missing: "recipe not found: ", missingCode: ExitInstallFailed},
	}
	for _, tt := range commands {
		run := func(t *testing.T, source recipe.RecipeProvider) (commandOutcome, string) {
			t.Helper()
			args := []string{tt.tool}
			if tt.tool == qualified {
				source = thirdParty{source}
			}
			if tt.inProject {
				projectDir(t)
				args = nil
			}
			out := runWithRecipes(t, tt.cmd, tt.flags, args, source)
			return out, out.stdout + out.stderr
		}

		for _, failure := range failedLoads {
			t.Run(tt.name+"/"+failure.name, func(t *testing.T) {
				out, output := run(t, failure.source(t))

				code := failure.code
				if tt.failureCode != 0 {
					code = tt.failureCode
				}
				if !out.exited || out.exit != code {
					t.Errorf("exited = %v with code %d, want exit code %d", out.exited, out.exit, code)
				}
				for _, want := range []string{`recipe "` + tt.tool + `" could not be ` + failure.verb + ": ", failure.cause} {
					if !strings.Contains(output, want) {
						t.Errorf("output = %q, want it to contain %q", output, want)
					}
				}
				for _, unwanted := range []string{"not found", "tsuku create"} {
					if strings.Contains(output, unwanted) {
						t.Errorf("output = %q, want no %q", output, unwanted)
					}
				}
			})
		}

		t.Run(tt.name+"/missing recipe", func(t *testing.T) {
			out, output := run(t, &mockProvider{source: recipe.SourceRegistry})

			if !out.exited || out.exit != tt.missingCode {
				t.Errorf("exited = %v with code %d, want exit code %d", out.exited, out.exit, tt.missingCode)
			}
			if !strings.Contains(output, tt.missing) || strings.Contains(output, "could not be") {
				t.Errorf("output = %q, want it to contain %q and nothing about a failed fetch", output, tt.missing)
			}
		})
	}
}

// 'tsuku verify' loads the recipe once more for a library it didn't install.
func TestVerifyLibrary_RecipeLoadFailure(t *testing.T) {
	cfg := setupNoticeHome(t, linuxTarget)
	verify := func(source recipe.RecipeProvider) string {
		t.Helper()
		loader = recipe.NewLoader(source)
		err := verifyLibrary("sometool", &install.State{}, cfg, LibraryVerifyOptions{})
		if err == nil {
			t.Fatal("verifyLibrary() found no fault")
		}
		return err.Error()
	}

	for _, failure := range failedLoads {
		got := verify(failure.source(t))
		if !strings.HasPrefix(got, `recipe "sometool" could not be `+failure.verb+": ") || !strings.Contains(got, failure.cause) {
			t.Errorf("%s: error = %q", failure.name, got)
		}
	}
	want := "library 'sometool' is not installed (not in state and recipe not found)"
	if got := verify(&mockProvider{source: recipe.SourceRegistry}); got != want {
		t.Errorf("missing recipe: error = %q, want %q", got, want)
	}
}

// A name that no recipe can have is no failed fetch.
func TestNamedTool_NameNotAllowed(t *testing.T) {
	for _, name := range []string{"../tool", "owner/repo", "owner/repo:../tool", "a/b/c:tool", "/repo:tool", "owner/:tool"} {
		out := runWithRecipes(t, infoCmd, nil, []string{name},
			registryAnswering(t, http.StatusServiceUnavailable),
			thirdParty{registryAnswering(t, http.StatusServiceUnavailable)})
		if !out.exited || out.exit != ExitRecipeNotFound || !strings.Contains(out.stdout, "Tool '"+name+"' not found in registry.") {
			t.Errorf("%s: exited = %v with code %d, output = %q", name, out.exited, out.exit, out.stdout+out.stderr)
		}
	}
}

// A repository without recipes isn't a missing recipe either: 'tsuku install
// <tool>' says the same when it meets such a source.
func TestNamedTool_RepositoryWithoutRecipes(t *testing.T) {
	noDir := &failingProvider{source: "owner/repo", err: &distributed.ErrNoRecipeDir{Owner: "owner", Repo: "repo"}}
	for _, cmd := range []*cobra.Command{installCmd, infoCmd} {
		out := runWithRecipes(t, cmd, nil, []string{"owner/repo:sometool"}, noDir)
		if !out.exited || out.exit != ExitInstallFailed ||
			!strings.Contains(out.stderr, `recipe "owner/repo:sometool" could not be fetched: `) ||
			!strings.Contains(out.stderr, "tsuku registry remove owner/repo") {
			t.Errorf("%s: exited = %v with code %d, output = %q", cmd.Name(), out.exited, out.exit, out.stdout+out.stderr)
		}
	}
}

func TestInstall_FromRepositoryLoadFailureJSON(t *testing.T) {
	out := runWithRecipes(t, installCmd, map[string]string{"json": "true"}, []string{"owner/repo:sometool"},
		thirdParty{registryAnswering(t, http.StatusServiceUnavailable)})

	var got installError
	if err := json.Unmarshal([]byte(out.stdout), &got); err != nil {
		t.Fatalf("stdout = %q: %v", out.stdout, err)
	}
	if out.exit != ExitNetwork || got.ExitCode != ExitNetwork || got.Category != "network_error" ||
		!strings.Contains(got.Message, `recipe "owner/repo:sometool" could not be fetched: `) {
		t.Errorf("exit code %d, answer = %+v", out.exit, got)
	}
}

func TestLoadRecipeForTool_UnreadableRecipe(t *testing.T) {
	cfg := setupNoticeHome(t, linuxTarget)
	loader = recipe.NewLoader(&mockProvider{source: "owner/repo", recipes: map[string][]byte{"sometool": []byte("[metadata\n")}})
	state := &install.State{Installed: map[string]install.ToolState{"sometool": {Source: "owner/repo"}}}

	_, err := loadRecipeForTool(context.Background(), "sometool", state, cfg)

	var parseErr *recipe.ParseError
	if !errors.As(err, &parseErr) || parseErr.Source != "owner/repo" {
		t.Errorf("error = %v, want a parse error that names owner/repo", err)
	}
}
