package actions

import (
	"os"
	"path/filepath"
)

// statArchive describes the archive at path before its extraction, or returns
// nil when it isn't a regular file.
func statArchive(path string) os.FileInfo {
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() {
		return nil
	}
	return info
}

// rememberExtracted records that the archive at path was extracted. info
// describes the file as it was before the extraction, so that a file which has
// replaced it since is told apart from it.
func (ctx *ExecutionContext) rememberExtracted(path string, info os.FileInfo) {
	if info == nil {
		return
	}
	if ctx.extractedArchives == nil {
		ctx.extractedArchives = make(map[string]os.FileInfo)
	}
	ctx.extractedArchives[filepath.Clean(path)] = info
}

// isExtractedArchive reports whether the file at path is still the archive that
// was extracted. An archive can hold a file with its own path, and a later step
// can write there too. Either is content: extraction truncates and rewrites the
// file in place, so size and modification time are compared besides identity.
func (ctx *ExecutionContext) isExtractedArchive(path string, info os.FileInfo) bool {
	archive, ok := ctx.extractedArchives[filepath.Clean(path)]
	return ok &&
		os.SameFile(archive, info) &&
		archive.Size() == info.Size() &&
		archive.ModTime().Equal(info.ModTime())
}

// copyWorkDir copies the work directory to the install directory. It leaves out
// the .install directory, which the install directory usually is, and the
// archives that were extracted, which nothing needs once their content is
// there. An archive the recipe names in outputs is copied.
func copyWorkDir(ctx *ExecutionContext, outputs []string) error {
	vars := GetStandardVars(ctx.Version, ctx.InstallDir, ctx.WorkDir, ctx.LibsDir)
	named := make(map[string]bool, len(outputs))
	for _, output := range outputs {
		named[filepath.Join(ctx.WorkDir, ExpandVars(output, vars))] = true
	}

	return copyDirectory(ctx.WorkDir, ctx.InstallDir, ".install", func(path string, info os.FileInfo) bool {
		if named[filepath.Clean(path)] || !ctx.isExtractedArchive(path, info) {
			return false
		}
		ctx.Log().Debug("leaving out extracted archive", "path", path)
		return true
	})
}
