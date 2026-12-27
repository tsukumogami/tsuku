# System Dependencies Guide

This guide explains how tsuku handles system dependencies - packages that require installation via your system's package manager.

## What Are System Dependencies?

Some tools require system-level packages that tsuku cannot install directly because they need:

- Root/sudo privileges
- Kernel modules or drivers
- System service configuration
- Package manager integration (apt, brew, dnf, etc.)

**Examples of system dependencies:**
- Docker (requires kernel modules, system services)
- GPU drivers (requires kernel modules)
- Network tools that need raw socket access
- Tools that integrate with system services

## How Tsuku Handles System Dependencies

When you install a recipe that has system dependencies, tsuku:

1. Detects your platform (macOS, Ubuntu, Fedora, etc.)
2. Filters the relevant instructions for your system
3. Displays step-by-step instructions you can copy and run
4. Exits so you can complete the system setup
5. After you run the commands, you can retry the install

### Example Output

```
This recipe requires system dependencies for Ubuntu/Debian:

  1. sudo apt-get update && sudo apt-get install -y docker-ce docker-ce-cli containerd.io
  2. sudo usermod -aG docker $USER

After completing these steps, run the install command again.
```

## Using the --target-family Flag

By default, tsuku detects your Linux distribution family automatically. You can override this with the `--target-family` flag to see instructions for a different platform.

**Supported families:**
- `debian` - Ubuntu, Debian, Linux Mint, Pop!_OS
- `rhel` - Fedora, RHEL, CentOS, Rocky Linux, AlmaLinux
- `arch` - Arch Linux, Manjaro, EndeavourOS
- `alpine` - Alpine Linux
- `suse` - openSUSE, SLES

**Example: See instructions for Fedora while on Ubuntu:**

```bash
tsuku install docker --target-family rhel
```

**Example: See instructions for Alpine:**

```bash
tsuku install docker --target-family alpine
```

This is useful when:
- Testing recipes across distributions
- Writing documentation for multiple platforms
- Setting up tools in containers

## System Action Types

Recipes use different action types for different package managers and configurations:

### Package Installation

| Action | Package Manager | Platform |
|--------|-----------------|----------|
| `apt_install` | apt-get | Ubuntu/Debian |
| `dnf_install` | dnf | Fedora/RHEL |
| `pacman_install` | pacman | Arch Linux |
| `apk_install` | apk | Alpine |
| `zypper_install` | zypper | openSUSE |
| `brew_install` | Homebrew | macOS, Linux |
| `brew_cask` | Homebrew Cask | macOS |

### Repository Configuration

| Action | Description | Platform |
|--------|-------------|----------|
| `apt_repo` | Add APT repository | Ubuntu/Debian |
| `apt_ppa` | Add PPA repository | Ubuntu |
| `dnf_repo` | Add DNF repository | Fedora/RHEL |

### System Configuration

| Action | Description |
|--------|-------------|
| `group_add` | Add user to a group |
| `service_enable` | Enable a system service |
| `service_start` | Start a system service |

### Verification

| Action | Description |
|--------|-------------|
| `require_command` | Verify a command is available |
| `manual` | Manual installation instructions |

## Recipe Examples

### Docker Recipe (Simplified)

```toml
[metadata]
name = "docker"

# For Ubuntu/Debian - apt_repo needs explicit when clause
[[steps]]
action = "apt_repo"
params = { name = "docker", url = "https://download.docker.com/linux/ubuntu", key_url = "https://download.docker.com/linux/ubuntu/gpg" }
when = { linux_family = "debian" }

# Package manager actions have IMPLICIT platform constraints
# apt_install automatically applies to debian family - no when clause needed
[[steps]]
action = "apt_install"
params = { packages = ["docker-ce", "docker-ce-cli", "containerd.io"] }

# dnf_install automatically applies to rhel family - no when clause needed
[[steps]]
action = "dnf_install"
params = { packages = ["docker-ce", "docker-ce-cli", "containerd.io"] }

# brew_cask automatically applies to darwin - no when clause needed
[[steps]]
action = "brew_cask"
params = { cask = "docker" }

# Common configuration
[[steps]]
action = "group_add"
params = { group = "docker" }
when = { os = "linux" }

# Verification
[[steps]]
action = "require_command"
params = { command = "docker", message = "Docker should now be available" }
```

When you run `tsuku install docker` on Ubuntu, you'll see:

```
This recipe requires system dependencies for Ubuntu/Debian:

  1. Add Docker repository
  2. sudo apt-get update && sudo apt-get install -y docker-ce docker-ce-cli containerd.io
  3. sudo usermod -aG docker $USER

After installation, verify with:
  docker --version

After completing these steps, run the install command again.
```

## Quiet Mode

The `--quiet` flag suppresses system dependency instructions:

```bash
tsuku install docker --quiet
```

In quiet mode, tsuku only shows errors. This is useful for scripted installations where you've already handled system dependencies.

## Sandbox Testing with System Dependencies

When using `--sandbox` mode, tsuku automatically builds container images with system dependencies pre-installed. This allows you to test recipes that require system packages without modifying your host system.

### How It Works

1. tsuku extracts system dependency actions from the recipe (e.g., `apt_install`, `dnf_install`)
2. A container image is built with those packages installed
3. The recipe installation runs inside the container
4. Container images are cached based on their dependency fingerprint

### Example

```bash
# Test a recipe with apt dependencies in a Debian container
tsuku install cmake --sandbox

# Test on a specific Linux family
tsuku install cmake --sandbox --target-family rhel
```

### Multi-Family Testing

Use the `--target-family` flag to test recipes on different distribution families:

```bash
# Test on all supported families
for family in debian rhel arch alpine suse; do
  tsuku install cmake --sandbox --target-family $family
done
```

This is useful for:
- Validating recipes work across distributions
- CI/CD pipelines that test on multiple platforms
- Recipe authors testing cross-platform compatibility

### Ecosystem Toolchain Caching

When a recipe has InstallTime dependencies (like Rust for `cargo_build` or Node.js for `npm_install`), the sandbox pre-installs those toolchains as Docker image layers before running the recipe. These layers are cached by your container runtime.

On the first sandbox run that needs Rust 1.82.0 on debian, tsuku builds a "foundation image" containing the installed toolchain. Every subsequent sandbox run that needs the same Rust version on debian reuses that image instantly. You don't need to configure anything -- tsuku detects the dependencies from the recipe's plan and handles image generation automatically.

```bash
# First run: builds a foundation image with Rust (~2-3 minutes)
tsuku install cargo-nextest --sandbox

# Second run: finds cached foundation image, skips Rust installation
tsuku install b3sum --sandbox
```

This caching complements the system dependency image caching described above. System packages (apt, dnf, etc.) are cached in one image layer, and ecosystem toolchains (Rust, Node.js, Go, etc.) are cached on top of that. If neither the system packages nor the toolchain version changed, the sandbox starts with everything already installed.

Foundation images are stored locally by Docker or Podman. They're rebuilt automatically when a dependency version changes, and you can reclaim space with `docker system prune` if needed.

## Troubleshooting

### "Invalid target-family" Error

```
Error: invalid target-family "gentoo", must be one of: debian, rhel, arch, alpine, suse
```

You specified an unsupported family. Use one of the supported values listed above.

### Instructions Don't Match My Distribution

If the displayed instructions don't match your distribution:

1. Check which family your distribution belongs to
2. Use `--target-family` to specify the correct family
3. If your distribution isn't supported, report it as an issue

### Dependencies Already Installed

If you've already installed the system dependencies, simply run the install command again. Tsuku will continue with the non-system parts of the installation.

### Service Won't Start

If a service action fails:

1. Check system logs: `journalctl -xe`
2. Verify the package installed correctly
3. Some services require a reboot or re-login

## Related Documentation

- [Actions and Primitives Guide](GUIDE-actions-and-primitives.md) - Complete list of available actions
- [Library Dependencies Guide](GUIDE-library-dependencies.md) - How tsuku handles library dependencies
- [System Dependency Actions Design](DESIGN-system-dependency-actions.md) - Technical design document

## Summary

System dependencies are packages that require your system's package manager. Tsuku:

- Detects your platform automatically
- Shows platform-specific instructions
- Supports `--target-family` for overriding detection
- Respects `--quiet` to suppress output

After running the displayed commands, retry your installation.
