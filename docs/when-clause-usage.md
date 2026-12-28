# When Clause Usage

Step-level `when` clauses allow conditional execution of recipe steps based on platform (OS/architecture) and runtime conditions.

## Syntax

When clauses use inline TOML syntax:

```toml
[[steps]]
action = "some_action"
when = { platform = ["darwin/arm64", "linux/amd64"] }
```

## Supported Conditions

### Platform Tuples

Execute on specific OS/architecture combinations:

```toml
[[steps]]
action = "apply_patch"
file = "fix-arm.patch"
when = { platform = ["darwin/arm64"] }
# Executes only on Apple Silicon Macs
```

```toml
[[steps]]
action = "run_command"
command = "./configure --enable-optimizations"
when = { platform = ["linux/amd64", "linux/arm64"] }
# Executes on Linux (both amd64 and arm64)
```

### OS Arrays

Execute on any architecture of specified operating systems:

```toml
[[steps]]
action = "homebrew"
formula = "gcc"
when = { os = ["linux"] }
# Executes on Linux (any architecture)
```

```toml
[[steps]]
action = "run_command"
command = "brew install deps"
when = { os = ["darwin"] }
# Executes on macOS (Intel or ARM)
```

### Libc Filter

Execute based on C library implementation (Linux only):

```toml
[[steps]]
action = "homebrew"
formula = "zlib"
when = { os = ["linux"], libc = ["glibc"] }
# Executes only on glibc-based Linux (Debian, Fedora, Arch, SUSE)

[[steps]]
action = "apk_install"
packages = ["zlib-dev"]
when = { os = ["linux"], libc = ["musl"] }
# Executes only on musl-based Linux (Alpine)
```

Valid values: `glibc`, `musl`

The `libc` filter is only valid when `os` includes `"linux"` or is omitted.

### Package Manager

Execute only when a specific package manager is available:

```toml
[[steps]]
action = "run_command"
command = "apt-get update"
when = { package_manager = "apt" }
# Executes only if apt is available
```

## Matching Semantics

### OR Logic Within Arrays

Multiple values in `platform` or `os` arrays are ORed together:

```toml
when = { platform = ["darwin/arm64", "linux/amd64"] }
# Matches: darwin/arm64 OR linux/amd64
```

```toml
when = { os = ["darwin", "linux"] }
# Matches: darwin (any arch) OR linux (any arch)
```

### Additive Matching Between Steps

All steps whose when clauses match the current platform will execute:

```toml
[[steps]]
action = "step1"
when = { os = ["linux"] }

[[steps]]
action = "step2"
when = { platform = ["linux/amd64"] }
```

On `linux/amd64`, **both steps execute** (additive semantics).

This follows precedents from Cargo and Homebrew.

### Empty Clause Matches All

Steps without a when clause (or with an empty clause) execute on all platforms:

```toml
[[steps]]
action = "download_archive"
# Executes on all platforms
```

## Mutual Exclusivity

The `platform` and `os` fields cannot coexist in the same when clause:

```toml
# INVALID - will cause validation error
when = { platform = ["darwin/arm64"], os = ["linux"] }
```

Choose one:
- Use `platform` for precise control
- Use `os` for any-architecture matching

## Validation

When clauses are validated at recipe load time:

1. **Platform tuple format**: Must use `os/arch` format with a slash
   ```toml
   when = { platform = ["darwin"] }  # ERROR: missing arch
   when = { platform = ["darwin/arm64"] }  # OK
   ```

2. **Supported platforms**: All platform tuples must exist in recipe's `GetSupportedPlatforms()`
   ```toml
   [metadata]
   supported_os = ["linux"]

   [[steps]]
   when = { platform = ["darwin/arm64"] }  # ERROR: darwin not supported
   ```

3. **Supported OS**: All OS values must exist in recipe's supported OS set
   ```toml
   [metadata]
   supported_os = ["linux"]

   [[steps]]
   when = { os = ["darwin"] }  # ERROR: darwin not supported
   ```

## Examples

### Linux-Only Step

```toml
[[steps]]
action = "link_dependencies"
library = "gcc-libs"
when = { os = ["linux"] }
```

### Apple Silicon Optimization

```toml
[[steps]]
action = "apply_patch"
file = "m1-optimizations.patch"
when = { platform = ["darwin/arm64"] }
```

### Multiple Platform-Specific Builds

```toml
[[steps]]
action = "run_command"
command = "./configure --enable-optimizations --with-universal-archs=universal2"
when = { platform = ["darwin/arm64", "darwin/amd64"] }

[[steps]]
action = "run_command"
command = "./configure --enable-optimizations"
when = { platform = ["linux/amd64", "linux/arm64"] }
```

### Migration from Old Syntax

**Old (table syntax):**
```toml
[[steps]]
action = "homebrew"
[steps.when]
os = "linux"
```

**New (inline syntax):**
```toml
[[steps]]
action = "homebrew"
when = { os = ["linux"] }
```

Note: OS values are now arrays to support multiple values.

## Platform Tuple Format

Platform tuples use the `os/arch` format:

- **Supported OS**: `linux`, `darwin`
- **Supported arch**: `amd64`, `arm64`

Valid tuples:
- `linux/amd64`
- `linux/arm64`
- `darwin/amd64`
- `darwin/arm64`

## Instructions for One Platform

`when` also decides which system dependency instructions tsuku shows, through steps such as `apt_install`, `brew_cask` or `manual`. It replaces the `install_guide` parameter of `require_system`, which tsuku no longer accepts. `when` has no fallback: tsuku shows every step that matches the platform and skips the rest. See [Installation Instructions per Platform](platform-tuple-support.md).

## See Also

- [Hybrid Libc Recipes Guide](guides/GUIDE-hybrid-libc-recipes.md) - How to write recipes for glibc and musl
- [Installation Instructions per Platform](platform-tuple-support.md)
- [Design: When Clause Platform Tuples](designs/current/DESIGN-when-clause-platform-tuples.md)
