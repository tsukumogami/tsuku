package verify

import (
	"bytes"
	"compress/zlib"
	"debug/elf"
	"debug/macho"
	"encoding/binary"
	"errors"
	"io"
	"os"
	"path/filepath"
	"testing"
)

const (
	testELFSize        = 64
	testFatSliceOffset = 64
)

// testELF returns the 64-byte header of a shared object with no sections.
func testELF() []byte {
	b := new(bytes.Buffer)
	b.Write([]byte{0x7f, 'E', 'L', 'F', 2, 1, 1, 0, 0, 0, 0, 0, 0, 0, 0, 0})
	le := binary.LittleEndian
	_ = binary.Write(b, le, []uint16{3, 62})               // ET_DYN, EM_X86_64
	_ = binary.Write(b, le, uint32(1))                     // version
	_ = binary.Write(b, le, []uint64{0, 0, 0})             // entry, program and section header offsets
	_ = binary.Write(b, le, uint32(0))                     // flags
	_ = binary.Write(b, le, []uint16{64, 56, 0, 64, 0, 0}) // sizes and counts
	return b.Bytes()
}

// testMachO returns a 64-bit dynamic library with one empty segment.
func testMachO() []byte {
	b := new(bytes.Buffer)
	le := binary.LittleEndian
	_ = binary.Write(b, le, []uint32{0xfeedfacf, 0x01000007, 3, 6, 1, 72, 0, 0})
	_ = binary.Write(b, le, []uint32{0x19, 72}) // LC_SEGMENT_64
	b.Write(append([]byte("__TEXT"), make([]byte, 10)...))
	_ = binary.Write(b, le, []uint64{0, 0, 0, 0})
	_ = binary.Write(b, le, []uint32{0, 0, 0, 0})
	return b.Bytes()
}

// testFat returns a universal binary with testMachO as its only slice.
func testFat() []byte {
	slice := testMachO()
	b := new(bytes.Buffer)
	_ = binary.Write(b, binary.BigEndian,
		[]uint32{0xcafebabe, 1, 0x01000007, 3, testFatSliceOffset, uint32(len(slice)), 2})
	b.Write(make([]byte, testFatSliceOffset-b.Len()))
	b.Write(slice)
	return b.Bytes()
}

// testCompressedELF returns an ELF file whose only section, the table of section
// names, is compressed.
func testCompressedELF(t *testing.T) []byte {
	t.Helper()
	names := []byte("\x00.shstrtab\x00")
	section := new(bytes.Buffer)
	le := binary.LittleEndian
	_ = binary.Write(section, le, elf.Chdr64{
		Type: uint32(elf.COMPRESS_ZLIB), Size: uint64(len(names)), Addralign: 1})
	w := zlib.NewWriter(section)
	if _, err := w.Write(names); err != nil {
		t.Fatal(err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}

	content := testELF()
	le.PutUint64(content[40:], uint64(len(content)+section.Len())) // section header offset
	le.PutUint16(content[60:], 2)                                  // section count
	le.PutUint16(content[62:], 1)                                  // section with the names
	b := bytes.NewBuffer(content)
	b.Write(section.Bytes())
	_ = binary.Write(b, le, elf.Section64{})
	_ = binary.Write(b, le, elf.Section64{
		Name: 1, Type: uint32(elf.SHT_STRTAB), Flags: uint64(elf.SHF_COMPRESSED),
		Off: testELFSize, Size: uint64(section.Len())})
	return b.Bytes()
}

// headerCategory runs ValidateHeader on a file with the given content.
func headerCategory(t *testing.T, content []byte) (ErrorCategory, error) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "lib")
	if err := os.WriteFile(path, content, 0644); err != nil {
		t.Fatal(err)
	}
	_, err := ValidateHeader(path)
	var verr *ValidationError
	if !errors.As(err, &verr) {
		t.Fatalf("ValidateHeader error = %v, want a ValidationError", err)
	}
	return verr.Category, err
}

func TestValidateHeader_CutOff(t *testing.T) {
	tests := []struct {
		name    string
		content []byte
	}{
		{"ELF", testELF()},
		{"ELF with a compressed section", testCompressedELF(t)},
		{"Mach-O", testMachO()},
		{"universal binary", testFat()},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// The first four bytes name the format.
			for size := 4; size < len(tt.content); size++ {
				got, err := headerCategory(t, tt.content[:size])
				if got != ErrTruncated {
					t.Errorf("first %d bytes: Category = %v, want %v (%v)", size, got, ErrTruncated, err)
				}
			}
		})
	}
}

func TestValidateHeader_Corrupted(t *testing.T) {
	with := func(content []byte, offset int, value ...byte) []byte {
		copy(content[offset:], value)
		return content
	}
	tests := []struct {
		name    string
		content []byte
	}{
		{"ELF class", with(testELF(), 4, 9)},
		{"ELF data encoding", with(testELF(), 5, 9)},
		{"ELF version", with(testELF(), 6, 9)},
		{"ELF section header offset", with(testELF(), 47, 0xff)},
		// The compressed data starts after its 24-byte header and 2 bytes of zlib's.
		{"ELF compressed section", with(testCompressedELF(t), testELFSize+26, 0xff)},
		{"Mach-O command size", with(testMachO(), 36, 0xff)},
		{"Mach-O command block", with(testMachO(), 20, 4)},
		{"universal binary without images", with(testFat(), 4, 0, 0, 0, 0)},
		{"universal binary, slice's command size", with(testFat(), testFatSliceOffset+36, 0xff)},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got, err := headerCategory(t, tt.content); got != ErrCorrupted {
				t.Errorf("Category = %v, want %v (%v)", got, ErrCorrupted, err)
			}
		})
	}
}

// failingReader reads content and returns err for every read past its first
// good bytes.
type failingReader struct {
	content []byte
	good    int64
	err     error
}

func (r failingReader) ReadAt(p []byte, off int64) (int, error) {
	if off+int64(len(p)) > r.good {
		return 0, r.err
	}
	return copy(p, r.content[off:]), nil
}

func TestParse_ReadFails(t *testing.T) {
	parseELF := func(r io.ReaderAt) *ValidationError {
		_, err := parse(r, elf.NewFile)
		return categorizeELFError("lib", err)
	}
	parseMachO := func(r io.ReaderAt) *ValidationError {
		_, err := parse(r, macho.NewFile)
		return categorizeMachOError("lib", err)
	}
	parseFat := func(r io.ReaderAt) *ValidationError {
		_, err := parse(r, macho.NewFatFile)
		return categorizeFatError("lib", err)
	}
	tests := []struct {
		name    string
		content []byte
		run     func(io.ReaderAt) *ValidationError
	}{
		{"ELF", testELF(), parseELF},
		{"ELF with a compressed section", testCompressedELF(t), parseELF},
		{"Mach-O", testMachO(), parseMachO},
		{"universal binary", testFat(), parseFat},
	}
	for _, tt := range tests {
		for _, readErr := range []error{errors.New("input/output error"), os.ErrPermission} {
			t.Run(tt.name+", "+readErr.Error(), func(t *testing.T) {
				for good := range tt.content {
					got := tt.run(failingReader{tt.content, int64(good), readErr})
					if got.Category != ErrUnreadable || !errors.Is(got, readErr) {
						t.Errorf("read fails after %d bytes: %v (%v), want %v and the read's error",
							good, got.Category, got, ErrUnreadable)
					}
				}
			})
		}
	}
}

// A read of no bytes at the end of the content may return io.EOF, which a
// bytes.Reader does. The parser ignores it and then rejects the content.
func TestParse_EmptyReadAtEnd(t *testing.T) {
	content := testMachO()[:32]
	content[20] = 0 // the size of all commands, of which there is still one
	_, err := parse(bytes.NewReader(content), macho.NewFile)
	if got := categorizeMachOError("lib", err); got.Category != ErrCorrupted {
		t.Errorf("Category = %v, want %v (%v)", got.Category, ErrCorrupted, err)
	}
}

// Go gives a wrong magic number the same type as any other format error, so
// it's recognized by its text. This fails if Go changes the text.
func TestCategorize_WrongMagic(t *testing.T) {
	content := bytes.NewReader(make([]byte, 64))
	_, err := parse(content, elf.NewFile)
	if got := categorizeELFError("lib", err); got.Category != ErrInvalidFormat || got.Message != "invalid ELF magic number" {
		t.Errorf("ELF: %v, %q, want %v (%v)", got.Category, got.Message, ErrInvalidFormat, err)
	}
	_, err = parse(content, macho.NewFile)
	if got := categorizeMachOError("lib", err); got.Category != ErrInvalidFormat || got.Message != "invalid Mach-O magic number" {
		t.Errorf("Mach-O: %v, %q, want %v (%v)", got.Category, got.Message, ErrInvalidFormat, err)
	}
}

func TestValidateHeader_SliceWithWrongMagic(t *testing.T) {
	content := testFat()
	copy(content[testFatSliceOffset:], "nope")
	if got, err := headerCategory(t, content); got != ErrInvalidFormat {
		t.Errorf("Category = %v, want %v (%v)", got, ErrInvalidFormat, err)
	}
}

func TestValidateHeader_ShorterThanMagic(t *testing.T) {
	for _, content := range []string{"", "\x7f", "\x7fE", "\x7fEL", "abc"} {
		if got, err := headerCategory(t, []byte(content)); got != ErrTruncated {
			t.Errorf("%q: Category = %v, want %v (%v)", content, got, ErrTruncated, err)
		}
	}
	if got, err := headerCategory(t, []byte("abcd")); got != ErrInvalidFormat {
		t.Errorf("four bytes: Category = %v, want %v (%v)", got, ErrInvalidFormat, err)
	}
}

// Every read of a library can fail, also those for its dependencies.
func TestValidateELF_ReadFails(t *testing.T) {
	skipUnlessELF64(t)
	content := newTestLibrary().bytes()
	readErr := errors.New("input/output error")
	failed := 0
	for n := 0; ; n++ {
		info, err := validateELF("lib", &failNthRead{r: bytes.NewReader(content), n: n, err: readErr}, false)
		if err == nil {
			if len(info.Dependencies) != 2 {
				t.Errorf("Dependencies = %q, want two", info.Dependencies)
			}
			break
		}
		failed++
		var verr *ValidationError
		if !errors.As(err, &verr) || verr.Category != ErrUnreadable || !errors.Is(err, readErr) {
			t.Errorf("read %d fails: %v, want %v and the read's error", n, err, ErrUnreadable)
		}
	}
	if _, err := parse(bytes.NewReader(content), elf.NewFile); err != nil {
		t.Fatal(err)
	}
	header := &failNthRead{r: bytes.NewReader(content), n: -1}
	if _, err := parse(header, elf.NewFile); err != nil {
		t.Fatal(err)
	}
	if failed <= header.reads {
		t.Errorf("%d reads failed, want more than the header's %d", failed, header.reads)
	}
}

// failNthRead returns err for the read number n, counted from 0. A read of no
// bytes, which never fails, doesn't count.
type failNthRead struct {
	r        io.ReaderAt
	n, reads int
	err      error
}

func (r *failNthRead) ReadAt(p []byte, off int64) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}
	r.reads++
	if r.reads-1 == r.n {
		return 0, r.err
	}
	return r.r.ReadAt(p, off)
}
