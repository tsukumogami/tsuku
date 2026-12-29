package verify

import (
	"bytes"
	"debug/elf"
	"debug/macho"
	"encoding/binary"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/tsukumogami/tsuku/internal/install"
)

// testELFProgram returns an ELF file of the given type for this architecture.
// It needs the given libraries, and looks for them in runPath. If interpreter
// isn't empty, the file asks for that dynamic linker.
func testELFProgram(fileType elf.Type, interpreter, runPath string, needed ...string) []byte {
	le := binary.LittleEndian
	names := []byte{0}
	name := func(s string) uint64 {
		at := len(names)
		names = append(append(names, s...), 0)
		return uint64(at)
	}
	var entries []elf.Dyn64
	for _, n := range needed {
		entries = append(entries, elf.Dyn64{Tag: int64(elf.DT_NEEDED), Val: name(n)})
	}
	if runPath != "" {
		entries = append(entries, elf.Dyn64{Tag: int64(elf.DT_RUNPATH), Val: name(runPath)})
	}
	entries = append(entries, elf.Dyn64{Tag: int64(elf.DT_NULL)})

	body := new(bytes.Buffer)
	const segmentSize = 56
	segments := 0
	if interpreter != "" {
		segments = 1
		size := uint64(len(interpreter) + 1)
		_ = binary.Write(body, le, elf.Prog64{Type: uint32(elf.PT_INTERP),
			Off: testELFSize + segmentSize, Filesz: size, Memsz: size})
		body.WriteString(interpreter + "\x00")
	}
	stringTable := elf.Section64{Type: uint32(elf.SHT_STRTAB),
		Off: uint64(testELFSize + body.Len()), Size: uint64(len(names))}
	body.Write(names)
	dynamic := elf.Section64{Type: uint32(elf.SHT_DYNAMIC), Link: 2, Entsize: 16,
		Off: uint64(testELFSize + body.Len()), Size: uint64(16 * len(entries))}
	_ = binary.Write(body, le, entries)

	header := testELF()
	le.PutUint16(header[16:], uint16(fileType))
	le.PutUint16(header[18:], uint16(mapGoArchToELF(runtime.GOARCH)))
	le.PutUint64(header[24:], 1) // entry point
	if segments > 0 {
		le.PutUint64(header[32:], testELFSize) // program header offset
		le.PutUint16(header[56:], uint16(segments))
	}
	le.PutUint64(header[40:], uint64(testELFSize+body.Len())) // section header offset
	le.PutUint16(header[60:], 3)                              // section count; none has a name
	_ = binary.Write(body, le, []elf.Section64{{}, dynamic, stringTable})
	return append(header, body.Bytes()...)
}

// testMachOProgram returns a Mach-O file of the given type for this architecture
// that needs the given libraries and has the given run path entries.
func testMachOProgram(fileType macho.Type, runPaths []string, needed ...string) []byte {
	le := binary.LittleEndian
	commands := new(bytes.Buffer)
	command := func(cmd uint32, fields []uint32, text string) {
		size := 8 + 4*(len(fields)+1) + len(text) + 1
		padding := (8 - size%8) % 8
		_ = binary.Write(commands, le, []uint32{cmd, uint32(size + padding), uint32(8 + 4*(len(fields)+1))})
		_ = binary.Write(commands, le, fields)
		commands.WriteString(text)
		commands.Write(make([]byte, 1+padding))
	}
	for _, n := range needed {
		command(uint32(macho.LoadCmdDylib), []uint32{0, 0, 0}, n)
	}
	for _, r := range runPaths {
		command(uint32(lcRpath), nil, r)
	}
	b := new(bytes.Buffer)
	_ = binary.Write(b, le, []uint32{0xfeedfacf, uint32(mapGoArchToMachO(runtime.GOARCH)), 0,
		uint32(fileType), uint32(len(needed) + len(runPaths)), uint32(commands.Len()), 0, 0})
	b.Write(commands.Bytes())
	return b.Bytes()
}

// writeFiles writes the given files to a new folder and returns it with symlinks
// resolved.
func writeFiles(t *testing.T, files map[string][]byte) string {
	t.Helper()
	home, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	for name, content := range files {
		path := filepath.Join(home, name)
		if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, content, 0755); err != nil {
			t.Fatal(err)
		}
	}
	return home
}

// checkProgram returns the reason why the one dependency of a program fails, or
// "" if it passes.
func checkProgram(t *testing.T, home, program, targetOS string, state *install.State) string {
	t.Helper()
	results, err := ValidateDependencies(filepath.Join(home, program), state, nil, nil,
		make(map[string]bool), true, targetOS, runtime.GOARCH, home)
	if err != nil {
		t.Fatal(err)
	}
	if len(results) != 1 {
		t.Fatalf("results = %v, want one", results)
	}
	if results[0].Status == ValidationPass {
		return ""
	}
	if results[0].Error == "" {
		t.Error("the dependency fails without a reason")
	}
	return results[0].Error
}

func TestOwnLibrary_ELF(t *testing.T) {
	skipUnlessELF64(t)
	library := testELFProgram(elf.ET_DYN, "", "")
	otherArch := testELFProgram(elf.ET_DYN, "", "")
	otherArch[18] = byte(elf.EM_386)

	tests := []struct {
		name    string
		runPath string // {home} stands for $TSUKU_HOME
		files   map[string][]byte
		pass    bool
	}{
		{"in the tool's folder", "$ORIGIN/../lib",
			map[string][]byte{"tools/app-1.0/lib/libown.so.1": library}, true},
		{"braces around ORIGIN", "${ORIGIN}/../lib",
			map[string][]byte{"tools/app-1.0/lib/libown.so.1": library}, true},
		{"beside the program", "$ORIGIN",
			map[string][]byte{"tools/app-1.0/bin/libown.so.1": library}, true},
		{"absolute run path", "{home}/tools/app-1.0/lib",
			map[string][]byte{"tools/app-1.0/lib/libown.so.1": library}, true},
		{"second entry", "$ORIGIN/../lib64:$ORIGIN/../lib",
			map[string][]byte{"tools/app-1.0/lib/libown.so.1": library}, true},
		{"file for another architecture first", "$ORIGIN/../lib32:$ORIGIN/../lib",
			map[string][]byte{"tools/app-1.0/lib32/libown.so.1": otherArch, "tools/app-1.0/lib/libown.so.1": library}, true},

		{"missing", "$ORIGIN/../lib", nil, false},
		{"no run path", "",
			map[string][]byte{"tools/app-1.0/lib/libown.so.1": library}, false},
		{"run path leads elsewhere in the tool's folder", "$ORIGIN/../lib64",
			map[string][]byte{"tools/app-1.0/lib/libown.so.1": library}, false},
		{"not a library", "$ORIGIN/../lib",
			map[string][]byte{"tools/app-1.0/lib/libown.so.1": []byte("INPUT(libother.so)")}, false},
		{"only for another architecture", "$ORIGIN/../lib",
			map[string][]byte{"tools/app-1.0/lib/libown.so.1": otherArch}, false},
		{"in another tool's folder", "$ORIGIN/../../other-1.0/lib",
			map[string][]byte{"tools/other-1.0/lib/libown.so.1": library}, false},
		{"in a folder with a longer name", "$ORIGIN/../../app-1.0.1/lib",
			map[string][]byte{"tools/app-1.0.1/lib/libown.so.1": library}, false},
		{"found elsewhere before the tool's own", "{home}/elsewhere:$ORIGIN/../lib",
			map[string][]byte{"elsewhere/libown.so.1": library, "tools/app-1.0/lib/libown.so.1": library}, false},
	}
	for _, fileType := range []elf.Type{elf.ET_DYN, elf.ET_EXEC} {
		for _, tt := range tests {
			t.Run(fileType.String()+"/"+tt.name, func(t *testing.T) {
				home := writeFiles(t, tt.files)
				program := "tools/app-1.0/bin/app"
				content := testELFProgram(fileType, "/bin/sh", strings.ReplaceAll(tt.runPath, "{home}", home), "libown.so.1")
				path := filepath.Join(home, program)
				if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(path, content, 0755); err != nil {
					t.Fatal(err)
				}
				if reason := checkProgram(t, home, program, "linux", nil); (reason == "") != tt.pass {
					t.Errorf("passes = %v, want %v; reason: %s", reason == "", tt.pass, reason)
				}
			})
		}
	}
}

// The loader takes $ORIGIN from the program's real place, not from the link.
func TestOwnLibrary_ProgramBehindLink(t *testing.T) {
	skipUnlessELF64(t)
	home := writeFiles(t, map[string][]byte{
		"tools/app-1.0/libexec/bin/app":         testELFProgram(elf.ET_DYN, "/bin/sh", "$ORIGIN/../lib", "libown.so.1"),
		"tools/app-1.0/libexec/lib/libown.so.1": testELFProgram(elf.ET_DYN, "", ""),
		"tools/app-1.0/bin/README":              nil, // creates the folder for the link
	})
	if err := os.Symlink("../libexec/bin/app", filepath.Join(home, "tools/app-1.0/bin/app")); err != nil {
		t.Fatal(err)
	}
	if reason := checkProgram(t, home, "tools/app-1.0/bin/app", "linux", nil); reason != "" {
		t.Errorf("fails: %s", reason)
	}
}

func TestOwnLibrary_MachO(t *testing.T) {
	skipUnlessELF64(t) // Mach-O programs exist for the same two architectures
	library := testMachOProgram(macho.TypeDylib, nil)
	recorded := &install.State{Libs: map[string]map[string]install.LibraryVersionState{"own": {"2.0": {}}}}

	tests := []struct {
		name     string
		needed   string // {home} stands for $TSUKU_HOME
		runPaths []string
		files    map[string][]byte
		state    *install.State
		pass     bool
	}{
		{"in the tool's folder", "@rpath/libown.dylib", []string{"@loader_path/../lib"},
			map[string][]byte{"tools/app-1.0/lib/libown.dylib": library}, nil, true},
		{"beside the program", "@executable_path/libown.dylib", nil,
			map[string][]byte{"tools/app-1.0/bin/libown.dylib": library}, nil, true},
		{"absolute path into the tool's folder", "{home}/tools/app-1.0/lib/libown.dylib", nil,
			map[string][]byte{"tools/app-1.0/lib/libown.dylib": library}, nil, true},
		{"in a recorded library's folder", "@rpath/libown.dylib",
			[]string{"@loader_path/../lib", "@loader_path/../../../libs/own-2.0/lib"},
			map[string][]byte{"libs/own-2.0/lib/libown.dylib": library}, recorded, true},
		{"of the system, not on disk", "/usr/lib/libSystem.B.dylib", nil, nil, nil, true},
		{"Swift's library of the system", "@rpath/libswift_Concurrency.dylib",
			[]string{"@loader_path/../lib", "/usr/lib/swift"}, nil, nil, true},
		{"known library of the system on the run path", "@rpath/libc++.1.dylib",
			[]string{"@loader_path/../lib", "/usr/lib"}, nil, nil, true},
		{"framework of the system on the run path", "@rpath/Security.framework/Versions/A/Security",
			[]string{"/System/Library/Frameworks"}, nil, nil, true},

		{"name without a path, which macOS doesn't look up on the run path", "libown.dylib",
			[]string{"@loader_path/../lib"},
			map[string][]byte{"tools/app-1.0/lib/libown.dylib": library}, nil, false},
		{"missing", "@rpath/libown.dylib", []string{"@loader_path/../lib"}, nil, nil, false},
		{"missing, no run path", "@rpath/libown.dylib", nil, nil, nil, false},
		{"missing, system folder on the run path", "@rpath/libown.dylib", []string{"/usr/lib"}, nil, nil, false},
		{"missing, run path leads out of tools", "@rpath/libown.dylib",
			[]string{"@loader_path/../../../libs/own-2.0/lib"}, nil, recorded, false},
		{"in the folder of a library that isn't recorded", "@rpath/libown.dylib",
			[]string{"@loader_path/../../../libs/own-2.0/lib"},
			map[string][]byte{"libs/own-2.0/lib/libown.dylib": library}, nil, false},
		{"in another tool's folder", "@loader_path/../../other-1.0/lib/libown.dylib", nil,
			map[string][]byte{"tools/other-1.0/lib/libown.dylib": library}, nil, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			home := writeFiles(t, tt.files)
			program := "tools/app-1.0/bin/app"
			path := filepath.Join(home, program)
			if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
				t.Fatal(err)
			}
			content := testMachOProgram(macho.TypeExec, tt.runPaths, strings.ReplaceAll(tt.needed, "{home}", home))
			if err := os.WriteFile(path, content, 0755); err != nil {
				t.Fatal(err)
			}
			if reason := checkProgram(t, home, program, "darwin", tt.state); (reason == "") != tt.pass {
				t.Errorf("passes = %v, want %v; reason: %s", reason == "", tt.pass, reason)
			}
		})
	}
}
