# Environment Variables

This document describes all environment variables recognized by tsuku.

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

If the value is invalid, too low, or too high, a warning is printed and the appropriate bound is used.

### TSUKU_REGISTRY_URL

Override the URL for fetching recipes from the remote registry.

- **Default:** `https://raw.githubusercontent.com/tsukumogami/tsuku/main/internal/recipe`
- **Example:** `export TSUKU_REGISTRY_URL=https://example.com/registry`

Useful for:
- Testing custom recipe repositories
- Using a mirror or fork of the official registry
- Air-gapped environments with a local registry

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

These variables control the behavior of the recipe cache, which stores downloaded recipes locally to reduce network requests and provide offline capabilities.

### TSUKU_RECIPE_CACHE_TTL

Time duration until a cached recipe is considered stale and needs refresh.

- **Default:** `24h`
- **Valid range:** `5m` to `168h` (7 days)
- **Format:** Go duration string (e.g., `1h`, `24h`, `168h`)
- **Example:** `export TSUKU_RECIPE_CACHE_TTL=12h`

After this duration, tsuku will attempt to refresh the recipe from the registry on next access. If the refresh fails, stale-if-error fallback may serve the cached version.

### TSUKU_RECIPE_CACHE_SIZE_LIMIT

Maximum total size of the recipe cache before LRU eviction is triggered.

- **Default:** `50MB` (52428800 bytes)
- **Valid range:** `1MB` to `1GB`
- **Format:** Integer (bytes) or size string (e.g., `50MB`, `100MB`)
- **Example:** `export TSUKU_RECIPE_CACHE_SIZE_LIMIT=100MB`

When the cache exceeds 80% of this limit, least-recently-used entries are evicted until the cache is below 60%.

### TSUKU_RECIPE_CACHE_MAX_STALE

Maximum age for a cached recipe to be used as a stale-if-error fallback when the registry is unavailable.

- **Default:** `168h` (7 days)
- **Valid range:** `1h` to `720h` (30 days)
- **Format:** Go duration string (e.g., `24h`, `168h`)
- **Example:** `export TSUKU_RECIPE_CACHE_MAX_STALE=72h`

If a registry request fails and the cached recipe is within this age limit, tsuku will use the cached version with a warning. This provides resilience against temporary network issues.

### TSUKU_RECIPE_CACHE_STALE_FALLBACK

Enable or disable stale-if-error fallback behavior.

- **Default:** `true`
- **Valid values:** `true`, `false`, `1`, `0`
- **Example:** `export TSUKU_RECIPE_CACHE_STALE_FALLBACK=false`

When enabled, tsuku will fall back to cached recipes when the registry is unavailable (subject to `TSUKU_RECIPE_CACHE_MAX_STALE`). Disable this for strict freshness requirements.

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

Disable all update checking and notifications.

- **Default:** (unset)
- **Example:** `export TSUKU_NO_UPDATE_CHECK=1`

When set to `1`, tsuku won't check for updates, auto-apply updates, or show update notifications. Takes precedence over all other update settings except `TSUKU_AUTO_UPDATE`.

### TSUKU_AUTO_UPDATE

Force update behavior in environments where it's normally suppressed.

- **Default:** (unset)
- **Example:** `export TSUKU_AUTO_UPDATE=1`

When set to `1`, tsuku runs update checks and shows notifications even in CI, non-TTY, or quiet mode. This is an explicit opt-in that overrides all suppression signals. Use this when you want update behavior in CI pipelines or automated scripts.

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

The flag does more than the variable: `-q` also hides normal status output, which `TSUKU_QUIET` leaves on. [`TSUKU_VERBOSE`](#tsuku_verbose) says which setting wins when several are set.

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
| `TSUKU_REGISTRY_URL` | GitHub | Remote registry URL |
| `TSUKU_RECIPE_CACHE_TTL` | `24h` | Recipe cache freshness duration |
| `TSUKU_RECIPE_CACHE_SIZE_LIMIT` | `50MB` | Recipe cache size limit |
| `TSUKU_RECIPE_CACHE_MAX_STALE` | `168h` | Maximum stale cache age for fallback |
| `TSUKU_RECIPE_CACHE_STALE_FALLBACK` | `true` | Enable stale-if-error fallback |
| `TSUKU_NO_TELEMETRY` | (unset) | Disable telemetry when set |
| `TSUKU_TELEMETRY` | (unset) | Disable telemetry when `0` or `false` |
| `TSUKU_TELEMETRY_DEBUG` | (unset) | Print telemetry to stderr |
| `TSUKU_LLM_IDLE_TIMEOUT` | `5m` | Local LLM addon server idle timeout |
| `TSUKU_LLM_MODEL` | (unset) | Override addon model selection |
| `TSUKU_LLM_BACKEND` | (unset) | Override addon backend detection |
| `TSUKU_NO_UPDATE_CHECK` | (unset) | Disable update checks and notifications when `1` |
| `TSUKU_AUTO_UPDATE` | (unset) | Force updates in suppressed environments when `1` |
| `TSUKU_SANDBOX` | (unset) | Set inside sandbox containers to indicate sandbox mode |
| `TSUKU_DEBUG` | (unset) | Enable verbose debug output |
| `TSUKU_VERBOSE` | (unset) | Show informational log messages |
| `TSUKU_QUIET` | (unset) | Limit log messages to errors |
| `GITHUB_TOKEN` | (unset) | GitHub API token |
| `ANTHROPIC_API_KEY` | (unset) | Anthropic API key for Claude |
| `GOOGLE_API_KEY` / `GEMINI_API_KEY` | (unset) | Google API key for Gemini |
| `TAVILY_API_KEY` | (unset) | Tavily search API key |
| `BRAVE_API_KEY` | (unset) | Brave search API key |
