#!/usr/bin/env python3
"""Cases for batch-import.py, and for how batch-generate.yml uses it.

The first part runs the script on made-up artifacts and compares the checkout afterwards
with the files that should have arrived. It also runs it over the repository's own recipes,
failure records and queue, which must all fit.

The second part reads the workflow: which job holds which token, where the app's secrets
are named, and that no `run:` block has a file list or an input pasted into it.

Nothing here reaches the network or installs a package.
"""
import json, os, re, shutil, subprocess, sys, tempfile
from pathlib import Path

HERE = Path(__file__).resolve().parent
ROOT = HERE.parent.parent.parent
SCRIPT = HERE.parent / "batch-import.py"
WORKFLOW = ROOT / ".github" / "workflows" / "batch-generate.yml"
STAMP = "2026-01-02T03-04-05Z"

passed = failed = 0


def report(ok, desc, detail=""):
    global passed, failed
    if ok:
        passed += 1
        print(f"  [PASS] {desc}")
    else:
        failed += 1
        print(f"  [FAIL] {desc} -- {detail}", file=sys.stderr)


def recipe(name, extra=""):
    return (f'[metadata]\nname = "{name}"\n{extra}\n[[steps]]\naction = "homebrew"\n'
            f'formula = "{name}"\n')


def failure(ecosystem="npm", **over):
    record = {"package_id": f"{ecosystem}:demo", "category": "install_failed",
              "message": "Error: <no> & \"such\"\nfile", "timestamp": "2026-01-02T03:04:05.123456789Z"}
    record.update(over)
    return record


def failure_file(ecosystem="npm", failures=None, **over):
    record = {"schema_version": 1, "ecosystem": ecosystem, "environment": "linux-glibc-x86_64",
              "updated_at": STAMP, "failures": failures if failures is not None else [failure(ecosystem)]}
    record.update(over)
    return json.dumps(record) + "\n"


class Case:
    """An artifact, an empty checkout, and one run of the script."""

    def __enter__(self):
        self.tmp = Path(tempfile.mkdtemp())
        self.artifact, self.checkout = self.tmp / "artifact", self.tmp / "checkout"
        self.artifact.mkdir()
        self.checkout.mkdir()
        return self

    def __exit__(self, *_):
        shutil.rmtree(self.tmp)

    def put(self, path, content, root=None):
        target = (root or self.artifact) / path
        target.parent.mkdir(parents=True, exist_ok=True)
        target.write_bytes(content if isinstance(content, bytes) else content.encode())
        return target

    def run(self, *args):
        done = subprocess.run([sys.executable, "-I", str(SCRIPT), *map(str, args)],
                              capture_output=True, text=True)
        self.code, self.out = done.returncode, done.stdout + done.stderr
        return self

    def recipes(self, *extra):
        return self.run("recipes", "--from", self.artifact, "--checkout", self.checkout,
                        "--list", self.tmp / "list", *extra)

    def records(self):
        return self.run("records", "--from", self.artifact, "--checkout", self.checkout,
                        "--counts", self.tmp / "counts")

    def results(self, names, files):
        (self.tmp / "list").write_text("".join(f"recipes/{n[0].lower()}/{n}.toml\n" for n in names))
        for job, content in files.items():
            text = content if isinstance(content, str) else json.dumps(content)
            self.put(f"{job}/validation-results-{job}.json", text)
        return self.run("results", "--from", self.artifact, "--list", self.tmp / "list",
                        "--into", self.checkout)

    def arrived(self):
        return sorted(str(p.relative_to(self.checkout)) for p in self.checkout.rglob("*")
                      if not p.is_dir())

    def lines(self, name):
        return (self.tmp / name).read_text().splitlines()


print("batch-import.py recipes")

with Case() as c:
    good = ["recipes/d/demo.toml", "recipes/g/gtk+.toml", "recipes/i/icu4c@78.toml",
            "recipes/7/7zip.toml", "recipes/a/a.b_c-d.toml"]
    for path in good:
        c.put(path, recipe(Path(path).name[:-5]))
    c.recipes("--parse", "--run-command-list", c.tmp / "rc")
    report(c.code == 0 and c.arrived() == sorted(good), "recipes with fitting names arrive", c.out)
    report(sorted(c.lines("list")) == sorted(good), "the list names the recipes that arrived", c.lines("list"))
    report(all((c.checkout / p).read_bytes() == (c.artifact / p).read_bytes() for p in good),
           "a recipe arrives unchanged")

unfit = {
    "a name with a space": ("recipes/d/de mo.toml", recipe("de mo")),
    "a name with a semicolon": ("recipes/d/de;mo.toml", recipe("de;mo")),
    "a name with a dollar sign": ("recipes/d/de$mo.toml", recipe("de$mo")),
    "a name with a line break": ("recipes/d/de\nmo.toml", recipe("demo")),
    "a name with a quote": ("recipes/d/de'mo.toml", recipe("de'mo")),
    "a name with two dots in a row": ("recipes/d/de..mo.toml", recipe("de..mo")),
    "a name that starts with a hyphen": ("recipes/-/-demo.toml", recipe("-demo")),
    "a name with a letter outside ASCII": ("recipes/d/démo.toml", recipe("démo")),
    "a name of 129 characters": ("recipes/d/" + "d" * 129 + ".toml", recipe("d" * 129)),
    "a recipe in another letter's folder": ("recipes/x/demo.toml", recipe("demo")),
    "a recipe one folder deeper": ("recipes/d/x/demo.toml", recipe("demo")),
    "a recipe without a letter's folder": ("recipes/demo.toml", recipe("demo")),
    "a file that isn't a recipe": ("recipes/d/demo.sh", "true\n"),
    "a discovery entry": ("recipes/discovery/d/de/demo.json", "{}"),
    "a recipe over the size limit": ("recipes/d/demo.toml", recipe("demo") + "#" * (256 * 1024)),
    "a recipe that isn't UTF-8": ("recipes/d/demo.toml", b"[metadata]\nname = \"\xff\"\n"),
    "a recipe with a control character": ("recipes/d/demo.toml", recipe("demo", "# \x1b[2J")),
}
for desc, (path, content) in unfit.items():
    with Case() as c:
        c.put("recipes/o/other.toml", recipe("other"))
        c.put(path, content)
        c.recipes()
        report(c.code == 0 and c.arrived() == ["recipes/o/other.toml"]
               and c.lines("list") == ["recipes/o/other.toml"]
               and c.out.count("::warning::") == 1 and len(c.out.splitlines()) == 2,
               f"{desc} is left out with one warning, the other recipe arrives", c.out)

with Case() as c:
    c.put("recipes/d/demo.toml", "main's own\n", c.checkout)
    c.put("recipes/d/demo.toml", recipe("demo"))
    c.recipes()
    report(c.code == 0 and (c.checkout / "recipes/d/demo.toml").read_text() == "main's own\n"
           and c.lines("list") == [] and "already in the checkout" in c.out,
           "a recipe already in the checkout stays as it is", c.out)

with Case() as c:
    outside = c.put("outside.toml", recipe("demo"), c.tmp)
    (c.artifact / "recipes/d").mkdir(parents=True)
    (c.artifact / "recipes/d/demo.toml").symlink_to(outside)
    (c.artifact / "recipes/e").symlink_to(c.artifact / "recipes/d")
    c.recipes()
    report(c.code == 0 and c.arrived() == [] and c.out.count("::warning::") == 2,
           "a link to a file or a folder is left out", c.out)

with Case() as c:
    c.put("elsewhere/d/demo.toml", recipe("demo"), c.tmp)
    (c.artifact / "recipes").symlink_to(c.tmp / "elsewhere")
    c.recipes()
    report(c.code == 0 and c.arrived() == [] and "::warning::" in c.out,
           "nothing is taken if recipes/ is a link", c.out)

with Case() as c:
    for path in (".github/workflows/x.yml", "scripts/x.sh", "data/queues/priority-queue.json"):
        c.put(path, "x")
    c.recipes()
    report(c.code == 0 and c.arrived() == [], "`recipes` takes nothing outside recipes/", c.arrived())

for desc, text in {
    "a file that isn't TOML": "[metadata\n",
    "a recipe under another name": recipe("other"),
    "a recipe without a name": "[metadata]\n",
    "a recipe without steps": '[metadata]\nname = "demo"\n',
    "a step without an action": '[metadata]\nname = "demo"\n[[steps]]\nformula = "demo"\n',
    "a table in upper case": recipe("demo") + '\n[[Steps]]\naction = "homebrew"\n',
    "a table with a letter outside ASCII": recipe("demo") + '\n[["ſteps"]]\naction = "homebrew"\n',
    "a metadata key in upper case": '[metadata]\nname = "demo"\nName = "demo"\n[[steps]]\naction = "homebrew"\n',
    "a step's key in upper case": recipe("demo") + 'Formula = "demo"\n',
}.items():
    with Case() as c:
        c.put("recipes/d/demo.toml", text)
        c.recipes("--parse")
        report(c.code == 0 and c.arrived() == [] and "::warning::" in c.out,
               f"with --parse, {desc} is left out", c.out)

for desc, line in {"double quotes": 'action = "run_command"', "single quotes": "action = 'run_command'",
                   "no spaces": 'action="run_command"'}.items():
    with Case() as c:
        c.put("recipes/d/demo.toml", recipe("demo") + f"\n[[steps]]\n{line}\n")
        c.put("recipes/o/other.toml", recipe("other", '# action = "run_command"'))
        c.recipes("--parse", "--run-command-list", c.tmp / "rc")
        report(c.code == 0 and c.lines("rc") == ["demo"], f"a run_command step with {desc} is listed",
               c.lines("rc"))

print("batch-import.py records")

with Case() as c:
    c.put(f"data/failures/npm-{STAMP}.jsonl", failure_file())
    c.put(f"data/failures/crates.io-{STAMP}.jsonl", failure_file("crates.io", [
        failure("crates.io", subcategory="timeout", blocked_by=["gtk+", "a b", 7])]))
    c.put("data/queues/batch-results.json", json.dumps({
        "batch_id": "x", "ecosystems": {"npm": 2}, "recipes": ["a"],
        "per_ecosystem": {"npm": {"total": 2, "succeeded": 1, "failed": 1, "more": 5}}}))
    c.records()
    report(c.code == 0 and c.arrived() == [f"data/failures/crates.io-{STAMP}.jsonl",
                                           f"data/failures/npm-{STAMP}.jsonl"],
           "failure records arrive, the counts don't land in the checkout", c.out)
    got = json.loads((c.checkout / f"data/failures/npm-{STAMP}.jsonl").read_text())
    report(got == json.loads(failure_file()), "a failure record keeps its content", got)
    got = json.loads((c.checkout / f"data/failures/crates.io-{STAMP}.jsonl").read_text())
    report(got["failures"][0]["blocked_by"] == ["gtk+"], "a dependency's name that doesn't fit is left out", got)
    counts = json.loads((c.tmp / "counts").read_text())
    report(counts == {"ecosystems": {"npm": 2},
                      "per_ecosystem": {"npm": {"total": 2, "succeeded": 1, "failed": 1}}},
           "only the counts are taken from batch-results.json", counts)

with Case() as c:
    c.put(f"data/failures/npm-{STAMP}.jsonl", failure_file("npm", [
        failure(), failure(package_id="npm:de mo"), failure(package_id="pypi:demo"),
        failure(category="x y"), failure(timestamp="now"), "text"]))
    c.records()
    got = json.loads((c.checkout / f"data/failures/npm-{STAMP}.jsonl").read_text())
    report(len(got["failures"]) == 1 and c.out.count("::warning::") == 5,
           "a failure that doesn't fit is left out, the others arrive", c.out)

for desc, path, content in (
    ("a file name with another ecosystem", f"data/failures/other-{STAMP}.jsonl", failure_file("other")),
    ("a file name without a time", "data/failures/npm.jsonl", failure_file()),
    ("a record under another ecosystem's file name", f"data/failures/npm-{STAMP}.jsonl", failure_file("pypi")),
    ("a record with another time", f"data/failures/npm-{STAMP}.jsonl", failure_file(updated_at="x")),
    ("a file that isn't JSON", f"data/failures/npm-{STAMP}.jsonl", "x\n"),
    ("an empty file", f"data/failures/npm-{STAMP}.jsonl", ""),
    ("the queue", "data/queues/priority-queue.json", "{}"),
    ("a metrics file", f"data/metrics/batch-runs-{STAMP}.jsonl", "{}\n"),
    ("a file in a deeper folder", f"data/failures/x/npm-{STAMP}.jsonl", failure_file()),
    ("a schema", "data/schemas/failure-record.schema.json", "{}"),
    ("a records file over the size limit", f"data/failures/npm-{STAMP}.jsonl",
     failure_file(note="x" * (4 * 1024 * 1024))),
):
    with Case() as c:
        c.put(path, content)
        c.records()
        report(c.code == 0 and c.arrived() == [] and c.out.count("::warning::") == 1,
               f"{desc} is left out", c.out)

for desc, content in {
    "an unknown ecosystem": {"ecosystems": {"x": 1}},
    "a count that isn't a number": {"ecosystems": {"npm": "1"}},
    "a count over the limit": {"ecosystems": {"npm": 10 ** 6 + 1}},
    "a count that is true": {"per_ecosystem": {"npm": {"failed": True}}},
    "a list": [1],
    "a list of ecosystems": {"ecosystems": ["npm"]},
}.items():
    with Case() as c:
        c.put("data/queues/batch-results.json", json.dumps(content))
        c.records()
        report(c.code == 0 and json.loads((c.tmp / "counts").read_text())
               == {"ecosystems": {}, "per_ecosystem": {}} and "::warning::" in c.out,
               f"counts with {desc} are left out", c.out)

print("batch-import.py results")

ok = {"recipe": "demo", "platform": "darwin-arm64", "status": "pass", "exit_code": 0, "attempts": 1,
      "blocked_by": []}
bad = {"recipe": "demo", "platform": "linux-alpine-musl-arm64", "status": "fail", "exit_code": 8,
       "attempts": 1, "blocked_by": ["gtk+"]}
skipped = {"recipe": "demo", "platform": "darwin-x86_64", "status": "skipped"}

with Case() as c:
    c.results(["demo", "Other"], {"darwin-arm64": [ok], "linux-arm64": [bad], "darwin-x86_64": [skipped]})
    read = lambda job: json.loads((c.checkout / f"validation-results-{job}.json").read_text())
    report(c.code == 0 and [read("darwin-arm64"), read("linux-arm64"), read("darwin-x86_64")]
           == [[ok], [bad], [skipped]], "pass, fail and skipped arrive unchanged", c.out)
    report(read("linux-x86_64") == [] and "no results from linux-x86_64" in c.out,
           "a job without results counts as empty, with a warning", c.out)
    report([(r["recipe"], r["status"]) for r in read("linux-debian-glibc-x86_64")]
           == [("demo", "pass"), ("Other", "pass")], "each recipe has generate's own result")

with Case() as c:
    c.results(["demo"], {"darwin-arm64": [ok, dict(ok, recipe="other")]})
    report(c.code == 0 and json.loads((c.checkout / "validation-results-darwin-arm64.json").read_text()) == [ok]
           and "not a recipe of this batch" in c.out,
           "a result for a recipe that didn't arrive is left out", c.out)

with Case() as c:
    c.results(["demo"], {"linux-arm64": [dict(bad, exit_code=-1)]})
    report(c.code == 0, "exit code -1 is a result", c.out)

with Case() as c:
    c.put("elsewhere/validation-results-darwin-arm64.json", json.dumps([ok]), c.tmp)
    (c.artifact / "darwin-arm64").symlink_to(c.tmp / "elsewhere")
    c.results(["demo"], {})
    report(c.code == 1, "results in a linked folder stop the run", c.out)

for desc, content in {
    "another job's platform": [dict(ok, platform="linux-debian-glibc-arm64")],
    "an unknown platform": [dict(ok, platform="x")],
    "a platform that is a list": [dict(ok, platform=["darwin-arm64"])],
    "an unknown status": [dict(ok, status="ok")],
    "a recipe's name with a space": [dict(ok, recipe="de mo")],
    "an exit code that is a fraction": [dict(ok, status="fail", exit_code=-1.0)],
    "more than ten attempts": [dict(ok, attempts=11)],
    "an exit code that is text": [dict(ok, exit_code="0")],
    "a pass with exit code 1": [dict(ok, exit_code=1)],
    "a failure with exit code 0": [dict(ok, status="fail")],
    "two results for one platform": [ok, ok],
    "an entry that is text": ["demo"],
    "no list": {"a": 1},
    "no JSON": "[",
    "more than the size limit": "[" + " " * (4 * 1024 * 1024) + "]",
}.items():
    with Case() as c:
        c.results(["demo"], {"darwin-arm64": content})
        report(c.code == 1 and "::error::validation-results-darwin-arm64.json" in c.out,
               f"a results file with {desc} stops the run", c.out)

print("the repository's own files")

with Case() as c:
    want = sorted(str(p.relative_to(ROOT)) for p in (ROOT / "recipes").rglob("*.toml"))
    for path in want:
        c.put(path, (ROOT / path).read_bytes())
    c.recipes("--parse", "--run-command-list", c.tmp / "rc")
    report(want and c.lines("list") and sorted(c.lines("list")) == want and "::warning::" not in c.out,
           f"all {len(want)} recipes fit", c.out[:500])
    by_text = sorted(Path(p).name[:-5] for p in want
                  if re.search(r'^\s*action.*=.*"run_command"', (ROOT / p).read_text(), re.M))
    report(sorted(c.lines("rc")) == by_text, "every recipe with a run_command step is listed", c.lines("rc"))

with Case() as c:
    # Files that `merge` wrote hold one record per platform and no list of failures.
    for path in (ROOT / "data/failures").glob("*.jsonl"):
        if '"failures":' in path.read_text():
            c.put(f"data/failures/{path.name}", path.read_bytes())
    want = len(list((c.artifact / "data/failures").iterdir()))
    c.records()
    same = all(json.loads(p.read_text()) == json.loads((ROOT / "data/failures" / p.name).read_text())
               for p in (c.checkout / "data/failures").iterdir())
    report(want and len(c.arrived()) == want and "::warning::" not in c.out and same,
           f"all {want} failure files fit and keep their content", c.out[:500])

sys.dont_write_bytecode = True
import importlib.util
spec = importlib.util.spec_from_file_location("batch_import", SCRIPT)
batch_import = importlib.util.module_from_spec(spec)
spec.loader.exec_module(batch_import)
entries = json.loads((ROOT / "data/queues/priority-queue.json").read_text())["entries"]
off = [e["source"] for e in entries if not (
    e["source"].partition(":")[0] in batch_import.ECOSYSTEMS
    and batch_import.is_identifier(e["source"].partition(":")[2]))]
report(entries and not off, f"all {len(entries)} sources in the queue fit", off[:5])
off = [e["name"] for e in entries if "/" not in e["name"] and not batch_import.NAME.fullmatch(e["name"])]
report(not off, "every queue name without a slash can be a recipe's name", off[:5])
report(not batch_import.NAME.fullmatch(".demo") and not batch_import.is_identifier("de..mo"),
       "a name starts with a letter or digit, and an identifier has no two dots in a row")

print("batch-generate.yml")

import yaml
wf = yaml.safe_load(WORKFLOW.read_text())
jobs = wf["jobs"]
READ = {"contents": "read"}
report(wf["permissions"] == READ, "the workflow's default is read access", wf["permissions"])
report({n: j["permissions"] for n, j in jobs.items() if "permissions" in j}
       == {"prepare": {"contents": "read", "pull-requests": "read"}},
       "no job raises its access to write")


def text_of(job):
    return json.dumps(job)


secrets = {n: sorted(set(re.findall(r"secrets\.(\w+)", text_of(j)))) for n, j in jobs.items()}
report(not re.search(r"(secrets|github)\s*\[|toJSON\(\s*(secrets|github)", WORKFLOW.read_text(), re.I),
       "secrets and tokens are only named with a dot")
APP = ["TSUKU_BATCH_GENERATOR_APP_ID", "TSUKU_BATCH_GENERATOR_APP_PRIVATE_KEY"]
report(secrets == {"prepare": [], "generate": [], "validate-linux-x86_64": ["GITHUB_TOKEN"],
                   "validate-linux-arm64": ["GITHUB_TOKEN"], "validate-darwin-arm64": [],
                   "validate-darwin-x86_64": [], "merge": APP},
       "only merge names the app's secrets", secrets)
report([n for n, j in jobs.items() if "app-token" in text_of(j)] == ["merge"], "only merge creates the app's token")
report([n for n, j in jobs.items() if "github.token" in text_of(j)] == ["prepare"],
       "only the look for open pull requests is given the workflow's token by name")
report("secrets." not in text_of({k: v for k, v in wf.items() if k != "jobs"}),
       "no secret is set for the whole workflow")


def uses(job, action):
    return [s for s in job["steps"] if s.get("uses", "").startswith(action + "@")]


for name, job in jobs.items():
    checkouts = uses(job, "actions/checkout")
    stored = [s for s in checkouts if s.get("with", {}).get("persist-credentials") is not False]
    report(len(checkouts) == 1 and bool(stored) == (name == "merge"),
           f"{name} {'stores the app token in' if name == 'merge' else 'stores no token in'} its checkout")

report([n for n, j in jobs.items() if uses(j, "actions/setup-go")] == ["prepare"]
       and uses(jobs["prepare"], "actions/setup-go")[0]["with"]["cache"] is False
       and "actions/cache" not in WORKFLOW.read_text(),
       "no job saves or restores a cache")
report([n for n, j in jobs.items() if "go build" in text_of(j)] == ["prepare"], "only prepare builds programs")
report(not re.search(r"\btsuku-(linux|darwin)|batch-bin", text_of(jobs["merge"])), "merge runs none of the built programs")

named = [(n, s["with"]) for n, j in jobs.items() for s in uses(j, "actions/download-artifact")
         if "name" in s["with"] or not s["with"].get("artifact-ids")]
report(not named, "every artifact is fetched by its ID", named)
inside = [s["with"] for s in uses(jobs["merge"], "actions/download-artifact")
          if not s["with"].get("path", "").startswith("${{ runner.temp }}/")]
report(len(uses(jobs["merge"], "actions/download-artifact")) == 5 and not inside,
       "merge downloads outside its checkout", inside)

pasted = [(n, s.get("name"), m) for n, j in jobs.items() for s in j["steps"]
          for m in re.findall(r"\$\{\{.*?\}\}", s.get("run", ""))]
report(not pasted, "no run block has a value pasted into it", pasted)
report(jobs["generate"]["if"] == "needs.prepare.outputs.should_skip == 'false'",
       "generate runs only after a clear answer that no batch pull request is open")

print()
print(f"batch-import: {passed} passed, {failed} failed")
sys.exit(1 if failed else 0)
