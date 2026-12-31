#!/usr/bin/env python3
"""Take the files one job of batch-generate.yml hands to another into a checkout.

A downloaded artifact is read as data. Each command knows which files it expects, copies
those and reports every other one with a warning. Nothing from an artifact is run.

  recipes   new recipe files, recipes/<first letter>/<name>.toml
  records   failure records, data/failures/<ecosystem>-<time>.jsonl, and the batch's
            counts, data/queues/batch-results.json
  results   the validation jobs' results, <job>/validation-results-<job>.json

A recipe or record that doesn't fit is left out and the run goes on. A validation result
that doesn't fit stops the run: left out, a failed platform would go unreported.

`results` also decides which recipes stay: those that installed on Debian on x86_64. It
takes the others out of the checkout again and records the installs that failed there.

Needs only Python's standard library. `recipes --parse` needs Python 3.11 for tomllib; the
validation jobs don't pass it, so they run on the older Python of a macOS runner too.
"""

import argparse
import json
import os
import re
import stat
import sys
from datetime import datetime, timezone

# Every ecosystem a queue entry's source can name. The self-test holds this list to the
# queue file.
ECOSYSTEMS = (
    "cargo", "cask", "cpan", "crates.io", "github", "go", "homebrew", "manual", "nix",
    "npm", "pypi", "rubygems",
)

# A recipe's name is also its file name.
NAME = re.compile(r"[A-Za-z0-9][A-Za-z0-9._+@-]{0,127}")
# What follows the ecosystem in a source, and the name of a missing dependency.
IDENTIFIER = re.compile(r"[A-Za-z0-9@][A-Za-z0-9._+@/-]{0,199}")
WORD = re.compile(r"[a-z][a-z0-9_-]{0,63}")
FILE_TIME = r"\d{4}-\d{2}-\d{2}T\d{2}-\d{2}-\d{2}Z"
TIME = re.compile(r"\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}(\.\d{1,9})?(Z|[+-]\d{2}:\d{2})")
FAILURE_FILE = re.compile(
    "(%s)-(%s)\\.jsonl" % ("|".join(re.escape(e) for e in ECOSYSTEMS), FILE_TIME))

# The platforms each validation job reports on.
RESULT_FILES = {
    "linux-x86_64": (
        "linux-debian-glibc-x86_64", "linux-rhel-glibc-x86_64", "linux-arch-glibc-x86_64",
        "linux-suse-glibc-x86_64", "linux-alpine-musl-x86_64",
    ),
    "linux-arm64": (
        "linux-debian-glibc-arm64", "linux-rhel-glibc-arm64", "linux-suse-glibc-arm64",
        "linux-alpine-musl-arm64",
    ),
    "darwin-arm64": ("darwin-arm64",),
    "darwin-x86_64": ("darwin-x86_64",),
}
# A recipe goes further only if it passed here. The validation starts with this platform.
REQUIRED_PLATFORM = "linux-debian-glibc-x86_64"
# The failure categories by an install's exit code. Any other code is install_failed.
CATEGORIES = {3: "recipe_not_found", 5: "network_error", 7: "verify_failed", 8: "missing_dep"}

MAX_RECIPE = 256 * 1024
MAX_DATA = 4 * 1024 * 1024
MAX_MESSAGE = 600


class Unfit(Exception):
    """The input doesn't have the expected form."""


def warn(text):
    # A warning is one line of the log.
    print("::warning::" + text.replace("%", "%25").replace("\r", "%0D").replace("\n", "%0A"))


def require(condition, reason):
    if not condition:
        raise Unfit(reason)


def is_count(value, limit=10 ** 6):
    return type(value) is int and 0 <= value <= limit


def is_identifier(value):
    return isinstance(value, str) and IDENTIFIER.fullmatch(value) and ".." not in value


def files_under(root):
    """Paths of everything under root that isn't a folder, relative to it, sorted."""
    found = []
    if os.path.islink(root):
        warn("left out %s: not a folder" % ascii(os.path.basename(root)))
        return found
    for folder, dirs, names in os.walk(root):
        # A link to a folder is listed among the folders and never entered.
        links = [d for d in dirs if os.path.islink(os.path.join(folder, d))]
        for name in names + links:
            found.append(os.path.relpath(os.path.join(folder, name), root).replace(os.sep, "/"))
    return sorted(found)


def read_file(path, limit):
    info = os.lstat(path)
    require(stat.S_ISREG(info.st_mode), "not a regular file")
    require(info.st_size <= limit, "larger than %d bytes" % limit)
    with open(path, "rb") as f:
        return f.read()


def read_text(path, limit):
    try:
        return read_file(path, limit).decode("utf-8")
    except UnicodeDecodeError:
        raise Unfit("not UTF-8")


def load_json(text):
    try:
        return json.loads(text)
    except (ValueError, RecursionError):
        raise Unfit("not JSON")


def write_new(path, data):
    os.makedirs(os.path.dirname(path) or ".", exist_ok=True)
    try:
        with open(path, "xb") as f:
            f.write(data)
    except FileExistsError:
        raise Unfit("already in the checkout")


def recipe_path_name(path):
    """The recipe's name if path is recipes/<first letter>/<name>.toml."""
    parts = path.split("/")
    require(len(parts) == 3 and parts[0] == "recipes" and parts[2].endswith(".toml"),
            "not a recipe's path")
    name = parts[2][:-len(".toml")]
    require(NAME.fullmatch(name) and ".." not in name, "not a recipe's name")
    require(parts[1] == name[0].lower(), "not in the folder of its first letter")
    return name


def parse_recipe(text, name):
    """Check the recipe reads as TOML under its own name; say whether it runs a command."""
    import tomllib
    try:
        recipe = tomllib.loads(text)
    except (tomllib.TOMLDecodeError, RecursionError):
        raise Unfit("not TOML")
    metadata = recipe.get("metadata")
    require(isinstance(metadata, dict) and metadata.get("name") == name,
            "metadata.name isn't the file's name")
    steps = recipe.get("steps")
    require(isinstance(steps, list) and steps
            and all(isinstance(s, dict) and isinstance(s.get("action"), str) for s in steps),
            "steps isn't a list of steps with an action")
    # A recipe writes these keys in lower case.
    require(all(key.isascii() and key == key.lower() for table in (recipe, metadata, *steps) for key in table),
            "has a key that isn't in lower case")
    return any(s["action"] == "run_command" for s in steps)


def cmd_recipes(args):
    taken, run_command = [], []
    root = os.path.join(args.source, "recipes")
    for relative in files_under(root):
        path = "recipes/" + relative
        try:
            name = recipe_path_name(path)
            text = read_text(os.path.join(root, relative), MAX_RECIPE)
            require(not re.search(r"[\x00-\x08\x0b-\x1f\x7f]", text), "has control characters")
            runs = parse_recipe(text, name) if args.parse else False
            write_new(os.path.join(args.checkout, path), text.encode("utf-8"))
        except Unfit as e:
            warn("left out %s: %s" % (ascii(path), e))
            continue
        taken.append(path)
        if runs:
            run_command.append(name)
    write_lines(args.list, taken)
    if args.run_command_list:
        write_lines(args.run_command_list, run_command)
    print("Took %d recipe(s)" % len(taken))


def write_lines(path, lines):
    with open(path, "w", encoding="utf-8") as f:
        f.writelines(line + "\n" for line in lines)


def clean_failure(failure, ecosystem):
    require(isinstance(failure, dict), "a failure isn't an object")
    package = failure.get("package_id")
    require(isinstance(package, str) and package.startswith(ecosystem + ":")
            and is_identifier(package[len(ecosystem) + 1:]), "package_id doesn't fit")
    category = failure.get("category")
    require(isinstance(category, str) and WORD.fullmatch(category), "category doesn't fit")
    time = failure.get("timestamp")
    require(isinstance(time, str) and TIME.fullmatch(time), "timestamp doesn't fit")
    message = failure.get("message", "")
    require(isinstance(message, str), "message isn't text")
    clean = {"package_id": package, "category": category}
    subcategory = failure.get("subcategory")
    if isinstance(subcategory, str) and WORD.fullmatch(subcategory):
        clean["subcategory"] = subcategory
    blocked_by = clean_names(failure.get("blocked_by"))
    if blocked_by:
        clean["blocked_by"] = blocked_by
    clean["message"] = message[:MAX_MESSAGE]
    clean["timestamp"] = time
    return clean


def clean_names(value):
    return [v for v in value if is_identifier(v)] if isinstance(value, list) else []


def clean_failure_file(text, ecosystem, file_time):
    """The records of one failure file, written again from the known fields only."""
    lines = []
    for line in text.rstrip("\n").split("\n"):
        record = load_json(line)
        require(isinstance(record, dict) and record.get("schema_version") == 1
                and record.get("ecosystem") == ecosystem
                and record.get("environment") == "linux-glibc-x86_64"
                and record.get("updated_at") == file_time
                and isinstance(record.get("failures"), list), "not a failure record")
        failures = []
        for failure in record["failures"]:
            try:
                failures.append(clean_failure(failure, ecosystem))
            except Unfit as e:
                warn("left out a failure of %s: %s" % (ecosystem, e))
        if failures:
            lines.append({"schema_version": 1, "ecosystem": ecosystem,
                          "environment": "linux-glibc-x86_64", "updated_at": file_time,
                          "failures": failures})
    require(lines, "holds no record")
    return "".join(dump_line(line) for line in lines)


def dump_line(value):
    return json.dumps(value, separators=(",", ":")) + "\n"


def clean_counts(text):
    """The per-ecosystem counts of batch-results.json, and nothing else from it."""
    results = load_json(text)
    require(isinstance(results, dict), "not an object")
    given = [results.get(k) or {} for k in ("ecosystems", "per_ecosystem")]
    require(all(isinstance(g, dict) for g in given), "counts aren't objects")
    ecosystems, per_ecosystem = {}, {}
    for name, count in given[0].items():
        require(name in ECOSYSTEMS and is_count(count), "ecosystems doesn't fit")
        ecosystems[name] = count
    for name, counts in given[1].items():
        require(name in ECOSYSTEMS and isinstance(counts, dict), "per_ecosystem doesn't fit")
        clean = {k: counts.get(k, 0) for k in ("total", "succeeded", "failed")}
        require(all(is_count(v) for v in clean.values()), "per_ecosystem doesn't fit")
        per_ecosystem[name] = clean
    return {"ecosystems": ecosystems, "per_ecosystem": per_ecosystem}


def cmd_records(args):
    counts = {"ecosystems": {}, "per_ecosystem": {}}
    taken = 0
    root = os.path.join(args.source, "data")
    for relative in files_under(root):
        path = "data/" + relative
        full = os.path.join(root, relative)
        try:
            if path == "data/queues/batch-results.json":
                counts = clean_counts(read_text(full, MAX_DATA))
                continue
            folder, _, name = path.rpartition("/")
            match = FAILURE_FILE.fullmatch(name) if folder == "data/failures" else None
            require(match, "not one of the batch's data files")
            text = clean_failure_file(read_text(full, MAX_DATA), *match.groups())
            write_new(os.path.join(args.checkout, path), text.encode("utf-8"))
            taken += 1
        except Unfit as e:
            warn("left out %s: %s" % (ascii(path), e))
    with open(args.counts, "w", encoding="utf-8") as f:
        json.dump(counts, f, indent=2)
    print("Took %d failure file(s)" % taken)


def clean_result(result, platforms):
    require(isinstance(result, dict), "a result isn't an object")
    recipe, platform, status = (result.get(k) for k in ("recipe", "platform", "status"))
    require(isinstance(recipe, str) and NAME.fullmatch(recipe), "recipe doesn't fit")
    require(platform in platforms, "platform doesn't fit")
    require(status in ("pass", "fail", "skipped"), "status doesn't fit")
    clean = {"recipe": recipe, "platform": platform, "status": status}
    if status != "skipped":
        exit_code, attempts = result.get("exit_code"), result.get("attempts")
        # -1 is what the sandbox reports for a container it stopped.
        require(type(exit_code) is int and -1 <= exit_code <= 255, "exit_code doesn't fit")
        require(is_count(attempts, 10), "attempts doesn't fit")
        require((status == "pass") == (exit_code == 0), "status and exit_code disagree")
        clean.update(exit_code=exit_code, attempts=attempts,
                     blocked_by=clean_names(result.get("blocked_by")))
    return clean


def install_failure(source, result, time):
    """The record of a recipe that didn't install on the required platform."""
    code = result["exit_code"]
    category = CATEGORIES.get(code, "install_failed")
    how = {124: "ran into the time limit", -1: "the container was stopped"}.get(
        code, "exit code %d" % code)
    failure = {"package_id": source, "category": category}
    if result["blocked_by"]:
        failure["blocked_by"] = result["blocked_by"]
    failure["message"] = "install on %s failed: %s" % (REQUIRED_PLATFORM, how)
    failure["timestamp"] = time
    return failure


def drop_uninstalled(args, recipes, required):
    """Take the recipes that didn't pass on the required platform out of the batch.

    One that failed there gets a failure record. One without a result gets none, and the
    next run finds it unchanged. The counts follow. Returns the recipes that stay.
    """
    with open(args.queue, encoding="utf-8") as f:
        sources = {e["name"]: e["source"] for e in json.load(f)["entries"]}
    with open(args.counts, encoding="utf-8") as f:
        counts = json.load(f)
    now = datetime.now(timezone.utc)
    kept, left_out, failures = {}, [], {}
    for name, path in recipes.items():
        result = required.get(name)
        if result and result["status"] == "pass":
            kept[name] = path
            continue
        os.remove(os.path.join(args.checkout, path))
        source = sources.get(name, "")
        ecosystem = source.partition(":")[0]
        numbers = counts["per_ecosystem"].get(ecosystem)
        if numbers and numbers["succeeded"]:
            numbers["succeeded"] -= 1
        if result and result["status"] == "fail" and ecosystem in ECOSYSTEMS:
            failure = install_failure(source, result, now.strftime("%Y-%m-%dT%H:%M:%SZ"))
            failures.setdefault(ecosystem, []).append(failure)
            # Blocked only by a missing recipe that is named. internal/markfailures also
            # looks whether that recipe exists by now, which isn't known here.
            blocked = failure["category"] == "missing_dep" and "blocked_by" in failure
            if numbers and not blocked:
                numbers["failed"] += 1
            left_out.append("- **%s**: %s" % (name, failure["message"]))
            print("left out %s: %s" % (name, failure["message"]))
            continue
        # Nothing is known about the package, so it doesn't count for its ecosystem.
        if numbers and numbers["total"]:
            numbers["total"] -= 1
            if not numbers["total"]:
                del counts["per_ecosystem"][ecosystem]
        reason = "no result on " + REQUIRED_PLATFORM if source else "not in the queue"
        left_out.append("- **%s**: %s" % (name, reason))
        warn("left out %s: %s" % (name, reason))
    file_time = now.strftime("%Y-%m-%dT%H-%M-%SZ")
    for ecosystem, records in failures.items():
        write_new(
            os.path.join(args.checkout, "data/failures/%s-%s.jsonl" % (ecosystem, file_time)),
            dump_line({"schema_version": 1, "ecosystem": ecosystem,
                       "environment": "linux-glibc-x86_64", "updated_at": file_time,
                       "failures": records}).encode("utf-8"))
    with open(args.counts, "w", encoding="utf-8") as f:
        json.dump(counts, f, indent=2)
    write_lines(args.left_out, left_out)
    write_lines(args.list, kept.values())
    return kept


def cmd_results(args):
    with open(args.list, encoding="utf-8") as f:
        paths = f.read().splitlines()
    recipes = {recipe_path_name(path): path for path in paths}
    by_job = {}
    for job, platforms in RESULT_FILES.items():
        name = "validation-results-%s.json" % job
        path = os.path.join(args.source, job, name)
        results, seen = [], set()
        if os.path.lexists(path):
            try:
                require(not os.path.islink(os.path.dirname(path)), "not in a folder")
                given = load_json(read_text(path, MAX_DATA))
                require(isinstance(given, list), "not a list of results")
                for entry in given:
                    result = clean_result(entry, platforms)
                    key = (result["recipe"], result["platform"])
                    require(key not in seen, "two results for one recipe and platform")
                    seen.add(key)
                    if result["recipe"] in recipes:
                        results.append(result)
                    else:
                        warn("left out a result for %s: not a recipe of this batch"
                             % result["recipe"])
            except Unfit as e:
                print("::error::%s: %s" % (name, e))
                return 1
        else:
            warn("no results from %s" % job)
        by_job[job] = results
    required = {r["recipe"]: r for results in by_job.values() for r in results
                if r["platform"] == REQUIRED_PLATFORM}
    if recipes and not required:
        # The run is at fault then, not the packages.
        print("::error::no recipe has a result on %s, so none is taken or recorded"
              % REQUIRED_PLATFORM)
        return 1
    kept = drop_uninstalled(args, recipes, required)
    seen = {(r["recipe"], r["platform"]) for results in by_job.values() for r in results}
    expected = [p for platforms in RESULT_FILES.values() for p in platforms]
    missing = {name: [p for p in expected if (name, p) not in seen] for name in kept}
    write_lines(args.incomplete, ["- **%s**: %s" % (name, ", ".join(platforms))
                                  for name, platforms in missing.items() if platforms])
    for job, results in by_job.items():
        write_results(args.checkout, job, [r for r in results if r["recipe"] in kept])
    return 0


def write_results(folder, job, results):
    with open(os.path.join(folder, "validation-results-%s.json" % job), "w",
              encoding="utf-8") as f:
        json.dump(results, f, indent=2)
        f.write("\n")
    print("%s: %d result(s)" % (job, len(results)))


def main(argv=None):
    parser = argparse.ArgumentParser(description=__doc__.split("\n")[0])
    commands = parser.add_subparsers(dest="command", required=True)

    p = commands.add_parser("recipes", help="copy new recipes into the checkout")
    p.add_argument("--from", dest="source", required=True, help="the downloaded artifact")
    p.add_argument("--checkout", default=".")
    p.add_argument("--list", required=True, help="write the paths taken, one per line")
    p.add_argument("--parse", action="store_true", help="also check each file reads as a recipe")
    p.add_argument("--run-command-list",
                   help="with --parse, write the names of recipes with a run_command step")
    p.set_defaults(run=cmd_recipes)

    p = commands.add_parser("records", help="copy the batch's records into the checkout")
    p.add_argument("--from", dest="source", required=True, help="the downloaded artifact")
    p.add_argument("--checkout", default=".")
    p.add_argument("--counts", required=True, help="write the per-ecosystem counts here")
    p.set_defaults(run=cmd_records)

    p = commands.add_parser("results", help="read the validation jobs' results")
    p.add_argument("--from", dest="source", required=True, help="folder with one folder of results per job")
    p.add_argument("--list", required=True,
                   help="the paths `recipes` wrote, written again without the ones left out")
    p.add_argument("--counts", required=True, help="the counts `records` wrote, corrected in place")
    p.add_argument("--left-out", required=True, help="write one line for each recipe left out")
    p.add_argument("--incomplete", required=True,
                   help="write one line for each recipe that stays without a result from every platform")
    p.add_argument("--queue", default="data/queues/priority-queue.json",
                   help="the queue, for the source of a recipe")
    p.add_argument("--checkout", default=".")
    p.set_defaults(run=cmd_results)

    args = parser.parse_args(argv)
    if args.command == "recipes" and args.run_command_list and not args.parse:
        parser.error("--run-command-list needs --parse")
    return args.run(args) or 0


if __name__ == "__main__":
    sys.exit(main())
