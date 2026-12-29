package verify

import (
	"bytes"
	"debug/elf"
	"debug/macho"
	"encoding/binary"
	"errors"
	"reflect"
	"runtime"
	"strings"
	"testing"
)

// slice is the part of a universal binary for one architecture.
type slice struct {
	cpu     macho.Cpu
	content []byte
}

// universal returns a universal binary with the given slices.
func universal(slices ...slice) []byte {
	const size = 4096 // of the header and of each slice
	b := new(bytes.Buffer)
	_ = binary.Write(b, binary.BigEndian, []uint32{0xcafebabe, uint32(len(slices))})
	for i, s := range slices {
		_ = binary.Write(b, binary.BigEndian,
			[]uint32{uint32(s.cpu), 0, uint32(size * (i + 1)), uint32(len(s.content)), 12})
	}
	for i, s := range slices {
		b.Write(make([]byte, size*(i+1)-b.Len()))
		b.Write(s.content)
	}
	return b.Bytes()
}

// The slices of a universal binary can have different run paths. The one for
// this architecture counts, wherever it stands in the file.
func TestExtractRpaths_UniversalBinary(t *testing.T) {
	skipUnlessELF64(t)
	other := testMachOProgram(macho.TypeExec, []string{"@loader_path/other"})
	otherCPU := macho.CpuArm64
	if runtime.GOARCH == "arm64" {
		otherCPU = macho.CpuAmd64
	}
	binary.LittleEndian.PutUint32(other[4:], uint32(otherCPU))
	content := universal(slice{otherCPU, other},
		slice{mapGoArchToMachO(runtime.GOARCH), testMachOProgram(macho.TypeExec, []string{"@loader_path/own"})})

	got, err := ExtractRpaths(writeTestFile(t, content))
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"@loader_path/own"}; !reflect.DeepEqual(got, want) {
		t.Errorf("run paths = %q, want %q", got, want)
	}
}

// The check of library files relies on ValidateHeader refusing a program, while
// the check of dependencies reads one.
func TestReadHeader_Programs(t *testing.T) {
	skipUnlessELF64(t)
	machOProgram := testMachOProgram(macho.TypeExec, nil, "libone.dylib", "libtwo.dylib")
	tests := []struct {
		name    string
		content []byte
		want    []string
	}{
		{"ELF", testELFProgram(elf.ET_EXEC, "/bin/sh", "", "libone.so", "libtwo.so"), []string{"libone.so", "libtwo.so"}},
		{"Mach-O", machOProgram, []string{"libone.dylib", "libtwo.dylib"}},
		{"universal binary", universal(slice{mapGoArchToMachO(runtime.GOARCH), machOProgram}), []string{"libone.dylib", "libtwo.dylib"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			path := writeTestFile(t, tt.content)
			var verr *ValidationError
			if _, err := ValidateHeader(path); !errors.As(err, &verr) || verr.Category != ErrNotSharedLib {
				t.Errorf("ValidateHeader: error = %v, want %v", err, ErrNotSharedLib)
			}
			info, err := readHeader(path, true)
			if err != nil {
				t.Fatal(err)
			}
			if info.Type != "executable" || !reflect.DeepEqual(info.Dependencies, tt.want) {
				t.Errorf("Type, Dependencies = %q, %q, want executable, %q", info.Type, info.Dependencies, tt.want)
			}
		})
	}
}

func TestDescribeNoDependencies(t *testing.T) {
	skipUnlessELF64(t)
	otherArch := testELFProgram(elf.ET_EXEC, "", "")
	otherArch[18] = byte(elf.EM_386)

	tests := []struct {
		name    string
		content []byte
		want    string
	}{
		{"static program", testELFProgram(elf.ET_EXEC, "", ""), "statically linked"},
		{"program with an interpreter", testELFProgram(elf.ET_EXEC, "/bin/sh", ""), "needs no other library"},
		{"library", testELFProgram(elf.ET_DYN, "", ""), "needs no other library"},
		{"macOS program", testMachOProgram(macho.TypeExec, nil), "needs no other library"},
		{"script", []byte("#!/bin/sh\n"), "a script"},
		{"other architecture", otherArch, "another architecture"},
		{"object file", testELFProgram(elf.ET_REL, "", ""), "not checked"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := DescribeNoDependencies(writeTestFile(t, tt.content))
			if !strings.Contains(got, tt.want) {
				t.Errorf("got %q, want %q in it", got, tt.want)
			}
			if tt.want != "statically linked" && strings.Contains(got, "statically") {
				t.Errorf("got %q for a file that isn't static", got)
			}
		})
	}

	t.Run("static position-independent program", func(t *testing.T) {
		content := testELFProgram(elf.ET_DYN, "", "")
		// The dynamic section follows the header and an empty string table. Its
		// only entry, the end mark, becomes the flags.
		flags := content[testELFSize+1:]
		binary.LittleEndian.PutUint64(flags, uint64(elf.DT_FLAGS_1))
		binary.LittleEndian.PutUint64(flags[8:], uint64(elf.DF_1_PIE))
		if got := DescribeNoDependencies(writeTestFile(t, content)); got != "statically linked" {
			t.Errorf("got %q, want statically linked", got)
		}
	})
}

// The aws command is such a program: it's linked at a fixed address and takes
// zlib from the system. Any other library it can't find still fails.
func TestValidateDependencies_FixedAddressProgram(t *testing.T) {
	skipUnlessELF64(t)
	const program = "tools/app-1.0/bin/app"
	for library, pass := range map[string]bool{"libz.so.1": true, "libmissing.so.1": false} {
		home := writeFiles(t, map[string][]byte{program: testELFProgram(elf.ET_EXEC, "/bin/sh", "", library)})
		if reason := checkProgram(t, home, program, "linux", nil); (reason == "") != pass {
			t.Errorf("%s passes = %v, want %v; reason: %s", library, reason == "", pass, reason)
		}
	}
}
