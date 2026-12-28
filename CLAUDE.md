# tsuku

Public monorepo for the tsuku package manager. Contains the CLI, recipe registry, marketing website, and telemetry service.

## Monorepo Structure

```
tsuku/
├── cmd/tsuku/           # CLI entry point
├── internal/            # CLI internal packages
├── recipes/             # Recipe registry
├── website/             # Marketing site (tsuku.dev)
├── telemetry/           # Telemetry worker
├── testdata/            # Test fixtures
└── .github/workflows/   # CI/CD pipelines
```

## Components

| Component | Description | Tech Stack |
|-----------|-------------|------------|
| CLI (root) | Package manager binary | Go |
| recipes/ | TOML recipe definitions | TOML, validation CI |
| website/ | tsuku.dev marketing site | Static HTML, Cloudflare Pages |
| telemetry/ | Usage analytics worker | TypeScript, Cloudflare Workers |

## Build, Test, Lint

```bash
# Build
go build -o tsuku ./cmd/tsuku

# Test
go test ./...

# Install locally
go install ./cmd/tsuku

# Lint
go vet ./...
golangci-lint run --timeout=5m ./...
```

## CLI Commands

| Command | Description |
|---------|-------------|
| `tsuku install <tool>` | Install a tool |
| `tsuku remove <tool>` | Remove a tool |
| `tsuku list` | List installed tools |
| `tsuku update <tool>` | Update tool to latest version |
| `tsuku recipes` | List available recipes |
| `tsuku search <query>` | Search for tools |
| `tsuku info <tool>` | Get information about a tool |
| `tsuku versions <tool>` | List available versions for a tool |
| `tsuku verify <tool>` | Verify tool installation |
| `tsuku outdated` | Check for outdated tools |
| `tsuku update-registry` | Refresh recipe cache |

## Key Internal Packages

| Package | Description |
|---------|-------------|
| actions/ | Action executors: build systems, compilers, package managers, archives, patching, binary install |
| autoinstall/ | Install-then-exec flow for `tsuku run`; consent mode, binary index lookup |
| config/ | Core configuration management (`$TSUKU_HOME` paths) |
| containerimages/ | Linux family to container image mapping (embedded at build time) |
| distributed/ | Distributed recipe discovery, GitHub API, caching, registry management |
| executor/ | Plan generation, step resolution, dependency expansion, plan execution |
| hook/ | Shell hook install/uninstall/status for bash/zsh/fish |
| index/ | Binary-to-recipe reverse lookup via SQLite (binary-index.db) |
| install/ | Tool installation orchestration, state management, version pinning |
| notices/ | User notification system (update availability, failures) |
| platform/ | OS/arch/libc detection, target resolution |
| project/ | `.tsuku.toml` parsing, parent directory walk, tool requirements |
| recipe/ | Recipe TOML types, loader, validator, embedded recipes |
| registry/ | Recipe registry caching, update, provider chain |
| sandbox/ | Containerized installation testing, family mapping |
| search/ | Tool and recipe search |
| secrets/ | API key resolution via env vars or config.toml `[secrets]` |
| shellenv/ | Per-directory PATH activation, init cache, doctor checks |
| telemetry/ | Usage analytics events and client |
| updates/ | Background update checks, auto-apply, self-update, throttle, GC |
| userconfig/ | User config.toml management (`tsuku config` command) |
| validate/ | Recipe validation, pre-download, golden file support |
| verify/ | Tool verification, library integrity, soname extraction |
| version/ | Version resolution, providers, factory, pin semantics |

## Development

### Development Build

`make build` builds a `tsuku` binary that keeps its data in `.tsuku-dev` in the current directory unless `TSUKU_HOME` is set. That default is a relative path, and links to the tools it installs break. Set `TSUKU_HOME` to an absolute path before you install anything:

```bash
make build
export TSUKU_HOME="$PWD/.tsuku-dev"

# Install a tool in a clean container (needs Docker or Podman)
./tsuku install gh --sandbox
```

### Integration Tests

```bash
# Build tsuku first
make build

# Keep its data apart from your own installation
export TSUKU_HOME="$PWD/.tsuku-dev"

# Put the tools this build installs on PATH
eval "$(./tsuku shellenv)"

# Run integration test
./tsuku install gh
gh --version
```

## Release Process

Releases are cut with `/shirabe:release`, which settles the version and the
notes, writes them to a draft release, and dispatches the Prepare Release
workflow (`release-prepare.yml`). Don't push a version tag by hand.

1. Prepare Release stamps the version, tags it with the draft's notes, bumps
   main to the next dev version and pushes the branch and the tag.
2. The tag starts `release.yml`, which builds the binaries with GoReleaser
   and uploads them to the draft.
3. `release-finalize.yml` publishes the draft once the build has attached its binaries.

## Conventions

- All Go code must pass `gofmt` formatting
- Linting uses `golangci-lint` (see `.golangci.yaml`)
- CI runs tests and linting on every PR
- Component-specific context is in subdirectory CLAUDE.local.md files

### Use `$TSUKU_HOME` in documentation

When referring to the tsuku installation directory in code comments or documentation, use `$TSUKU_HOME` rather than the literal `~/.tsuku`. While `~/.tsuku` is the default, users can customize the location via the `$TSUKU_HOME` environment variable. Using the variable name keeps documentation accurate for all configurations.

This applies to code comments, design documents, README and other documentation, and error messages that reference paths.

## Plugin Maintenance

Skills in `plugins/` guide agents through recipe authoring, testing, and end-user workflows. They drift silently when tsuku internals change without a corresponding skill update.

The three split on whose problem it is, not on which command shows up in the request:

| Skill | Path | Scope |
|-------|------|-------|
| tsuku-recipe-author | plugins/tsuku-recipes/skills/recipe-author/ | Deciding how a tool gets installed and writing it down -- actions, version providers, when clauses, aliases, distributed recipes |
| tsuku-recipe-test | plugins/tsuku-recipes/skills/recipe-test/ | Proving a recipe under development installs across platforms, and diagnosing why it doesn't |
| tsuku-user | plugins/tsuku-user/skills/tsuku-user/ | Someone using tsuku on their own machine or repo hitting something wrong, surprising, or needing configuration |

Changing tsuku's own Go code is none of them -- no skill covers `internal/` or `cmd/`. The table below is the map for that work, and it reads in the other direction: it says which skill's documentation a source change obliges you to refresh.

**After completing any source change in the areas below, assess the relevant skills:**

1. **Broken contracts** -- read the diff and each affected skill's SKILL.md plus reference files: does anything documented no longer match the code?
2. **New surface** -- does this change add behavior that no skill mentions? If so, update the relevant skill in the same PR.

| Source Area | What to check | Relevant Skill |
|-------------|---------------|----------------|
| internal/actions/ -- action names, params, `Dependencies()` | New or renamed actions, changed parameters | tsuku-recipe-author |
| internal/version/ -- provider types, source values | New version providers, changed resolution logic | tsuku-recipe-author |
| internal/recipe/ -- TOML structure, when clauses, validation | Changed recipe fields, new clause types | tsuku-recipe-author |
| internal/executor/ -- plan generation, decomposition | Changed step ordering, new decomposition rules | tsuku-recipe-test |
| cmd/tsuku/validate.go -- validation rules, exit codes | New validation checks, changed exit semantics | tsuku-recipe-test |
| cmd/tsuku/ -- CLI commands, flags, exit codes | New commands, changed flags or output format | tsuku-user |
| internal/project/ -- .tsuku.toml parsing, pin resolution | Changed config fields, new pin levels | tsuku-user |
| internal/shellenv/ -- shell integration, doctor checks | Changed PATH setup, new doctor diagnostics | tsuku-user |
| internal/userconfig/ -- config.toml structure | New settings, changed defaults | tsuku-user |
| internal/updates/ -- background checks, auto-apply, self-update | Changed update behavior, new env overrides | tsuku-user |
