// Package toolsource answers one question: does a recipe still install the
// program that is already installed?
//
// A recipe's name stays the same when its source changes. The next version can
// then come from another registry, another project or another host, and be
// another program. An update must not make that switch on its own, so before
// one runs, the source the recipe names now is compared with the source the
// installed version's stored plan recorded.
package toolsource

import (
	"net"
	"regexp"
	"strings"

	"github.com/tsukumogami/tsuku/internal/actions"
	"github.com/tsukumogami/tsuku/internal/executor"
	"github.com/tsukumogami/tsuku/internal/install"
	"github.com/tsukumogami/tsuku/internal/platform"
	"github.com/tsukumogami/tsuku/internal/recipe"
)

// Kinds of source. The value is what the user reads in front of the name.
const (
	kindHomebrew  = "Homebrew"
	kindNpm       = "npm"
	kindPyPI      = "PyPI"
	kindRubyGems  = "RubyGems"
	kindCrates    = "crates.io"
	kindGo        = "Go module"
	kindCPAN      = "CPAN"
	kindNix       = "Nix"
	kindGitHub    = "GitHub"
	kindGitLab    = "GitLab"
	kindApt       = "apt"
	kindDnf       = "dnf"
	kindPacman    = "pacman"
	kindApk       = "apk"
	kindZypper    = "zypper"
	kindBrewCask  = "Homebrew cask"
	kindSystem    = "this system"
	kindDownload  = "download from"
	kindOwnScript = "the recipe's own command"
)

// Source is one place a program comes from: a kind, and a name within it.
type Source struct {
	Kind string
	Name string
}

// String renders the source for a person, e.g. "RubyGems (lxc)".
func (s Source) String() string {
	switch s.Kind {
	case kindDownload:
		return s.Name
	case kindOwnScript:
		return s.Kind
	}
	return s.Kind + " (" + s.Name + ")"
}

var pypiSeparators = regexp.MustCompile(`[-_.]+`)

// key is what two sources are compared by. GitHub, GitLab, Homebrew and host
// names ignore case, and PyPI treats "-", "_" and "." as the same character.
func (s Source) key() string {
	name := s.Name
	switch s.Kind {
	case kindGitHub, kindGitLab, kindHomebrew, kindBrewCask, kindDownload:
		name = strings.ToLower(name)
	case kindPyPI:
		name = pypiSeparators.ReplaceAllString(strings.ToLower(name), "-")
	}
	return s.Kind + "\x00" + name
}

// Set holds the sources of one recipe or plan, without duplicates.
type Set []Source

func (s Set) String() string {
	if len(s) == 0 {
		return "an unknown source"
	}
	names := make([]string, len(s))
	for i, src := range s {
		names[i] = src.String()
	}
	return strings.Join(names, " and ")
}

func (s *Set) add(kind, name string) {
	if name == "" {
		return
	}
	src := Source{Kind: kind, Name: name}
	if !s.has(src) {
		*s = append(*s, src)
	}
}

func (s Set) has(src Source) bool {
	for _, have := range s {
		if have.key() == src.key() {
			return true
		}
	}
	return false
}

func (s Set) within(other Set) bool {
	for _, src := range s {
		if !other.has(src) {
			return false
		}
	}
	return true
}

// matches reports whether both sets describe the same program. A recipe may
// gain or lose an extra download beside its main source, so one set containing
// the other is a match. Two sets that each name something the other doesn't
// are not, even if they share a helper file.
func (s Set) matches(other Set) bool {
	return len(s) > 0 && len(other) > 0 && (s.within(other) || other.within(s))
}

// onlyCommands reports whether nothing but the recipe's own commands is known.
func (s Set) onlyCommands() bool {
	for _, src := range s {
		if src.Kind != kindOwnScript {
			return false
		}
	}
	return len(s) > 0
}

// onlySystem reports whether the system's own package manager installs it, so
// that tsuku has nothing to install. A check for a command may go with it.
func (s Set) onlySystem() bool {
	packages := false
	for _, src := range s {
		switch src.Kind {
		case kindApt, kindDnf, kindPacman, kindApk, kindZypper, kindBrewCask:
			packages = true
		case kindSystem:
		default:
			return false
		}
	}
	return packages
}

// step is the part of a recipe step and of a stored plan step this package
// reads. Both spell their parameters the same way.
type step struct {
	action string
	params map[string]interface{}
	url    string
}

// ofRecipe returns the sources a recipe installs from on the target.
//
// late is true when the recipe takes its address from the version lookup
// ({version.url}). Its source is known only once a plan exists.
func ofRecipe(r *recipe.Recipe, target platform.Target) (set Set, late bool) {
	var steps []step
	for _, s := range executor.FilterStepsByTarget(r.Steps, target) {
		steps = append(steps, step{action: s.Action, params: s.Params})
	}
	return ofSteps(steps, "")
}

// ofPlan returns the sources a stored plan installed from. The plan's nested
// dependencies are other tools and don't count.
func ofPlan(p *install.Plan) Set {
	steps := make([]step, 0, len(p.Steps))
	for _, s := range p.Steps {
		steps = append(steps, step{action: s.Action, params: s.Params, url: s.URL})
	}
	set, _ := ofSteps(steps, p.Version)
	return set
}

// packageParam maps an action to the parameter that names its package. A
// composite action and the primitive its plan holds stand side by side.
var packageParam = map[string]struct{ kind, param string }{
	"homebrew":           {kindHomebrew, "formula"},
	"homebrew_relocate":  {kindHomebrew, "formula"},
	"npm_install":        {kindNpm, "package"},
	"npm_exec":           {kindNpm, "package"},
	"pipx_install":       {kindPyPI, "package"},
	"pip_install":        {kindPyPI, "package"},
	"pip_exec":           {kindPyPI, "package"},
	"gem_install":        {kindRubyGems, "gem"},
	"gem_exec":           {kindRubyGems, "gem"},
	"install_gem_direct": {kindRubyGems, "gem"},
	"cargo_install":      {kindCrates, "crate"},
	"cargo_build":        {kindCrates, "crate"},
	"cpan_install":       {kindCPAN, "distribution"},
	"nix_install":        {kindNix, "package"},
	"nix_realize":        {kindNix, "package"},
	"github_archive":     {kindGitHub, "repo"},
	"github_file":        {kindGitHub, "repo"},
	"require_command":    {kindSystem, "command"},
	"require_system":     {kindSystem, "command"},
}

// systemPackages maps the actions that use the system's package manager.
var systemPackages = map[string]string{
	"apt_install":    kindApt,
	"dnf_install":    kindDnf,
	"pacman_install": kindPacman,
	"apk_install":    kindApk,
	"zypper_install": kindZypper,
	"brew_install":   kindHomebrew,
	"brew_cask":      kindBrewCask,
}

// addressParam maps the actions that download from an address.
var addressParam = map[string]string{
	"download":         "url",
	"download_file":    "url",
	"download_archive": "url",
	"app_bundle":       "url",
	"fossil_archive":   "repo",
}

func ofSteps(steps []step, version string) (set Set, late bool) {
	for _, s := range steps {
		if p, ok := packageParam[s.action]; ok {
			name, _ := actions.GetString(s.params, p.param)
			set.add(p.kind, name)
			continue
		}
		if kind, ok := systemPackages[s.action]; ok {
			packages, _ := actions.GetStringSlice(s.params, "packages")
			for _, name := range packages {
				set.add(kind, name)
			}
			continue
		}
		switch s.action {
		case "go_install", "go_build":
			// A plan's "module" is the module the version belongs to. The
			// package that gets installed is "install_module".
			name, ok := actions.GetString(s.params, "install_module")
			if !ok || name == "" {
				name, _ = actions.GetString(s.params, "module")
			}
			set.add(kindGo, name)
			continue
		}
		if param, ok := addressParam[s.action]; ok {
			address, _ := actions.GetString(s.params, param)
			if address == "" {
				address = s.url
			}
			src, known := ofAddress(address)
			switch {
			case known:
				set.add(src.Kind, src.Name)
			case strings.Contains(address, "{"):
				late = true
			}
		}
	}

	// A recipe that names no source at all may fetch the program in a command
	// of its own. The command's text is then the only thing left to compare.
	if len(set) == 0 && !late {
		for _, s := range steps {
			if s.action != "run_command" {
				continue
			}
			command, _ := actions.GetString(s.params, "command")
			if version != "" {
				command = strings.ReplaceAll(command, version, "{version}")
			}
			set.add(kindOwnScript, command)
		}
	}
	return set, late
}

// ofAddress names the source behind a download address. On GitHub and GitLab
// that's the project; anywhere else, and where the address doesn't show the
// project, it's the host. known is false when the address says neither, and
// for a Homebrew bottle, whose formula stands in a step of its own.
func ofAddress(address string) (src Source, known bool) {
	_, rest, ok := strings.Cut(address, "://")
	if !ok {
		return Source{}, false
	}
	rest, _, _ = strings.Cut(rest, "?")
	rest, _, _ = strings.Cut(rest, "#")
	host, path, _ := strings.Cut(rest, "/")
	if i := strings.LastIndex(host, "@"); i >= 0 {
		host = host[i+1:]
	}
	if h, _, err := net.SplitHostPort(host); err == nil {
		host = h
	}
	host = strings.ToLower(host)
	if host == "" || strings.Contains(host, "{") {
		return Source{}, false
	}

	switch host {
	case "ghcr.io":
		if strings.HasPrefix(path, "v2/homebrew/") {
			return Source{}, false
		}
	case "github.com", "raw.githubusercontent.com":
		parts := strings.Split(path, "/")
		// Owner, repository, and something below it.
		if len(parts) >= 3 && parts[0] != "" && parts[1] != "" {
			return project(kindGitHub, parts[0]+"/"+parts[1])
		}
	case "gitlab.com":
		// A project can sit in nested groups. Everything in front of "/-/" is
		// its path.
		if name, _, ok := strings.Cut(path, "/-/"); ok && strings.Contains(name, "/") {
			return project(kindGitLab, name)
		}
	}
	return Source{Kind: kindDownload, Name: host}, true
}

// project returns a project as a source. A placeholder in its name means the
// project is known only once the address is filled in.
func project(kind, name string) (Source, bool) {
	if strings.Contains(name, "{") {
		return Source{}, false
	}
	return Source{Kind: kind, Name: strings.TrimSuffix(name, ".git")}, true
}
