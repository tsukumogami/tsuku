---
name: tsuku-user
description: >-
  Use when someone is using tsuku on their own machine or repo and something is
  wrong, surprising, or needs configuring -- installing and updating tools,
  pinning a project's toolchain in `.tsuku.toml`, shell integration, `doctor`,
  rollback, auto-update, telemetry, and secrets. Most of the situations that
  need it never say "tsuku". "I upgraded but I'm still getting the old version"
  is PATH shadowing, and it is the one worth catching because every other signal
  looks healthy: the right version is installed, nothing reports as outdated,
  and the wrong binary keeps answering forever. So are "new hires keep ending
  up on the wrong node version" (pin the repo's toolchain), "my shell function vanished after I installed the tool" (init
  fragments are bash and zsh only), and "$TSUKU_HOME is 40GB, what can I delete"
  (tool data survives both upgrade and remove, and nothing tsuku ships deletes
  it). It covers what happens when a command you don't have installed is run --
  the consent mode, why a project's `.tsuku.toml` no longer overrides a mode you
  set, and the two exits people hit in CI: "my build says confirm mode requires
  a terminal" and "it refuses because two recipes provide the same command". It
  also settles `--reinstall` against `--fresh`, which is genuinely
  surprising: one replays the plan stored at install time, the other regenerates
  it from the current recipe. Do NOT use it to write or change a recipe
  (`tsuku-recipe-author`), to validate or test one under development or read a
  CI failure on a recipe PR (`tsuku-recipe-test`), or to change tsuku's own Go code -- new
  commands, flags, and config fields live under `cmd/` and `internal/`, which no
  skill covers.
---

## .tsuku.toml Project Configuration

A `.tsuku.toml` file at your project root declares which tools the project needs. When a collaborator clones the repo and runs `tsuku install -y`, they get the same toolchain.

### Creating a Project Config

```bash
tsuku init
```

This writes a starter `.tsuku.toml` in the current directory. Use `--force` to overwrite an existing one.

### [tools] Section

```toml
[tools]
node = "20"
python = "3.12.0"
jq = "latest"
go = { version = "1.23" }
```

Each key is a tool name. The value controls how tightly the version is pinned:

| Pin Level | Syntax | Example | Auto-Update Behavior |
|-----------|--------|---------|----------------------|
| Latest | `""` or `"latest"` | `jq = "latest"` | Updates to any new version |
| Major | `"N"` | `node = "20"` | Updates within 20.x.y |
| Minor | `"N.M"` | `python = "3.12"` | Updates within 3.12.z |
| Exact | `"N.M.P"` | `go = "1.23.4"` | No auto-updates |
| Channel | `"@name"` | `rust = "@nightly"` | Provider-specific |

### Installing Project Tools

```bash
# Install all tools from .tsuku.toml (prompts for confirmation)
tsuku install

# Skip confirmation
tsuku install -y

# Preview without installing
tsuku install --dry-run
```

tsuku finds `.tsuku.toml` by walking up from the current directory, stopping at `$HOME` (or directories listed in `TSUKU_CEILING_PATHS`).

Outside your home directory the walk reaches `/`, so it also checks whether you can be held to have chosen each config it finds. A config is applied when you own it, when root owns it, or when it is owned by somebody else and nothing above it is writable by anyone but that same owner — and in every case only when neither the file nor its directory is left writable by everyone. That accepts the ordinary cases outside `$HOME`: a checkout on a server, a volume in a container, files copied into an image with a different owner. It refuses a config somebody planted in a shared directory like `/tmp`, and one in a directory anybody can delete from.

A refused config is never silent. You get one line on stderr naming the file, why it was not applied, and what to do about it — usually taking ownership, moving the checkout somewhere only you can write, or `chmod o-w`. On a Windows drive mounted without the `metadata` option, `chmod` cannot help and the message says so: remount with that option instead. `tsuku install` and `tsuku shim install` stop with exit code 14; `tsuku run` and the shell hook report and carry on as if no config were there.

Nothing below your home directory changed.

## Core CLI Commands

### Install and Manage

| Command | Description | Common Flags |
|---------|-------------|--------------|
| `tsuku install <tool>` | Install a tool (supports `@version` suffix) | `--force`, `--sandbox`, `--dry-run`, `--reinstall`, `--fresh` |
| `tsuku install` | Install all tools from `.tsuku.toml` | `--yes`, `--dry-run`, `--fresh`, `--reinstall` |
| `tsuku remove <tool>` | Remove a tool (or specific version with `@version`) | `--force` |
| `tsuku update <tool>` | Update within pin boundaries | `--dry-run` |
| `tsuku update --all` | Update all tools (skips exact-pinned, unless `dev` was installed in place of the version) | `--dry-run` |
| `tsuku activate <tool> <version>` | Switch to another already-installed version | |
| `tsuku rollback <tool>` | Revert to the version active before the last update | |
| `tsuku list` | List installed tools | `--json`, `--all` |
| `tsuku outdated` | Show tools with available updates | `--json` |

**Tool data outlives the tool**: a few tools keep things for you rather than just being a program — nvm holds every Node version you install, their global npm packages, and your `default` alias. Those live in `$TSUKU_HOME/data/<tool>/`, which is separate from the versioned directory tsuku installs into and recycles. Upgrading the tool leaves them alone, and so does `tsuku remove`. Nothing tsuku ships deletes that directory, so reclaim the space with `rm -rf "$TSUKU_HOME/data/<tool>"`. Data an older tsuku left somewhere else is not moved for you — see `docs/tool-data-directory.md`. Note this makes `rm -rf $TSUKU_HOME` destructive to data you cannot get back cheaply.

**Reinstalling**: plain `tsuku install <tool>` is idempotent — if the version it
resolves to is already installed, it says so and stops. `--reinstall` makes it run
the installation again and replace the files on disk, which is how a modified
install gets repaired. It reinstalls the tool you name and leaves its dependencies
alone, so reinstall a dependency by naming it. Anything the tool keeps in
`$TSUKU_HOME/data/<tool>/` is untouched. With no tool argument,
`tsuku install --reinstall` reinstalls every tool declared in `.tsuku.toml`.

`--reinstall` re-runs the plan stored when the tool was installed, so it picks up
a fix in tsuku itself but not a fix in the recipe — the stored plan still
describes the old steps. Add `--fresh` to regenerate the plan from the current
recipe: `tsuku install <tool> --fresh --reinstall`. Repairing modified files is
the case where you want the stored plan, since it is what produced the originals.

If the recipe of one of the tool's dependencies can't be fetched or read, `--reinstall`
and `--fresh` can exit 8. The installed version stays as it is, so try
again later. Plain `tsuku install <tool>` usually makes no new plan when the version is
already installed, so it doesn't download the tool for one and still says that it's
installed. It does stop when the recipe that can't be loaded belongs to a runtime
dependency, or to a library or hidden tool that the recipe's metadata declares as a
dependency. A hidden tool, and a recipe that now installs from another source, still
need a plan.

**When a new version fails its check**: after an install or update, tsuku runs the
recipe's verification command. If that fails and another version was active before,
tsuku makes that one active again and removes the new one: `gh 2.0.0 failed its
verification and was removed; 1.9.0 is active again: <reason>`. It keeps the new
version if another tool uses it, and says so. It also keeps a version that was
installed before this run, and names the `tsuku remove` command for it. With nothing to go back to (a first install, or
`--reinstall` of the active version) the unverified version stays installed and
active, and the message says how to remove it. If going back itself fails, tsuku
removes nothing and says which version is active now. After Ctrl-C during the check
it goes back the same way and says that the run was canceled. It leaves no notice if
the earlier version is active again. The exit code is 6. If the
reason shows that the recipe's own check is wrong, retrying doesn't help: that tool
can't be updated until the recipe is fixed, so report it.

`tsuku install <tool>@<version>` for a version that is already installed doesn't
switch to it. If another version is active, tsuku says so and names the
`tsuku activate` command. A background update that stops there says the same in a
notice.

**Generating a recipe**: `tsuku install <tool> --from <builder>` writes a recipe to
`$TSUKU_HOME/recipes/<tool>.toml` and installs it. Running the same command again
works as long as it generates the same recipe. If the file has any other content, the
command stops, exits 1 and leaves the file alone. That happens when someone edited the
file, when the package's own data or tsuku changed, when a download failed or a
sandbox test repaired the recipe in only one of the runs, and usually with recipes
generated by a language model. Run `tsuku install <tool>` to use the
existing recipe, or `tsuku create <tool> --from <builder> --force` to replace it.
`tsuku install ... --from ... --force` replaces it too, but also skips security
warnings and the recipe preview. No copy of the old file is kept either way, and both
say so when they replaced a different recipe. `--dry-run` doesn't work together with `--from`.

**A platform the recipe leaves out**: `Warning: recipe '<tool>' doesn't list
linux/amd64 (glibc) as supported; trying anyway` means that the recipe's own limits
exclude this machine. `tsuku install`, `tsuku update` and `tsuku run` print it before
they download the tool and then go on, so the tool may still install and work. Install
and update also print it when the tool turns out to be up to date, and with `--quiet`.
The warning doesn't change the exit code. With `--dry-run`, install and update refuse
the tool and list its limits instead. `tsuku eval` also refuses an excluded
target and exits 1 without a plan. On Linux it uses the libc of the family
you name with `--linux-family`, or this machine's libc if you omit the flag.
Background updates, `--plan` and `--sandbox` don't print the warning.

**A retired recipe**: `recipe '<tool>' can't be installed anymore: <reason>` means that
the recipe is kept only to say why the tool is gone and what to use instead, if there is
a successor. No flag or version gets around it. A tool that depends on it can't be
installed or updated either, even if the dependency is installed; the message names the
dependency and its reason. Reinstalling it works only from the plan tsuku stored for that
version, so not with `--fresh`. A dry run doesn't mention a retired dependency, so the
real install or update can still refuse. A version you already have keeps working,
and `tsuku run` still uses it. `tsuku outdated` says that it gets no more updates (not
with `--json`), `tsuku update <tool>` exits 6 with the reason, and `tsuku update --all` names it, counts the
tool as up to date and goes on with the others. `outdated` and `update --all` skip a
tool pinned to an exact version without a word, as always. `tsuku remove <tool>` removes
the tool, or exits 8 and names the tools that still need it; `--force` removes it anyway.

**A tool that became a library**: when a recipe changes from a tool to a library, the
version you installed as a tool stays and gets no more updates; `update` and `outdated`
say so, as for a retired recipe. Tools that need the library get it by themselves.
`tsuku install <tool>` installs the library next to the old tool, and `tsuku remove
<tool>` removes only the old tool. If a tool that needs the library is installed,
`remove` may take the old tool for what it needs and ask for `--force`; the library stays
in any case.

**Switching versions**: `activate` and `rollback` both re-point everything tsuku
owns for that tool — the `$TSUKU_HOME/bin` symlinks and the shell integration.
Rollback is one level deep and does not change the version pin. The version you
left stays installed, so auto-update doesn't switch back to it and only leaves a
notice that it's installed but not active. A later release is applied as usual; pin
with `tsuku install <tool>@<version>` to prevent that. If the recipe has since moved
to another source, a later release from there isn't applied either (see "When a
recipe's source changes" below). Neither command downloads anything: the target
version has to be installed already.

**Install output**: In a terminal, `tsuku install` shows a single in-place status line that updates throughout the full install — including dependency resolution, action execution, and verification — then replaces with a permanent success line when done. In CI or piped output (non-TTY), it prints one line when a tool starts installing, one line per verification step, and one line on completion. A binary tool with one dependency produces 4 permanent lines; tools with no dependencies produce 3. Errors, retries, and command output also appear as permanent lines. `--quiet` hides only part of the normal output: the progress and result lines above still appear.

### Discover

| Command | Description | Common Flags |
|---------|-------------|--------------|
| `tsuku search <query>` | Search recipes by name or description | `--json` |
| `tsuku recipes` | List all available recipes | `--local`, `--json` |
| `tsuku info <tool>` | Tool details (homepage, deps, status) | `--json` |
| `tsuku versions <tool>` | Available versions for a tool | `--refresh`, `--json` |
| `tsuku which <command>` | Which recipe provides a command | |

### Utilities

| Command | Description | Common Flags |
|---------|-------------|--------------|
| `tsuku run <tool> [args]` | Install if missing, then execute — see the consent-mode section | `--mode suggest/confirm/auto` |
| `tsuku check-deps <tool>` | Report each dependency's type and status before installing | `--json` |
| `tsuku verify <tool>` | Check binary integrity and deps | `--integrity`, `--skip-dlopen` |
| `tsuku doctor` | Environment health check | `--fix` |
| `tsuku cache clear` | Clear download and version caches | `--downloads`, `--versions` |
| `tsuku update-registry` | Refresh the cached central registry recipes and each distributed registry's recipe list, and rebuild the binary index | `--dry-run`, `--recipe` |
| `tsuku plan show <tool>` | Show the plan an installed tool was installed from | `--json` |
| `tsuku plan export <tool>` | Write that plan to a file for `tsuku install --plan` | `-o` (`-` for stdout) |

All commands accept `--verbose` (`-v`), `--quiet` (`-q`), and `--debug` for log control.

### Reading `check-deps --json`

Don't infer "ready to install" from the exit code. `check-deps` exits 0 whenever
every system dependency is present, even if provisionable ones are missing --
tsuku installs those for you. The `all_satisfied` field is the stricter signal:
it's `true` only when every dependency, provisionable or system, already reports
`"status": "installed"`. Script against `all_satisfied`, or against each
dependency's own `status`, rather than against the exit code alone.

It exits 8 without printing any JSON when a dependency's recipe couldn't be
fetched or read. The cause is on stderr.

`tsuku info` still exits 0 then, but warns on stderr that its dependency list may
be incomplete. With `--deps-only --system` it exits 8 and prints no list.

### Stored plans

`tsuku plan show` and `tsuku plan export` read the plan recorded at install time,
not a fresh one. If that record was written by an older tsuku, it may be missing
the tool's dependencies, its verification block, and its recipe type -- so an
exported copy would install less than the original did. Both commands warn on
stderr when they hit one. Reinstalling with a new plan refreshes the record. It
takes both flags: `--fresh` alone stops at "already installed" and stores
nothing, and `--reinstall` alone can use the old plan again:

```bash
tsuku install <tool> --fresh --reinstall
```

`tsuku install --plan` warns too, which is what covers a file exported before
that warning existed and kept for offline use. It fires when the plan declares
no recipe type, no dependencies and no verification *and* carries no marker
saying that is deliberate -- the shape of a plan exported before those fields
were stored. It installs anyway: refusing would strand anyone whose whole reason
for holding the file is that the target machine cannot reach the registry. If
you can reach it, regenerate:

```bash
tsuku eval <tool> > <tool>.plan.json
```

A plan that carries any of those fields never triggers the warning, whichever
tsuku wrote it, so `tsuku eval` output is unaffected. Seeing the warning means
the file genuinely declares nothing -- either because the tool has nothing to
declare, or because an old export dropped it, and the file cannot say which.

If a tool installed from a plan doesn't start because a program or library it
runs with is missing, the plan may hold no runtime dependencies. That's so for
one that `tsuku plan export` writes after an ordinary install, one from an older
`tsuku eval`, and one made with `--no-runtime-deps`. Make it anew with
`tsuku eval <tool>`: the plan then holds them.

## A Library Without a Run Path

`<library> is installed without a run path to <other>` during an install means that
an older tsuku left that library unable to find another one it needs. tsuku doesn't
change a library that is already installed. Run the command that the warning
gives, `tsuku install <library>@<version> --reinstall`. Keep the version: without it
tsuku may install a newer one beside it, and the installed tools go on using the old
one. Reinstalling the tool that uses the library doesn't repair it, and a version that
can't be downloaded any more can't be repaired this way.

## Shell Integration

tsuku needs two directories on your PATH: `$TSUKU_HOME/bin` (wrapper scripts) and `$TSUKU_HOME/tools/current` (active tool symlinks). The `shellenv` command sets this up.

### Setup

Add one line to your shell profile:

**bash** (`~/.bashrc`):
```bash
eval "$(tsuku shellenv)"
```

**zsh** (`~/.zshrc`):
```zsh
eval "$(tsuku shellenv)"
```

**fish** (`~/.config/fish/config.fish`):
```fish
tsuku shellenv | source
```

`tsuku shellenv` prints the PATH exports and sources the shell init cache for your shell.

On fish this gets you PATH. Tool-specific shell init — the next section — is bash and zsh only.

### Tool-Specific Shell Init

Some tools need more than PATH — nvm is a shell function, direnv installs a hook, and a recipe can export variables the tool reads at startup. Those land in `$TSUKU_HOME/share/shell.d/`, one fragment per tool version per shell, named `<target>@<version>.<shell>`:

```
share/shell.d/
  00-env-nvm@0.40.6.bash     # variables the recipe exports
  nvm@0.40.5.bash            # nvm 0.40.5's own init script
  nvm@0.40.6.bash            # nvm 0.40.6's own init script
  .init-cache.bash           # what your shell actually sources
```

Your shell never sources those fragments directly. tsuku concatenates them in filename order into `.init-cache.{bash,zsh}`, and `$TSUKU_HOME/env` sources the cache. Only the active version's fragment goes in — install 0.40.6 alongside 0.40.5 and the older fragment stays on disk but drops out of the cache. Anything tsuku has no record of is included as-is, so a fragment you dropped in yourself keeps working.

The cache is rebuilt whenever the active version changes: install, upgrade, `activate`, `rollback`, and removing one version among several.

**bash and zsh only.** Recipes can target those two shells for init fragments, and nothing else. The cache is plain POSIX shell and it reaches you through `$TSUKU_HOME/env`, which fish can't parse — so rather than write a fish fragment nothing would load, tsuku rejects `shells = ["fish"]` when a recipe is validated. On fish you still get PATH from `tsuku shellenv | source`. What you don't get is a tool's own startup script, so something like nvm — which only exists as a shell function the fragment defines — won't be there. A recipe can still install a fish completion file, which lands in `$TSUKU_HOME/share/completions/fish/`; putting that directory somewhere your shell looks is currently up to you.

### Verifying Your Setup

```bash
tsuku doctor
```

Doctor checks that `$TSUKU_HOME` exists, both directories are on PATH, the state file is accessible, shell init caches are current, no orphaned staging directories remain, every tool tsuku manages is the one your shell actually reaches, and the tool wrappers in `tools/current` are up to date. If something's wrong, it tells you what to fix.

Three shell.d diagnostics are worth knowing:

| Message | Meaning |
|---------|---------|
| `<shell> cache is stale` | A fragment changed since the cache was built. `--fix` rebuilds it. |
| `<file>: content hash mismatch` | The fragment's bytes no longer match what tsuku recorded when it wrote them — the file was edited or replaced after install. |
| `<file>: symlink detected` | A shell.d entry is a symlink. tsuku refuses to source it. |

```bash
tsuku doctor --fix
```

`--fix` repairs the two things it can generate from scratch: a stale `$TSUKU_HOME/env`, and stale shell caches. It won't touch a hash mismatch or a symlink, because both mean something outside tsuku wrote into `share/shell.d/` and tsuku can't reproduce the original bytes. Recover with `tsuku remove <tool>@<version> && tsuku install <tool>@<version>`, or delete the offending file if you put it there.

### Outdated Tool Wrappers

Some tools start through a small script in `$TSUKU_HOME/tools/current`. When a new tsuku version changes that script, the first command you run updates the ones already installed and says so once on stderr:

```
tsuku: updated 15 tool wrappers written by an earlier version
```

A file that was edited, or that another user owns, is left alone. `tsuku doctor` lists it under `Tool wrappers` as a `WARN`, which doesn't change the exit code. Run `tsuku install <tool> --reinstall` to write a new one, or remove the file if you don't need it. `--fix` doesn't change these files.

### When Another Copy Wins

The `Tool precedence` check is the one that catches a problem nothing else reports:

```
  Tool precedence ... WARN (1 shadowed)
    koto resolves to /home/you/.koto/bin/koto, not tsuku's $TSUKU_HOME/tools/current/koto
```

tsuku is fine here. It resolved the pin, installed the right version, and pointed `tools/current` at it. What's wrong is your PATH: something earlier on it provides a binary of the same name, so that's what runs. It happens when another installer prepends its own prefix — `~/.koto/env`, `~/.cargo/env`, a language version manager — and your shell profile sources it *after* `$TSUKU_HOME/env`. Whichever prepend runs last wins.

This is easy to miss, because every other signal looks healthy. `tsuku list` shows the version you expect, `tsuku outdated` finds nothing, and the tool keeps working — it just keeps working at whatever version the other copy is pinned to, forever.

Two ways out: move the tsuku entries ahead of the competing prefix in your profile (source `$TSUKU_HOME/env` last), or remove the other copy. If you put the other one first on purpose, ignore the warning — it's a `WARN`, it doesn't change the exit code, and `tsuku doctor || exit 1` keeps passing.

`--fix` won't touch this. Which directory wins is a property of your shell profile, and tsuku doesn't edit that.

Only tools that are visible on PATH are checked. Execution dependencies tsuku installed for its own use — the npm or Python behind a recipe — are deliberately kept off PATH, so a system copy answering for them isn't a conflict.

Symlinks are followed, so if you link managed binaries into a directory that's already on your PATH instead of adding `$TSUKU_HOME/bin` to it, none of them is reported. The name is outside `$TSUKU_HOME`, but the file it runs is tsuku's. Point those links at `$TSUKU_HOME/tools/current/<binary>` rather than at a specific version's directory — a link to `current` follows updates, and one pinned to `tools/<tool>-<version>/bin/<binary>` keeps running that version after you upgrade. Doctor doesn't yet flag the pinned case.

## `tsuku run` and the Consent Mode

`tsuku run <command>` installs the tool that provides the command, if it isn't
installed, and then executes it. The command-not-found hook
(`tsuku hook install`) routes every command your shell can't resolve through it,
so a user with that hook meets this path without ever typing `tsuku run`. The
hook is not advisory: it installs.

Whether it installs is the **consent mode**, resolved in this order:

1. `--mode` flag
2. `TSUKU_AUTO_INSTALL_MODE`
3. `auto_install_mode` in `$TSUKU_HOME/config.toml`
4. Default `confirm`, raised to `auto` for a tool the project's `.tsuku.toml` declares — unless the declaration's key names a recipe source you have not registered, in which case you are asked. A key with no source component always qualifies, and so does one naming a source you have registered, however it got there.

`suggest` prints an install instruction and installs nothing. `confirm` prompts.
`auto` installs without asking.

Two things about that list are worth knowing before you debug someone's report.

**A declaration only raises step 4.** "The project config is consent" was true
unconditionally once and is not any more. A declaration raises the mode when,
and only when, nobody set one; a mode set at steps 1 through 3 reaches the
install as set, `suggest` included. So "I set `auto_install_mode = suggest` and
the repo installed something anyway" is not the current behavior, and if someone
reports it, look at whether the tool was already installed rather than at the
setting.

**The environment can't raise the mode on its own.**
`TSUKU_AUTO_INSTALL_MODE=auto` is honored only when `config.toml` already says
`auto`. Without that, the run falls back to `confirm` — which in a script means
exit 12, not an install. This surprises people setting the variable in CI.

An install a declaration authorized announces itself on stderr before it starts:

```
project-declaration: /home/dev/myproject/.tsuku.toml declares fd@10.2.0 (recipe source: registry)
```

A mode of `auto` can also be lowered back to `confirm` before the install, by
one of three checks that each name themselves on stderr:
`config-permissions` (your `config.toml` grants access beyond its owner, is
owned by someone else, or can't be read), `recipe-verification` (the recipe
carries no checksum or signature to verify), and `multiple-providers` (more than
one recipe provides the command — this one can't fire for a declared command).
So an unexpected prompt in `auto` is diagnosable: the line above it says which
check caused it.

### Two exits people hit here

**Exit 12 — no terminal.** `confirm` needs a TTY to ask. In a script, a
pipeline, a Makefile or a CI job it stops:

```
tsuku: confirm mode requires a terminal; use --mode=auto for non-interactive use
```

When a mode-lowering check would block `auto` anyway, the message says that
instead of naming a flag that wouldn't work:

```
tsuku: confirm mode requires a terminal, and auto mode is unavailable here: more than one recipe provides "fd"
```

Follow whichever hatch the message actually names. The fix for the first is
`--mode auto` or `auto_install_mode = "auto"`; for the second it's resolving the
named condition first. Shims (`tsuku shim install`) are the supported route for
CI generally.

**Exit 10 — the project declares two providers of one command.** If
`.tsuku.toml` declares both `fd` and `fdclone`, and both provide `fd`, tsuku
refuses rather than picking:

```
tsuku run: 2 recipes in /home/dev/myproject/.tsuku.toml provide "fd". Nothing was
installed and nothing was run: the file that was meant to settle which provider
to use names more than one of them.
```

It then lists each declaration with the `tsuku install` line and the exact
binary path that reaches it. Removing all but one declaration fixes it. Note
this is about what the *project file* declares, not about how many recipes exist
— plenty of commands have several providers in the registry and run fine,
because the project named one.

## Troubleshooting

### Exit Codes

When a command fails, the exit code tells you what went wrong:

| Code | Meaning |
|------|---------|
| 0 | Success |
| 1 | General error |
| 2 | Invalid arguments or usage |
| 3 | Recipe not found |
| 4 | Version not found |
| 5 | Network error, also while fetching the recipe |
| 6 | Installation failed (or all tools failed in batch install), or the recipe couldn't be loaded for a reason other than a network error, such as a damaged recipe file or HTTP 429 |
| 7 | Verification failed |
| 8 | Dependency resolution failed |
| 10 | The project declares more than one recipe providing the command (`tsuku run`), or a name that can't be narrowed to one recipe |
| 11 | Binary index not built — run `tsuku update-registry` |
| 12 | `confirm` mode requires a terminal (`tsuku run`) |
| 13 | User declined the install, or canceled the preview of a generated recipe |
| 14 | Forbidden: running as root, or a `.tsuku.toml` discovery refused |
| 15 | Partial failure (some tools failed in batch install) |
| 16 | A project-named recipe source needs your approval; its tools were skipped and nothing was written |
| 17 | `tsuku update <tool>` left the tool as it is: its recipe installs from another source now, or the source can't be told. From `tsuku run`: the installed version doesn't fit the project either, or lacks the command, so nothing was run |
| 130 | Cancelled (Ctrl+C) |

For a tool you name, `install`, `info`, `versions`, `eval`, `check-deps`,
`verify-deps` and `verify` return 3 only when there's no such recipe. If the
recipe couldn't be loaded, they name the tool and the cause and return 5 or 6.
After 5, try again. `install --from` also returns 3 when the source doesn't
have the package. `install --dry-run` and `install --sandbox` return 6 in
all these cases, also when there's no such recipe.

Codes 10 through 14 come from `tsuku run` and so from the command-not-found
hook and from shims — see the section above for what each one means in
practice. Code 13 also comes from `tsuku install`, when somebody declines the
install or cancels the recipe preview. That tool isn't installed then; tools
named before it in the same command stay installed.
Code 16 comes from `tsuku install` with no arguments, and it is the
one worth scripting against rather than retrying: a retry cannot supply an
approval nobody gave. It outranks the install-failure codes, so a run that both
skips a source and fails an unrelated tool returns 16 and you meet the failure
on the next run. Code 17 comes from `tsuku update <tool>`, also with `--dry-run`,
and from `tsuku run`.
Nothing failed and a retry changes nothing: a person has to decide.
`tsuku update --all` goes on with the other tools and doesn't return it.

### Diagnosing Issues

**Tool won't run after install?** Check that shell integration is set up:
```bash
tsuku doctor
```

**Suspect a corrupted install?** Verify the binary:
```bash
tsuku verify <tool>
```
This checks that the binary exists, its version matches the recorded state, and runs the tool's verification command if one is defined.

If verify reports files were modified after installation, put the original files back:
```bash
tsuku install <tool> --reinstall
```

**Registry out of date?** Refresh it:
```bash
tsuku update-registry
```

## Auto-Update Workflow

By default, tsuku checks for updates in the background and applies them within your pin boundaries.

### How It Works

1. On most commands, tsuku spawns a background check for newer versions.
2. If `updates.auto_apply` is enabled, updates within pin boundaries are installed automatically.
3. A later tsuku command shows which updates were installed or failed, with any
   warnings they gave. For a failed update it names the error and the version that
   is still active; `tsuku notices` shows the same until the tool is updated, or
   until the tool or the version that failed is removed. An
   update whose new version fails its check goes back the same way as by hand. If
   `updates.auto_apply` is off, tsuku shows a summary of available updates instead.
   An update that a shutdown interrupts isn't a failure: tsuku says nothing about it
   and tries it again in the next background run.
4. Superseded versions of the updated tool are reclaimed once they're older than
   `updates.version_retention`. The active version and the rollback target are always
   kept.

Exact-pinned tools (`go = "1.23.4"`) are never auto-updated.

An update keeps the version you asked for: after `tsuku install fzf@0.60`, every
update stays within 0.60. Up to v0.17.0, `tsuku update` installed the right version
but forgot the request, so the next update went to the newest one. A request lost
that way doesn't come back by itself; `tsuku install fzf@0.60 --reinstall` sets it
again.

When a version can't be looked up, install and update stop with the reason, and the
installed version stays. Up to v0.17.0 they could install a version called `dev` instead.
`tsuku outdated` lists such a tool, and `tsuku update` replaces it, also when you
had asked for an exact version. `pipx` is the exception: its recipe has also moved
to PyPI, so `tsuku update` leaves it alone and `tsuku install pipx` replaces it (see
the next section).

### When a recipe's source changes

A recipe can move to another source under the same name, for example from
npm to Homebrew. What it installs then can be a different program, so no
update makes that switch by itself. The tool stays as it is and tsuku says so:

```
example now comes from a different source and wasn't updated.
  installed: 1.0.0 from npm (example)
  recipe:    6.0.0 from Homebrew (example)
To switch, run: tsuku install example
To keep 1.0.0, do nothing.
```

Background updates show this once per change. `tsuku notices` keeps it,
`tsuku outdated` lists it every time (with `--json`: `held_back`,
`installed_source` and `recipe_source`), and `tsuku update <tool>` prints it and
exits with 17. Other tools are still updated.

`tsuku run` never makes the switch either, not even after its install prompt. If
the installed version fits what the project's `.tsuku.toml` declares, that
version runs, and the message appears on stderr once per change. If it doesn't
fit or lacks the command, the message appears every time, nothing runs and the
exit code is 17. That also goes for a declared version that is still on disk
after a rollback, if it came from the new source. All of this holds in `suggest`
mode too, where a missing tool only gets its install command printed.

Check that the new source is the program you want before you run the command.
`tsuku install <tool>` switches without asking, also when it runs because of a
`.tsuku.toml`, and prints one line that names both sources. `tsuku rollback <tool>`
goes back, as long as the earlier version is still installed.

If tsuku can't tell where the installed version or the recipe's program comes
from, the tool waits in the same way and the message names the reason. A tool
that has no stored installation plan, and one that is only there because another
tool needs it and doesn't show in `tsuku list`, update as before.

### When a tool changes its shell init

Some tools ship a script your shell runs at every start (see Shell Integration
below). When an update changes what that script contains, tsuku says so:

```
warning: shell init changed for nvm (bash)
```

Every update path reports it — `tsuku update <tool>`, `tsuku update --all`, and
the background auto-apply. Auto-apply has no terminal to print to, so its warning
arrives as a notice shown by your next tsuku command instead.

It isn't an error. It means the tool rewrote code that runs in your shell, which
is worth a look if you didn't expect it. Read the new fragment under
`$TSUKU_HOME/share/shell.d/` if you want to see what changed, and
`tsuku rollback <tool>` if you'd rather go back.

Reclamation only touches versions tsuku installed and still records in its state. A
directory under `$TSUKU_HOME/tools` that tsuku has no record of -- left behind by an
interrupted install, or put there by hand -- is left alone however old it is. Remove
those yourself if you want the space back.

### Controlling Updates

| Setting | Effect |
|---------|--------|
| `TSUKU_NO_UPDATE_CHECK=1` | Disable all background checks |
| `TSUKU_AUTO_UPDATE=1` | Force auto-apply even in CI |
| `CI=true` | Suppresses auto-apply (unless overridden) |
| `TSUKU_NO_SELF_UPDATE=1` | Disable tsuku self-updates |

Or configure via `config.toml` (see below).

### Checking Manually

```bash
# See what's outdated (names the tools it couldn't check)
tsuku outdated

# Update one tool
tsuku update node

# Update everything
tsuku update --all

# Preview changes
tsuku update --all --dry-run
```

"All tools are up to date!" from `tsuku outdated` means that every tool was
checked, apart from those pinned to an exact version, which it leaves out. A tool
it couldn't check is named on stderr with the reason. That's the case when its
recipe or its latest version couldn't be loaded, and always when its recipe
doesn't say where versions come from:

```
Couldn't check for updates:
  example: pypi resolver: unexpected status code: 503
```

The exit code is 0 either way, so a script should read `--json`: `unchecked`
lists these tools with `name` and `reason`, and is left out when there are none.
An empty `updates` alone doesn't say that everything is current. A pinned tool can
be in both lists: the version within its pin is known then, and the latest one
overall isn't.

## User Configuration

User settings live in `$TSUKU_HOME/config.toml`. View and modify them with:

```bash
# Show all settings
tsuku config

# Get a specific value
tsuku config get telemetry

# Set a value
tsuku config set telemetry false
```

### Key Settings

**Telemetry**: Opt out of anonymous usage stats with `tsuku config set telemetry false`, or set environment variables: `TSUKU_NO_TELEMETRY=1` or `TSUKU_TELEMETRY=0`.

**Updates** (`[updates]` section):
- `enabled` -- toggle background update checks (default: true)
- `auto_apply` -- auto-install updates within pin boundaries (default: true)
- `check_interval` -- minimum time between checks, e.g. `"12h"` (default: `"24h"`)
- `self_update` -- check for tsuku self-updates (default: true)
- `version_retention` -- how long to keep superseded versions of a tool before reclaiming
  them, e.g. `"168h"` (default: 7 days)

**Registries**: Add third-party recipe sources:
```bash
tsuku config set registries.myorg/recipes.url https://github.com/myorg/recipes
```

**Custom home directory**: Set `TSUKU_HOME` in your shell profile to move tsuku's data out of `~/.tsuku`:
```bash
export TSUKU_HOME="$HOME/.local/share/tsuku"
```

**Secrets**: Store API keys (for LLM-powered recipe generation):
```bash
echo "sk-..." | tsuku config set secrets.anthropic_api_key
```
Secrets can also be provided via `TSUKU_SECRET_<NAME>` environment variables, which take precedence over config.toml.
