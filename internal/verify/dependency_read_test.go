package verify

import (
	"bytes"
	"debug/elf"
	"encoding/binary"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"testing"
)

// testLibrary is a shared object for this architecture that needs two libraries.
// The section headers can be changed before calling bytes.
type testLibrary struct {
	names, entries   []byte
	dynamic, strings elf.Section64
}

func newTestLibrary() *testLibrary {
	names := []byte("\x00libone.so\x00libtwo.so\x00")
	entries := new(bytes.Buffer)
	_ = binary.Write(entries, binary.LittleEndian, []elf.Dyn64{
		{Tag: int64(elf.DT_NEEDED), Val: 1},
		{Tag: int64(elf.DT_NEEDED), Val: 11},
		{Tag: int64(elf.DT_NULL)},
	})
	stringsEnd := uint64(testELFSize + len(names))
	return &testLibrary{
		names:   names,
		entries: entries.Bytes(),
		strings: elf.Section64{Type: uint32(elf.SHT_STRTAB), Off: testELFSize, Size: uint64(len(names))},
		dynamic: elf.Section64{Type: uint32(elf.SHT_DYNAMIC), Off: stringsEnd,
			Size: uint64(entries.Len()), Link: 2, Entsize: 16},
	}
}

func (l *testLibrary) bytes() []byte {
	le := binary.LittleEndian
	header := testELF()
	le.PutUint16(header[18:], uint16(mapGoArchToELF(runtime.GOARCH)))
	le.PutUint64(header[40:], uint64(testELFSize+len(l.names)+len(l.entries))) // section header offset
	le.PutUint16(header[60:], 3)                                               // section count; none has a name
	b := bytes.NewBuffer(header)
	b.Write(l.names)
	b.Write(l.entries)
	_ = binary.Write(b, le, []elf.Section64{{}, l.dynamic, l.strings})
	return b.Bytes()
}

func writeTestFile(t *testing.T, content []byte) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "lib.so")
	if err := os.WriteFile(path, content, 0644); err != nil {
		t.Fatal(err)
	}
	return path
}

// skipUnlessELF64 skips on architectures that testLibrary can't stand for.
func skipUnlessELF64(t *testing.T) {
	t.Helper()
	if runtime.GOARCH != "amd64" && runtime.GOARCH != "arm64" {
		t.Skip("the test library is a 64-bit ELF file")
	}
}

func TestDependencies_CannotBeRead(t *testing.T) {
	skipUnlessELF64(t)
	tests := []struct {
		name   string
		damage func(*testLibrary)
		want   ErrorCategory
	}{
		{"section past the end of the file", func(l *testLibrary) { l.dynamic.Off = 1 << 20 }, ErrTruncated},
		{"names past the end of the file", func(l *testLibrary) { l.strings.Off = 1 << 20 }, ErrTruncated},
		{"section with an impossible size", func(l *testLibrary) { l.dynamic.Size -= 3 }, ErrCorrupted},
		{"section names no string table", func(l *testLibrary) { l.dynamic.Link = 0 }, ErrCorrupted},
		{"one name outside the string table", func(l *testLibrary) { l.entries[24] = 0xff }, ErrCorrupted},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			lib := newTestLibrary()
			tt.damage(lib)
			path := writeTestFile(t, lib.bytes())

			info, err := ValidateHeader(path)
			if err == nil {
				t.Fatalf("the damaged library is reported as valid, with the dependencies %q", info.Dependencies)
			}
			if got := err.(*ValidationError).Category; got != tt.want {
				t.Errorf("Category = %v, want %v (%v)", got, tt.want, err)
			}
			if _, err := ValidateDependenciesSimple(path, nil, t.TempDir()); err == nil {
				t.Error("the dependency check reports no error")
			}
		})
	}
}

func TestDependencies_Intact(t *testing.T) {
	skipUnlessELF64(t)
	tests := []struct {
		name   string
		change func(*testLibrary)
		want   []string
	}{
		{"two libraries", func(*testLibrary) {}, []string{"libone.so", "libtwo.so"}},
		{"no libraries", func(l *testLibrary) { clear(l.entries) }, nil},
		{"no section", func(l *testLibrary) { l.dynamic = elf.Section64{} }, nil},
		// Separate debug files keep the section's header, without its content.
		{"section without content", func(l *testLibrary) {
			l.dynamic.Type = uint32(elf.SHT_NOBITS)
			l.dynamic.Off = 1 << 20
		}, nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			lib := newTestLibrary()
			tt.change(lib)
			info, err := ValidateHeader(writeTestFile(t, lib.bytes()))
			if err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(info.Dependencies, tt.want) {
				t.Errorf("Dependencies = %q, want %q", info.Dependencies, tt.want)
			}
		})
	}
}
