#!/usr/bin/env python3
"""Cases for batch-schedule.sh, and for how batch-generate.yml uses it.

The last part runs the two steps that commit batch-control.json in a local clone, while
`enabled` changes on the clone's main. Nothing here reaches the network.
"""
import json, os, subprocess, sys, tempfile
from pathlib import Path

import yaml

ROOT = Path(__file__).resolve().parent.parent.parent.parent
SCRIPT = ROOT / ".github/scripts/batch-schedule.sh"
WORKFLOW = ROOT / ".github/workflows/batch-generate.yml"
passed = failed = 0


def report(ok, desc, detail=""):
    global passed, failed
    if ok:
        passed += 1
        print(f"  [PASS] {desc}")
    else:
        failed += 1
        print(f"  [FAIL] {desc} -- {detail}", file=sys.stderr)


print("batch-schedule.sh")

ON, OFF = '{"enabled": true}', '{"enabled": false, "reason": "two\\nlines"}'
for desc, event, content, want in (
    ("on: a scheduled run goes on", "schedule", ON, (0, "paused=false")),
    ("off: a scheduled run is paused", "schedule", OFF, (0, "paused=true")),
    ("off: a run started by hand goes on", "workflow_dispatch", OFF, (0, "paused=false")),
    ("no file: a run started by hand goes on", "workflow_dispatch", None, (0, "paused=false")),
    ("no file: a scheduled run stops", "schedule", None, (1, "")),
    ("an empty file: a scheduled run stops", "schedule", "", (1, "")),
    ("not JSON: a scheduled run stops", "schedule", "<<<<<<< x", (1, "")),
    ("cut off after the field: a scheduled run stops", "schedule", '{"enabled": true,', (1, "")),
    ("broken after the first value: a scheduled run stops", "schedule", ON + "}", (1, "")),
    ("not an object: a scheduled run stops", "schedule", "[true]", (1, "")),
    ("no field: a scheduled run stops", "schedule", "{}", (1, "")),
    ("null: a scheduled run stops", "schedule", '{"enabled": null}', (1, "")),
    ("the text \"true\": a scheduled run stops", "schedule", '{"enabled": "true"}', (1, "")),
    ("the number 1: a scheduled run stops", "schedule", '{"enabled": 1}', (1, "")),
    ("two values: a scheduled run stops", "schedule", ON + ON, (1, "")),
    ("another event counts as scheduled", "push", OFF, (0, "paused=true")),
):
    with tempfile.TemporaryDirectory() as tmp:
        control, output = Path(tmp, "control.json"), Path(tmp, "output")
        output.touch()
        if content is not None:
            control.write_text(content)
        done = subprocess.run([SCRIPT, event, control], capture_output=True, text=True,
                              env={"PATH": os.environ["PATH"], "GITHUB_OUTPUT": str(output)})
        said = ("::error::" in done.stderr) == bool(want[0])
        if want[1] == "paused=true":
            notices = [l for l in done.stdout.splitlines() if l.startswith("::notice::")]
            said = said and len(notices) == 1 and "paused" in notices[0] and notices[0].endswith("two lines")
        report((done.returncode, output.read_text().strip()) == want and said, desc,
               (done.returncode, output.read_text(), done.stdout, done.stderr))

print("batch-generate.yml")

wf = yaml.safe_load(WORKFLOW.read_text())
jobs = wf["jobs"]
steps = jobs["prepare"]["steps"]
at = [i for i, s in enumerate(steps) if s.get("id") == "schedule"]
report(len(at) == 1 and steps[at[0]]["run"] == '.github/scripts/batch-schedule.sh "$GITHUB_EVENT_NAME"'
       and "if" not in steps[at[0]] and "continue-on-error" not in steps[at[0]],
       "every run asks the switch")
look = [s for s in steps if s.get("id") == "check-open-prs"][0]
report(steps.index(look) == at[0] + 1 and look["if"] == "steps.schedule.outputs.paused == 'false'",
       "a paused run doesn't look for pull requests")
report(jobs["prepare"]["outputs"]["should_skip"] == "${{ steps.check-open-prs.outputs.should_skip }}"
       and jobs["generate"]["if"] == "needs.prepare.outputs.should_skip == 'false'"
       and all(s.get("if") == "steps.check-open-prs.outputs.should_skip == 'false'" for s in steps[at[0] + 2:]),
       "without that look nothing is built or generated")

print("the batch's own commits")


def git(folder, *args):
    return subprocess.run(["git", "-C", str(folder), "-c", "user.name=t", "-c", "user.email=t@example.invalid",
                           "-c", "commit.gpgsign=false", *args],
                          check=True, capture_output=True, text=True).stdout


def step_text(name):
    found = [s["run"] for s in jobs["merge"]["steps"] if s.get("name") == name]
    assert len(found) == 1, name
    return found[0]


PERSIST = step_text("Persist circuit breaker and metrics state")
OPEN_PR = step_text("Create pull request")
adding = [s.get("name") for j in jobs.values() for s in j["steps"] if "git add" in s.get("run", "")]
report(adding == ["Persist circuit breaker and metrics state", "Create pull request"],
       "only the two steps tried here commit anything", adding)


def commit_while_main_changes(script, before, after, branch):
    """Run a step whose checkout has `before` while main already has `after`."""
    with tempfile.TemporaryDirectory() as folder:
        tmp = Path(folder)
        control = json.loads((ROOT / "batch-control.json").read_text())
        control["enabled"] = before
        origin, other, checkout = tmp / "origin", tmp / "other", tmp / "checkout"
        git(tmp, "init", "-q", "--bare", "-b", "main", str(origin))
        git(tmp, "clone", "-q", str(origin), str(other))
        git(other, "checkout", "-q", "-B", "main")
        (other / "batch-control.json").write_text(json.dumps(control, indent=2) + "\n")
        for path in ("recipes/a/a.toml", "data/failures/x", "data/metrics/x"):
            (other / path).parent.mkdir(parents=True)
            (other / path).write_text("\n")
        git(other, "add", ".")
        git(other, "commit", "-qm", "start")
        git(other, "push", "-q", "origin", "main")
        git(tmp, "clone", "-q", str(origin), str(checkout))

        control.update(enabled=after, reason="changed", disabled_at="2026-01-02T03:04:05Z")
        (other / "batch-control.json").write_text(json.dumps(control, indent=2) + "\n")
        git(other, "commit", "-qam", "switch")
        git(other, "push", "-q", "origin", "main")

        env = {"PATH": f"{tmp / 'bin'}:{os.environ['PATH']}", "HOME": str(tmp), "RUNNER_TEMP": str(tmp),
               "GITHUB_ENV": str(tmp / "env"), "BATCH_ID": "x", "INCLUDED_COUNT": "1",
               "EXCLUDED_COUNT": "0", "CONSTRAINED_COUNT": "0", "INCOMPLETE_COUNT": "0"}
        (tmp / "bin").mkdir()
        for name, text in (("gh", "echo https://example.invalid/pull/7"), ("sleep", ":")):
            (tmp / "bin" / name).write_text(f"#!/bin/sh\n{text}\n")
            (tmp / "bin" / name).chmod(0o755)
        # The scripts the job runs on the file before it commits.
        for eco in ("github", "homebrew", "default"):
            for command in (["check_breaker.sh", eco], ["update_breaker.sh", eco, "failure"]):
                subprocess.run([ROOT / "scripts" / command[0], *command[1:]], cwd=checkout, env=env,
                               check=True, capture_output=True)
        (checkout / "recipes/a/b.toml").write_text("\n")
        done = subprocess.run(["bash", "-e", "-c", script.replace("/tmp/", f"{tmp}/")], cwd=checkout,
                              env=env, capture_output=True, text=True)
        heads = git(origin, "for-each-ref", "--format=%(refname:short)", "refs/heads").split()
        ref = [h for h in heads if h.startswith("batch/")] if branch else ["main"]
        if done.returncode or len(ref) != 1:
            return done.returncode, heads, done.stderr[-400:]
        got = json.loads(git(origin, "show", f"{ref[0]}:batch-control.json"))
        # The commit has to carry the breakers, or it would show nothing.
        return got["enabled"], got["reason"], got["circuit_breaker"]["default"]["failures"]


for name, script, branch in (("the state commit", PERSIST, False), ("the pull request", OPEN_PR, True)):
    for before, after in ((True, False), (False, True)):
        got = commit_while_main_changes(script, before, after, branch)
        report(got == (after, "changed", 1),
               f"{name} keeps enabled={str(after).lower()} from main", got)

print(f"\n{passed} passed, {failed} failed")
sys.exit(1 if failed else 0)
