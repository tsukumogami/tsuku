package actions

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/tsukumogami/tsuku/internal/config"
	"github.com/tsukumogami/tsuku/internal/install"
)

// The two lookups of the actions don't take a library whose name begins with
// another library's name for that other library (#2481), and they find the
// version that the running installation has just added, which has no record yet.
func TestLibraryVersionLookups_NameBeginsWithAnother(t *testing.T) {
	for _, lib := range []struct{ short, long string }{
		{"zlib", "zlib-ng-compat"},
		{"libcurl", "libcurl-source"},
	} {
		for _, tt := range []struct {
			name             string
			recorded, folder string // versions of the shorter one
			want             string
		}{
			{"only the longer one", "", "", ""},
			{"both recorded", "1.3.1", "", "1.3.1"},
			{"without a record", "", "1.3.1", "1.3.1"},
			{"a newer one without a record", "1.3.1", "1.4", "1.4"},
		} {
			t.Run(lib.short+"/"+tt.name, func(t *testing.T) {
				home := t.TempDir()
				cfg := &config.Config{HomeDir: home, LibsDir: filepath.Join(home, "libs")}
				state := install.NewStateManager(cfg)
				put := func(name, version string, record bool) {
					if version == "" {
						return
					}
					if err := os.MkdirAll(cfg.LibDir(name, version), 0755); err != nil {
						t.Fatal(err)
					}
					if record {
						if err := state.AddLibraryUsedBy(name, version, "git-2.50.0"); err != nil {
							t.Fatal(err)
						}
					}
				}
				put(lib.long, "8.17.0", true)
				put(lib.short, tt.recorded, true)
				put(lib.short, tt.folder, false)

				got, ok := resolveRuntimeDepVersion(&ExecutionContext{LibsDir: cfg.LibsDir}, lib.short)
				if got != tt.want || ok != (tt.want != "") {
					t.Errorf("resolveRuntimeDepVersion = %q, %v, want %q", got, ok, tt.want)
				}

				got, err := (&LinkDependenciesAction{}).discoverLibraryVersion(filepath.Join(home, "tools"), lib.short)
				if got != tt.want || (err == nil) != (tt.want != "") {
					t.Errorf("discoverLibraryVersion = %q, %v, want %q", got, err, tt.want)
				}
			})
		}
	}
}
