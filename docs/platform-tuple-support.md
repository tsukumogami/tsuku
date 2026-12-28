# Installation Instructions per Platform

Some tools have to come from the system's package manager or a vendor's installer. A recipe can carry separate instructions for each operating system, Linux family or architecture, and tsuku shows only the ones for the user's machine.

Recipes used to do this with an `install_guide` table on `require_system`. That parameter was removed: `tsuku validate` rejects a recipe that has it. Write one step per platform instead.

## Writing the Steps

Use the step type that matches how the tool is installed:

- **Package managers**: `apt_install`, `dnf_install`, `pacman_install`, `apk_install`, `zypper_install`, `brew_install`, `brew_cask`. Each one already applies only to its own platform, so it needs no `when` clause for that.
- **Anything else**: `manual`, with the instruction in `text`. It applies everywhere unless a `when` clause limits it.

Add a `when` clause with platform tuples (`os/arch`) where the architecture matters. End with `require_command`, which checks that the command is there:

```toml
[metadata]
name = "mytool"
description = "Example tool installed by the system package manager"

[[steps]]
action = "brew_cask"
packages = ["mytool"]
when = { platform = ["darwin/arm64"] }

[[steps]]
action = "manual"
text = "Download the Intel build from https://example.com/mytool"
when = { platform = ["darwin/amd64"] }

[[steps]]
action = "apt_install"
packages = ["mytool"]

[[steps]]
action = "dnf_install"
packages = ["mytool"]

[[steps]]
action = "require_command"
command = "mytool"

[verify]
command = "mytool --version"
mode = "output"
pattern = "."
reason = "The system package manager decides the version"
```

What each platform gets from the package and `manual` steps:

| Platform | Step |
|----------|------|
| `darwin/arm64` | `brew_cask` |
| `darwin/amd64` | `manual` |
| Linux, Debian family | `apt_install` |
| Linux, RHEL family | `dnf_install` |

## No Fallback

`install_guide` looked for the most specific entry and fell back to a general one. Steps don't work that way: tsuku shows every step that matches. Two consequences:

- A `manual` step without a `when` clause appears on every platform, beside the specific steps, not in place of them.
- A platform that no step names gets no installation instruction. In the example, that's Arch Linux, Alpine and openSUSE.

## Moving a Recipe off install_guide

| `install_guide` key | Replacement |
|---------------------|-------------|
| `darwin` | `brew_install` or `brew_cask` |
| `linux` | One package manager step for each Linux family you support |
| `"darwin/arm64"` | A step with `when = { platform = ["darwin/arm64"] }` |
| `fallback` | A `manual` step, with a `when` clause if some platforms have their own step |

Then run `tsuku validate <recipe>`.

## Related

- [When Clause Usage](when-clause-usage.md) - Every way to match a platform
- [System Dependencies Guide](guides/GUIDE-system-dependencies.md) - What users see
- [Actions and Primitives Guide](guides/GUIDE-actions-and-primitives.md) - All system dependency actions
