#!/usr/bin/env python3
"""Cases for batch-import.py, and for how batch-generate.yml uses it.

The first part runs the script on made-up artifacts and compares the checkout afterwards
with the files that should have arrived. It also runs it over the repository's own recipes,
failure records and queue, which must all fit.

The second part reads the workflow: which job holds which token, where the app's secrets
are named, and that no `run:` block has a file list or an input pasted into it.

Nothing here reaches the network or installs a package.
"""
import importlib.util, json, os, re, shutil, subprocess, sys, tempfile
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

    def results(self, names, files, counts=None, debian=True):
        """Run `results` for these recipes, npm packages all. With debian, each passed there."""
        paths = [f"recipes/{n[0].lower()}/{n}.toml" for n in names]
        for path in paths:
            self.put(path, "x", self.checkout)
        (self.tmp / "list").write_text("".join(p + "\n" for p in paths))
        self.put("counts", json.dumps({"ecosystems": {}, "per_ecosystem": counts or {}}), self.tmp)
        self.put("queue", json.dumps({"entries": [{"name": n, "source": f"npm:{n}-src"} for n in names]}),
                 self.tmp)
        if debian:
            files = {"linux-x86_64": [dict(ok, recipe=n, platform=DEBIAN) for n in names], **files}
        for job, content in files.items():
            text = content if isinstance(content, str) else json.dumps(content)
            self.put(f"{job}/validation-results-{job}.json", text)
        return self.run("results", "--from", self.artifact, "--list", self.tmp / "list",
                        "--counts", self.tmp / "counts", "--left-out", self.tmp / "left",
                        "--incomplete", self.tmp / "incomplete",
                        "--queue", self.tmp / "queue", "--checkout", self.checkout)

    def job(self, name):
        return json.loads((self.checkout / f"validation-results-{name}.json").read_text())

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

sys.dont_write_bytecode = True
spec = importlib.util.spec_from_file_location("batch_import", SCRIPT)
batch_import = importlib.util.module_from_spec(spec)
spec.loader.exec_module(batch_import)

DEBIAN = "linux-debian-glibc-x86_64"
JOBS = ("linux-x86_64", "linux-arm64", "darwin-arm64", "darwin-x86_64")
ok = {"recipe": "demo", "platform": "darwin-arm64", "status": "pass", "exit_code": 0, "attempts": 1,
      "blocked_by": []}
bad = {"recipe": "demo", "platform": "linux-alpine-musl-arm64", "status": "fail", "exit_code": 8,
       "attempts": 1, "blocked_by": ["gtk+"]}
skipped = {"recipe": "demo", "platform": "darwin-x86_64", "status": "skipped"}

with Case() as c:
    c.results(["demo", "Other"], {"darwin-arm64": [ok], "linux-arm64": [bad], "darwin-x86_64": [skipped]})
    report(c.code == 0 and [c.job("darwin-arm64"), c.job("linux-arm64"), c.job("darwin-x86_64")]
           == [[ok], [bad], [skipped]], "pass, fail and skipped arrive unchanged", c.out)
    report(c.arrived() == sorted(["recipes/d/demo.toml", "recipes/o/Other.toml"]
                                 + [f"validation-results-{j}.json" for j in JOBS]),
           "recipes that passed on Debian stay, and only results that were given are written", c.arrived())

with Case() as c:
    c.results(["demo"], {"darwin-arm64": [ok]})
    report(c.code == 0 and c.job("linux-arm64") == [] and "no results from linux-arm64" in c.out,
           "another job without results counts as empty, with a warning", c.out)


def deb(name, **over):
    return {**ok, "recipe": name, "platform": DEBIAN, **over}


with Case() as c:
    names = ["good", "bad", "slow", "stopped", "needs", "unnamed", "unchecked", "none"]
    rhel = "linux-rhel-glibc-x86_64"
    c.results(names, {
        "linux-x86_64": [
            deb("good"), deb("bad", status="fail", exit_code=7), deb("slow", status="fail", exit_code=124),
            deb("stopped", status="fail", exit_code=-1),
            deb("needs", status="fail", exit_code=8, blocked_by=["gtk+"]),
            deb("unnamed", status="fail", exit_code=8),
            {"recipe": "unchecked", "platform": DEBIAN, "status": "skipped"},
            # Results from other platforms don't change who stays, or the number of records.
            deb("bad", platform=rhel, status="fail", exit_code=7), deb("none", platform=rhel)],
        "darwin-arm64": [dict(ok, recipe="good"), dict(ok, recipe="bad")]},
        counts={"npm": {"total": 10, "succeeded": 8, "failed": 1}, "pypi": {"total": 1, "succeeded": 1, "failed": 0}})
    kept = [p for p in c.arrived() if p.startswith("recipes/")]
    report(c.code == 0 and kept == ["recipes/g/good.toml"] and c.lines("list") == kept,
           "only the recipe that passed on Debian stays", c.out)
    report({r["recipe"] for j in ("linux-x86_64", "darwin-arm64") for r in c.job(j)} == {"good"},
           "no result of another recipe stays")
    files = list((c.checkout / "data/failures").iterdir())
    record = json.loads(files[0].read_text())
    got = [(f["package_id"], f["category"], f["message"], f.get("blocked_by")) for f in record["failures"]]
    where = f"install on {DEBIAN} failed: "
    report(len(files) == 1 and got == [
        ("npm:bad-src", "verify_failed", where + "exit code 7", None),
        ("npm:slow-src", "install_failed", where + "ran into the time limit", None),
        ("npm:stopped-src", "install_failed", where + "the container was stopped", None),
        ("npm:needs-src", "missing_dep", where + "exit code 8", ["gtk+"]),
        ("npm:unnamed-src", "missing_dep", where + "exit code 8", None)],
        "each failed install has one record, under the queue's source", got)
    got = json.loads((c.tmp / "counts").read_text())["per_ecosystem"]
    report(got == {"npm": {"total": 8, "succeeded": 1, "failed": 5},
                   "pypi": {"total": 1, "succeeded": 1, "failed": 0}},
           "the counts follow: only a missing dependency that is named isn't a failure, and no result isn't counted", got)
    report([l.split("**")[1] for l in c.lines("left")] == names[1:], "each one left out has its line", c.lines("left"))
    again = c.tmp / "again"
    c.put("data/failures/" + files[0].name, files[0].read_bytes(), again)
    c.run("records", "--from", again, "--checkout", c.tmp / "out", "--counts", c.tmp / "counts2")
    report("::warning::" not in c.out and "Took 1 failure" in c.out,
           "the record has the form of generate's own records", c.out)

with Case() as c:
    c.results(["one", "two"], {"linux-x86_64": [deb("one", status="fail", exit_code=6)]},
              counts={"npm": {"total": 2, "succeeded": 2, "failed": 0}})
    got = json.loads((c.tmp / "counts").read_text())["per_ecosystem"]
    report(c.code == 0 and got == {"npm": {"total": 1, "succeeded": 0, "failed": 1}} and c.lines("list") == []
           and all(c.job(j) == [] for j in JOBS), "a batch without any installed recipe still has its record", c.out)

with Case() as c:
    c.results(["one", "two"], {"linux-x86_64": [deb("one")]}, counts={"npm": {"total": 2, "succeeded": 2, "failed": 0}})
    report(c.code == 0 and c.lines("list") == ["recipes/o/one.toml"] and "no result on" in c.out
           and not (c.checkout / "data/failures").exists(),
           "a recipe without a result is left out with a warning and no record", c.out)

every = {job: [dict(ok, recipe=n, platform=p) for n in ("one", "two") for p in platforms]
         for job, platforms in batch_import.RESULT_FILES.items()}
absent = "linux-alpine-musl-x86_64"
for desc, files, want in (
    ("complete results leave nothing to name", every, []),
    ("one missing install is named",
     dict(every, **{"linux-x86_64": [r for r in every["linux-x86_64"]
                                     if (r["recipe"], r["platform"]) != ("two", absent)]}),
     [f"- **two**: {absent}"]),
    ("a missing job is named for each recipe", {k: v for k, v in every.items() if k != "darwin-arm64"},
     ["- **one**: darwin-arm64", "- **two**: darwin-arm64"]),
    ("a skipped install is a result",
     dict(every, **{"darwin-arm64": [{"recipe": n, "platform": "darwin-arm64", "status": "skipped"}
                                      for n in ("one", "two")]}), []),
):
    with Case() as c:
        c.results(["one", "two"], files)
        report(c.code == 0 and c.lines("incomplete") == want, desc, c.lines("incomplete"))

for desc, files in {"no file": {}, "an empty list": {"linux-x86_64": []},
                    "only other platforms": {"linux-x86_64": [dict(ok, platform="linux-rhel-glibc-x86_64")]}}.items():
    with Case() as c:
        c.results(["demo"], files, debian=False)
        report(c.code == 1 and c.arrived() == ["recipes/d/demo.toml"] and "::error::no recipe has a result" in c.out,
               f"{desc} from Debian stops the run, and nothing is recorded", c.out)

with Case() as c:
    c.results([], {}, debian=False)
    report(c.code == 0, "a batch without recipes needs no result", c.out)

with Case() as c:
    c.results(["demo"], {"darwin-arm64": [ok, dict(ok, recipe="other")]})
    report(c.code == 0 and c.job("darwin-arm64") == [ok]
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
       == {"prepare": {"contents": "read", "pull-requests": "read"},
           "merge-pull-request": {"actions": "read", "checks": "read", "contents": "read",
                                  "pull-requests": "read", "statuses": "read"}},
       "no job raises its access to write")


def text_of(job):
    return json.dumps(job)


secrets = {n: sorted(set(re.findall(r"secrets\.(\w+)", text_of(j)))) for n, j in jobs.items()}
report(not re.search(r"(secrets|github)\s*\[|toJSON\(\s*(secrets|github)", WORKFLOW.read_text(), re.I),
       "secrets and tokens are only named with a dot")
APP = ["TSUKU_BATCH_GENERATOR_APP_ID", "TSUKU_BATCH_GENERATOR_APP_PRIVATE_KEY"]
report(secrets == {"prepare": [], "generate": [], "validate-linux-x86_64": ["GITHUB_TOKEN"],
                   "validate-linux-arm64": ["GITHUB_TOKEN"], "validate-darwin-arm64": [],
                   "validate-darwin-x86_64": [], "merge": APP, "merge-pull-request": APP},
       "only the two merging jobs name the app's secrets", secrets)
report([n for n, j in jobs.items() if "app-token" in text_of(j)] == ["merge", "merge-pull-request"],
       "only the two merging jobs create the app's token")
report([n for n, j in jobs.items() if "github.token" in text_of(j)] == ["prepare", "merge-pull-request"],
       "only the looks at pull requests are given the workflow's token by name")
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

script = (WORKFLOW.parents[1] / "scripts/batch-validate.sh").read_text()
limits = [int(re.search(name + r":-(\d+)\}", script)[1]) for name in ("RECIPE_LIMIT", "RUN_LIMIT")]
for name in ("validate-linux-x86_64", "validate-linux-arm64"):
    run = [s for s in jobs[name]["steps"] if "batch-validate.sh run" in s.get("run", "")]
    # `timeout` gives the last install 30 more seconds before it kills it.
    job = name.removeprefix("validate-")
    families = {p.split("-")[1] for p in batch_import.RESULT_FILES[job]}
    report(set(run[0]["run"].split()[-len(families) - 1:]) == families | {'"$RUNNER_TEMP/validation"'},
           f"{name}: the families are the ones results are expected from", run[0]["run"])
    report(len(run) == 1 and run[0]["continue-on-error"] is True
           and sum(limits) + 30 < 60 * run[0]["timeout-minutes"] < 60 * jobs[name]["timeout-minutes"],
           f"{name}: the last install ends within the step's time, and the step within the job's", limits)

aggregate = [s for s in jobs["merge"]["steps"] if s.get("name", "").startswith("Aggregate results")][0]
for desc, run_command, want in (("a recipe without every result is counted", "", ("1", [f"- **two**: {absent}"])),
                                ("a recipe that doesn't go in isn't counted", "two\n", ("0", []))):
    with Case() as c:
        c.results(["one", "two"], dict(every, **{"linux-x86_64": [
            r for r in every["linux-x86_64"] if (r["recipe"], r["platform"]) != ("two", absent)]}))
        for name, file in (("list", "recipes.txt"), ("incomplete", "incomplete.md")):
            shutil.copy(c.tmp / name, c.tmp / file)
        c.put("run-command.txt", run_command, c.tmp)
        done = subprocess.run(["bash", "-e", "-c", aggregate["run"].replace("/tmp/", f"{c.tmp}/")],
                              cwd=c.checkout, capture_output=True, text=True, env={
            "PATH": os.environ["PATH"], "RUNNER_TEMP": str(c.tmp), "GITHUB_ENV": str(c.tmp / "env"),
            "GITHUB_STEP_SUMMARY": str(c.tmp / "summary")})
        got = [l.partition("=")[2] for l in c.lines("env") if l.startswith("INCOMPLETE_COUNT=")]
        report(done.returncode == 0 and got == [want[0]] and c.lines("incomplete.md") == want[1], desc,
               (got, c.lines("incomplete.md"), done.stderr[-300:]))

print("the merge of the pull request")

report(not re.search(r"gh pr merge|/merge\b", WORKFLOW.read_text()), "the workflow itself merges nothing")
report(wf[True]["workflow_dispatch"]["inputs"]["auto_merge"]
       == {"description": "Merge the pull request once its checks pass", "required": False,
           "type": "boolean", "default": False}, "a manual start doesn't merge unless that's chosen")
step = [s for s in jobs["merge"]["steps"] if s.get("id") == "hand-over"][0]
expression = step["env"].get("AUTO_MERGE")
report(expression == "${{ github.event_name == 'schedule' || inputs.auto_merge }}",
       "the hourly run or the choice turns the merge on", expression)


def hand_over(auto_merge, excluded=0, incomplete=0, results=("pass", "pass")):
    """Run the step with a stand-in for gh. Return what gh was asked for and what was handed over."""
    with Case() as c:
        c.put("bin/gh", '#!/bin/bash\necho "$1 $2 $3" >> "$CALLS"\n', c.tmp).chmod(0o755)
        c.put("bin/git", "#!/bin/bash\necho 0123abcd\n", c.tmp).chmod(0o755)
        c.put("all-results.json", json.dumps(
            [{"recipe": "one", "platform": str(n), "status": s} for n, s in enumerate(results)]
            + [{"recipe": "two", "platform": "0", "status": "pass"},
               {"recipe": "left-out", "platform": "0", "status": "fail"}]), c.checkout)
        for name in ("calls", "output"):
            c.put(name, "", c.tmp)
        done = subprocess.run(["bash", "-e", "-c", step["run"]], cwd=c.checkout, capture_output=True, text=True, env={
            "PATH": f"{c.tmp / 'bin'}:{os.environ['PATH']}", "CALLS": str(c.tmp / "calls"),
            "AUTO_MERGE": auto_merge, "PR_URL": "https://example.invalid/pull/7", "INCLUDED_RECIPES": "one two",
            "GITHUB_OUTPUT": str(c.tmp / "output"),
            "EXCLUDED_COUNT": str(excluded), "INCOMPLETE_COUNT": str(incomplete), "INCLUDED_COUNT": "2"})
        return done.returncode, c.lines("calls"), c.lines("output")


person = (0, ["pr comment 7"], [])
goes_on = (0, [], ["pr_number=7", "head_sha=0123abcd", "included=2"])
for start, auto_merge in (("the hourly run", "true"), ("a manual start with auto_merge", "true")):
    for desc, given, want in (
        ("hands over a batch that passed everywhere", {}, goes_on),
        ("leaves excluded recipes to a person", dict(excluded=1), person),
        ("leaves missing results to a person", dict(incomplete=1), person),
        ("leaves a recipe that failed somewhere to a person", dict(results=("pass", "fail")), person),
        ("leaves a recipe that was skipped somewhere to a person", dict(results=("pass", "skipped")), person),
        ("leaves a recipe without any result to a person", dict(results=()), person),
    ):
        got = hand_over(auto_merge, **given)
        report(got == want, f"{start} {desc}", got)
got = hand_over("false")
report(got == person, "a manual start leaves the merge to a person", got)

job = jobs["merge-pull-request"]
report(job["needs"] == "merge" and "needs.merge.result == 'success'" in job["if"]
       and "needs.merge.outputs.pr_number != ''" in job["if"],
       "the job that merges runs only after a hand-over")
report(jobs["merge"]["outputs"] == {
    "pr_number": "${{ steps.hand-over.outputs.pr_number }}", "head_sha": "${{ steps.hand-over.outputs.head_sha }}",
    "included": "${{ steps.hand-over.outputs.included }}"}, "the hand-over names the commit")
looks = [s for s in job["steps"] if "batch-merge.py" in s.get("run", "")]
report([s["run"] for s in looks] == [f"python3 -I .github/scripts/batch-merge.py {w}" for w in ("look", "finish")]
       and looks[0]["env"] == {"GH_TOKEN": "${{ github.token }}"} and "continue-on-error" not in text_of(job),
       "it looks with the workflow's token before it merges")
report(looks[1]["env"] == {
    "GH_TOKEN": "${{ steps.app-token.outputs.token }}", "READY": "${{ steps.look.outputs.ready }}",
    "REASON": "${{ steps.look.outputs.reason }}", "INCLUDED_COUNT": "${{ needs.merge.outputs.included }}"}
       and looks[1]["if"] == "${{ !cancelled() }}", "the last step gets the look's answer, also if the look failed")
report(120 < looks[0]["timeout-minutes"] < job["timeout-minutes"] - 12,
       "a look that hangs leaves time for the last step")

print()
print(f"batch-import: {passed} passed, {failed} failed")
sys.exit(1 if failed else 0)
