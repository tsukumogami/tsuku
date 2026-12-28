package install

import (
	"os"
	"slices"
	"testing"

	"github.com/tsukumogami/tsuku/internal/testutil"
)

// Library names that begin with another library's name, and both are in the
// registry (#2481).
var collidingLibraries = []struct{ short, shortVersion, long, longVersion string }{
	{"zlib", "1.3.1", "zlib-ng-compat", "2.3.2"},
	{"libcurl", "8.17.0", "libcurl-source", "8.17.0"},
}

func TestInstalledLibraryVersions_NameBeginsWithAnother(t *testing.T) {
	const (
		none     = iota
		folder   // no record
		recorded // in state.Libs
		planned  // only in the stored plan of a tool
	)
	tests := []struct {
		name        string
		short, long int
		wrongRecord bool // the longer one's folder is also recorded for the shorter name
	}{
		{"only the longer one", none, recorded, false},
		{"only the longer one, from a tool's plan", none, planned, false},
		{"only the longer one, with a wrong record", none, recorded, true},
		{"both recorded", recorded, recorded, false},
		{"the shorter one without a record", folder, recorded, false},
		{"the shorter one without a record, with a wrong record", folder, planned, true},
	}
	for _, lib := range collidingLibraries {
		for _, tt := range tests {
			t.Run(lib.short+"/"+tt.name, func(t *testing.T) {
				cfg, cleanup := testutil.NewTestConfig(t)
				defer cleanup()
				mgr := New(cfg)

				put := func(name, version string, how int) {
					if how == none {
						return
					}
					mkLib(t, cfg.LibDir(name, version))
					var err error
					switch how {
					case recorded:
						err = mgr.AddLibraryUsedBy(name, version, "git-2.50.0")
					case planned:
						// One level down, as a dependency's dependency.
						err = mgr.GetState().UpdateTool("git", func(ts *ToolState) {
							ts.Versions = map[string]VersionState{"2.50.0": {Plan: &Plan{
								Dependencies: []PlanDependency{{Tool: "curl", Version: "8.17.0", Dependencies: []PlanDependency{
									{Tool: name, Version: version, RecipeType: "library"},
								}}},
							}}}
						})
					}
					if err != nil {
						t.Fatal(err)
					}
				}
				put(lib.short, lib.shortVersion, tt.short)
				put(lib.long, lib.longVersion, tt.long)
				if tt.wrongRecord {
					wrong := lib.long[len(lib.short)+1:] + "-" + lib.longVersion
					if err := mgr.AddLibraryUsedBy(lib.short, wrong, "git-2.50.0"); err != nil {
						t.Fatal(err)
					}
				}

				want := ""
				if tt.short != none {
					want = lib.shortVersion
				}
				if got := mgr.GetInstalledLibraryVersion(lib.short); got != want {
					t.Errorf("GetInstalledLibraryVersion(%q) = %q, want %q", lib.short, got, want)
				}
				if got := mgr.GetInstalledLibraryVersion(lib.long); got != lib.longVersion {
					t.Errorf("GetInstalledLibraryVersion(%q) = %q, want %q", lib.long, got, lib.longVersion)
				}
			})
		}
	}
}

// A version without a record counts beside a recorded one: the running
// installation can just have put it there. Plain files and records without a
// folder don't count.
func TestInstalledLibraryVersions_OnlySomeRecorded(t *testing.T) {
	cfg, cleanup := testutil.NewTestConfig(t)
	defer cleanup()
	mgr := New(cfg)

	mkLib(t, cfg.LibDir("zlib", "1.2.13"))
	mkLib(t, cfg.LibDir("zlib", "1.3.1"))
	mkLib(t, cfg.LibDir("zlib", "1.4"))
	if err := os.WriteFile(cfg.LibDir("zlib", "1.0"), nil, 0644); err != nil {
		t.Fatal(err)
	}
	for _, v := range []string{"1.3.1", "1.1"} {
		if err := mgr.AddLibraryUsedBy("zlib", v, "git-2.50.0"); err != nil {
			t.Fatal(err)
		}
	}

	got, err := InstalledLibraryVersions(cfg.LibsDir, mgr.GetState(), "zlib")
	if want := []string{"1.2.13", "1.3.1", "1.4"}; err != nil || !slices.Equal(got, want) {
		t.Errorf("InstalledLibraryVersions = %v, %v, want %v", got, err, want)
	}
	if got := mgr.GetInstalledLibraryVersion("zlib"); got != "1.2.13" {
		t.Errorf("GetInstalledLibraryVersion = %q, want the first, 1.2.13", got)
	}
}

func mkLib(t *testing.T, dir string) {
	t.Helper()
	if err := os.MkdirAll(dir, 0755); err != nil {
		t.Fatal(err)
	}
}
