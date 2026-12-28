#!/usr/bin/env python3
"""Merge the batch's pull request once all of its checks have passed.

    batch-merge.py look      wait for the checks, and write ready=... to GITHUB_OUTPUT
    batch-merge.py finish    merge, or say on the pull request why a person has to

Both read REPO, PR_NUMBER and HEAD_SHA. `finish` also reads READY and REASON, which `look`
wrote, and INCLUDED_COUNT for the commit message.

When in doubt, a person merges. That goes for every case this script doesn't know, and for
an answer from GitHub that is refused or can't be read.

`look` reads the workflow runs at the pull request's head commit, not its list of checks:
the list is still short right after the pull request was opened, while a run is there as
soon as its workflow starts and ends with its last job.
"""
import contextlib, json, os, re, subprocess, sys, time

# The workflows that run for every pull request that adds a recipe to recipes/.
# checks/batch-merge_test.py works this list out from the workflows' triggers.
EXPECTED = {
    "check-artifacts.yml", "deploy-website.yml", "lifecycle.yml", "lint-workflows.yml",
    "platform-integration.yml", "test-recipe.yml", "test.yml", "validate-embedded-deps.yml",
    "validate-golden-execution.yml", "validate-pr-body.yml", "validate-recipe-golden-files.yml",
    "validate-recipe-structure.yml", "validate-skill-content.yml",
}
# The jobs such a pull request skips, because it adds nothing they test. GitHub leaves the
# expressions in a skipped job's name as they are.
SKIPPED = {
    "test.yml": {
        "Unit Tests", "Lint Tests", "Functional Tests", "Rust: ${{ matrix.os }}",
        "LLM Integration Tests", "LLM Quality Gate",
    },
    # Pull requests never run it. The batch installs the recipes on Intel Macs itself.
    "test-recipe.yml": {
        "macOS x86_64 (batch ${{ matrix.batch.batch_id }}/${{ needs.build.outputs.darwin_batch_count }})",
    },
    # These run the plans in testdata/, and the last one replaces the registry's jobs.
    "validate-golden-execution.yml": {
        "Coverage: ${{ matrix.recipe }}", "${{ matrix.tool }} (${{ matrix.platform }})",
        "macOS (darwin-arm64)", "Linux Containers (${{ matrix.family }})",
        "Registry Execution (R2 Unavailable)",
    },
}
# What the lists above were made for: new recipes, and the batch's own records.
FILES = (
    (re.compile(r"recipes/[a-z0-9]/[a-z0-9][A-Za-z0-9._@+-]*\.toml"), {"added"}),
    (re.compile(r"data/(failures|metrics)/[A-Za-z0-9][A-Za-z0-9._-]*\.jsonl"), {"added", "modified"}),
    (re.compile(r"batch-control\.json"), {"modified"}),
)
INSTALLS = "Linux x86_64", "Linux arm64", "macOS arm64"

WAIT_LIMIT = 2 * 60 * 60
WAIT_STEP = 5 * 60
MERGE_LIMIT = 10 * 60
MERGE_STEP = 15


class Leave(Exception):
    """A person has to merge, for the reason given."""


class Closed(Exception):
    """Somebody merged or closed the pull request already."""


def require(ok, reason):
    if not ok:
        raise Leave(reason)


def gh(*args):
    done = subprocess.run(["gh", *args], capture_output=True, text=True, timeout=120)
    if done.returncode:
        print(done.stderr.strip(), file=sys.stderr)
        raise Leave("GitHub refused a request")
    return done.stdout


def api(path, *args):
    return json.loads(gh("api", f"repos/{os.environ['REPO']}/{path}", *args))


def pages(path, key=None, total=None):
    """Every entry of a list that GitHub hands out in pages."""
    found, page = [], 1
    while True:
        answer = api(f"{path}{'&' if '?' in path else '?'}per_page=100&page={page}")
        entries = answer if key is None else answer[key]
        found += entries
        count = total if key is None else answer["total_count"]
        if len(found) >= count or not entries:
            require(len(found) == count, "a list from GitHub wasn't complete")
            return found
        page += 1


def look_at_pull_request(number, head):
    pull = api(f"pulls/{number}")
    if pull["state"] != "open":
        raise Closed()
    require(pull["head"]["sha"] == head, "the branch was changed after the batch pushed it")
    require(pull["base"]["ref"] == "main", "the pull request doesn't go to main")
    require(pull["draft"] is False, "the pull request is a draft")
    require(pull["head"]["repo"]["full_name"] == os.environ["REPO"], "the branch is in another repository")
    files = pages(f"pulls/{number}/files", total=pull["changed_files"])
    for file in files:
        require(any(kind.fullmatch(file["filename"]) and file["status"] in how for kind, how in FILES),
                "it changes a file that a batch doesn't change")
    require(any(file["filename"].startswith("recipes/") for file in files), "it adds no recipe")
    return pull["head"]["ref"]


def newest_runs(head, branch):
    """The newest run of each workflow at the commit, by file name and event.

    If somebody repeats a job, GitHub lists the run with its newest attempt.
    """
    newest = {}
    for run in pages(f"actions/runs?head_sha={head}", "workflow_runs"):
        require(run["head_sha"] == head and run["head_branch"] == branch
                and run["head_repository"]["full_name"] == os.environ["REPO"],
                "there is a run of another commit or branch")
        key = run["path"].partition("@")[0].rpartition("/")[2], run["event"]
        if key not in newest or run["run_number"] > newest[key]["run_number"]:
            newest[key] = run
    return newest


def still_open(runs):
    """The names of what is missing or still going. Raises Leave if a run isn't green."""
    names = []
    for (file, _), run in runs.items():
        if run["status"] != "completed":
            names.append(file)
        else:
            require(run["conclusion"] == "success", f"{file} didn't pass")
    names += [file for file in EXPECTED if (file, "pull_request") not in runs]
    return sorted(set(names))


def look_at_jobs(file, jobs):
    require(jobs, f"{file} ran no job")
    for job in jobs:
        if job["conclusion"] == "skipped":
            require(job["name"] in SKIPPED.get(file, ()), f"{file} skipped a job that should have run")
        else:
            require(job["status"] == "completed" and job["conclusion"] == "success",
                    f"a job of {file} didn't pass")


def look_at_installs(jobs):
    """Each platform's installs are split into numbered jobs, and all of them have to be there."""
    for platform in INSTALLS:
        found = [re.fullmatch(re.escape(platform) + r" \(batch (\d+)/(\d+)\)", job["name"]) for job in jobs]
        found = sorted((int(m[1]), int(m[2])) for m in found if m)
        require(found and found == [(n + 1, len(found)) for n in range(len(found))],
                f"the installs on {platform} aren't all there")


def look_at_other_checks(head):
    """Checks that don't come from a workflow."""
    for check in pages(f"commits/{head}/check-runs", "check_runs"):
        if check["app"]["slug"] != "github-actions":
            require(check["status"] == "completed" and check["conclusion"] == "success",
                    "a check from outside the workflows didn't pass")
    for status in pages(f"commits/{head}/status", "statuses"):
        require(status["state"] == "success", "a status from outside the workflows isn't green")


def attempts(runs):
    return {key: (run["id"], run["run_attempt"]) for key, run in runs.items()}


def look(number, head):
    """Return once everything has passed. Every other end is a Leave or a Closed."""
    branch = look_at_pull_request(number, head)
    end = time.monotonic() + WAIT_LIMIT
    while True:
        runs = newest_runs(head, branch)
        waiting = still_open(runs)
        if not waiting:
            for (file, event), run in runs.items():
                jobs = pages(f"actions/runs/{run['id']}/jobs?filter=latest", "jobs")
                look_at_jobs(file, jobs)
                if (file, event) == ("test-recipe.yml", "pull_request"):
                    look_at_installs(jobs)
            look_at_other_checks(head)
            look_at_pull_request(number, head)
            # A run may have started or been repeated while its jobs were read.
            again = newest_runs(head, branch)
            if not still_open(again) and attempts(again) == attempts(runs):
                return
            waiting = ["a new or repeated run"]
        require(time.monotonic() + WAIT_STEP <= end,
                "not everything had finished after two hours: " + ", ".join(waiting))
        print("Waiting for " + ", ".join(waiting), flush=True)
        time.sleep(WAIT_STEP)


def merge(number, head):
    """Merge the commit that was looked at.

    `sha` makes GitHub refuse if the branch has another head by then. `bypass_rules` keeps
    main's rules in place whatever the token may do. The answer comes before the merge is
    done, so its result has to be asked for.
    """
    count = os.environ["INCLUDED_COUNT"]
    answer = api(f"pulls/{number}/merge-async", "-X", "PUT", "-f", f"sha={head}",
                 "-f", "merge_method=squash", "-f", "merge_action=direct_merge", "-F", "bypass_rules=false",
                 "-f", f"commit_title=feat(recipes): add batch recipes ({count} recipes) (#{number})",
                 "-f", f"commit_message=Batch generation of {count} packages. "
                       "All recipes passed validation across platform environments.")
    end = time.monotonic() + MERGE_LIMIT
    while answer["status"] == "pending":
        require(time.monotonic() + MERGE_STEP <= end, "GitHub hadn't finished the merge after ten minutes")
        uuid = answer["details"]["uuid"]
        time.sleep(MERGE_STEP)
        try:
            answer = api(f"pulls/{number}/merge-async/{uuid}")
        except (Leave, ValueError, subprocess.TimeoutExpired):
            pass  # The merge goes on without us, so ask again until the time is up.
    print(json.dumps(answer))
    require(answer["status"] == "merged", "GitHub didn't merge it")


def is_closed(number):
    return api(f"pulls/{number}")["state"] == "closed"


def in_doubt(step, *args):
    """Run a step. Return None if it got through, or the reason why a person has to merge."""
    try:
        step(*args)
    except Leave as why:
        return str(why)
    except Closed:
        raise
    except Exception as error:
        print(f"{type(error).__name__}: {error}", file=sys.stderr)
        return "an answer from GitHub couldn't be read"
    return None


def main():
    number, head = os.environ["PR_NUMBER"], os.environ["HEAD_SHA"]
    require(re.fullmatch(r"[0-9]+", number) and re.fullmatch(r"[0-9a-f]{40}", head), "no pull request given")
    if sys.argv[1:] == ["look"]:
        try:
            reason = in_doubt(look, number, head)
            ready = "false" if reason else "true"
        except Closed:
            ready, reason = "closed", None
        with open(os.environ["GITHUB_OUTPUT"], "a") as output:
            output.write(f"ready={ready}\nreason={reason or ''}\n")
        print(reason or f"ready={ready}")
    elif sys.argv[1:] == ["finish"]:
        ready = os.environ["READY"]
        if ready == "closed":
            print("The pull request is closed already")
            return
        if ready == "true":
            reason = in_doubt(merge, number, head)
            with contextlib.suppress(Exception):
                if reason and is_closed(number):
                    print(f"The pull request is closed or merged by now ({reason})")
                    return
        else:
            reason = os.environ["REASON"] or "looking at the checks didn't finish"
        if reason is None:
            print("Merged")
            return
        print(f"::warning::Leaving the merge to a person: {reason}")
        # A merge that was asked for may still go through, so don't say that it didn't.
        what = "The automatic merge couldn't be confirmed" if ready == "true" else "This pull request wasn't merged automatically"
        gh("pr", "comment", number, "--repo", os.environ["REPO"], "--body",
           f"{what}: {reason}. Please review, and merge manually if it's still open.")
    else:
        sys.exit("usage: batch-merge.py look|finish")


if __name__ == "__main__":
    main()
