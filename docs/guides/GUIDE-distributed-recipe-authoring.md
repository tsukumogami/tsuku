# Distributed Recipe Authoring Guide

This guide is for tool authors and organizations who want to host tsuku recipes in their own GitHub repositories.

## Setup

Create a `.tsuku-recipes/` directory at the root of your GitHub repository. That's it. No manifest file, no registration step, no special configuration.

```
my-repo/
├── .tsuku-recipes/
│   ├── my-tool.toml
│   └── my-other-tool.toml
├── src/
│   └── ...
└── README.md
```

Users can install your recipes with:

```bash
tsuku install your-org/my-repo:my-tool
```

## Recipe Format

Distributed recipes use exactly the same TOML format as the central registry. Everything that works in a central registry recipe works in a distributed one: actions, version providers, dependencies, verification, platform filtering.

Here's a minimal example:

```toml
[metadata]
name = "my-tool"
description = "A useful development tool"
homepage = "https://github.com/your-org/my-tool"

[version_provider]
type = "github"
owner = "your-org"
repo = "my-tool"

[[steps]]
action = "download"
url = "https://github.com/your-org/my-tool/releases/download/v{version}/my-tool-{os}-{arch}.tar.gz"

[[steps]]
action = "extract"

[[steps]]
action = "install_binaries"
binaries = ["my-tool"]

[verification]
command = "my-tool --version"
pattern = "my-tool {version}"
version_format = "strip_v"
```

See the [Actions and Primitives Guide](GUIDE-actions-and-primitives.md) for the full list of available actions and fields.

## Install Notices

A recipe can carry a notice: text tsuku prints after it installs the tool, for something the person has to know about the install they just got. Put it in a `[metadata.notice]` table:

```toml
[metadata.notice]
text = """
On Ubuntu with unprivileged user namespaces restricted, my-tool runs without
its sandbox. Install the .deb from the releases page for the sandboxed build.
"""
when = { os = ["linux"] }
```

`text` is required and can't be empty or only whitespace; `tsuku validate` rejects it otherwise. `when` is optional and takes the same conditions as a step's `when` clause (`os`, `platform`, `arch`, `linux_family`, `libc`, `gpu`), matched against the machine running the install. Without `when`, the notice is shown on every platform. `package_manager` isn't accepted here.

tsuku prints the notice under a `Notice from <tool>:` heading as the last block of output, after the PATH hint and any other warnings. It prints it:

- only after an install that succeeded, and only on a platform `when` matches
- only for the tool named on the command line, never for its dependencies
- with `-y`/`--yes` too

It doesn't print it under `-q`/`--quiet`, when the install fails, or when the tool is already installed and nothing was installed. When several tools are named and a later one fails, the notices of the tools that did install are printed before the error.

The text is printed as written. Placeholders such as `{version}` are not expanded, and control characters other than newline and tab (escape sequences, carriage returns, DEL and the C1 range) are removed, so a notice can't rewrite the terminal. Blank lines at the start and end of the text are dropped, so a `"""` block needs no special care.

## Naming Conventions

Recipe filenames should use kebab-case and match the recipe's `metadata.name` field:

| Filename | `metadata.name` |
|----------|-----------------|
| `deploy-cli.toml` | `deploy-cli` |
| `my-tool.toml` | `my-tool` |

Mismatches between filename and `metadata.name` will confuse users. tsuku uses the filename for discovery and the `metadata.name` for installation state.

## Single-Recipe Repositories

If your repository contains just one recipe, users can skip the `:recipe` qualifier:

```bash
# These are equivalent when the repo has one recipe
tsuku install your-org/my-tool:my-tool
tsuku install your-org/my-tool
```

This works well for tool authors who ship a recipe alongside their source code.

## Multiple Recipes

A single repository can host any number of recipes. This makes sense for organizations with several internal tools:

```
.tsuku-recipes/
├── deploy-cli.toml
├── config-validator.toml
└── log-viewer.toml
```

Users install specific tools by name:

```bash
tsuku install your-org/internal-tools:deploy-cli
tsuku install your-org/internal-tools:config-validator
```

## How Caching Works

When a user installs one of your recipes, tsuku fetches the list of files in your `.tsuku-recipes/` directory and the recipe itself, and caches both locally. Each copy is used for one hour. That hour is fixed; `TSUKU_RECIPE_CACHE_TTL` doesn't change it.

Cache refresh happens:
- When tsuku needs the list or a recipe and its copy is more than an hour old
- For the list only, when the user runs `tsuku update-registry`. A recipe that's already cached is still used until its hour is up

You don't need to do anything special to support caching. Just keep your `.tsuku-recipes/` directory up to date, and users will pick up your changes within about an hour.

## Testing Your Recipes

Before publishing, test your recipes locally:

```bash
# Validate the recipe file
tsuku validate .tsuku-recipes/my-tool.toml

# Strict validation checks verification best practices
tsuku validate --strict .tsuku-recipes/my-tool.toml

# Test installation in a sandbox
tsuku install --recipe .tsuku-recipes/my-tool.toml --sandbox
```

Sandbox testing runs the installation in an isolated container. See the README's sandbox testing section for details.

## Telling Users About Your Recipes

Add installation instructions to your project's README:

```markdown
## Install with tsuku

```bash
tsuku install your-org/my-tool
```

Don't have tsuku? Install it first:

```bash
curl -fsSL https://get.tsuku.dev/now | bash
```
```

If users install from your repo frequently, suggest they add it as a trusted registry:

```bash
tsuku registry add your-org/my-tool
```

This skips the first-install confirmation prompt on future installs.

## Claude Code Integration

If you use Claude Code (or another AI coding agent), the tsuku-recipes plugin provides contextual guidance for recipe authoring and testing.

Add this to your project's `.claude/settings.json` to install the plugin:

```json
{
  "enabledPlugins": {
    "tsuku-recipes@tsuku": true
  },
  "extraKnownMarketplaces": {
    "tsuku": {
      "source": {
        "source": "github",
        "repo": "tsukumogami/tsuku",
        "sparsePaths": [".claude-plugin", "plugins/tsuku-recipes"]
      }
    }
  }
}
```

This gives Claude Code two skills:

- **recipe-author** -- reach for it when you're deciding how a tool gets installed and writing that down: which actions fetch or build it, how versions resolve, which steps run on which platforms, what verification proves it worked. It fires on requests that never say "recipe", like "tsuku can't install our internal CLI yet" or "users type `nvim`, not `neovim`". It ships its reference files, so the agent doesn't need the tsuku repo.
- **recipe-test** -- reach for it when you're proving a recipe you're working on actually installs, across linux families and macOS, or working out why it doesn't. It covers validate, eval, sandbox runs, and golden plans, plus the failure symptoms that name none of those, like a tool that installs on Debian and blows up on Alpine.

The `autoUpdate` field is intentionally omitted. This means Claude Code won't pull plugin updates automatically -- you control when updates happen by re-fetching the plugin on your own schedule.
