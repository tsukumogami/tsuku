package actions

import "path/filepath"

// archiveSum returns the checksum of the archive at path before its extraction.
// It returns "" when the file can't be read, which the extraction reports.
func archiveSum(path string) string {
	sum, err := computeSHA256(path)
	if err != nil {
		return ""
	}
	return sum
}

// rememberExtracted records that the archive at path was extracted. sum is the
// archive's checksum from before the extraction.
func (ctx *ExecutionContext) rememberExtracted(path, sum string) {
	if sum == "" {
		return
	}
	if ctx.extractedArchives == nil {
		ctx.extractedArchives = make(map[string]string)
	}
	ctx.extractedArchives[filepath.Clean(path)] = sum
}

// isExtractedArchive reports whether the file at path is still the archive that
// was extracted. An archive can hold a file with its own path, and a later step
// can write there too. Either is content, and only the checksum tells it apart
// for certain: the file is rewritten in place, perhaps with the same size and
// within the resolution of its modification time.
func (ctx *ExecutionContext) isExtractedArchive(path string) (bool, error) {
	want, ok := ctx.extractedArchives[filepath.Clean(path)]
	if !ok {
		return false, nil
	}
	got, err := computeSHA256(path)
	return got == want, err
}

// copyWorkDir copies the work directory to the install directory. It leaves out
// the .install directory, which the install directory usually is, and the
// archives that were extracted. An archive the recipe names in outputs is
// copied.
func copyWorkDir(ctx *ExecutionContext, outputs []string) error {
	vars := GetStandardVars(ctx.Version, ctx.InstallDir, ctx.WorkDir, ctx.LibsDir)
	named := make(map[string]bool, len(outputs))
	for _, output := range outputs {
		named[filepath.Join(ctx.WorkDir, ExpandVars(output, vars))] = true
	}

	return copyDirectory(ctx.WorkDir, ctx.InstallDir, ".install", func(path string) (bool, error) {
		if named[filepath.Clean(path)] {
			return false, nil
		}
		skip, err := ctx.isExtractedArchive(path)
		if skip {
			ctx.Log().Debug("leaving out extracted archive", "path", path)
		}
		return skip, err
	})
}
