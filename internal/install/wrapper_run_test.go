package install

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
)

const (
	printVarEnv    = "TSUKU_TEST_PRINT_VAR"
	printVarMarker = "tsuku-test-value="
)

// TestPrintVarHelper is the stand-in for an installed tool, not a test. The
// wrapper under test runs this binary, which prints the variable it was given.
//
// It is a compiled binary rather than a shell script because macOS removes
// DYLD_* variables when it starts a protected binary such as /bin/sh.
func TestPrintVarHelper(t *testing.T) {
	name := os.Getenv(printVarEnv)
	if name == "" {
		t.Skip("stand-in target for the wrapper tests")
	}
	fmt.Printf("%s%s\n", printVarMarker, os.Getenv(name))
}

// runWrapper writes script to a file, runs it with varName set to value (or
// unset when value is nil), and returns what the stand-in target received.
func runWrapper(t *testing.T, script, varName string, value *string) string {
	t.Helper()

	wrapper := filepath.Join(t.TempDir(), "wrapper")
	if err := os.WriteFile(wrapper, []byte(script), 0755); err != nil {
		t.Fatal(err)
	}

	env := []string{printVarEnv + "=" + varName}
	for _, e := range os.Environ() {
		if !strings.HasPrefix(e, varName+"=") {
			env = append(env, e)
		}
	}
	if value != nil {
		env = append(env, varName+"="+*value)
	}

	// Run through sh so that a concurrent fork holding the file open for
	// writing can't fail the test with "text file busy".
	cmd := exec.Command("/bin/sh", wrapper, "-test.run=^TestPrintVarHelper$")
	cmd.Env = env
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("run wrapper: %v\n%s\nscript:\n%s", err, out, script)
	}
	for line := range strings.SplitSeq(string(out), "\n") {
		if got, ok := strings.CutPrefix(line, printVarMarker); ok {
			return got
		}
	}
	t.Fatalf("stand-in target printed no value:\n%s", out)
	return ""
}

func TestWrapperLibraryPathHasNoEmptyEntry(t *testing.T) {
	target, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	str := func(s string) *string { return &s }
	const libs = "/opt/one/lib:/opt/two/lib"

	tests := []struct {
		name  string
		value *string
		want  string
	}{
		{"unset", nil, libs},
		{"empty", str(""), libs},
		{"one entry", str("/usr/a"), libs + ":/usr/a"},
		{"two entries", str("/usr/a:/usr/b"), libs + ":/usr/a:/usr/b"},
		{"entry with a space", str("/usr/a b:/usr/c"), libs + ":/usr/a b:/usr/c"},
		{"explicit current directory", str("."), libs + ":."},
		{"glob characters", str("/usr/*:/usr/[a]"), libs + ":/usr/*:/usr/[a]"},
		{"backslash", str(`/usr/a\:/usr/b`), libs + `:/usr/a\:/usr/b`},
		{"trailing colon", str("/usr/a:"), libs + ":/usr/a"},
		{"leading colon", str(":/usr/a"), libs + ":/usr/a"},
		{"double colon", str("/usr/a::/usr/b"), libs + ":/usr/a:/usr/b"},
		{"many colons", str(":::/usr/a::::/usr/b:::"), libs + ":/usr/a:/usr/b"},
		{"only a colon", str(":"), libs},
	}

	for _, goos := range []string{"linux", "darwin"} {
		varName := libraryPathVar(goos)
		script := wrapperScriptFor(goos, target, nil, strings.Split(libs, ":"))

		for _, tt := range tests {
			t.Run(goos+"/"+tt.name, func(t *testing.T) {
				got := runWrapper(t, script, varName, tt.value)
				if slices.Contains(strings.Split(got, ":"), "") {
					t.Errorf("%s = %q has an empty entry", varName, got)
				}
				if runtime.GOOS == "darwin" {
					// macOS may remove the inherited value before /bin/sh starts.
					return
				}
				if got != tt.want {
					t.Errorf("%s = %q, want %q", varName, got, tt.want)
				}
			})
		}
	}
}

// On Linux the loader also separates entries with ";". On macOS it doesn't, so
// the wrapper must leave ";" alone there.
func TestWrapperLibraryPathSemicolons(t *testing.T) {
	if runtime.GOOS == "darwin" {
		t.Skip("macOS may remove the inherited value before /bin/sh starts")
	}
	target, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}

	tests := []struct {
		goos, value, want string
	}{
		{"linux", "/usr/a;/usr/b", "/opt/lib:/usr/a;/usr/b"},
		{"linux", ";/usr/a;;/usr/b;:;", "/opt/lib:/usr/a:/usr/b"},
		{"linux", ";", "/opt/lib"},
		{"darwin", "/usr/a;;b;", "/opt/lib:/usr/a;;b;"},
	}
	for _, tt := range tests {
		t.Run(tt.goos+"/"+tt.value, func(t *testing.T) {
			script := wrapperScriptFor(tt.goos, target, nil, []string{"/opt/lib"})
			got := runWrapper(t, script, libraryPathVar(tt.goos), &tt.value)
			if got != tt.want {
				t.Errorf("got %q, want %q", got, tt.want)
			}
		})
	}
}

func TestWrapperPathHasNoEmptyEntry(t *testing.T) {
	target, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	script := generateWrapperScript(target, []string{"/opt/one/bin", "/opt/two/bin"}, nil)

	for value, want := range map[string]string{
		"":              "/opt/one/bin:/opt/two/bin",
		"/usr/bin:/bin": "/opt/one/bin:/opt/two/bin:/usr/bin:/bin",
	} {
		if got := runWrapper(t, script, "PATH", &value); got != want {
			t.Errorf("PATH %q: got %q, want %q", value, got, want)
		}
	}
}
