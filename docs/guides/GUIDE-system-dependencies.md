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

Tsuku doesn't check first whether the packages are already there. See [Dependencies Already Installed](#dependencies-already-installed) for what to do after you've run the commands.

Library recipes, such as `vulkan-loader`, work differently: tsuku doesn't print instructions. On Linux it checks the packages, and the install fails with an error if one is missing.

### Example Output

On Ubuntu, `tsuku install tmux` prints:

```
This recipe requires system dependencies for Ubuntu/Debian:

  1. sudo apt-get install -y tmux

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

This isn't a dry run. If no system step in the recipe matches the family you name, tsuku starts a real install for your own machine. That's common with Alpine: only name `alpine` when you're on Alpine, and don't name another family there. Library recipes, such as `vulkan-loader`, never show instructions, so the flag doesn't stop their install either.

To see the package names for any family without installing anything, use `tsuku info`. The list includes packages that the tool's dependencies need:

```bash
tsuku info --deps-only --system --family alpine tmux
```

**Example: See instructions for Fedora while on Ubuntu:**

```bash
tsuku install tmux --target-family rhel
```

**Example: See instructions for Arch Linux:**

```bash
tsuku install tmux --target-family arch
```

The flag is useful when:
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

### NVIDIA Driver Recipe (Simplified)

```toml
[metadata]
name = "nvidia-driver"
description = "NVIDIA GPU kernel driver"
supported_os = ["linux"]

# Package manager actions have IMPLICIT platform constraints
# apt_install automatically applies to debian family - no when clause needed
[[steps]]
action = "apt_install"
packages = ["nvidia-driver"]

# dnf_install automatically applies to rhel family - no when clause needed
[[steps]]
action = "dnf_install"
packages = ["akmod-nvidia"]

# pacman_install automatically applies to arch family - no when clause needed
[[steps]]
action = "pacman_install"
packages = ["nvidia"]

# Check that the driver's command is there
[[steps]]
action = "require_command"
command = "nvidia-smi"

[verify]
command = "nvidia-smi --query-gpu=driver_version --format=csv,noheader"
mode = "output"
pattern = "."
reason = "The system package manager decides the driver version"
```

When you run `tsuku install nvidia-driver` on Ubuntu, you'll see:

```
This recipe requires system dependencies for Ubuntu/Debian:

  1. sudo apt-get install -y nvidia-driver

After installation, verify with:
  Requires: nvidia-smi

After completing these steps, run the install command again.
```

## Quiet Mode

The `--quiet` flag suppresses system dependency instructions, and tsuku goes on with the install instead of stopping. Progress, warnings and the result still appear.

Don't use it for a recipe that only installs system packages on your machine, such as `tmux` on Linux. There's nothing left for tsuku to install, and the attempt can leave a broken `tmux` command that hides the working one.

For other recipes, it's useful in scripts where you've already installed the system packages:

```bash
tsuku install <tool> --quiet
```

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

For a tool, `tsuku install` prints the instructions every time, even when the packages are installed. What to do next depends on whether the tool works now:

- If it does, you're done. That's the case for recipes that only install or check system packages, such as `tmux` on Linux and `nvidia-driver`. Don't run the install again with `--quiet`.
- If the tool still isn't there, the recipe has more steps. Run `tsuku install <tool> --quiet` to go on with the install. On Linux, tsuku then checks the packages itself, and the install fails with an error if one is missing.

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

After running the displayed commands, see [Dependencies Already Installed](#dependencies-already-installed).
