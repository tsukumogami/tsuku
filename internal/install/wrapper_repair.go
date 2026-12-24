package install

import (
	"errors"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/tsukumogami/tsuku/internal/config"
)

const (
	// wrapperLockFile serializes changes to $TSUKU_HOME/tools/current.
	wrapperLockFile = ".wrappers.lock"
	// wrapperMarkerFile holds the format number below and the modification time
	// that tools/current had when a pass last found nothing to rewrite.
	wrapperMarkerFile = ".wrappers-checked"
	// wrapperMarkerFormat goes up when RepairWrappers learns to rewrite more, so
	// that a folder checked under the earlier rules is checked again.
	wrapperMarkerFormat = "1"
	// maxWrapperSize bounds what is read. A wrapper lists every library folder,
	// so it can be long, but not this long.
	maxWrapperSize = 1 << 20
)

// earlierWrapper matches the text that versions up to v0.16.3 wrote. The path
// characters are the ones validateShellSafePath accepts.
var earlierWrapper = regexp.MustCompile(`\A#!/bin/sh\n` +
	`(?:PATH="([^\n\r"'` + "`" + `$\\;]+):\$PATH"\n)?` +
	`(?:((?:DY)?LD_LIBRARY_PATH)="([^\n\r"'` + "`" + `$\\;]+):\$(?:DY)?LD_LIBRARY_PATH"\nexport (?:DY)?LD_LIBRARY_PATH\n)?` +
	`exec "([^\n\r"'` + "`" + `$\\;]+)" "\$@"\n\z`)

// unconditionalLibraryPath matches a line that adds the old library path
// whether or not it is set.
var unconditionalLibraryPath = regexp.MustCompile(
	`(?m):(?:\$(?:DY)?LD_LIBRARY_PATH|\$\{(?:DY)?LD_LIBRARY_PATH\})"?[ \t]*$`)

// earlierWrapperScript returns the text that versions up to v0.16.3 wrote.
func earlierWrapperScript(libVar, target, paths, libs string) string {
	s := "#!/bin/sh\n"
	if paths != "" {
		s += `PATH="` + paths + `:$PATH"` + "\n"
	}
	if libs != "" {
		s += libVar + `="` + libs + `:$` + libVar + `"` + "\nexport " + libVar + "\n"
	}
	return s + `exec "` + target + `" "$@"` + "\n"
}

// updatedWrapper returns the current text for a wrapper that an earlier version
// wrote. It reports false for any other text, so an edited file is left alone.
func updatedWrapper(text string) (string, bool) {
	m := earlierWrapper.FindStringSubmatch(text)
	if m == nil {
		return "", false
	}
	paths, libVar, libs, target := m[1], m[2], m[3], m[4]
	if (paths == "" && libs == "") || earlierWrapperScript(libVar, target, paths, libs) != text {
		return "", false
	}

	goos := "linux"
	if libVar == libraryPathVar("darwin") {
		goos = "darwin"
	}
	var pathList, libList []string
	if paths != "" {
		pathList = strings.Split(paths, ":")
	}
	if libs != "" {
		libList = strings.Split(libs, ":")
	}
	return wrapperScriptFor(goos, target, pathList, libList), true
}

// RepairWrappers rewrites the wrappers in $TSUKU_HOME/tools/current that an
// earlier version wrote, and returns how many it rewrote.
//
// It runs at every start, so it does two small reads when nothing has changed
// since the last pass. It never waits for another process and has no error to
// return: what it can't do now, a later start does.
//
// It does nothing in a folder that another user owns. When root runs tsuku with
// a user's $TSUKU_HOME, the repair and its files are left to that user.
func RepairWrappers(cfg *config.Config) int {
	info, err := os.Lstat(cfg.CurrentDir)
	if err != nil || !info.IsDir() || !ownedByUser(info) {
		return 0
	}
	stamp := wrapperMarkerFormat + " " + strconv.FormatInt(info.ModTime().UnixNano(), 10)
	marker := filepath.Join(cfg.HomeDir, wrapperMarkerFile)
	if data, err := os.ReadFile(marker); err == nil && string(data) == stamp {
		return 0
	}

	lock := NewFileLock(filepath.Join(cfg.HomeDir, wrapperLockFile))
	if ok, err := lock.TryLockExclusive(); err != nil || !ok {
		return 0
	}
	defer func() { _ = lock.Unlock() }()

	entries, err := os.ReadDir(cfg.CurrentDir)
	if err != nil {
		return 0
	}
	rewritten, complete := 0, true
	for _, entry := range entries {
		if !entry.Type().IsRegular() {
			continue
		}
		changed, err := repairWrapper(filepath.Join(cfg.CurrentDir, entry.Name()))
		if err != nil {
			complete = false
		}
		if changed {
			rewritten++
		}
	}

	// A change made in the same clock tick as this pass could leave the folder's
	// time as it was, so a folder that changed just now is checked again.
	if rewritten == 0 && complete && time.Since(info.ModTime()) > time.Second {
		_ = writeFileByRename(marker, stamp, 0644)
	}
	return rewritten
}

var errOtherOwner = errors.New("another user owns the file")

// ownedByUser reports whether the current user owns the file. It is a variable
// so that tests can stand in for a file with another owner.
var ownedByUser = func(info os.FileInfo) bool {
	stat, ok := info.Sys().(*syscall.Stat_t)
	return ok && int(stat.Uid) == os.Geteuid()
}

// repairWrapper rewrites one file if an earlier version wrote it. A file that
// another user owns is an error, so the folder isn't recorded as checked.
func repairWrapper(path string) (bool, error) {
	text, info, err := readWrapper(path)
	if err != nil {
		return false, err
	}
	if !ownedByUser(info) {
		return false, errOtherOwner
	}
	updated, ok := updatedWrapper(text)
	if !ok {
		return false, nil
	}

	// Earlier versions don't take the lock, so check that the file is still the
	// one that was read.
	if now, err := os.Lstat(path); err != nil || !os.SameFile(info, now) {
		return false, err
	}
	if err := writeFileByRename(path, updated, info.Mode().Perm()); err != nil {
		return false, err
	}
	return true, nil
}

// readWrapper reads a regular file without following a symbolic link. For
// anything else it returns empty text.
func readWrapper(path string) (string, os.FileInfo, error) {
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return "", nil, err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() || info.Size() > maxWrapperSize {
		return "", info, err
	}
	data, err := io.ReadAll(io.LimitReader(f, maxWrapperSize))
	return string(data), info, err
}

// writeFileByRename replaces path in one step. The temporary file has a new
// name, so it never writes through an existing link.
func writeFileByRename(path, text string, mode os.FileMode) error {
	tmp, err := os.CreateTemp(filepath.Dir(path), ".wrapper-*.tmp")
	if err != nil {
		return err
	}
	_, err = tmp.WriteString(text)
	if err == nil {
		err = tmp.Chmod(mode)
	}
	if err == nil {
		// Without this, a power loss could leave an empty file, and an empty
		// wrapper runs as a silent success.
		err = tmp.Sync()
	}
	if closeErr := tmp.Close(); err == nil {
		err = closeErr
	}
	if err == nil {
		err = os.Rename(tmp.Name(), path)
	}
	if err != nil {
		_ = os.Remove(tmp.Name())
	}
	return err
}

// OutdatedWrappers returns the names of the files in $TSUKU_HOME/tools/current
// that still add the old library path when it is empty. RepairWrappers left
// them alone: their text isn't tsuku's, another user owns them, or the folder
// can't be written.
func OutdatedWrappers(cfg *config.Config) []string {
	entries, err := os.ReadDir(cfg.CurrentDir)
	if err != nil {
		return nil
	}
	var names []string
	for _, entry := range entries {
		if !entry.Type().IsRegular() {
			continue
		}
		text, _, err := readWrapper(filepath.Join(cfg.CurrentDir, entry.Name()))
		if err == nil && unconditionalLibraryPath.MatchString(text) {
			names = append(names, entry.Name())
		}
	}
	return names
}

// lockCurrentDir takes the lock that RepairWrappers holds while it rewrites, so
// that it can't put back a file this process is replacing or removing. Without
// the lock the caller goes on as it would alone.
func (m *Manager) lockCurrentDir() (unlock func()) {
	lock := NewFileLock(filepath.Join(m.config.HomeDir, wrapperLockFile))
	if err := lock.LockExclusive(); err != nil {
		return func() {}
	}
	return func() { _ = lock.Unlock() }
}
