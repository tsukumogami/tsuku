package verify

import (
	"bytes"
	"debug/elf"
	"debug/macho"
	"errors"
	"fmt"
	"io"
	"os"
	"runtime"
	"strings"
)

// Magic numbers for binary format detection
var (
	elfMagic   = []byte{0x7f, 'E', 'L', 'F'}
	machO32    = []byte{0xfe, 0xed, 0xfa, 0xce}
	machO64    = []byte{0xfe, 0xed, 0xfa, 0xcf}
	machO32Rev = []byte{0xce, 0xfa, 0xed, 0xfe}
	machO64Rev = []byte{0xcf, 0xfa, 0xed, 0xfe}
	fatMagic   = []byte{0xca, 0xfe, 0xba, 0xbe}
	arMagic    = []byte{'!', '<', 'a', 'r', 'c', 'h', '>', '\n'}
)

// magicSize is the length of the shortest magic number. A shorter file has no format.
const magicSize = 4

// ValidateHeader validates that the file at path is a valid shared library
// for the current platform. It returns header information on success or
// a categorized error on failure.
func ValidateHeader(path string) (*HeaderInfo, error) {
	return readHeader(path, false)
}

// readHeader does the work of ValidateHeader. With programs set, it accepts a
// program as well as a shared library.
func readHeader(path string, programs bool) (*HeaderInfo, error) {
	// Read magic bytes for format detection
	magic, err := readMagic(path)
	if err != nil {
		return nil, &ValidationError{
			Category: ErrUnreadable,
			Path:     path,
			Message:  fmt.Sprintf("cannot read file: %v", err),
			Err:      err,
		}
	}

	if len(magic) < magicSize {
		return nil, &ValidationError{
			Category: ErrTruncated,
			Path:     path,
			Message:  "file is truncated",
		}
	}

	format := detectFormat(magic)
	switch format {
	case "elf":
		return validateELFPath(path, programs)
	case "macho":
		return validateMachOPath(path, programs)
	case "fat":
		return validateFatPath(path, programs)
	case "ar":
		return nil, &ValidationError{
			Category: ErrNotSharedLib,
			Path:     path,
			Message:  "file is a static library (ar archive), not a shared library",
		}
	default:
		return nil, &ValidationError{
			Category: ErrInvalidFormat,
			Path:     path,
			Message:  "file is not a recognized binary format (ELF, Mach-O, or Fat)",
		}
	}
}

// readMagic reads the first 8 bytes of a file for format detection.
func readMagic(path string) ([]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()

	magic := make([]byte, 8)
	n, err := io.ReadFull(f, magic)
	if err != nil && !errors.Is(err, io.EOF) && !errors.Is(err, io.ErrUnexpectedEOF) {
		return nil, err
	}
	return magic[:n], nil
}

// detectFormat determines the binary format from magic bytes.
func detectFormat(magic []byte) string {
	if len(magic) < magicSize {
		return ""
	}

	switch {
	case bytes.HasPrefix(magic, elfMagic):
		return "elf"
	case bytes.Equal(magic[:4], machO32) || bytes.Equal(magic[:4], machO32Rev) ||
		bytes.Equal(magic[:4], machO64) || bytes.Equal(magic[:4], machO64Rev):
		return "macho"
	case bytes.Equal(magic[:4], fatMagic):
		return "fat"
	case len(magic) >= 8 && bytes.Equal(magic[:8], arMagic):
		return "ar"
	default:
		return ""
	}
}

// expectedType names what a header check accepts, for its error message.
func expectedType(library string, programs bool) string {
	if programs {
		return library + " or program"
	}
	return library
}

// validateELFPath validates an ELF file as a shared object. With programs set, a
// program linked at a fixed address passes too.
func validateELFPath(path string, programs bool) (info *HeaderInfo, err error) {
	// Panic recovery for robustness against malicious input
	defer func() {
		if r := recover(); r != nil {
			err = &ValidationError{
				Category: ErrCorrupted,
				Path:     path,
				Message:  fmt.Sprintf("parser panic: %v", r),
			}
		}
	}()

	file, err := os.Open(path)
	if err != nil {
		return nil, categorizeELFError(path, err)
	}
	defer func() { _ = file.Close() }()

	return validateELF(path, file, programs)
}

// validateELF is validateELFPath for the ELF file that r reads.
func validateELF(path string, r io.ReaderAt, programs bool) (*HeaderInfo, error) {
	// The dependencies are read after parse returns, so keep a reader of our own.
	reader := &lastReadReader{r: r}
	f, err := parse(reader, elf.NewFile)
	if err != nil {
		return nil, categorizeELFError(path, err)
	}

	// Check file type - must be shared object (ET_DYN), which a
	// position-independent program is too
	if f.Type != elf.ET_DYN && (!programs || f.Type != elf.ET_EXEC) {
		return nil, &ValidationError{
			Category: ErrNotSharedLib,
			Path:     path,
			Message:  fmt.Sprintf("file is %s, not %s", elfTypeName(f.Type), expectedType("shared object", programs)),
		}
	}

	// Check architecture
	currentArch := mapGoArchToELF(runtime.GOARCH)
	if f.Machine != currentArch {
		return nil, &ValidationError{
			Category: ErrWrongArch,
			Path:     path,
			Message: fmt.Sprintf("library is %s, expected %s",
				mapELFMachine(f.Machine), mapELFMachine(currentArch)),
		}
	}

	// Extract dependencies
	deps, err := elfDependencies(f)
	if err != nil {
		return nil, categorizeELFError(path, reader.explain(err))
	}

	// Symbol counting is lazy - skip by default for performance
	symbolCount := -1

	return &HeaderInfo{
		Format:       "ELF",
		Type:         elfTypeName(f.Type),
		Architecture: mapELFMachine(f.Machine),
		Dependencies: deps,
		SymbolCount:  symbolCount,
	}, nil
}

// elfDependencies lists the libraries that f needs. There are none, and no error,
// if f has no dynamic section or, like a separate debug file, one without content.
func elfDependencies(f *elf.File) ([]string, error) {
	deps, err := f.ImportedLibraries()
	if err != nil {
		return nil, err
	}
	// ImportedLibraries leaves out a library whose name isn't in the string table.
	needed, err := f.DynValue(elf.DT_NEEDED)
	if err != nil {
		return nil, err
	}
	if len(deps) != len(needed) {
		return nil, fmt.Errorf("%d of %d needed libraries have no name", len(needed)-len(deps), len(needed))
	}
	return deps, nil
}

// validateMachOPath validates a Mach-O file as a dynamic library. With programs
// set, a program passes too.
func validateMachOPath(path string, programs bool) (info *HeaderInfo, err error) {
	// Panic recovery for robustness against malicious input
	defer func() {
		if r := recover(); r != nil {
			err = &ValidationError{
				Category: ErrCorrupted,
				Path:     path,
				Message:  fmt.Sprintf("parser panic: %v", r),
			}
		}
	}()

	file, err := os.Open(path)
	if err != nil {
		return nil, categorizeMachOError(path, err)
	}
	defer func() { _ = file.Close() }()

	f, err := parse(file, macho.NewFile)
	if err != nil {
		return nil, categorizeMachOError(path, err)
	}

	// Check file type - must be dylib or bundle, or a program if those are wanted
	if !acceptsMachOType(f.Type, programs) {
		return nil, &ValidationError{
			Category: ErrNotSharedLib,
			Path:     path,
			Message:  fmt.Sprintf("file is %s, not %s", machoTypeName(f.Type), expectedType("dynamic library", programs)),
		}
	}

	// Check architecture
	currentCpu := mapGoArchToMachO(runtime.GOARCH)
	if f.Cpu != currentCpu {
		return nil, &ValidationError{
			Category: ErrWrongArch,
			Path:     path,
			Message: fmt.Sprintf("library is %s, expected %s",
				mapMachOCpu(f.Cpu), mapMachOCpu(currentCpu)),
		}
	}

	// Extract dependencies
	deps, err := f.ImportedLibraries()
	if err != nil {
		return nil, categorizeMachOError(path, contentError{err})
	}

	// Symbol counting is lazy - skip by default for performance
	symbolCount := -1

	return &HeaderInfo{
		Format:       "Mach-O",
		Type:         machoTypeName(f.Type),
		Architecture: mapMachOCpu(f.Cpu),
		Dependencies: deps,
		SymbolCount:  symbolCount,
	}, nil
}

func acceptsMachOType(t macho.Type, programs bool) bool {
	return t == macho.TypeDylib || t == macho.TypeBundle || programs && t == macho.TypeExec
}

// validateFatPath validates a fat/universal binary and extracts the appropriate architecture.
func validateFatPath(path string, programs bool) (info *HeaderInfo, err error) {
	// Panic recovery for robustness against malicious input
	defer func() {
		if r := recover(); r != nil {
			err = &ValidationError{
				Category: ErrCorrupted,
				Path:     path,
				Message:  fmt.Sprintf("parser panic: %v", r),
			}
		}
	}()

	file, err := os.Open(path)
	if err != nil {
		return nil, categorizeFatError(path, err)
	}
	defer func() { _ = file.Close() }()

	ff, err := parse(file, macho.NewFatFile)
	if err != nil {
		return nil, categorizeFatError(path, err)
	}

	targetCpu := mapGoArchToMachO(runtime.GOARCH)

	// Find matching architecture
	for _, arch := range ff.Arches {
		if arch.Cpu == targetCpu {
			info, err := validateMachOFile(path, arch.File, programs)
			if err != nil {
				return nil, err
			}
			info.SourceArch = fmt.Sprintf("fat(%s)", mapMachOCpu(arch.Cpu))
			return info, nil
		}
	}

	// No matching architecture
	available := make([]string, len(ff.Arches))
	for i, arch := range ff.Arches {
		available[i] = mapMachOCpu(arch.Cpu)
	}

	return nil, &ValidationError{
		Category: ErrWrongArch,
		Path:     path,
		Message: fmt.Sprintf("no %s slice in universal binary (has: %s)",
			runtime.GOARCH, strings.Join(available, ", ")),
	}
}

// validateMachOFile validates a Mach-O file struct (used for fat binary slices).
func validateMachOFile(path string, f *macho.File, programs bool) (*HeaderInfo, error) {
	// Check file type - must be dylib or bundle, or a program if those are wanted
	if !acceptsMachOType(f.Type, programs) {
		return nil, &ValidationError{
			Category: ErrNotSharedLib,
			Path:     path,
			Message:  fmt.Sprintf("file is %s, not %s", machoTypeName(f.Type), expectedType("dynamic library", programs)),
		}
	}

	// Extract dependencies
	deps, err := f.ImportedLibraries()
	if err != nil {
		return nil, categorizeMachOError(path, contentError{err})
	}

	// Symbol counting is lazy
	symbolCount := -1

	return &HeaderInfo{
		Format:       "Mach-O",
		Type:         machoTypeName(f.Type),
		Architecture: mapMachOCpu(f.Cpu),
		Dependencies: deps,
		SymbolCount:  symbolCount,
	}, nil
}

// Architecture mapping functions

func mapGoArchToELF(goarch string) elf.Machine {
	switch goarch {
	case "amd64":
		return elf.EM_X86_64
	case "arm64":
		return elf.EM_AARCH64
	case "386":
		return elf.EM_386
	case "arm":
		return elf.EM_ARM
	default:
		return elf.EM_NONE
	}
}

func mapGoArchToMachO(goarch string) macho.Cpu {
	switch goarch {
	case "amd64":
		return macho.CpuAmd64
	case "arm64":
		return macho.CpuArm64
	case "386":
		return macho.Cpu386
	default:
		return 0
	}
}

func mapELFMachine(m elf.Machine) string {
	switch m {
	case elf.EM_X86_64:
		return "x86_64"
	case elf.EM_AARCH64:
		return "arm64"
	case elf.EM_386:
		return "i386"
	case elf.EM_ARM:
		return "arm"
	default:
		return fmt.Sprintf("unknown(%d)", m)
	}
}

func mapMachOCpu(c macho.Cpu) string {
	switch c {
	case macho.CpuAmd64:
		return "x86_64"
	case macho.CpuArm64:
		return "arm64"
	case macho.Cpu386:
		return "i386"
	default:
		return fmt.Sprintf("unknown(%d)", c)
	}
}

// ELF type name mapping
func elfTypeName(t elf.Type) string {
	switch t {
	case elf.ET_NONE:
		return "unknown"
	case elf.ET_REL:
		return "relocatable object"
	case elf.ET_EXEC:
		return "executable"
	case elf.ET_DYN:
		return "shared object"
	case elf.ET_CORE:
		return "core dump"
	default:
		return fmt.Sprintf("unknown type (%d)", t)
	}
}

// Mach-O type name mapping
func machoTypeName(t macho.Type) string {
	switch t {
	case macho.TypeObj:
		return "object file"
	case macho.TypeExec:
		return "executable"
	case macho.TypeDylib:
		return "dynamic library"
	case macho.TypeBundle:
		return "bundle"
	default:
		return fmt.Sprintf("unknown type (%d)", t)
	}
}

// Error categorization functions

// lastReadReader remembers the error of the last read, if that read came up short.
type lastReadReader struct {
	r   io.ReaderAt
	err error
}

func (l *lastReadReader) ReadAt(p []byte, off int64) (int, error) {
	n, err := l.r.ReadAt(p, off)
	l.err = err
	if n == len(p) {
		l.err = nil // a read of no bytes at the end may return io.EOF
	}
	return n, err
}

// explain returns the reason for err, a parser's error: the last read's error if
// that read failed, and otherwise err as a contentError.
func (l *lastReadReader) explain(err error) error {
	if err == nil {
		return nil
	}
	if l.err != nil {
		return l.err
	}
	return contentError{err}
}

// contentError is a parser's error about content that was read without a failure.
type contentError struct{ error }

func (e contentError) Unwrap() error { return e.error }

// parse runs one of Go's parsers on r. The type of a parser's error doesn't say
// whether the content is wrong or a read failed. A format error can stand for a
// failed read without wrapping its error: those for the header of a universal
// binary do, and since Go 1.27 the one for the first 16 bytes of an ELF file.
// And a compressed section can fail with an error that isn't a format error.
//
// No parser reads on after a failed read, though a decompressor may first use up
// the bytes it got. So the last read tells: if it failed, parse returns its
// error, and otherwise the parser's as a contentError.
func parse[T any](r io.ReaderAt, newFile func(io.ReaderAt) (T, error)) (T, error) {
	reader := &lastReadReader{r: r}
	f, err := newFile(reader)
	return f, reader.explain(err)
}

func categorizeELFError(path string, err error) *ValidationError {
	return categorizeParseError(path, err, "ELF", "bad magic number")
}

func categorizeMachOError(path string, err error) *ValidationError {
	return categorizeParseError(path, err, "Mach-O", "invalid magic number")
}

// categorizeParseError sorts an error from opening the file or from parse. The
// end of the file comes first: content that ends too early counts as truncated
// even in a complete file, for example in a load command that is too short. A
// wrong magic number has the same type as any other format error, so only its
// text, badMagic, tells it apart.
func categorizeParseError(path string, err error, format, badMagic string) *ValidationError {
	var content contentError
	category, message := ErrUnreadable, fmt.Sprintf("cannot read %s file: %v", format, err)

	switch {
	case errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF):
		category, message = ErrTruncated, "file is truncated"
	case errors.Is(err, os.ErrNotExist):
		message = "file not found"
	case errors.Is(err, os.ErrPermission):
		message = "permission denied"
	case errors.As(err, &content) && strings.Contains(err.Error(), badMagic):
		category, message = ErrInvalidFormat, fmt.Sprintf("invalid %s magic number", format)
	case errors.As(err, &content):
		category, message = ErrCorrupted, fmt.Sprintf("invalid %s structure: %v", format, err)
	}

	return &ValidationError{Category: category, Path: path, Message: message, Err: err}
}

func categorizeFatError(path string, err error) *ValidationError {
	if errors.Is(err, macho.ErrNotFat) {
		return &ValidationError{Category: ErrInvalidFormat, Path: path, Err: err,
			Message: "file is not a universal binary"}
	}
	return categorizeMachOError(path, err)
}
