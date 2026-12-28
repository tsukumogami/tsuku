package install

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

// ToolSnapshot is what a tool looked like before an installation, so that
// StepBack can bring it back when the new version fails its verification.
//
// It holds files and not only state, for two reasons. Several versions of a
// tool write some files outside their folder under one name, so the new
// version's file replaces the old one's. And a wrapper in tools/current names
// the versions of the tool's dependencies, which state doesn't record.
type ToolSnapshot struct {
	// Parent is the tool that this installation was made for, if any. Its entry
	// in RequiredBy goes away with the step back, since its own installation
	// fails too.
	Parent string

	m      *Manager
	name   string
	before *ToolState // nil if the tool wasn't installed

	onDisk  map[string]bool      // versions that had a folder
	current map[string]savedPath // every entry of tools/current, by path
	outside map[string]savedPath // files the installed versions recorded, by path
	err     error                // why the snapshot is incomplete
}

// StepBackResult says how things stand after StepBack.
type StepBackResult struct {
	Active  string // the version that is active now
	Removed bool   // whether the failed version was removed
}

var errOtherVersionActive = errors.New("another command changed the active version in the meantime")

// SnapshotTool records the tool before an installation changes it. before is
// its recorded state, nil if it has none. The caller passes it because it may
// have written to the state itself since then.
//
// It returns no error. A snapshot that isn't complete makes StepBack fail,
// and that only matters if the new version fails too.
func (m *Manager) SnapshotTool(name string, before *ToolState) *ToolSnapshot {
	s := &ToolSnapshot{
		m:       m,
		name:    name,
		before:  before,
		onDisk:  make(map[string]bool),
		current: make(map[string]savedPath),
		outside: make(map[string]savedPath),
	}
	if before == nil {
		return s
	}

	// The links and files read below have to be those of the version that
	// before names.
	state, err := m.state.Load()
	if err != nil {
		s.err = fmt.Errorf("failed to load state: %w", err)
		return s
	}
	if activeVersionOf(state.Installed[name]) != activeVersionOf(*before) {
		s.err = errOtherVersionActive
		return s
	}

	prefix := name + "-"
	dirs, err := os.ReadDir(m.config.ToolsDir)
	if err != nil && !os.IsNotExist(err) {
		s.err = err
	}
	for _, d := range dirs {
		if version, ok := strings.CutPrefix(d.Name(), prefix); ok {
			s.onDisk[version] = true
		}
	}

	entries, err := os.ReadDir(m.config.CurrentDir)
	if err != nil && !os.IsNotExist(err) {
		s.err = err
	}
	for _, e := range entries {
		path := m.config.CurrentSymlink(e.Name())
		s.current[path] = savePath(path)
	}

	for _, vs := range before.Versions {
		for _, path := range m.outsideFiles(vs) {
			s.outside[path] = savePath(path)
		}
	}
	return s
}

// outsideFiles lists the files and links a version recorded outside its own
// folder, as absolute paths.
func (m *Manager) outsideFiles(vs VersionState) []string {
	var paths []string
	for _, ca := range vs.CleanupActions {
		if ca.Action == "delete_file" {
			paths = append(paths, filepath.Join(m.config.HomeDir, ca.Path))
		}
	}
	for _, f := range vs.DesktopFiles {
		if isDesktopFilePath(f) {
			paths = append(paths, f)
		}
	}
	if vs.ApplicationSymlink != "" {
		paths = append(paths, vs.ApplicationSymlink)
	}
	return paths
}

// StepBack makes the version active again that was active when the snapshot
// was taken, puts back what the installation of version changed around it, and
// then removes version.
//
// version stays installed if it was there before the installation or if another
// tool uses it. Without an earlier version there is nothing to go back to, and
// version stays installed and active.
//
// If going back fails, nothing is removed, version stays active and the error
// says why.
//
// StepBack takes no context: a canceled installation has to go back as well.
func (s *ToolSnapshot) StepBack(version string) (StepBackResult, error) {
	stays := StepBackResult{Active: version}
	if s.before == nil {
		return stays, nil
	}
	old := activeVersionOf(*s.before)
	if old == "" || old == version {
		return stays, nil
	}
	if err := ValidateVersionString(version); err != nil {
		return stays, fmt.Errorf("invalid version: %w", err)
	}
	if s.err != nil {
		return stays, s.err
	}

	state, err := s.m.state.Load()
	if err != nil {
		return stays, fmt.Errorf("failed to load state: %w", err)
	}
	now := state.Installed[s.name]
	if active := activeVersionOf(now); active != version {
		return StepBackResult{Active: active}, errOtherVersionActive
	}
	if _, err := os.Stat(s.m.config.ToolDir(s.name, old)); err != nil {
		return stays, err
	}

	if err := s.goBack(old, version, now); err != nil {
		if errors.Is(err, errOtherVersionActive) {
			if state, loadErr := s.m.state.Load(); loadErr == nil {
				return StepBackResult{Active: activeVersionOf(state.Installed[s.name])}, err
			}
		}
		return stays, err
	}
	failed := now.Versions[version]
	shells := make(map[string]bool)
	for _, ca := range failed.CleanupActions {
		if shell := shellFromCleanupPath(ca.Path); shell != "" {
			shells[shell] = true
		}
	}
	s.m.rebuildShellCachesForTool(s.name, shells)

	result := StepBackResult{Active: old}
	_, recorded := s.before.Versions[version]
	if recorded || s.onDisk[version] || s.usedByAnotherTool(version, state) {
		return result, nil
	}
	if err := s.remove(version, failed); err != nil {
		// The old version works again. The failed one is still there, which
		// the result says.
		s.m.getReporter().Warn("could not remove %s %s: %v", s.name, version, err)
		return result, nil
	}
	result.Removed = true
	return result, nil
}

// goBack puts links, files and state back. If one of them fails, the links and
// files are left as the failed version had them.
func (s *ToolSnapshot) goBack(old, version string, now ToolState) error {
	defer s.m.lockCurrentDir()()

	targets := make(map[string]savedPath)
	for _, v := range []VersionState{s.before.Versions[old], now.Versions[version]} {
		binaries := v.Binaries
		if len(binaries) == 0 {
			binaries = []string{s.name}
		}
		for _, b := range binaries {
			path := s.m.config.CurrentSymlink(filepath.Base(b))
			saved, ok := s.current[path]
			if !ok {
				saved = savedPath{path: path, missing: true}
			}
			targets[path] = saved
		}
	}
	// A file that only the failed version records stays as it is: remove
	// deletes it with the version, or it belongs to the version that stays.
	restore := make(map[string]bool)
	for v, vs := range s.before.Versions {
		if v == version {
			continue
		}
		for _, path := range s.m.outsideFiles(vs) {
			restore[path] = true
		}
	}
	for path, saved := range s.outside {
		if restore[path] {
			targets[path] = saved
		}
	}

	var changed []savedPath
	undo := func(err error) error {
		for _, p := range changed {
			if undoErr := p.restore(); undoErr != nil {
				err = fmt.Errorf("%w; %s could not be put back either: %v", err, p.path, undoErr)
			}
		}
		return err
	}
	for path, saved := range targets {
		changed = append(changed, savePath(path))
		if err := saved.restore(); err != nil {
			return undo(fmt.Errorf("failed to restore %s: %w", path, err))
		}
	}

	gone, switched := false, false
	err := s.m.state.UpdateTool(s.name, func(ts *ToolState) {
		// Another command can have switched since StepBack looked.
		if activeVersionOf(*ts) != version {
			switched = true
			return
		}
		if _, had := s.before.Versions[old]; had {
			if _, has := ts.Versions[old]; !has {
				gone = true
				return
			}
		}
		// Installed versions and dependents may have been added by others.
		// Everything else is as it was before.
		restored := *s.before
		restored.Versions = ts.Versions
		restored.RequiredBy = ts.RequiredBy
		if s.Parent != "" && !slices.Contains(s.before.RequiredBy, s.Parent) {
			restored.RequiredBy = slices.DeleteFunc(slices.Clone(ts.RequiredBy), func(t string) bool { return t == s.Parent })
		}
		*ts = restored
	})
	if err == nil && switched {
		err = errOtherVersionActive
	}
	if err == nil && gone {
		err = fmt.Errorf("version %s is no longer installed", old)
	}
	if err != nil {
		return undo(fmt.Errorf("failed to update state: %w", err))
	}
	return nil
}

// usedByAnotherTool reports whether another tool needs this version: its
// wrapper has the version's folder on its PATH, or its plan installed it.
func (s *ToolSnapshot) usedByAnotherTool(version string, state *State) bool {
	own := make(map[string]bool)
	for _, vs := range state.Installed[s.name].Versions {
		for _, b := range vs.Binaries {
			own[filepath.Base(b)] = true
		}
	}
	folder := s.m.config.ToolDir(s.name, version) + string(filepath.Separator)
	entries, err := os.ReadDir(s.m.config.CurrentDir)
	if err != nil {
		return true // can't tell
	}
	for _, e := range entries {
		if own[e.Name()] || e.Name() == s.name {
			continue
		}
		p := savePath(s.m.config.CurrentSymlink(e.Name()))
		if strings.Contains(p.target, folder) || strings.Contains(string(p.content), folder) {
			return true
		}
	}
	for tool, ts := range state.Installed {
		if tool == s.name {
			continue
		}
		for _, vs := range ts.Versions {
			if vs.Plan != nil && planNeeds(vs.Plan.Dependencies, s.name, version) {
				return true
			}
		}
	}
	return false
}

func planNeeds(deps []PlanDependency, tool, version string) bool {
	for _, d := range deps {
		if d.Tool == tool && d.Version == version || planNeeds(d.Dependencies, tool, version) {
			return true
		}
	}
	return false
}

// remove deletes a version that is no longer active, with its record and the
// files only it wrote.
//
// The folder is first renamed, so that there is never a record without a
// folder: with one, the next installation would stop at "already installed".
func (s *ToolSnapshot) remove(version string, failed VersionState) error {
	toolDir := s.m.config.ToolDir(s.name, version)
	aside := s.m.stagingDir(s.name, version)
	if err := os.RemoveAll(aside); err != nil {
		return err
	}
	if err := os.Rename(toolDir, aside); err != nil && !os.IsNotExist(err) {
		return err
	}
	err := s.m.state.UpdateTool(s.name, func(ts *ToolState) {
		delete(ts.Versions, version)
	})
	if err != nil {
		if undoErr := os.Rename(aside, toolDir); undoErr != nil {
			return fmt.Errorf("%w; its folder could not be put back either: %v", err, undoErr)
		}
		return err
	}
	// From here on the version is gone. What can't be deleted is left over but
	// does no harm.
	_ = os.RemoveAll(aside)

	retained := s.m.recordedPaths()
	for _, ca := range failed.CleanupActions {
		if !retained[ca.Path] {
			s.m.executeSingleCleanup(ca)
		}
	}
	for _, path := range s.m.outsideFiles(VersionState{
		DesktopFiles:       failed.DesktopFiles,
		ApplicationSymlink: failed.ApplicationSymlink,
	}) {
		if _, shared := s.outside[path]; !shared {
			_ = os.Remove(path)
		}
	}
	if failed.AppPath != "" && !s.recordsApp(failed.AppPath) {
		_ = os.RemoveAll(failed.AppPath)
	}

	if err := s.m.state.removeUsedBy(s.name + "-" + version); err != nil {
		s.m.getReporter().Warn("could not update the libraries %s %s used: %v", s.name, version, err)
	}
	return nil
}

func (s *ToolSnapshot) recordsApp(path string) bool {
	for _, vs := range s.before.Versions {
		if vs.AppPath == path {
			return true
		}
	}
	return false
}

// RemoveFailedLibrary removes a library version that failed its verification,
// unless a tool uses it or no other version is installed. It reports whether it
// removed the version. The caller makes sure that the version wasn't there
// before the installation.
func (m *Manager) RemoveFailedLibrary(name, version string) (bool, error) {
	state, err := m.state.Load()
	if err != nil {
		return false, fmt.Errorf("failed to load state: %w", err)
	}
	if len(state.Libs[name][version].UsedBy) > 0 {
		return false, nil
	}
	for _, ts := range state.Installed {
		for _, vs := range ts.Versions {
			if vs.Plan != nil && planNeeds(vs.Plan.Dependencies, name, version) {
				return false, nil
			}
		}
	}
	other := false
	for v := range state.Libs[name] {
		if v != version && m.IsLibraryInstalled(name, v) {
			other = true
		}
	}
	if !other {
		return false, nil
	}

	// Renamed first for the same reason as in remove. Scans of the folder skip
	// names that begin with a dot.
	libDir := m.config.LibDir(name, version)
	aside := m.libStagingDir(name, version)
	if err := os.RemoveAll(aside); err != nil {
		return false, err
	}
	if err := os.Rename(libDir, aside); err != nil {
		return false, err
	}
	if err := m.state.RemoveLibraryVersion(name, version); err != nil {
		if undoErr := os.Rename(aside, libDir); undoErr != nil {
			return false, fmt.Errorf("%w; its folder could not be put back either: %v", err, undoErr)
		}
		return false, err
	}
	_ = os.RemoveAll(aside)
	return true, nil
}

// savedPath is a file or link as it was, or the fact that there was none.
type savedPath struct {
	path    string
	missing bool
	target  string // for a link
	content []byte // for a file
	mode    os.FileMode
	err     error // why it couldn't be read
}

func savePath(path string) savedPath {
	p := savedPath{path: path}
	info, err := os.Lstat(path)
	switch {
	case os.IsNotExist(err):
		p.missing = true
	case err != nil:
		p.err = err
	case info.Mode()&os.ModeSymlink != 0:
		p.target, p.err = os.Readlink(path)
	case info.Mode().IsRegular():
		p.mode = info.Mode().Perm()
		p.content, p.err = os.ReadFile(path)
	default:
		p.err = fmt.Errorf("%s is neither a file nor a link", path)
	}
	return p
}

// restore makes the path what it was. The replacement is atomic, so a shell
// that starts in between finds the one or the other.
func (p savedPath) restore() error {
	switch {
	case p.err != nil:
		return p.err
	case p.missing:
		if err := os.Remove(p.path); err != nil && !os.IsNotExist(err) {
			return err
		}
		return nil
	case p.target != "":
		return AtomicSymlink(p.target, p.path)
	}

	dir := filepath.Dir(p.path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".tsuku-restore-*")
	if err != nil {
		return err
	}
	_, err = tmp.Write(p.content)
	if chmodErr := tmp.Chmod(p.mode); err == nil {
		err = chmodErr
	}
	if closeErr := tmp.Close(); err == nil {
		err = closeErr
	}
	if err == nil {
		err = os.Rename(tmp.Name(), p.path)
	}
	if err != nil {
		_ = os.Remove(tmp.Name())
	}
	return err
}
