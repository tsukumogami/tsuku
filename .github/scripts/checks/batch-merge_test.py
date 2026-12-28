#!/usr/bin/env python3
"""Cases for batch-merge.py: when the batch's pull request is merged without a person.

The first part holds the script's two lists to the workflows. The second runs the script
against a stand-in for `gh` that gives made-up answers in the form GitHub documents.
Nothing here reaches the network, and the waiting takes no time.
"""
import contextlib, copy, importlib.util, io, json, os, re, sys, tempfile
from pathlib import Path

import yaml

ROOT = Path(__file__).resolve().parent.parent.parent.parent
WORKFLOWS = ROOT / ".github/workflows"
spec = importlib.util.spec_from_file_location("batch_merge", ROOT / ".github/scripts/batch-merge.py")
batch_merge = importlib.util.module_from_spec(spec)
spec.loader.exec_module(batch_merge)
passed = failed = 0


def report(ok, desc, detail=""):
    global passed, failed
    if ok:
        passed += 1
        print(f"  [PASS] {desc}")
    else:
        failed += 1
        print(f"  [FAIL] {desc} -- {detail}", file=sys.stderr)


print("the lists")


def matches(pattern, path):
    """GitHub's path filters: `*` stays inside a folder, `**` doesn't."""
    regex = re.escape(pattern).replace(r"\*\*/", "(.*/)?").replace(r"\*\*", ".*").replace(r"\*", "[^/]*")
    return re.fullmatch(regex, path) is not None


def runs_for(trigger, paths):
    """Whether a new pull request to main that changes these files starts the workflow."""
    trigger = trigger or {}
    unknown = set(trigger) - {"types", "branches", "paths"}
    assert not unknown, f"batch-merge_test.py doesn't know the filter {unknown}"
    if "opened" not in trigger.get("types", ["opened"]):
        return False
    if not any(matches(b, "main") for b in trigger.get("branches", ["main"])):
        return False
    if "paths" not in trigger:
        return True
    for path in paths:
        hit = False
        for pattern in trigger["paths"]:
            if matches(pattern.lstrip("!"), path):
                hit = not pattern.startswith("!")
        if hit:
            return True
    return False


RECIPE = ["recipes/d/demo.toml"]
RECORDS = ["data/failures/npm-2026-01-02T03-04-05Z.jsonl", "data/metrics/batch-runs-x.jsonl", "batch-control.json"]
workflows = {p.name: yaml.safe_load(p.read_text()) for p in sorted(WORKFLOWS.glob("*.y*ml"))}
started, by_records, other_kind = set(), set(), set()
for name, workflow in workflows.items():
    on = workflow[True]
    on = on if isinstance(on, dict) else dict.fromkeys([on] if isinstance(on, str) else on)
    if "pull_request" in on:
        if runs_for(on["pull_request"], RECIPE):
            started.add(name)
        elif runs_for(on["pull_request"], RECORDS):
            by_records.add(name)
    if "pull_request_target" in on:
        other_kind.add(name)
report(started == batch_merge.EXPECTED, "EXPECTED is what a new recipe starts",
       f"missing: {started - batch_merge.EXPECTED}, too many: {batch_merge.EXPECTED - started}")
report(not by_records and not other_kind, "no other workflow belongs on the list", (by_records, other_kind))

for name, skipped in batch_merge.SKIPPED.items():
    can_skip = {j.get("name", key) for key, j in workflows.get(name, {"jobs": {}})["jobs"].items() if "if" in j}
    report(name in batch_merge.EXPECTED and skipped <= can_skip,
           f"SKIPPED names jobs of {name} that can be skipped", skipped - can_skip)
installs = {j.get("name", "").partition(" (batch ")[0] for j in workflows["test-recipe.yml"]["jobs"].values()
            if " (batch " in j.get("name", "")}
report(installs == {*batch_merge.INSTALLS, "macOS x86_64"}, "INSTALLS names the platforms of test-recipe.yml", installs)

print("the script")

HEAD, OTHER = "a" * 40, "b" * 40
OK = {"status": "completed", "conclusion": "success"}


def installs_of(count=1):
    return [{"name": f"{p} (batch {n + 1}/{count})", **OK} for p in batch_merge.INSTALLS for n in range(count)]


class GitHub:
    """Answers like GitHub for one pull request whose checks have all passed."""

    def __init__(self):
        self.calls, self.comments, self.merges, self.polls = [], [], [], 0
        self.pull = {"state": "open", "draft": False, "base": {"ref": "main"},
                     "head": {"sha": HEAD, "ref": "batch/x", "repo": {"full_name": "owner/repo"}}}
        self.files = [{"filename": f, "status": "added"} for f in RECIPE + RECORDS[:2]]
        self.files.append({"filename": "batch-control.json", "status": "modified"})
        self.runs, self.jobs = [], {}
        for number, name in enumerate(sorted(batch_merge.EXPECTED)):
            self.runs.append({"id": number, "path": f".github/workflows/{name}", "event": "pull_request",
                              "head_sha": HEAD, "head_branch": "batch/x",
                              "head_repository": {"full_name": "owner/repo"}, "run_number": 50, "run_attempt": 1, **OK})
            self.jobs[number] = [{"name": "a job", **OK}] + [
                {"name": job, "status": "completed", "conclusion": "skipped"}
                for job in sorted(batch_merge.SKIPPED.get(name, ()))]
        self.jobs[self.run("test-recipe.yml")["id"]] += installs_of()
        self.checks = [{"app": {"slug": "github-actions"}, "status": "completed", "conclusion": "skipped"}]
        self.statuses = []
        self.merge_answers = [{"status": "pending", "details": {"message": "queued", "uuid": "u-1"}},
                              {"status": "merged", "details": {"message": "done", "sha": OTHER}}]
        self.refuse = None
        self.on_poll = lambda polls: None

    def run(self, name, event="pull_request"):
        return [r for r in self.runs if r["path"].endswith("/" + name) and r["event"] == event][0]

    def add_run(self, name, event="pull_request", **over):
        run = {**copy.deepcopy(self.run("test.yml")), "id": 100 + len(self.runs), "event": event,
               "path": f".github/workflows/{name}", **over}
        self.runs.append(run)
        self.jobs[run["id"]] = [{"name": "a job", **OK}]
        return run

    def gh(self, *args):
        self.calls.append(args)
        if self.refuse and any(self.refuse in a for a in args):
            raise batch_merge.Leave("GitHub refused a request")
        if args[:2] == ("pr", "comment"):
            self.comments.append(args[args.index("--body") + 1])
            return ""
        assert args[0] == "api", args
        path = args[1].removeprefix("repos/owner/repo/")
        base, _, query = path.partition("?")
        page = int((re.search(r"\bpage=(\d+)", query) or [0, "1"])[1])

        def listed(key, entries):
            return json.dumps({"total_count": len(entries), key: entries[(page - 1) * 100:page * 100]})

        if "merge-async" in base:
            if "PUT" in args:
                self.merges.append(args)
            return json.dumps(self.merge_answers.pop(0))
        if base == "pulls/7":
            return json.dumps({"changed_files": len(self.files), **self.pull})
        if base == "pulls/7/files":
            return json.dumps(self.files[(page - 1) * 100:page * 100])
        if base == "actions/runs":
            self.polls += page == 1
            self.on_poll(self.polls)
            return listed("workflow_runs", self.runs)
        if base.startswith("actions/runs/"):
            return listed("jobs", self.jobs[int(base.split("/")[2])])
        if base.endswith("/check-runs"):
            return listed("check_runs", self.checks)
        if base.endswith("/status"):
            return listed("statuses", self.statuses)
        raise AssertionError(args)


class Clock:
    def __init__(self):
        self.now, self.slept = 0, []

    def monotonic(self):
        return self.now

    def sleep(self, seconds):
        self.now += seconds
        self.slept.append(seconds)


def run_script(hub, **over):
    """Run `look`, then `finish` with what `look` wrote. Return (ready, reason, clock)."""
    clock, real = Clock(), (batch_merge.gh, batch_merge.time, dict(os.environ), sys.argv)
    batch_merge.time = clock
    if not hasattr(hub, "real_gh"):
        batch_merge.gh = hub.gh
    try:
        with tempfile.TemporaryDirectory() as tmp, contextlib.redirect_stdout(io.StringIO()), \
                contextlib.redirect_stderr(io.StringIO()):
            os.environ.update(REPO="owner/repo", PR_NUMBER="7", HEAD_SHA=HEAD, INCLUDED_COUNT="3",
                              GITHUB_OUTPUT=f"{tmp}/output")
            sys.argv = ["batch-merge.py", "look"]
            batch_merge.main()
            wrote = dict(l.split("=", 1) for l in Path(tmp, "output").read_text().splitlines())
            wrote.update(over)
            os.environ.update(READY=wrote["ready"], REASON=wrote["reason"])
            sys.argv = ["batch-merge.py", "finish"]
            batch_merge.main()
        return wrote["ready"], wrote["reason"], clock
    finally:
        batch_merge.gh, batch_merge.time = real[:2]
        os.environ.clear()
        os.environ.update(real[2])
        sys.argv = real[3]


hub = GitHub()
ready, reason, clock = run_script(hub)
report(ready == "true" and not hub.comments and len(hub.merges) == 1, "everything green: it merges",
       (ready, reason, hub.comments))
sent = hub.merges[0]
report(f"sha={HEAD}" in sent and sent[sent.index("bypass_rules=false") - 1] == "-F"
       and "merge_method=squash" in sent and "merge_action=direct_merge" in sent,
       "the merge names the commit it looked at and keeps main's rules", sent)
report(not any(a[:2] == ("pr", "merge") or a[1].endswith("/merge") for a in hub.calls),
       "it never uses another way to merge")


def left(desc, change, words="", waits=False, **over):
    """After this change to a green pull request, a person has to merge."""
    hub = GitHub()
    change(hub)
    ready, reason, clock = run_script(hub, **over)
    report(ready != "true" and not hub.merges and len(hub.comments) == 1 and words in hub.comments[0]
           and (sum(clock.slept) > 0) == waits and sum(clock.slept) <= batch_merge.WAIT_LIMIT,
           desc, (ready, reason, hub.comments, len(hub.merges), sum(clock.slept)))


def edit(name, **over):
    return lambda hub: hub.run(name).update(over)


def drop(name):
    return lambda hub: hub.runs.remove(hub.run(name))


def job(name, job_name, **over):
    def change(hub):
        jobs = hub.jobs[hub.run(name)["id"]]
        found = [j for j in jobs if j["name"] == job_name]
        found[0].update(over) if found else jobs.append({"name": job_name, **OK, **over})
    return change


def without_job(name, job_name):
    def change(hub):
        run = hub.run(name)["id"]
        hub.jobs[run] = [j for j in hub.jobs[run] if j["name"] != job_name]
    return change


for conclusion in ("failure", "cancelled", "timed_out", "action_required", "skipped", "neutral", "stale", None, "new"):
    left(f"a run that ended with {conclusion}", edit("test.yml", conclusion=conclusion), "test.yml didn't pass")
for name in sorted(batch_merge.EXPECTED):
    left(f"no run of {name} within two hours", drop(name), name, waits=True)
left("a run that is still going after two hours", edit("test.yml", status="in_progress", conclusion=None),
     "after two hours: test.yml", waits=True)
left("a run whose state is unknown", edit("test.yml", status="new"), "after two hours", waits=True)
left("the required check is red", edit("validate-pr-body.yml", conclusion="failure"), "validate-pr-body.yml")
left("a push run of the branch is red",
     lambda hub: hub.add_run("validate-recipe-structure.yml", "push", conclusion="failure"), "didn't pass")
left("a workflow that isn't on the list is red", lambda hub: hub.add_run("new.yml", conclusion="failure"), "new.yml")
left("a newer run of the same workflow is red",
     lambda hub: hub.add_run("test.yml", run_number=51, conclusion="failure"), "test.yml")
left("a job was skipped without a known reason", job("test.yml", "Validate Recipes", conclusion="skipped"), "skipped")
left("a skip that is known for another workflow only", job("test-recipe.yml", "Unit Tests", conclusion="skipped"),
     "skipped")
left("a job is red although its run is green", job("test.yml", "a job", conclusion="failure"), "didn't pass")
left("a run without a job", lambda hub: hub.jobs.update({hub.run("test.yml")["id"]: []}), "ran no job")
for platform in batch_merge.INSTALLS:
    left(f"no installs on {platform}", without_job("test-recipe.yml", f"{platform} (batch 1/1)"), platform)
left("one of two install jobs is missing", lambda hub: (
    hub.jobs.update({hub.run("test-recipe.yml")["id"]: installs_of(2)}),
    without_job("test-recipe.yml", "Linux arm64 (batch 2/2)")(hub)), "Linux arm64")
left("a check from outside the workflows is red", lambda hub: hub.checks.append(
    {"app": {"slug": "codecov"}, "status": "completed", "conclusion": "failure"}), "outside the workflows")
left("a check from outside the workflows is still going", lambda hub: hub.checks.append(
    {"app": {"slug": "codecov"}, "status": "queued", "conclusion": None}), "outside the workflows")
left("a status from outside the workflows is pending", lambda hub: hub.statuses.append({"state": "pending"}),
     "outside the workflows")

for file, status in ((".github/workflows/test.yml", "modified"), ("internal/recipe/recipes/d/demo.toml", "added"),
                     ("recipes/d/demo.toml", "modified"), ("recipes/d/demo.toml", "removed"),
                     ("recipes/d/demo.toml", "renamed"), ("recipes/d/demo.sh", "added"),
                     ("recipes/d/e/demo.toml", "added"), ("batch-control.json", "removed"),
                     ("data/queues/priority-queue.json", "modified"), ("data/metrics/x.jsonl", "removed")):
    left(f"{file} {status}", lambda hub: hub.files.append({"filename": file, "status": status}), "changes a file")
left("a file on the second page", lambda hub: hub.files.extend(
    [{"filename": f"recipes/d/demo-{n}.toml", "status": "added"} for n in range(120)]
    + [{"filename": "go.mod", "status": "modified"}]), "changes a file")
left("no recipe", lambda hub: hub.files.pop(0), "adds no recipe")
left("another head", lambda hub: hub.pull["head"].update(sha=OTHER), "branch was changed")
left("a branch in a fork", lambda hub: hub.pull["head"].update(repo={"full_name": "else/repo"}), "another repository")
left("a green run of another branch hides nothing", lambda hub: (
    hub.run("validate-pr-body.yml").update(conclusion="failure"),
    hub.add_run("validate-pr-body.yml", run_number=51, head_branch="other")), "another commit or branch")
left("a run of a fork", lambda hub: hub.add_run("test.yml", head_repository={"full_name": "else/repo"}),
     "another commit or branch")
left("another base", lambda hub: hub.pull.update(base={"ref": "other"}), "doesn't go to main")
left("a draft", lambda hub: hub.pull.update(draft=True), "draft")


def later(change, poll=2):
    """The change comes while the script waits or reads."""
    def prepare(hub):
        hub.on_poll = lambda polls: change(hub) if polls == poll else None
    return prepare


left("the branch is pushed to while the jobs are read",
     lambda hub: setattr(hub, "on_poll", lambda polls: hub.pull["head"].update(sha=OTHER)), "branch was changed")
left("a run turns red while the jobs are read",
     later(lambda hub: hub.run("test.yml").update(run_attempt=2, conclusion="failure")), "test.yml")

for part in ("pulls/7", "pulls/7/files", "actions/runs?", "/jobs?", "/check-runs", "/status?"):
    left(f"GitHub refuses {part}", lambda hub: setattr(hub, "refuse", part), "refused a request")


def garbled(part, answer):
    def change(hub):
        real = hub.gh
        hub.gh = lambda *args: answer if part in args[1] else real(*args)
    return change


for part, answer in (("pulls/7", "{}"), ("pulls/7", "<html>"), ("actions/runs?", "[]"), ("actions/runs?", ""),
                     ("/jobs?", '{"total_count": 1, "jobs": [{}]}'), ("/check-runs", "null")):
    left(f"an answer that can't be read: {part} {answer!r}", garbled(part, answer), "couldn't be read")
left("a list that isn't complete", garbled("actions/runs?", '{"total_count": 3, "workflow_runs": []}'), "complete")
left("the look was cut off", lambda hub: None, "didn't finish", ready="", reason="")


def merges(desc, change, waited=None):
    hub = GitHub()
    change(hub)
    ready, reason, clock = run_script(hub)
    before = [s for s in clock.slept if s == batch_merge.WAIT_STEP]
    report(ready == "true" and len(hub.merges) == 1 and not hub.comments
           and (waited is None or len(before) == waited), desc, (ready, reason, hub.comments, len(before)))
    return hub


def missing_at_first(hub):
    run = hub.run("test-recipe.yml")
    hub.runs.remove(run)
    hub.on_poll = lambda polls: hub.runs.append(run) if polls == 3 else None


def slow(hub):
    hub.run("test.yml").update(status="queued", conclusion=None)
    hub.on_poll = lambda polls: hub.run("test.yml").update(OK) if polls == 24 else None


merges("it waits for a run that isn't there yet", missing_at_first, waited=2)
hub = merges("it waits for a run that is still going", slow, waited=23)
report(sum("/jobs?" in a[1] for a in hub.calls) == len(hub.runs) and hub.polls == 25,
       "while it waits, it asks once in five minutes and reads no jobs", hub.polls)
merges("the newest attempt counts", edit("test.yml", run_attempt=2))
merges("the newest run counts", lambda hub: hub.add_run("test.yml", run_number=49, conclusion="cancelled"))
merges("it looks again if a run was repeated while it read",
       later(lambda hub: hub.run("test.yml").update(run_attempt=2)), waited=1)
merges("several install jobs", lambda hub: hub.jobs.update({hub.run("test-recipe.yml")["id"]: installs_of(3)}))
merges("more than a hundred jobs", lambda hub: hub.jobs[hub.run("test.yml")["id"]].extend(
    [{"name": f"job {n}", **OK} for n in range(150)]))

for state in ("before", "after"):
    hub = GitHub()
    close = lambda polls: hub.pull.update(state="closed")
    close(0) if state == "before" else setattr(hub, "on_poll", close)
    ready, _, _ = run_script(hub)
    report(ready == "closed" and not hub.merges and not hub.comments,
           f"somebody closed or merged it {state} the look: nothing happens", (ready, hub.comments))

PENDING = {"status": "pending", "details": {"message": "queued", "uuid": "u-1"}}
for desc, answers, words in (
    ("GitHub says the merge failed", [PENDING, {"status": "failed", "details": {"message": "no"}}], "didn't merge it"),
    ("GitHub puts it into a queue", [{"status": "enqueued", "details": {"message": "queued"}}], "didn't merge it"),
    ("a state nobody knows", [{"status": "new", "details": {}}], "didn't merge it"),
    ("an answer without a state", [{"message": "x"}], "couldn't be read"),
    ("a pending merge without a number", [{"status": "pending", "details": {}}], "couldn't be read"),
    ("no result within ten minutes", [PENDING] * 100, "after ten minutes"),
):
    hub = GitHub()
    hub.merge_answers = list(answers)
    ready, _, _ = run_script(hub)
    report(ready == "true" and len(hub.merges) == 1 and len(hub.comments) == 1 and words in hub.comments[0]
           and not any(a[:2] == ("pr", "merge") or a[1].endswith("/merge") for a in hub.calls),
           f"{desc}: a person merges", hub.comments)
hub = GitHub()
hub.merge_answers = [PENDING, "<html>", PENDING, {"status": "merged", "details": {}}]
real = hub.gh
hub.gh = lambda *args: "<html>" if "merge-async/u-1" in args[1] and len(hub.merge_answers) == 3 \
    and hub.merge_answers.pop(0) else real(*args)
run_script(hub)
report(len(hub.merges) == 1 and not hub.comments and not hub.merge_answers,
       "one unreadable answer about a merge that goes on: it asks again", hub.comments)
hub = GitHub()
hub.merge_answers = [{"status": "failed", "details": {}}]
real_too = hub.gh
hub.gh = lambda *args: (hub.pull.update(state="closed") if "merge-async" in args[1] else None, real_too(*args))[1]
run_script(hub)
report(not hub.comments, "somebody merged it just before: no comment says it wasn't", hub.comments)
hub = GitHub()
hub.refuse = "merge-async"
run_script(hub)
report(len(hub.comments) == 1 and "refused" in hub.comments[0], "GitHub refuses the merge: a person merges", hub.comments)

print("the real call")

with tempfile.TemporaryDirectory() as tmp:
    fake = Path(tmp, "gh")
    fake.write_text(f'#!/bin/sh\necho "$@" >> {tmp}/calls\n[ "$1" = pr ] && exit 0\necho "HTTP 403" >&2\nexit 1\n')
    fake.chmod(0o755)
    path, os.environ["PATH"] = os.environ["PATH"], f"{tmp}:{os.environ['PATH']}"

    class Refusing:
        real_gh = True
    try:
        ready, reason, _ = run_script(Refusing())
    finally:
        os.environ["PATH"] = path
    calls = Path(tmp, "calls").read_text().splitlines()
    report(ready == "false" and calls[0] == "api repos/owner/repo/pulls/7" and len(calls) == 2
           and calls[1].startswith("pr comment 7 --repo owner/repo --body This pull request wasn't merged"),
           "a refused read ends with a comment and nothing else", (ready, reason, calls))

print(f"\n{passed} passed, {failed} failed")
sys.exit(1 if failed else 0)
