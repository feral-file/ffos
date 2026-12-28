#!/usr/bin/env python3
"""Names, finds and collects the five packages an FFOS image is built from.

An image installs five packages of ours next to the Arch ones. Each is named
by a hash of everything that decides its bytes, so a build with the same
inputs can be reused instead of repeated (feral-file/feral-file#3652).

Subcommands, all run by .github/workflows/build-packages.yaml:

  plan      hash the inputs, look for reusable builds, say what to build
  collect   download the selected builds into one directory with a manifest

Only a Development image, on a branch other than staging and release, reuses
a build, and that build can come from any branch. A Staging image builds all
five from its own checkout, so what Production ships depends on nothing built
on another branch.

A Production image builds nothing. It takes the set that the Staging image of
the same version used, because the Staging image is the one that was tested
on a device. A Staging image run on the staging branch uploads that set as
the artifact staging-set-<version> as soon as its ISO is in R2.

What must stay true:

- Every file that can change a package's bytes is in INPUTS or SHARED. A file
  left out means an old package is reused after that file changes, with no
  failing build. The recipe therefore lives in packages/<name>/ and not in
  workflow YAML, and this file hashes itself.
- Only artifacts made by this repository's own push or workflow_dispatch runs
  are reused. A pull request from a fork runs here and can upload an artifact
  under any name.
- A build on the "latest" snapshot is never reused: the name stays the same
  while the packages behind it change every day.
- Production fails closed. No Staging set for the version, a Staging set
  from a different source tree, or one whose input hashes differ from this
  build's (a different snapshot, say) each stop the build; none of them
  falls back to building.
"""
import argparse
import hashlib
import json
import os
import re
import subprocess
import sys
from pathlib import Path

# Sources and recipe of each package, as paths in this repository.
# feral-display's egress module imports feral-controld/contentpath through a
# replace directive; scripts/verify.sh fails when it imports anything else
# from feral-controld, because that would be an input missing here.
INPUTS = {
    "feral-controld": ["components/feral-controld", "packages/go-service"],
    "feral-sys-monitord": ["components/feral-sys-monitord", "packages/go-service"],
    "feral-watchdog": ["components/feral-watchdog", "packages/go-service"],
    "feral-display": [
        "components/feral-display",
        "components/feral-controld/contentpath",
        "components/feral-controld/go.mod",
        "components/feral-controld/go.sum",
        "packages/feral-display",
    ],
    "amdgpu-vcn-h264-cap": ["packages/amdgpu-vcn-h264-cap"],
}
GO_SERVICES = ["feral-controld", "feral-sys-monitord", "feral-watchdog"]

# What every package build runs through.
SHARED = [
    ".github/workflows/build-packages.yaml",
    ".github/actions/setup-pacman",
    "scripts/install-build-packages.sh",
    "scripts/package-set.py",
]

REUSABLE_EVENTS = ("push", "workflow_dispatch")
MANIFEST = "manifest.json"
STAGING_BRANCH = "staging"


def staging_set_name(version):
    return f"staging-set-{version}"


def git_object(path):
    """Object id of a tracked file or directory at HEAD."""
    return subprocess.run(
        ["git", "rev-parse", "--verify", "--quiet", f"HEAD:{path}"],
        check=True, capture_output=True, text=True,
    ).stdout.strip()


def input_hash(name, snapshot, container, object_of=git_object):
    """Hash of everything that decides the package's bytes."""
    lines = [f"{path} {object_of(path)}" for path in INPUTS[name] + SHARED]
    lines += [f"snapshot {snapshot}", f"container {container}"]
    return hashlib.sha256("\n".join(lines).encode()).hexdigest()[:16]


def describe(name, snapshot, container, object_of=git_object):
    digest = input_hash(name, snapshot, container, object_of)
    return {
        "hash": digest,
        "artifact": f"pkg-{name}-{digest}",
        # pkgver of the packages whose recipe takes one. It starts with a
        # digit because makepkg and packages/feral-display/prepare.py require
        # it. amdgpu-vcn-h264-cap keeps the kernel version its PKGBUILD pins.
        "version": f"0.{digest}",
    }


def select(candidates, repository_id):
    """The newest reusable build among artifacts of one name, or None.

    candidates: dicts with id, expired, created_at, run_id, repository_id,
    head_repository_id and event.
    """
    usable = [
        c for c in candidates
        if not c["expired"]
        and c["repository_id"] == repository_id
        and c["head_repository_id"] == repository_id
        and c["event"] in REUSABLE_EVENTS
    ]
    return max(usable, key=lambda c: c["created_at"], default=None)


def plan(names, snapshot, container, repository_id, find, object_of=git_object, reuse=False):
    """What each package is called and which earlier run, if any, built it.

    find(artifact_name) returns the candidates for select(). It is asked only
    when reuse is true and the snapshot is a fixed one.
    """
    result = {}
    for name in names:
        entry = describe(name, snapshot, container, object_of)
        chosen = select(find(entry["artifact"]), repository_id) if reuse and snapshot != "latest" else None
        entry["run"] = chosen["run_id"] if chosen else None
        result[name] = entry
    return result


def select_staging_set(candidates, repository_id, tree):
    """The Staging set a Production build of `tree` must use, or None.

    candidates: artifacts named staging-set-<version>, as for select(), with
    head_branch and the tree of the commit their run built.
    The newest one wins: it describes the Staging ISO that is in R2 now.
    """
    usable = [
        c for c in candidates
        if not c["expired"]
        and c["repository_id"] == repository_id
        and c["head_repository_id"] == repository_id
        and c["event"] == "workflow_dispatch"
        and c["head_branch"] == STAGING_BRANCH
        and c["tree"] == tree
    ]
    return max(usable, key=lambda c: c["created_at"], default=None)


def check_staging_set(directory, planned):
    """Refuse a Staging set that is not what this build would have made.

    The tree already matched. The hashes also cover what the tree does not:
    the snapshot and the build container chosen at dispatch.
    """
    record = json.loads((Path(directory) / MANIFEST).read_text())["packages"]
    problems = []
    if set(record) != set(planned):
        problems.append(f"holds {sorted(record)}, expected {sorted(planned)}")
    for name, entry in planned.items():
        staged = record.get(name)
        if not staged:
            continue
        if staged["hash"] != entry["hash"]:
            problems.append(f"{name}: input hash {staged['hash']} in the Staging set, {entry['hash']} here "
                            "(a different pacman snapshot?)")
            continue
        path = Path(directory) / staged["file"]
        if not path.is_file() or hashlib.sha256(path.read_bytes()).hexdigest() != staged["sha256"]:
            problems.append(f"{name}: {staged['file']} is missing or does not match its recorded digest")
    if problems:
        raise SystemExit("the Staging package set cannot be used for this Production build:\n  "
                         + "\n  ".join(problems))
    return record


def package_file(directory, name):
    """The one package file of `name` in directory, with its pacman version."""
    pattern = re.compile(re.escape(name) + r"-([^-]+-[^-]+)-[^-]+\.pkg\.tar\.zst")
    found = [(p, m.group(1)) for p in sorted(Path(directory).iterdir())
             if (m := pattern.fullmatch(p.name))]
    if len(found) != 1:
        raise SystemExit(f"expected one {name} package in {directory}, found {[p.name for p, _ in found]}")
    return found[0]


def manifest(directory, planned, source=None):
    """Record of the set in directory: what the image verifies itself against.

    source: the commit and tree the set was collected for.
    """
    packages = {}
    for name, entry in planned.items():
        path, version = package_file(directory, name)
        packages[name] = {
            "hash": entry["hash"],
            "version": version,
            "file": path.name,
            "sha256": hashlib.sha256(path.read_bytes()).hexdigest(),
            "run": entry["run"],
        }
    return {**(source or {}), "packages": packages}


# --- GitHub access: thin, and not part of the tested logic -----------------

def gh_json(*args):
    out = subprocess.run(["gh", "api", *args], check=True, capture_output=True, text=True).stdout
    return json.loads(out)


def github_finder(repository):
    events = {}

    def event_of(run_id):
        if run_id not in events:
            events[run_id] = gh_json(f"repos/{repository}/actions/runs/{run_id}")["event"]
        return events[run_id]

    def find(artifact_name, with_tree=False):
        listing = gh_json(f"repos/{repository}/actions/artifacts?name={artifact_name}&per_page=100")
        candidates = []
        for artifact in listing["artifacts"]:
            run = artifact.get("workflow_run") or {}
            if artifact["expired"] or not run.get("id"):
                continue
            candidate = {
                "id": artifact["id"],
                "expired": artifact["expired"],
                "created_at": artifact["created_at"],
                "run_id": run["id"],
                "repository_id": run.get("repository_id"),
                "head_repository_id": run.get("head_repository_id"),
                "head_branch": run.get("head_branch"),
                "event": event_of(run["id"]),
            }
            if with_tree:
                commit = gh_json(f"repos/{repository}/git/commits/{run['head_sha']}")
                candidate["tree"] = commit["tree"]["sha"]
            candidates.append(candidate)
        return candidates

    return find


def write_outputs(values):
    with open(os.environ["GITHUB_OUTPUT"], "a", encoding="utf-8") as out:
        for key, value in values.items():
            out.write(f"{key}={value}\n")


def git_output(*args):
    return subprocess.run(["git", *args], check=True, capture_output=True, text=True).stdout.strip()


def cmd_plan(args):
    repository = os.environ["GITHUB_REPOSITORY"]
    repository_id = int(os.environ["GITHUB_REPOSITORY_ID"])
    find = github_finder(repository)
    tree = git_output("rev-parse", "HEAD^{tree}")
    staging_run = ""
    if args.environment == "Production":
        # Nothing is built or looked up by hash: the hashes are computed only
        # to be compared with the Staging set's in collect.
        planned = {name: {**describe(name, args.snapshot, args.container), "run": None} for name in INPUTS}
        name = staging_set_name(args.version)
        chosen = select_staging_set(find(name, with_tree=True), repository_id, tree)
        if not chosen:
            raise SystemExit(
                f"::error::no Staging package set for this Production build: no unexpired artifact {name} "
                f"from a Staging image run on the {STAGING_BRANCH} branch built from tree {tree}. "
                "Production ships what Staging tested: run the Staging image build for this version from "
                "the same source first (RELEASES.md).")
        staging_run = str(chosen["run_id"])
        print(f"Production: taking {name} from Staging run {staging_run}")
        missing = []
    else:
        planned = plan(list(INPUTS), args.snapshot, args.container, repository_id, find,
                       reuse=args.environment == "Development"
                       and os.environ["GITHUB_REF_NAME"] not in (STAGING_BRANCH, "release"))
        for name, entry in planned.items():
            source = f"reusing run {entry['run']}" if entry["run"] else "building"
            print(f"{name}: {entry['artifact']} ({source})")
        missing = [name for name, entry in planned.items() if entry["run"] is None]
    write_outputs({
        "staging_run": staging_run,
        "tree": tree,
        "plan": json.dumps(planned, separators=(",", ":")),
        "go": json.dumps([name for name in GO_SERVICES if name in missing]),
        "display": str("feral-display" in missing).lower(),
        "amdgpu": str("amdgpu-vcn-h264-cap" in missing).lower(),
        # SOURCE_DATE_EPOCH for a feral-display package built in this run.
        "epoch": git_output("show", "-s", "--format=%ct", "HEAD"),
    })


def cmd_collect(args):
    planned = json.loads(args.plan)
    directory = Path(args.dir)
    directory.mkdir(parents=True, exist_ok=True)
    this_run = os.environ["GITHUB_RUN_ID"]
    repository = os.environ["GITHUB_REPOSITORY"]
    if args.staging_run:
        subprocess.run(["gh", "run", "download", args.staging_run, "--repo", repository,
                        "--name", staging_set_name(args.version), "--dir", str(directory)], check=True)
        check_staging_set(directory, planned)
        print((directory / MANIFEST).read_text())
        return
    for name, entry in planned.items():
        run = str(entry["run"] or this_run)
        subprocess.run(["gh", "run", "download", run, "--repo", repository,
                        "--name", entry["artifact"], "--dir", str(directory)], check=True)
    record = manifest(directory, planned, {"commit": os.environ["GITHUB_SHA"], "tree": args.tree})
    (directory / MANIFEST).write_text(json.dumps(record, indent=2) + "\n")
    print(json.dumps(record, indent=2))


def main():
    parser = argparse.ArgumentParser(description=__doc__.splitlines()[0])
    commands = parser.add_subparsers(dest="command", required=True)
    p = commands.add_parser("plan")
    p.add_argument("--snapshot", required=True)
    p.add_argument("--container", required=True)
    p.add_argument("--environment", default="Development")
    p.add_argument("--version", default="")
    p.set_defaults(run=cmd_plan)
    p = commands.add_parser("collect")
    p.add_argument("--plan", required=True)
    p.add_argument("--dir", required=True)
    p.add_argument("--tree", default="")
    p.add_argument("--staging-run", default="")
    p.add_argument("--version", default="")
    p.set_defaults(run=cmd_collect)
    args = parser.parse_args()
    args.run(args)


if __name__ == "__main__":
    sys.exit(main())
