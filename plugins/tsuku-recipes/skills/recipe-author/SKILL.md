---
name: tsuku-recipe-author
description: >-
  Use when you are deciding how a tool gets installed and writing that down as a
  tsuku recipe TOML -- the actions that fetch or build it, the version provider,
  the platform conditionals, the verify block, the dependencies. Reach for it
  even when nobody says "recipe": "tsuku can't install ripgrep, can you add
  support for it?" is a recipe that does not exist yet, and so are "users type
  `nvim`, not `neovim` -- make that work" (an alias), "we want the team
  installing our internal CLIs from our own repo" (a distributed
  `.tsuku-recipes/` directory), "this only works on glibc and our CI images are
  Alpine" (a libc split), and "installing this tool has to define a shell
  function the way nvm does" (an init fragment the recipe declares). Without it
  an agent hand-writes TOML from a half-remembered format and misses the parts
  with no obvious syntax: which phase a step runs in, aliases, libc coverage, the transforms
  that make a verify pattern match what the tool actually prints. Do NOT use it
  to prove a recipe installs or to read a failing sandbox run or CI diff
  (`tsuku-recipe-test`), to help someone install and configure tools on their
  own machine (`tsuku-user`), or to change tsuku's own Go code -- adding an
  action, a version provider, or a CLI flag is source work under `internal/`,
  which no skill covers and CLAUDE.md's Source Area table maps.
---

# Recipe Authoring

## Recipe Structure

Every recipe is a TOML file with four sections:

```toml
[metadata]        # Name, description, platform support
[version]         # How to resolve the latest version (often inferred)
[[steps]]         # Ordered installation actions
[verify]          # Post-install verification command
```

Optional sections: `[[resources]]` for extra downloads, `[[patches]]` for source patches.

## Actions

Actions are the building blocks of `[[steps]]`. Each step has an `action` field
and action-specific parameters.

### Download and Archive

| Action | Description |
|--------|-------------|
| `github_archive` | Download and extract a GitHub release asset |
| `github_file` | Download a single file from a GitHub release |
| `download` | Download from any URL with `{version}`, `{os}`, `{arch}` placeholders |
| `download_archive` | Download + extract + install binaries in one step |
| `fossil_archive` | Download from a Fossil SCM tarball endpoint |

### Ecosystem

| Action | Description |
|--------|-------------|
| `cargo_install` | Install a Rust crate via Cargo |
| `npm_install` | Install an npm package globally |
| `pipx_install` | Install a Python package in an isolated venv |
| `go_install` | Install a Go module |
| `gem_install` | Install a Ruby gem |
| `cpan_install` | Install a Perl distribution |
| `nix_install` | Install via Nix (Linux only) |

### Package Managers

| Action | Description |
|--------|-------------|
| `homebrew` | Download a Homebrew bottle (macOS and glibc Linux) |
| `apt_install` | Check for Debian/Ubuntu packages |
| `apk_install` | Check for Alpine packages |
| `dnf_install` | Check for Fedora/RHEL packages |
| `pacman_install` | Check for Arch packages |
| `zypper_install` | Check for openSUSE packages |
| `brew_install` | Check for system Homebrew packages (macOS) |
| `brew_cask` | Install macOS GUI apps via Homebrew Cask |

### Build Systems

| Action | Description |
|--------|-------------|
| `configure_make` | Autotools-style ./configure && make |
| `cmake_build` | CMake build |
| `meson_build` | Meson + Ninja build |
| `setup_build_env` | Configure PATH/CFLAGS/LDFLAGS from dependencies |

### File Operations and Shell

| Action | Description |
|--------|-------------|
| `extract` | Unpack an archive from the work dir; contained, so no entry can be written outside the destination |
| `install_binaries` | Copy binaries to install dir; register for PATH symlinking |
| `chmod` | Set file permissions |
| `set_rpath` | Modify ELF RPATH for library resolution (Linux) |
| `set_env` | Export environment variables into the user's shell via shell.d |
| `text_replace` | Find/replace in files |
| `install_shell_init` | Write shell init scripts to `share/shell.d/{target}@{version}.{shell}` |
| `install_completions` | Write completions to `share/completions/{shell}/{target}` |
| `install_program_files` | Copy a tool's own program files into its stable data dir `data/{tool}` |
| `homebrew_relocate` | Fix @@HOMEBREW_PREFIX@@ paths in bottles |

### Special

| Action | Description |
|--------|-------------|
| `app_bundle` | Install a macOS .app bundle from ZIP/DMG |
| `desktop_entry` | Add a Linux GUI app's launcher entry and icon |
| `run_command` | Execute a shell command |
| `require_system` | Validate a system dependency exists |
| `require_command` | Check that a command is in PATH |

See [references/action-reference.md](references/action-reference.md) for full
parameter tables and usage notes.

### Step Phases

Steps run in one of two phases. `install` is the default and does the work.
`post-install` runs after the tool has moved from its staging directory to
`$TSUKU_HOME/tools/{name}-{version}`, which is the only point where
`{install_dir}` names a path that survives the install.

```toml
[[steps]]
action = "install_shell_init"
phase = "post-install"
source_command = "{install_dir}/bin/mytool init {shell}"
target = "mytool"
```

An action can declare its own default when it cannot work in `install` —
`set_env` declares `post-install` — and `tsuku validate` rejects a step that
overrides such a declaration with a phase the action can't honor. Leave `phase`
off unless you need `post-install`.

See [Step Phases](references/action-reference.md#step-phases) for the resolution
order and which actions declare a default.

## Version Providers

The `[version]` section controls how tsuku resolves the latest version.
Most providers auto-detect from actions -- you can often omit `[version]` entirely.

| Source | Resolves From | Auto-Detects From |
|--------|---------------|-------------------|
| `github` | GitHub releases/tags | `github_archive`, `github_file` |
| `npm` | npm registry | `npm_install` |
| `pypi` | PyPI | `pipx_install` |
| `crates_io` | crates.io | `cargo_install` |
| `rubygems` | RubyGems.org | `gem_install` |
| `goproxy` | proxy.golang.org | `go_install` |
| `metacpan` | MetaCPAN | `cpan_install` |
| `homebrew` | Homebrew API | `homebrew` |
| `cask` | Homebrew Cask API | -- (set `cask` field) |
| `tap` | Third-party Homebrew tap | -- (set `tap` + `formula`) |
| `fossil` | Fossil VCS timeline | `fossil_archive` |
| `nixpkgs` | NixOS channels | -- |
| `go_toolchain` | go.dev/dl | -- |

When auto-detection works, skip the `[version]` section. Override with explicit
fields when the inferred source is wrong or you need `tag_prefix`, `github_repo`,
or other provider-specific config.

A recipe with neither a `[version]` section nor an action that implies a source has
no version. It installs as `dev`, and only while no step uses `{version}` or
`{version_tag}` and nobody names a version; otherwise the install stops. When a
recipe has a source and the lookup fails, the install stops with the reason and
never falls back to `dev`.

The `github` provider picks "latest" and range pins (`tool@1`, `tool@1.2`) from
published releases, not bare tags. It skips drafts and, when the repository
attaches assets to its releases, releases that have none, so a tag pushed before
its binaries are uploaded isn't chosen. A repository whose releases never carry
assets (the recipe downloads from a vendor site) counts every published release,
and one that only tags falls back to its tags. When the list of releases
can't be read, the lookup stops with the reason rather than using the tags. An
exact pin (`tool@1.2.3`, three parts or more) resolves to its tag directly,
whether or not a release exists.

## Platform Conditionals

Steps can target specific platforms with a `when` clause.

```toml
[[steps]]
action = "homebrew"
formula = "pcre2"
when = { os = ["linux"], libc = ["glibc"] }

[[steps]]
action = "configure_make"
source_dir = "pcre2-{version}"
when = { os = ["linux"], libc = ["musl"] }

[[steps]]
action = "homebrew"
formula = "pcre2"
when = { os = ["darwin"] }
```

Available `when` fields:

| Field | Values | Example |
|-------|--------|---------|
| `os` | `["linux"]`, `["darwin"]` | `when = { os = ["linux"] }` |
| `arch` | `"amd64"`, `"arm64"` | `when = { arch = "amd64" }` |
| `libc` | `["glibc"]`, `["musl"]` | `when = { libc = ["musl"] }` |
| `linux_family` | `"debian"`, `"rhel"`, `"alpine"`, `"arch"`, `"suse"` | `when = { linux_family = "debian" }` |
| `gpu` | `["nvidia"]`, `["amd"]`, `["intel"]`, `["none"]` | `when = { gpu = ["nvidia"] }` |
| `platform` | `["linux/amd64"]` | `when = { platform = ["linux/arm64"] }` |
| `package_manager` | `"brew"`, `"apt"`, `"dnf"` | `when = { package_manager = "apt" }` |

Multiple fields AND together. Empty `when` (or omitted) matches all platforms.

See [references/platform-reference.md](references/platform-reference.md) for the
libc decision tree and migration templates.

## Verification

Every tool recipe needs a `[verify]` section. Libraries are exempt.

**Version mode** (default) -- extracts and compares version:
```toml
[verify]
command = "trivy --version"
pattern = "{version}"
```

**Output mode** -- checks the command runs, no version comparison:
```toml
[verify]
command = "mytool --help"
mode = "output"
reason = "Tool prints no parseable version string"
```

**Format transforms** -- normalize extracted versions:

| Transform | Input | Output |
|-----------|-------|--------|
| `semver` | `1.2.3-beta` | `1.2.3` |
| `semver_full` | `v1.2.3-beta+build` | `1.2.3-beta+build` |
| `strip_v` | `v1.2.3` | `1.2.3` |
| `raw` | (as-is) | (as-is) |
| `calver` | `2024.01.15` | `2024.01.15` |

Set via `version_format` in `[verify]` or `[metadata]`.

Tools that exit non-zero on `--version`: set `exit_code` in `[verify]`.

See [references/verification-reference.md](references/verification-reference.md)
for the full decision flowchart and common patterns.

## Dependencies

Declare dependencies in `[metadata]`:

```toml
[metadata]
dependencies = ["openssl", "zlib"]          # needed at install time
runtime_dependencies = ["python-standalone"] # needed when tool runs
extra_dependencies = ["pkg-config"]          # extends auto-detected deps
```

Most ecosystem actions (cargo_install, npm_install, etc.) auto-detect their
toolchain dependency. Use `extra_dependencies` to add more without replacing
the implicit set.

See [references/dependencies-reference.md](references/dependencies-reference.md)
for library dependencies, build environment setup, and resolution order.

## Aliases

If a recipe's canonical name differs from the binary users actually invoke, declare an alias under `[metadata.satisfies]`:

```toml
[metadata.satisfies]
aliases = ["rg"]  # users type "tsuku install rg", gets ripgrep
```

This enables `tsuku install <alias>` to resolve transparently to the canonical recipe with no picker or error (single-satisfier path). The canonical recipe name is unchanged.

**When to add an alias:**
- The project name is long but the binary is short (`ripgrep` → `rg`, `neovim` → `nvim`)
- The recipe has a `-cli` suffix to disambiguate from a server/library, but users only type the bare command (`cilium-cli` → `cilium`)
- The upstream tarball or project name differs from what users type (`golang` → `go`)

**When not to add an alias:**
- The alias could match multiple recipes (use multi-satisfier instead)
- The alias is already the canonical name

## Distributed Recipes (.tsuku-recipes/)

Distribute recipes from any GitHub repo without contributing to the central registry.

**Setup:**
1. Create `.tsuku-recipes/` at your repo root
2. Add `recipe-name.toml` files (filename must match `metadata.name`)
3. Push to main or master branch

**Install syntax:**
```bash
tsuku install owner/repo              # single-recipe repo
tsuku install owner/repo:recipe       # named recipe from multi-recipe repo
tsuku install owner/repo@v1.0.0       # pinned version
tsuku install owner/repo:recipe@v1.0  # named recipe + version
```

First install from an unregistered source prompts for confirmation. Use
`tsuku registry add owner/repo` to pre-approve, or set `strict_registries = true`
in `$TSUKU_HOME/config.toml` to block unregistered sources entirely.

See [references/distributed-reference.md](references/distributed-reference.md)
for manifest.json, cache behavior, and the trust model.

## Bundled References

| File | When to Read |
|------|-------------|
| [action-reference.md](references/action-reference.md) | Looking up action parameters or platform constraints |
| [platform-reference.md](references/platform-reference.md) | Writing when clauses, handling glibc/musl splits |
| [verification-reference.md](references/verification-reference.md) | Choosing verification mode or format transforms |
| [dependencies-reference.md](references/dependencies-reference.md) | Declaring dependencies or building libraries |
| [distributed-reference.md](references/distributed-reference.md) | Publishing recipes from your own repo |
| [exemplar-recipes.md](references/exemplar-recipes.md) | Finding a starting-point recipe for your pattern |

## Additional Guides

Central registry contributors who have the full tsuku repo can find extended
guides in `docs/guides/`. External consumers who installed this plugin via
sparsePaths won't have access to that directory -- the bundled references
above cover the same material in condensed form.

| Guide | Topic |
|-------|-------|
| `docs/guides/GUIDE-actions-and-primitives.md` | Deep dive on action types and determinism |
| `docs/guides/GUIDE-hybrid-libc-recipes.md` | Full libc migration templates |
| `docs/guides/GUIDE-recipe-verification.md` | Verification troubleshooting |
| `docs/guides/GUIDE-library-dependencies.md` | Library auto-provisioning internals |
| `docs/guides/GUIDE-distributed-recipe-authoring.md` | Extended distributed authoring guide |

## Validation

Before submitting a recipe:

```bash
tsuku validate path/to/recipe.toml
tsuku validate --strict path/to/recipe.toml        # treats warnings as errors
tsuku validate --check-libc-coverage path/to/recipe.toml  # library libc coverage
```

For distributed recipes, test with sandbox mode:

```bash
tsuku install --recipe .tsuku-recipes/my-tool.toml --sandbox
```
