package verify

import (
	"debug/elf"
	"errors"
	"fmt"
)

// DescribeNoDependencies says why ValidateDependencies found no library to check
// for the file at path, for someone reading the output of tsuku verify.
func DescribeNoDependencies(path string) string {
	info, err := readHeader(path, true)
	var verr *ValidationError
	switch {
	case errors.As(err, &verr) && verr.Category == ErrInvalidFormat:
		return "not checked (a script or another file that isn't a program)"
	case errors.As(err, &verr) && verr.Category == ErrWrongArch:
		return "not checked (built for another architecture)"
	case err != nil:
		return fmt.Sprintf("not checked (%v)", err)
	case info.Format == "ELF" && isStaticELFProgram(path):
		return "statically linked"
	default:
		return "needs no other library"
	}
}

// isStaticELFProgram reports whether path is an ELF program that runs without a
// dynamic linker. A position-independent one has the type of a shared object, and
// only a flag tells the two apart.
func isStaticELFProgram(path string) bool {
	f, err := elf.Open(path)
	if err != nil {
		return false
	}
	defer func() { _ = f.Close() }()

	if interpreter, err := interpreterPath(path, f); err != nil || interpreter != "" {
		return false
	}
	if f.Type == elf.ET_EXEC {
		return true
	}
	flags, err := f.DynValue(elf.DT_FLAGS_1)
	return err == nil && len(flags) > 0 && flags[0]&uint64(elf.DF_1_PIE) != 0
}
