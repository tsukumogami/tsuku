package install

import (
	"os"
	"testing"

	"github.com/tsukumogami/tsuku/internal/testutil"
)

// Library names that begin with another library's name, and both are in the
// registry (#2481).
var collidingLibraries = []struct{ short, shortVersion, long, longVersion string }{
	{"zlib", "1.3.1", "zlib-ng-compat", "2.3.2"},
	{"libcurl", "8.17.0", "libcurl-source", "8.17.0"},
}

func TestManager_GetInstalledLibraryVersion_NameBeginsWithAnother(t *testing.T) {
	const (
		none = iota
		folder
		recorded
	)
	tests := []struct {
		name                string
		short, long         int
		wantShort, wantLong bool
	}{
		{"only the longer one", none, recorded, false, true},
		{"both recorded", recorded, recorded, true, true},
		{"the shorter one without a record", folder, recorded, true, true},
		{"the longer one without a record", recorded, folder, true, true},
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
					if err := os.MkdirAll(cfg.LibDir(name, version), 0755); err != nil {
						t.Fatal(err)
					}
					if how == recorded {
						if err := mgr.EnsureLibraryRecorded(name, version); err != nil {
							t.Fatal(err)
						}
					}
				}
				put(lib.short, lib.shortVersion, tt.short)
				put(lib.long, lib.longVersion, tt.long)

				check := func(name, version string, there bool) {
					want := ""
					if there {
						want = version
					}
					if got := mgr.GetInstalledLibraryVersion(name); got != want {
						t.Errorf("GetInstalledLibraryVersion(%q) = %q, want %q", name, got, want)
					}
				}
				check(lib.short, lib.shortVersion, tt.wantShort)
				check(lib.long, lib.longVersion, tt.wantLong)
			})
		}
	}
}

// Before #2481 was fixed, a tool that needed zlib recorded zlib-ng-compat's
// folder as version "ng-compat-2.3.2" of zlib.
func TestManager_GetInstalledLibraryVersion_WrongRecord(t *testing.T) {
	for _, lib := range collidingLibraries {
		for _, longRecorded := range []bool{true, false} {
			cfg, cleanup := testutil.NewTestConfig(t)
			defer cleanup()
			mgr := New(cfg)

			if err := os.MkdirAll(cfg.LibDir(lib.long, lib.longVersion), 0755); err != nil {
				t.Fatal(err)
			}
			wrong := lib.long[len(lib.short)+1:] + "-" + lib.longVersion
			if err := mgr.AddLibraryUsedBy(lib.short, wrong, "git-2.50.0"); err != nil {
				t.Fatal(err)
			}
			if longRecorded {
				if err := mgr.EnsureLibraryRecorded(lib.long, lib.longVersion); err != nil {
					t.Fatal(err)
				}
				if got := mgr.GetInstalledLibraryVersion(lib.short); got != "" {
					t.Errorf("%s = %q, want none", lib.short, got)
				}
			}
			// The library that is really there must not count as missing.
			if got := mgr.GetInstalledLibraryVersion(lib.long); got != lib.longVersion {
				t.Errorf("%s = %q, want %q (recorded: %v)", lib.long, got, lib.longVersion, longRecorded)
			}
		}
	}
}

// A record whose folder is gone isn't an installed library, and it mustn't hide
// an older version that is there without a record.
func TestManager_GetInstalledLibraryVersion_RecordWithoutFolder(t *testing.T) {
	cfg, cleanup := testutil.NewTestConfig(t)
	defer cleanup()
	mgr := New(cfg)

	if err := mgr.AddLibraryUsedBy("zlib", "1.3.1", "git-2.50.0"); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(cfg.LibsDir, 0755); err != nil {
		t.Fatal(err)
	}
	if got := mgr.GetInstalledLibraryVersion("zlib"); got != "" {
		t.Errorf("with only a record: got %q, want none", got)
	}
	if err := os.MkdirAll(cfg.LibDir("zlib", "1.2.13"), 0755); err != nil {
		t.Fatal(err)
	}
	if got := mgr.GetInstalledLibraryVersion("zlib"); got != "1.2.13" {
		t.Errorf("with an older folder: got %q, want 1.2.13", got)
	}
}

func TestManager_EnsureLibraryRecorded(t *testing.T) {
	cfg, cleanup := testutil.NewTestConfig(t)
	defer cleanup()
	mgr := New(cfg)

	if err := mgr.EnsureLibraryRecorded("zlib", "1.3.1"); err != nil {
		t.Fatal(err)
	}
	if ls, err := mgr.GetState().GetLibraryState("zlib", "1.3.1"); err != nil || ls != nil {
		t.Errorf("a library without a folder was recorded: %v, %v", ls, err)
	}

	if err := os.MkdirAll(cfg.LibDir("zlib", "1.3.1"), 0755); err != nil {
		t.Fatal(err)
	}
	if err := mgr.AddLibraryUsedBy("zlib", "1.3.1", "git-2.50.0"); err != nil {
		t.Fatal(err)
	}
	if err := mgr.EnsureLibraryRecorded("zlib", "1.3.1"); err != nil {
		t.Fatal(err)
	}
	ls, err := mgr.GetState().GetLibraryState("zlib", "1.3.1")
	if err != nil || ls == nil || len(ls.UsedBy) != 1 {
		t.Errorf("the existing record didn't stay as it was: %+v, %v", ls, err)
	}
}
