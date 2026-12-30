#!/usr/bin/env python3
"""Whether batch-operations.yml keeps to `enabled` in batch-control.json (#3036).

The steps of "Pre-flight Checks" run as the file has them, in a local clone. What they
write then decides, by the conditions in the file, which other jobs would start. No
workflow is started, no other job's steps run, and nothing here reaches the network.
"""
import json, os, re, shutil, subprocess, sys, tempfile
from pathlib import Path

import yaml

ROOT = Path(__file__).resolve().parent.parent.parent.parent
SCRIPT = ".github/scripts/batch-schedule.sh"
JOBS = yaml.safe_load((ROOT / ".github/workflows/batch-operations.yml").read_text())["jobs"]
FIRST = "pre-flight"
passed = failed = 0


def report(ok, desc, detail=""):
    global passed, failed
    if ok:
        passed += 1
        print(f"  [PASS] {desc}")
    else:
        failed += 1
        print(f"  [FAIL] {desc} -- {detail}", file=sys.stderr)


def git(folder, *args):
    return subprocess.run(["git", "-C", str(folder), "-c", "user.name=t", "-c", "user.email=t@example.invalid",
                           "-c", "commit.gpgsign=false", *args],
                          check=True, capture_output=True, text=True).stdout


def commit(repo, control):
    """Give main this control file, or none."""
    file = repo / "batch-control.json"
    if control is None:
        file.unlink(missing_ok=True)
    else:
        file.write_text(control)
    git(repo, "add", "-A")
    git(repo, "commit", "-q", "--allow-empty", "-m", "control")
    git(repo, "push", "-q", "origin", "main")


def holds(condition, scope, values):
    """Evaluate `<scope>.<id>.outputs.<name> == '<text>'`, the only form allowed here.

    Anything else, always() above all, could start a job or a step after a failure.
    """
    found = re.fullmatch(rf"{scope}\.([\w-]+)\.outputs\.(\w+) == '([^']*)'", condition)
    assert found, f"this test can't judge the condition: {condition}"
    return values.get(found[1], {}).get(found[2], "") == found[3]


def pre_flight(checkout, tmp, event):
    """Run the job's steps. Returns whether it passed, its outputs and what it printed."""
    job, written, printed = JOBS[FIRST], {}, ""
    assert "if" not in job and "continue-on-error" not in job
    for number, step in enumerate(job["steps"]):
        if number == 0:
            # `checkout` stands for this one: the event's commit alone, with no history.
            assert step["uses"].startswith("actions/checkout@")
            assert set(step.get("with", {})) <= {"persist-credentials"}
            continue
        assert set(step) <= {"name", "id", "if", "run"}, f"this test can't judge the step: {step}"
        if "if" in step and not holds(step["if"], "steps", written):
            continue
        output = tmp / f"output-{number}"
        output.touch()
        done = subprocess.run(["bash", "-e", "-c", step["run"]], cwd=checkout, capture_output=True, text=True,
                              env={"PATH": os.environ["PATH"], "HOME": str(tmp), "GITHUB_OUTPUT": str(output),
                                   "GITHUB_EVENT_NAME": event})
        printed += done.stdout + done.stderr
        written[step.get("id")] = dict(line.split("=", 1) for line in output.read_text().splitlines())
        if done.returncode:
            return False, {}, printed
    outputs = {}
    for name, text in job["outputs"].items():
        found = re.fullmatch(r"\$\{\{ steps\.([\w-]+)\.outputs\.(\w+) \}\}", text)
        assert found, f"this test can't judge the output: {text}"
        outputs[name] = written.get(found[1], {}).get(found[2], "")
    return True, outputs, printed


def run(event, control, main=None, unreachable=False):
    """A run on a commit with `control`. With `main`, main has moved on to that since."""
    with tempfile.TemporaryDirectory() as folder:
        tmp = Path(folder)
        origin, other, checkout = tmp / "origin", tmp / "other", tmp / "checkout"
        git(tmp, "init", "-q", "--bare", "-b", "main", str(origin))
        git(tmp, "clone", "-q", str(origin), str(other))
        git(other, "checkout", "-q", "-B", "main")
        (other / SCRIPT).parent.mkdir(parents=True)
        shutil.copy(ROOT / SCRIPT, other / SCRIPT)
        commit(other, control)
        git(tmp, "clone", "-q", "--depth=1", f"file://{origin}", str(checkout))
        git(checkout, "checkout", "-q", "--detach")
        if main is not None:
            commit(other, main)
        if unreachable:
            git(checkout, "remote", "set-url", "origin", f"{folder}/gone")
        ok, outputs, printed = pre_flight(checkout, tmp, event)
    # A job whose condition has no status function is skipped when the job it needs failed.
    started = [JOBS[name]["name"] for name in JOBS if name != FIRST
               and ok and holds(JOBS[name]["if"], "needs", {FIRST: outputs})]
    return ok, started, outputs.get("disabled_ecosystems", ""), printed


others = [name for name in JOBS if name != FIRST]
report(others and all(JOBS[name].get("needs") in (FIRST, [FIRST]) and JOBS[name].get("if") for name in others),
       "every other job waits for Pre-flight Checks and has a condition", others)

ON, OFF = '{"enabled": true}', '{"enabled": false, "reason": "a reason"}'
# The repository's own file, switched on, so that its real shape is tried too.
OWN = json.loads((ROOT / "batch-control.json").read_text())
OWN["enabled"] = True
WORK = ["Batch Processing"]

for event, how in (("schedule", "scheduled"), ("workflow_dispatch", "by hand")):
    print(f"A run {how}")

    for desc, args in (("off", (OFF,)), ("switched off after the run's commit", (ON, OFF))):
        ok, started, _, printed = run(event, *args)
        report(ok and started == [], f"{desc}: no other job starts", (ok, started, printed))
        shown = [l for l in printed.splitlines() if re.match(r"::(notice|warning)::.*a reason$", l)]
        report(len(shown) == 1, f"{desc}: the run shows the reason", printed)

    for desc, args, disabled in (
        ("on, in the repository's own file", (json.dumps(OWN, indent=2),), ",".join(OWN.get("disabled_ecosystems") or [])),
        ("on, with ecosystems disabled", ('{"enabled": true, "disabled_ecosystems": ["npm", "pypi"]}',), "npm,pypi"),
        ("switched on after the run's commit", (OFF, ON), ""),
    ):
        got = run(event, *args)
        report(got[:3] == (True, WORK, disabled), f"{desc}: Batch Processing starts", got)

    for desc, content in (
        ("no file", None),
        ("an empty file", ""),
        ("not JSON", "<<<<<<< x"),
        ("no field", "{}"),
        ("null", '{"enabled": null}'),
        ('the text "false"', '{"enabled": "false"}'),
        ('the text "true"', '{"enabled": "true"}'),
        ("the number 0", '{"enabled": 0}'),
    ):
        ok, started, _, printed = run(event, content)
        report(not ok and started == [] and "::error::" in printed,
               f"{desc}: the run fails, and no other job starts", (ok, started, printed))

    ok, started, _, printed = run(event, ON, unreachable=True)
    report(not ok and started == [] and "::error::" in printed,
           "main can't be reached: the run fails, and no other job starts", (ok, started, printed))

print(f"\n{passed} passed, {failed} failed")
sys.exit(1 if failed else 0)
