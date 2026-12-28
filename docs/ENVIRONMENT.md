# Environment Variables

This document describes the main environment variables you can set to configure tsuku.

## Core Configuration

### TSUKU_HOME

Base directory for all tsuku data.

- **Default:** `~/.tsuku`
- **Example:** `export TSUKU_HOME=/opt/tsuku`

When set, tsuku stores all data (installed tools, cached recipes, configuration) under this directory instead of `~/.tsuku`.

Directory structure:
```
$TSUKU_HOME/
├── tools/          # Installed tools
│   └── current/    # Symlinks to active versions
├── apps/           # Installed macOS applications (.app bundles)
├── libs/           # Shared libraries
├── recipes/        # Local recipe overrides
├── registry/       # Cached recipes from remote registry
└── config.toml     # User configuration
```

### TSUKU_API_TIMEOUT

Timeout for HTTP API requests to version providers (GitHub, PyPI, crates.io, etc.).

- **Default:** `30s`
- **Valid range:** `1s` to `10m`
- **Format:** Go duration string (e.g., `30s`, `1m`, `2m30s`)
- **Example:** `export TSUKU_API_TIMEOUT=60s`

If tsuku can't read the value, it prints a warning and uses the default. A value below `1s` or above `10m` also gives a warning, and tsuku uses that bound instead.

Whatever this is set to, tsuku gives GitHub and most other sources ten seconds to start their answer. After a 5xx or a timeout it asks most sources once more, unless the time set here has run out.

The time set here also covers a download from the recipe registry. After a 5xx, or a timeout before the file starts to arrive, tsuku asks the registry up to twice more. It stops trying 15 seconds after the first request, even if a further try is still running. If no try succeeds, tsuku asks only once for each further file until the registry answers again. When it gets no file, it uses an expired copy from its cache when that copy is recent enough. Recipe registries added with `tsuku registry add` are asked once.

### TSUKU_VERSION_CACHE_TTL

How long `tsuku versions` reuses a version list it has already fetched.

- **Default:** `1h`
- **Valid range:** `5m` to `168h` (7 days)
- **Format:** Go duration string (e.g., `30m`, `2h`, `24h`)
- **Example:** `export TSUKU_VERSION_CACHE_TTL=6h`

A list's expiry time is fixed when it's fetched, so a new value applies to lists fetched from then on. To skip the cache once, run `tsuku versions <tool> --refresh`.

If tsuku can't read the value, it prints a warning and uses the default. A value outside the range gives a warning, and tsuku uses the nearest bound.

### TSUKU_REGISTRY_URL

Override the URL for fetching recipes from the remote registry.

- **Default:** `https://raw.githubusercontent.com/tsukumogami/tsuku/main`
- **Example:** `export TSUKU_REGISTRY_URL=https://example.com/registry`

Useful for:
- Testing custom recipe repositories
- Using a mirror or fork of the official registry
- Air-gapped environments with a local registry

With a mirror or fork, set [`TSUKU_MANIFEST_URL`](#tsuku_manifest_url) as well.

### TSUKU_MANIFEST_URL

Override where `tsuku update-registry` gets the registry manifest (`recipes.json`): the list of all recipes, with the aliases and package names that lead to them.

- **Default:** `https://tsuku.dev/recipes.json`
- **Example:** `export TSUKU_MANIFEST_URL=https://example.com/registry/recipes.json`

`TSUKU_REGISTRY_URL` doesn't change this address when it points to a remote registry, so a mirror needs both variables.

When `TSUKU_REGISTRY_URL` is a local directory, tsuku reads `_site/recipes.json` inside it. If you set `TSUKU_MANIFEST_URL` too, it wins there as well, and it has to be a file path.

## Telemetry

Tsuku collects anonymous usage telemetry to help improve the tool. The [privacy policy](https://tsuku.dev/telemetry) describes what's sent when you install or update a tool, and how to opt out. To see the events themselves, set [`TSUKU_TELEMETRY_DEBUG`](#tsuku_telemetry_debug).

`tsuku config get telemetry` prints the setting saved in `config.toml`. The variables below can turn telemetry off whatever that setting says.

### TSUKU_NO_TELEMETRY

Disable telemetry collection.

- **Default:** (unset - telemetry enabled)
- **Example:** `export TSUKU_NO_TELEMETRY=1`

When set to any non-empty value, tsuku will not send any telemetry data. This takes precedence over the `telemetry` setting in `config.toml`.

### TSUKU_TELEMETRY

Alternative way to control telemetry.

- **Default:** (unset - telemetry enabled)
- **Example:** `export TSUKU_TELEMETRY=0`

Setting this to `0` or `false` disables telemetry. This is an alias for `TSUKU_NO_TELEMETRY` for users who prefer the `VARIABLE=0` convention.

### TSUKU_TELEMETRY_DEBUG

Enable telemetry debug mode.

- **Default:** (unset)
- **Example:** `export TSUKU_TELEMETRY_DEBUG=1`

When set, telemetry events are printed to stderr instead of being sent to the telemetry server. Useful for seeing what data would be collected without actually sending it.

## Recipe Cache

tsuku keeps the recipes it downloads in `$TSUKU_HOME/registry`. When you install a tool, the cache works with fixed values that no variable changes:

- A cached recipe is used for 24 hours. After that, tsuku asks the registry for a newer copy the next time it needs the recipe.
- If that request fails, tsuku uses the expired copy for up to 7 more days. It doesn't print a warning.
- When the cache grows past 80% of 50 MB, tsuku removes the least recently used recipes until it's down to 60%.

To get current recipes at any time, run `tsuku update-registry`.

The first two variables below change what the cache commands report or clean up. The last two have no effect.

### TSUKU_RECIPE_CACHE_TTL

The age at which tsuku's cache reports call a recipe stale.

- **Default:** `24h`
- **Valid range:** `5m` to `168h` (7 days)
- **Format:** Go duration string (e.g., `1h`, `24h`, `168h`)
- **Example:** `export TSUKU_RECIPE_CACHE_TTL=12h`

It's used in two places:

- `tsuku update-registry --dry-run` lists a recipe as "would refresh" once its copy is older than this.
- `tsuku cache info` counts a recipe as stale when it was last used longer ago than this.

It doesn't change when `tsuku install` refreshes a recipe. `tsuku update-registry` without `--dry-run` refreshes every cached recipe, whatever its age.

### TSUKU_RECIPE_CACHE_SIZE_LIMIT

The recipe cache size limit used by `tsuku cache info` and `tsuku cache cleanup`.

- **Default:** `50MB` (52428800 bytes)
- **Valid range:** `1MB` to `10GB`
- **Format:** Integer (bytes) or size string (e.g., `50MB`, `1GB`)
- **Example:** `export TSUKU_RECIPE_CACHE_SIZE_LIMIT=100MB`

`tsuku cache info` shows how much of the limit is in use. `tsuku cache cleanup --force-limit` applies it: when the cache is above 80% of the limit, it removes the least recently used recipes until the cache is down to 60%.

It doesn't change the 50 MB limit that applies when you install tools.

### TSUKU_RECIPE_CACHE_MAX_STALE

Setting this has no effect. When the registry can't be reached, tsuku uses an expired recipe for up to 7 days after it expired.

### TSUKU_RECIPE_CACHE_STALE_FALLBACK

Setting this has no effect. The fallback to an expired recipe is always on, so `false` doesn't turn it off. If you need current recipes, run `tsuku update-registry` first and check that it reports no errors.

## Local LLM Runtime

### TSUKU_LLM_IDLE_TIMEOUT

Idle timeout for the local LLM addon server. The server shuts itself down after this duration with no inference requests.

- **Default:** `5m`
- **Format:** Go duration string (e.g., `30s`, `5m`, `10m`)
- **Example:** `export TSUKU_LLM_IDLE_TIMEOUT=10s`

This overrides the `idle_timeout` setting in the `[llm]` section of `$TSUKU_HOME/config.toml`. Useful for testing (short timeouts for quick cleanup) and CI pipelines that need different timeout behavior without modifying config files.

The server starts on demand when local inference is needed and stays alive to serve subsequent requests. A longer timeout keeps the model loaded between multiple `tsuku create` calls. A shorter timeout frees resources sooner.

### TSUKU_LLM_MODEL

Override automatic model selection in the tsuku-llm addon.

- **Default:** (unset -- addon auto-selects based on GPU VRAM)
- **Example:** `export TSUKU_LLM_MODEL=qwen2.5-7b-instruct-q4_k_m`

This is read directly by the tsuku-llm addon binary, not by the Go CLI. The value must match a model name in the addon's built-in manifest.

### TSUKU_LLM_BACKEND

Override automatic backend detection in the tsuku-llm addon.

- **Default:** (unset -- addon auto-detects GPU type)
- **Valid values:** `cuda`, `metal`, `vulkan`
- **Example:** `export TSUKU_LLM_BACKEND=vulkan`

This is read directly by the tsuku-llm addon binary. Use this when automatic GPU detection selects the wrong backend (e.g., forcing Vulkan on a system with both CUDA and Vulkan support).

## Sandbox

When you run `tsuku install --sandbox`, the sandbox container gets a fixed set of environment variables that can't be overridden via `--env`:

| Variable | Value | Purpose |
|----------|-------|---------|
| `TSUKU_SANDBOX` | `1` | Signals to tsuku that it's running inside a sandbox container |
| `TSUKU_HOME` | `/home/tsuku/.tsuku` | Isolated tsuku home inside the container |
| `HOME` | `/home/tsuku` | Container user's home directory |
| `DEBIAN_FRONTEND` | `noninteractive` | Prevents apt prompts in Debian-based containers |
| `PATH` | (sandbox-specific) | Includes `$TSUKU_HOME/bin` and standard system paths |

If you pass `--env KEY=VALUE` where `KEY` matches one of these, the value is silently dropped. This protects the container environment from accidental misconfiguration.

`TSUKU_REGISTRY_URL` doesn't need `--env` passthrough because it's consumed on the host during plan generation, not inside the container. Set it in your shell environment before running the sandbox command.

### TSUKU_SANDBOX

Indicates that tsuku is running inside a sandbox container.

- **Default:** (unset outside sandbox)
- **Set by:** The sandbox runtime (not user-configurable)

This variable is set automatically inside sandbox containers. Recipes or scripts can check for it to detect sandbox mode. Don't set this manually outside of sandbox contexts.

## Updates

### TSUKU_NO_UPDATE_CHECK

Disable update checks and update notifications.

- **Default:** (unset)
- **Example:** `export TSUKU_NO_UPDATE_CHECK=1`

When set to `1`, tsuku won't check for updates in the background or show update notifications, whatever `updates.enabled` says. It doesn't stop tsuku from installing updates that an earlier check already found; to stop that, run `tsuku config set updates.auto_apply false`. If `TSUKU_AUTO_UPDATE=1` is set too, notifications are shown, except the summary of available updates, but the checks stay off.

### TSUKU_AUTO_UPDATE

Force update behavior in environments where it's normally suppressed.

- **Default:** (unset)
- **Example:** `export TSUKU_AUTO_UPDATE=1`

When set to `1`:

- tsuku shows update notifications even in CI, without a terminal, with `--quiet`, or with `TSUKU_NO_UPDATE_CHECK=1`. The summary of available updates (`N updates available`) isn't among them: tsuku shows it only when it doesn't install updates by itself, and this variable makes it install them.
- tsuku installs the updates it has found without asking, even in CI and even when `updates.auto_apply` is `false`.

It has no effect on update checks. They run in CI, without a terminal and with `--quiet` anyway, and `TSUKU_NO_UPDATE_CHECK=1` or `updates.enabled = false` still turns them off.

### TSUKU_UPDATE_CHECK_INTERVAL

How long tsuku waits between background update checks.

- **Default:** `24h`
- **Valid range:** `1h` to `720h` (30 days)
- **Format:** Go duration string (e.g., `12h`, `48h`)
- **Example:** `export TSUKU_UPDATE_CHECK_INTERVAL=48h`
- **Config alternative:** `tsuku config set updates.check_interval 48h`

The variable wins over the config setting. If tsuku can't read the value, it prints a warning and uses `24h`, even when the config sets another interval. A value outside the range gives a warning, and tsuku uses the nearest bound.

### TSUKU_NO_SELF_UPDATE

Stop tsuku from updating itself in the background.

- **Default:** (unset)
- **Example:** `export TSUKU_NO_SELF_UPDATE=1`
- **Config alternative:** `tsuku config set updates.self_update false`

Only the value `1` has an effect, and it wins over the config setting. Your tools still get their update checks, and you can still run `tsuku self-update` yourself. Background self-updates are also off when `CI` is `true`.

## Running Tools

### TSUKU_AUTO_INSTALL_MODE

What `tsuku run` does when the tool you ask for isn't installed. The command-not-found hook uses it too.

- **Default:** (unset - `auto_install_mode` from `config.toml`; without that, `auto` for a tool your `.tsuku.toml` declares and `confirm` for any other)
- **Valid values:** `suggest`, `confirm`, `auto` (lowercase)
- **Example:** `export TSUKU_AUTO_INSTALL_MODE=suggest`
- **Related flag:** `tsuku run --mode`

`suggest` prints the install command, `confirm` asks first, and `auto` installs without asking. The `--mode` flag wins over the variable, and the variable wins over the config setting.

`TSUKU_AUTO_INSTALL_MODE=auto` only counts when `config.toml` also says `auto_install_mode = "auto"`; otherwise tsuku uses `confirm`. Any value not listed above stops `tsuku run` with an error. [Shell Integration](guides/shell-integration.md#consent-mode-configuration) covers the modes in full.

### TSUKU_CEILING_PATHS

Extra directories where tsuku stops looking for a `.tsuku.toml`.

- **Default:** (unset - the search stops at `$HOME`, or at `/` when you start outside it)
- **Format:** Directories separated by colons
- **Example:** `export TSUKU_CEILING_PATHS="$HOME/vendor:/tmp"`

tsuku looks for `.tsuku.toml` in the working directory, then in each parent. It stops when it reaches a listed directory and doesn't read that directory's own `.tsuku.toml`. Directories below it are still read. `$HOME` is always a stopping point, whatever you list here. [Shell Integration](guides/shell-integration.md#config-discovery) has the details.

## Development and Debugging

### TSUKU_DEBUG

Enable verbose debug output.

- **Default:** (unset)
- **Example:** `export TSUKU_DEBUG=1`

When set, tsuku prints additional debug information during operations, such as:
- Output from package manager commands (go install, cargo install, etc.)
- Wrapper script generation details
- Other internal debugging information

### TSUKU_VERBOSE

Show informational log messages, such as the steps tsuku takes to look for a tool.

- **Default:** (unset)
- **Valid values:** `1`, `true`, `yes`, `on` (case-insensitive); any other value has no effect
- **Example:** `export TSUKU_VERBOSE=1`
- **Flag equivalent:** `--verbose`, `-v`

If you pass `--debug`, `--verbose` or `--quiet`, the flag sets the log level and `TSUKU_DEBUG`, `TSUKU_VERBOSE` and `TSUKU_QUIET` don't change it. If several of the variables are set, `TSUKU_DEBUG` wins over `TSUKU_VERBOSE`, and `TSUKU_VERBOSE` wins over `TSUKU_QUIET`.

### TSUKU_QUIET

Limit log messages to errors.

- **Default:** (unset - warnings and errors)
- **Valid values:** `1`, `true`, `yes`, `on` (case-insensitive); any other value has no effect
- **Example:** `export TSUKU_QUIET=1`
- **Related flag:** `--quiet`, `-q`

The flag does more than the variable: `-q` also hides some of tsuku's normal output, which `TSUKU_QUIET` leaves on. The progress and result lines of an install still appear with either. [`TSUKU_VERBOSE`](#tsuku_verbose) says which setting wins when several are set.

### GITHUB_TOKEN

GitHub personal access token for API requests.

- **Default:** (unset - anonymous requests)
- **Example:** `export GITHUB_TOKEN=ghp_xxxxxxxxxxxxxxxxxxxx`
- **Config alternative:** `tsuku config set secrets.github_token`

Tsuku checks the `GITHUB_TOKEN` environment variable first. If it isn't set, tsuku looks for `github_token` in the `[secrets]` section of `$TSUKU_HOME/config.toml`.

GitHub's API has rate limits:
- Anonymous: 60 requests/hour
- Authenticated: 5,000 requests/hour

If you're installing many tools or hitting rate limits, set a personal access token with no special permissions (public repo access only is sufficient).

To create a token:
1. Go to https://github.com/settings/tokens
2. Click "Generate new token (classic)"
3. Select no scopes (public repo access is default)
4. Copy the token and either set the environment variable or store it via `tsuku config set secrets.github_token`

### ANTHROPIC_API_KEY

Anthropic API key for Claude, used by LLM-powered recipe generation.

- **Default:** (unset)
- **Example:** `export ANTHROPIC_API_KEY=sk-ant-xxxxxxxxxxxxxxxxxxxx`
- **Config alternative:** `tsuku config set secrets.anthropic_api_key`

The environment variable is checked first. If unset, tsuku falls back to `anthropic_api_key` in the `[secrets]` section of `$TSUKU_HOME/config.toml`.

### GOOGLE_API_KEY / GEMINI_API_KEY

Google API key for Gemini, used by LLM-powered recipe generation.

- **Default:** (unset)
- **Example:** `export GOOGLE_API_KEY=AIza...`
- **Config alternative:** `tsuku config set secrets.google_api_key`

Tsuku checks `GOOGLE_API_KEY` first, then `GEMINI_API_KEY`. If neither is set, it falls back to `google_api_key` in the `[secrets]` section of `$TSUKU_HOME/config.toml`.

### TAVILY_API_KEY

Tavily search API key, used for web search during tool discovery.

- **Default:** (unset)
- **Example:** `export TAVILY_API_KEY=tvly-xxxxxxxxxxxxxxxxxxxx`
- **Config alternative:** `tsuku config set secrets.tavily_api_key`

The environment variable is checked first. If unset, tsuku falls back to `tavily_api_key` in the `[secrets]` section of `$TSUKU_HOME/config.toml`.

### BRAVE_API_KEY

Brave search API key, used as an alternative search provider during tool discovery.

- **Default:** (unset)
- **Example:** `export BRAVE_API_KEY=BSA...`
- **Config alternative:** `tsuku config set secrets.brave_api_key`

The environment variable is checked first. If unset, tsuku falls back to `brave_api_key` in the `[secrets]` section of `$TSUKU_HOME/config.toml`.

## Summary Table

| Variable | Default | Description |
|----------|---------|-------------|
| `TSUKU_HOME` | `~/.tsuku` | Base directory for tsuku data |
| `TSUKU_API_TIMEOUT` | `30s` | HTTP API request timeout |
| `TSUKU_VERSION_CACHE_TTL` | `1h` | How long `tsuku versions` reuses a fetched list |
| `TSUKU_REGISTRY_URL` | GitHub | Remote registry URL |
| `TSUKU_MANIFEST_URL` | tsuku.dev | Registry manifest used by `tsuku update-registry` |
| `TSUKU_RECIPE_CACHE_TTL` | `24h` | Age at which cache reports call a recipe stale; no effect on installs |
| `TSUKU_RECIPE_CACHE_SIZE_LIMIT` | `50MB` | Size limit for `tsuku cache info` and `tsuku cache cleanup`; no effect on installs |
| `TSUKU_RECIPE_CACHE_MAX_STALE` | (none) | No effect |
| `TSUKU_RECIPE_CACHE_STALE_FALLBACK` | (none) | No effect |
| `TSUKU_NO_TELEMETRY` | (unset) | Disable telemetry when set |
| `TSUKU_TELEMETRY` | (unset) | Disable telemetry when `0` or `false` |
| `TSUKU_TELEMETRY_DEBUG` | (unset) | Print telemetry to stderr |
| `TSUKU_LLM_IDLE_TIMEOUT` | `5m` | Local LLM addon server idle timeout |
| `TSUKU_LLM_MODEL` | (unset) | Override addon model selection |
| `TSUKU_LLM_BACKEND` | (unset) | Override addon backend detection |
| `TSUKU_NO_UPDATE_CHECK` | (unset) | Disable update checks and notifications when `1` |
| `TSUKU_AUTO_UPDATE` | (unset) | Show notifications and install found updates even where that's normally off, when `1` |
| `TSUKU_UPDATE_CHECK_INTERVAL` | `24h` | Time between background update checks |
| `TSUKU_NO_SELF_UPDATE` | (unset) | Stop tsuku updating itself in the background when `1` |
| `TSUKU_AUTO_INSTALL_MODE` | (unset) | What `tsuku run` does when a tool isn't installed |
| `TSUKU_CEILING_PATHS` | (unset) | Extra directories where the search for `.tsuku.toml` stops |
| `TSUKU_SANDBOX` | (unset) | Set inside sandbox containers to indicate sandbox mode |
| `TSUKU_DEBUG` | (unset) | Enable verbose debug output |
| `TSUKU_VERBOSE` | (unset) | Show informational log messages |
| `TSUKU_QUIET` | (unset) | Limit log messages to errors |
| `GITHUB_TOKEN` | (unset) | GitHub API token |
| `ANTHROPIC_API_KEY` | (unset) | Anthropic API key for Claude |
| `GOOGLE_API_KEY` / `GEMINI_API_KEY` | (unset) | Google API key for Gemini |
| `TAVILY_API_KEY` | (unset) | Tavily search API key |
| `BRAVE_API_KEY` | (unset) | Brave search API key |
