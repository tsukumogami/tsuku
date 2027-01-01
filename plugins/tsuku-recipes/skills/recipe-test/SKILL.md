---
name: tsuku-recipe-test
description: >-
  Use when you are proving that a recipe you are working on actually installs,
  across linux families and macOS, or working out why it doesn't. Covers the
  validate, eval, sandbox, and golden-plan checks, and the symptoms that name
  none of them: "CI is red with a golden file diff I didn't expect", "it
  installs on Debian and blows up on Alpine", "patchelf cannot run on this
  system" (a different failure from "patchelf not found"), "why is tsuku warning
  me that this plan declares no dependencies", or "I want to see which steps my
  when clauses select before anything installs". Skipping it costs real time in
  both directions: an unexpected golden diff gets accepted instead of
  investigated, and a sandbox run off a stored plan passes for the wrong reason
  because that plan carries no dependencies and no verification. Do NOT use it
  to decide what a recipe should do in the first place (`tsuku-recipe-author`),
  to install, update, configure, or repair tools on someone's own machine, where
  the install in question is theirs rather than a recipe under development
  (`tsuku-user`), or to change tsuku's own Go code -- validation rules, exit
  codes, and plan generation live under `cmd/` and `internal/`, which no skill
  covers.
---

## Phase 1: Validate

Check syntax, required fields, and security rules.

```bash
tsuku validate <recipe.toml>
tsuku validate <recipe.toml> --strict              # warnings become errors
tsuku validate <recipe.toml> --check-libc-coverage  # flag missing musl support
```

Exit codes: 0 = valid, 1 = invalid, 2 = bad usage.

## Phase 2: Evaluate

Generate a resolved installation plan (JSON) to inspect before installing.

```bash
tsuku eval --recipe <recipe.toml>
tsuku eval --recipe <recipe.toml> --version <version>
tsuku eval --recipe <recipe.toml> --os darwin --arch arm64
```

For registry or embedded recipes:

```bash
tsuku eval <tool>@<version>
tsuku eval <tool> --os linux --linux-family alpine --arch amd64
tsuku eval <tool> --install-deps     # auto-install eval-time deps
tsuku eval <tool> --require-embedded # fail if LLM fallback needed
```

Pipe to `jq` for inspection: `tsuku eval <tool> | jq .`

If the recipe excludes the target platform, `eval` exits 1 without writing a
plan. On Linux it checks `supported_libc` and exclusions such as
`linux/arm64/musl` against the requested family's libc (musl for Alpine,
glibc for the others) or the host's libc when you omit `--linux-family`.

Exit codes: 0 = success, 1 = general error (including unsupported platforms), 3 = recipe not found, 4 = version not found, 5 = network error, 6 = the recipe couldn't be loaded for another reason, 8 = dependency failed.

## Phase 3: Sandbox Install

Test in an isolated container without touching the host.

```bash
tsuku install --recipe <recipe.toml> --sandbox --force
tsuku install <tool> --sandbox --force                          # embedded/registry
tsuku install <tool> --sandbox --force --env GITHUB_TOKEN="$GITHUB_TOKEN"
```

From a plan:

```bash
tsuku eval <tool> | tsuku install --plan - --sandbox --force
```

Use `tsuku eval` here, not `tsuku plan export`. They look interchangeable and are
not: `eval` resolves the recipe now, while `plan export` replays what was recorded
when the tool was installed. A record written by an older tsuku can be missing the
dependency tree and verify block, which would make the sandbox run pass for the
wrong reason. `plan export` warns when it hands you one, and `install --plan` warns
when it reads one.

That warning means the plan declares no dependencies, no verification and no recipe
type, and carries no marker saying that is deliberate -- so a sandbox run driven
from it proves less than it appears to. It does not fire on `tsuku eval` output or
on golden plans, whatever tsuku version wrote them, so a run that prints it is
worth repeating from a fresh `tsuku eval` before you trust the result.

The plan from `tsuku eval`, like the one `--sandbox` makes itself, installs a tool's
runtime dependencies and links a library to the ones that are there. A library's
runtime dependencies are installed only if they're in its `dependencies` too, or
something else in the plan needs them; then they come before the library. If a
step's `dependencies` name a tool with `runtime_dependencies`, an ordinary install
leaves those out and the plan doesn't, so check that case with an ordinary install as
well. With `--no-runtime-deps`, `tsuku eval` leaves all of this out,
as in golden files, and the program can fail to start on an image that lacks the library.

A plan holds each dependency once, below the first entry that needs it. A later
entry that needs it too names it in `shared_dependencies`, with its version. On
macOS a library gets its run paths to those libraries from there. An install stops
with an error if one of them is neither in the plan nor installed. Plans made with
`--no-runtime-deps`, and golden files, don't have the field.

### Cross-Family Testing

Run the loop only for families the recipe supports. For example, leave out
Alpine when the recipe lists only glibc.

```bash
for family in debian rhel arch alpine suse; do
  echo "Testing $family..."
  tsuku eval <tool> --os linux --linux-family "$family" --arch amd64 | \
    tsuku install --plan - --sandbox --force --json || echo "FAILED: $family"
done
```

Requires Docker or Podman. JSON output (`--json`) returns `passed`, exit codes, stdout, stderr, and duration.

## Phase 4: Golden File Validation

Golden files are stored plans used as regression tests. CI compares freshly generated plans against these files.

**Paths:**
- Embedded: `testdata/golden/plans/embedded/<recipe>/<version>-<os>[-<family>]-<arch>.json`
- Registry: `testdata/golden/plans/<first-letter>/<recipe>/<version>-<os>[-<family>]-<arch>.json`

**Regenerate for a recipe:**

```bash
./scripts/regenerate-golden.sh <recipe> --os linux --arch amd64
./scripts/regenerate-golden.sh <recipe> --os darwin --arch arm64
```

Or use the GitHub Actions workflow: Actions > Generate Golden Files > enter recipe name > check "commit_back" > Run.

**Verify determinism with constrained eval:**

```bash
tsuku eval <tool>@<version> --no-runtime-deps --pin-from testdata/golden/plans/.../<file>.json > test.json
diff test.json testdata/golden/plans/.../<file>.json
```

When to regenerate: after intentional recipe or code changes that affect plan output. If CI shows a golden file diff you didn't expect, investigate before accepting.

## Test Infrastructure

| Tool | Purpose |
|------|---------|
| `make build-test` | Build `tsuku-test` binary with `$TSUKU_HOME` set to `.tsuku-test` |
| `tsuku doctor` | Check environment health |
| `TSUKU_HOME=/tmp/test-home` | Isolate testing from real installs |
| `TSUKU_REGISTRY_URL=<url>` | Point at a local or branch registry |

**Local testing setup:**

```bash
make build-test
export TSUKU_HOME=$(mktemp -d)
./tsuku-test validate recipes/my-recipe.toml
./tsuku-test install my-tool --sandbox --force
```

## Common Failure Patterns

**Exit code 3 -- recipe not found.** Recipe doesn't exist in embedded or registry recipes. Check the name matches a file in `recipes/` or an embedded recipe.

**Exit code 4 -- version not found.** Version provider can't resolve the requested version. Check the `[version]` source in the recipe, verify the tag exists upstream.

**Exit code 5 -- network error.** GitHub API rate limiting is the most common cause. Set `GITHUB_TOKEN` and retry.

**Exit code 6 -- installation failed.** The install step itself failed (bad archive, build error, container failure in sandbox mode), or the recipe itself couldn't be loaded, for example because it can't be parsed. Run with `--debug` to see the full error. For sandbox failures, verify Docker/Podman is running and the container image can be pulled.

**Exit code 7 -- verification failed.** The verify command ran but the output didn't match the expected pattern. Run the tool directly (e.g., `my-tool --version`) to see its actual output, then update the recipe's `verify.pattern` to match. Common issues: the tool prints `v1.2.3` but the pattern expects `1.2.3` (use `strip_v = true`), or the version appears in a different format.

**Exit code 8 -- dependency failed.** A required dependency isn't available or its recipe is broken. Test the dependency in isolation: `tsuku eval <dep>`.

**"go not found" (or cargo, or python) during eval, with the toolchain apparently installed.** Eval-time dependency detection asks tsuku's state which tools are installed; it does not read directory names under `$TSUKU_HOME/tools`. A toolchain staged there by hand is not installed as far as `tsuku eval` is concerned, and neither is a tool whose name merely starts the same way -- `go-task` is not `go`. Install the dependency with `tsuku install <dep>`, or let `--install-deps` do it.

**Sandbox won't start.** Docker/Podman not running or not in PATH. Run `docker --version` or `podman --version` to confirm. Sandbox failures typically surface as exit code 6 (installation failed).

**Verification fails after successful install.** Run the tool manually (e.g., `my-tool --version`) to see what it actually prints. Then update the recipe's `[verify]` section: set `command` to the correct binary, `pattern` to match the actual output format, and add `strip_v = true` if the tool prints a `v` prefix. Check that `verify.command` matches the installed binary name and that it lands on PATH.

**"patchelf not found" warning.** A dependency is missing and RPATH won't be fixed. The recipe needs patchelf as a dependency, or the tool needs static linking.

**"patchelf cannot run on this system" during relocation.** Different problem: patchelf installed but the host's glibc is older than the one its Homebrew bottle was built against, so nothing that needs relocation can install. Install patchelf with the system package manager -- tsuku prefers a working one over its own -- or test on a newer base image.

**Golden file mismatch in CI.** Regenerate locally and diff. Use `--pin-from` to test determinism. If the change is intentional, regenerate via the Actions workflow with `commit_back` enabled.

**Family-specific failures (passes on Debian, fails on Alpine).** Usually a glibc/musl difference or missing package. Test all five families before submitting. Check that family-specific install actions (`apt_install`, `apk_install`, etc.) cover every target.

## Further Reading

See CONTRIBUTING.md for full CI patterns, test scripts in `test/scripts/`, and the recipe authoring guide.
