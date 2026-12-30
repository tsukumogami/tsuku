package builders

import (
	"archive/tar"
	"context"
	"net/http"
	"reflect"
	"strings"
	"testing"

	"github.com/tsukumogami/tsuku/internal/llm"
	"github.com/tsukumogami/tsuku/internal/recipe"
	"github.com/tsukumogami/tsuku/internal/sandbox"
	"github.com/tsukumogami/tsuku/internal/validate"
)

// newBottleSession returns a session for a made-up formula whose bottle holds
// files, the same ones for every platform. A stand-in for the language model
// gives one answer per entry in answers: the executables of its recipe.
func newBottleSession(t *testing.T, files []string, answers ...[]string) *HomebrewSession {
	t.Helper()

	var entries []struct {
		name     string
		body     string
		typeflag byte
	}
	for _, file := range files {
		entries = append(entries, struct {
			name     string
			body     string
			typeflag byte
		}{"xyz/1.2.0/" + file, "content", tar.TypeReg})
	}
	blob := createBottleTarballBytes(t, entries)
	server, client := newMockGHCRBottleServer(t, "xyz", "1.2.0", map[string][]byte{
		"x86_64_linux": blob,
		"arm64_linux":  blob,
		"arm64_sonoma": blob,
		"sonoma":       blob,
	})
	t.Cleanup(server.Close)

	info := &homebrewFormulaInfo{Name: "xyz", Description: "Made-up tool", Homepage: "https://example.com/xyz"}
	info.Versions.Stable = "1.2.0"

	provider := &mockProvider{name: "mock"}
	for _, executables := range answers {
		provider.responses = append(provider.responses, &llm.CompletionResponse{
			StopReason: "tool_use",
			ToolCalls: []llm.ToolCall{{
				ID:   "call_1",
				Name: ToolExtractRecipe,
				Arguments: map[string]any{
					"executables":    executables,
					"verify_command": "xyz --version",
				},
			}},
		})
	}

	return &HomebrewSession{
		builder:  &HomebrewBuilder{httpClient: client, sanitizer: validate.NewSanitizer()},
		req:      BuildRequest{Package: "xyz"},
		genCtx:   &homebrewGenContext{formula: "xyz", formulaInfo: info, httpClient: client},
		formula:  "xyz",
		provider: provider,
	}
}

// failDeterministic gives the formula a dependency without a recipe, so that
// the session reads the bottle and then asks the language model.
func failDeterministic(s *HomebrewSession) {
	s.genCtx.formulaInfo.Dependencies = []string{"no-recipe"}
	s.builder.registry = &mockRegistryChecker{}
}

// checkGenerated checks who made the recipe and its install_binaries step.
func checkGenerated(t *testing.T, result *BuildResult, err error, provider string, params map[string]interface{}) {
	t.Helper()
	if err != nil {
		t.Fatalf("no recipe: %v", err)
	}
	if result.Provider != provider {
		t.Errorf("Provider = %q, want %q", result.Provider, provider)
	}
	steps := result.Recipe.Steps
	if len(steps) != 2 || steps[0].Action != "homebrew" || steps[1].Action != "install_binaries" {
		t.Fatalf("Steps = %v, want homebrew and install_binaries", steps)
	}
	if steps[1].When != nil {
		t.Errorf("When = %v, want none", steps[1].When)
	}
	if !reflect.DeepEqual(steps[1].Params, params) {
		t.Errorf("install_binaries params = %v, want %v", steps[1].Params, params)
	}
}

func binariesOnly(binaries ...string) map[string]interface{} {
	return map[string]interface{}{"binaries": binaries}
}

func wholeBottle(binaries ...string) map[string]interface{} {
	return map[string]interface{}{"binaries": binaries, "install_mode": "directory"}
}

// A bottle with programs and shared libraries has to be installed as a whole:
// the programs look for the libraries in its lib/. Any other bottle with
// programs keeps the step that installs the programs alone.
func TestHomebrewSession_Generate_OwnLibraries(t *testing.T) {
	tests := []struct {
		name  string
		files []string
		whole bool
	}{
		{"so", []string{"lib/libxyz.so"}, true},
		{"versioned so", []string{"lib/libxyz.so.1.2"}, true},
		{"dylib", []string{"lib/libxyz.dylib"}, true},
		{"versioned dylib", []string{"lib/libxyz.1.2.dylib"}, true},
		{"so in a subfolder", []string{"lib/xyz/plugin.so"}, true},
		{"so among other files", []string{"lib/libxyz.a", "lib/libxyz.so.1", "include/xyz.h"}, true},
		{"programs only", nil, false},
		{"static library, pkg-config file and header", []string{"lib/libxyz.a", "lib/pkgconfig/xyz.pc", "include/xyz.h"}, false},
		{"scripts in lib", []string{"lib/xyz/main.py"}, false},
		{"so outside lib", []string{"share/xyz/example.so"}, false},
	}
	for _, tt := range tests {
		files := append([]string{"bin/xyz", "bin/xyzcat"}, tt.files...)
		want := binariesOnly("bin/xyz", "bin/xyzcat")
		if tt.whole {
			want = wholeBottle("bin/xyz", "bin/xyzcat")
		}

		t.Run("deterministic/"+tt.name, func(t *testing.T) {
			s := newBottleSession(t, files)
			result, err := s.Generate(context.Background())
			checkGenerated(t, result, err, "deterministic", want)
		})
		t.Run("llm/"+tt.name, func(t *testing.T) {
			s := newBottleSession(t, files, []string{"bin/xyz", "bin/xyzcat"})
			failDeterministic(s)
			result, err := s.Generate(context.Background())
			checkGenerated(t, result, err, "mock", want)
			if len(result.Warnings) != 1 {
				t.Errorf("Warnings = %q, want only the LLM usage", result.Warnings)
			}
		})
	}
}

// The files of a bottle without programs still become a library recipe.
func TestHomebrewSession_Generate_LibrariesOnly(t *testing.T) {
	s := newBottleSession(t, []string{"lib/libxyz.so.1.2", "include/xyz.h"})
	result, err := s.Generate(context.Background())
	if err != nil {
		t.Fatalf("Generate() error = %v", err)
	}
	if got := result.Recipe.Metadata.Type; got != recipe.RecipeTypeLibrary {
		t.Errorf("Type = %q, want %q", got, recipe.RecipeTypeLibrary)
	}
	want := map[string]interface{}{
		"install_mode": "directory",
		"outputs":      []string{"lib/libxyz.so.1.2", "include/xyz.h"},
	}
	if got := result.Recipe.Steps[1].Params; !reflect.DeepEqual(got, want) {
		t.Errorf("install_binaries params = %v, want %v", got, want)
	}
}

// A repair asks the language model again. The recipe it gives has to install
// the libraries as well, whoever made the one that failed.
func TestHomebrewSession_Repair_OwnLibraries(t *testing.T) {
	files := []string{"bin/xyz", "lib/libxyz.so.1"}
	failure := &sandbox.SandboxResult{ExitCode: 1, Stderr: "xyz: unknown option --version"}

	t.Run("after a deterministic recipe", func(t *testing.T) {
		s := newBottleSession(t, files, []string{"bin/xyz"})
		result, err := s.Generate(context.Background())
		checkGenerated(t, result, err, "deterministic", wholeBottle("bin/xyz"))

		result, err = s.Repair(context.Background(), failure)
		checkGenerated(t, result, err, "mock", wholeBottle("bin/xyz"))
	})
	t.Run("after a recipe from the language model", func(t *testing.T) {
		s := newBottleSession(t, files, []string{"bin/xyz"}, []string{"bin/xyz"})
		failDeterministic(s)
		result, err := s.Generate(context.Background())
		checkGenerated(t, result, err, "mock", wholeBottle("bin/xyz"))

		result, err = s.Repair(context.Background(), failure)
		checkGenerated(t, result, err, "mock", wholeBottle("bin/xyz"))
	})
}

// Without the bottle nobody knows whether it holds libraries, so the recipe
// stays the simple one and the result says so.
func TestHomebrewSession_Generate_UnreadableBottle(t *testing.T) {
	s := newBottleSession(t, []string{"bin/xyz", "lib/libxyz.so"}, []string{"bin/xyz"})
	s.builder.httpClient = &http.Client{Transport: notFoundTransport{}}

	result, err := s.Generate(context.Background())
	checkGenerated(t, result, err, "mock", binariesOnly("bin/xyz"))
	if got := strings.Join(result.Warnings, "\n"); !strings.Contains(got, "bottle couldn't be read") {
		t.Errorf("Warnings = %q, want one about the unread bottle", got)
	}
}

// notFoundTransport answers every request with 404, without a network.
type notFoundTransport struct{}

func (notFoundTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	return &http.Response{StatusCode: http.StatusNotFound, Body: http.NoBody, Request: req}, nil
}

// A program that isn't in the bottle stops an installation that copies the
// programs one by one. One that copies the whole bottle would go through and
// leave a dead link, so the language model's answer is refused before that.
func TestHomebrewSession_Generate_MissingProgram(t *testing.T) {
	withLibrary := []string{"bin/xyz", "bin/xyzcat", "lib/libxyz.so.1"}
	tests := []struct {
		name    string
		files   []string
		answers [][]string
		want    map[string]interface{} // nil: no recipe
	}{
		{"wrong name, then the right one", withLibrary, [][]string{{"bin/xyz", "bin/abc"}, {"bin/xyz"}}, wholeBottle("bin/xyz")},
		{"wrong bare name, then the right one", withLibrary, [][]string{{"abc"}, {"xyz"}}, wholeBottle("bin/xyz")},
		{"other spelling of a wrong path, then the right one", withLibrary, [][]string{{"./bin/abc"}, {"./bin/xyz"}}, wholeBottle("bin/xyz")},
		{"wrong name in every turn", withLibrary, [][]string{{"abc"}, {"abc"}, {"abc"}, {"abc"}, {"abc"}, {"xyz"}}, nil},
		{"outside bin", withLibrary, [][]string{{"libexec/abc"}}, wholeBottle("libexec/abc")},
		{"no shared library", []string{"bin/xyz", "lib/libxyz.a"}, [][]string{{"abc", "bin/abc"}}, binariesOnly("abc", "bin/abc")},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s := newBottleSession(t, tt.files, tt.answers...)
			failDeterministic(s)
			result, err := s.Generate(context.Background())
			if tt.want != nil {
				checkGenerated(t, result, err, "mock", tt.want)
				return
			}
			if err == nil {
				t.Fatalf("Generate() gave a recipe, want an error: %v", result.Recipe.Steps)
			}
			if !strings.Contains(err.Error(), "max turns") {
				t.Errorf("Generate() error = %v, want the limit on turns", err)
			}
		})
	}
}

func TestBottleContents_checkBinaryExists_Message(t *testing.T) {
	c := &bottleContents{Binaries: []string{"xyz", "xyzcat"}, LibFiles: []string{"lib/libxyz.so"}}
	err := c.checkBinaryExists("abc")
	if want := "the bottle has no bin/abc; its bin/ holds: xyz, xyzcat"; err == nil || err.Error() != want {
		t.Errorf("error = %v, want %q", err, want)
	}

	c.Binaries = nil
	err = c.checkBinaryExists("abc")
	if want := "the bottle has no bin/abc; it has no programs in bin/"; err == nil || err.Error() != want {
		t.Errorf("error = %v, want %q", err, want)
	}

	c.Binaries = strings.Split(strings.Repeat("p,", 32)+"p", ",")
	err = c.checkBinaryExists("bin/abc")
	if err == nil || strings.Count(err.Error(), "p,") != 29 || !strings.HasSuffix(err.Error(), "p and 3 more") {
		t.Errorf("error = %v, want 30 names and the number of the others", err)
	}
}

func TestIsSharedLibrary(t *testing.T) {
	for name, want := range map[string]bool{
		"libxyz.so":        true,
		"libxyz.so.1.2":    true,
		"libxyz-1.2.so":    true,
		"libxyz.dylib":     true,
		"libxyz.1.2.dylib": true,
		"libxyz.a":         false,
		"xyz.pc":           false,
		"xyz.socket":       false,
		"xyz.py":           false,
	} {
		if got := isSharedLibrary(name); got != want {
			t.Errorf("isSharedLibrary(%q) = %v, want %v", name, got, want)
		}
	}
}
