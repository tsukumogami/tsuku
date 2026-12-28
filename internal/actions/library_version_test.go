package actions

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/tsukumogami/tsuku/internal/config"
	"github.com/tsukumogami/tsuku/internal/install"
)

// The two lookups of the actions take a library whose name begins with another
// library's name for that other library only if nothing says better (#2481).
func TestLibraryVersionLookups_NameBeginsWithAnother(t *testing.T) {
	for _, tt := range []struct {
		name   string
		zlib   bool
		record bool // of zlib
		want   string
	}{
		{"only zlib-ng-compat", false, false, ""},
		{"both recorded", true, true, "1.3.1"},
		{"zlib without a record", true, false, "1.3.1"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			home := t.TempDir()
			cfg := &config.Config{HomeDir: home, LibsDir: filepath.Join(home, "libs")}
			state := install.NewStateManager(cfg)
			put := func(name, version string, record bool) {
				if err := os.MkdirAll(cfg.LibDir(name, version), 0755); err != nil {
					t.Fatal(err)
				}
				if record {
					if err := state.AddLibraryUsedBy(name, version, "git-2.50.0"); err != nil {
						t.Fatal(err)
					}
				}
			}
			put("zlib-ng-compat", "2.3.2", true)
			if tt.zlib {
				put("zlib", "1.3.1", tt.record)
			}

			got, ok := resolveRuntimeDepVersion(&ExecutionContext{LibsDir: cfg.LibsDir}, "zlib")
			if got != tt.want || ok != (tt.want != "") {
				t.Errorf("resolveRuntimeDepVersion = %q, %v, want %q", got, ok, tt.want)
			}

			got, err := (&LinkDependenciesAction{}).discoverLibraryVersion(filepath.Join(home, "tools"), "zlib")
			if got != tt.want || (err == nil) != (tt.want != "") {
				t.Errorf("discoverLibraryVersion = %q, %v, want %q", got, err, tt.want)
			}
		})
	}
}
