#!/usr/bin/env python3
"""Names, finds and collects the five packages an FFOS image is built from.

An image installs five packages of ours next to the Arch ones. Each is named
by a hash of everything that decides its bytes, so a build with the same
inputs can be reused instead of repeated (feral-file/feral-file#3652).

Subcommands, all run by .github/workflows/build-packages.yaml:

  plan      hash the inputs, look for reusable builds, say what to build
  collect   download the selected builds into one directory with a manifest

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


def plan(names, snapshot, container, repository_id, find, object_of=git_object):
    """What each package is called and which earlier run, if any, built it.

    find(artifact_name) returns the candidates for select().
    """
    result = {}
    for name in names:
        entry = describe(name, snapshot, container, object_of)
        chosen = None if snapshot == "latest" else select(find(entry["artifact"]), repository_id)
        entry["run"] = chosen["run_id"] if chosen else None
        result[name] = entry
    return result


def package_file(directory, name):
    """The one package file of `name` in directory, with its pacman version."""
    pattern = re.compile(re.escape(name) + r"-([^-]+-[^-]+)-[^-]+\.pkg\.tar\.zst")
    found = [(p, m.group(1)) for p in sorted(Path(directory).iterdir())
             if (m := pattern.fullmatch(p.name))]
    if len(found) != 1:
        raise SystemExit(f"expected one {name} package in {directory}, found {[p.name for p, _ in found]}")
    return found[0]


def manifest(directory, planned):
    """Record of the set in directory: what the image verifies itself against."""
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
    return {"packages": packages}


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

    def find(artifact_name):
        listing = gh_json(f"repos/{repository}/actions/artifacts?name={artifact_name}&per_page=100")
        candidates = []
        for artifact in listing["artifacts"]:
            run = artifact.get("workflow_run") or {}
            if artifact["expired"] or not run.get("id"):
                continue
            candidates.append({
                "id": artifact["id"],
                "expired": artifact["expired"],
                "created_at": artifact["created_at"],
                "run_id": run["id"],
                "repository_id": run.get("repository_id"),
                "head_repository_id": run.get("head_repository_id"),
                "event": event_of(run["id"]),
            })
        return candidates

    return find


def write_outputs(values):
    with open(os.environ["GITHUB_OUTPUT"], "a", encoding="utf-8") as out:
        for key, value in values.items():
            out.write(f"{key}={value}\n")


def cmd_plan(args):
    repository = os.environ["GITHUB_REPOSITORY"]
    repository_id = int(os.environ["GITHUB_REPOSITORY_ID"])
    planned = plan(list(INPUTS), args.snapshot, args.container, repository_id, github_finder(repository))
    for name, entry in planned.items():
        source = f"reusing run {entry['run']}" if entry["run"] else "building"
        print(f"{name}: {entry['artifact']} ({source})")
    missing = [name for name, entry in planned.items() if entry["run"] is None]
    write_outputs({
        "plan": json.dumps(planned, separators=(",", ":")),
        "go": json.dumps([name for name in GO_SERVICES if name in missing]),
        "display": str("feral-display" in missing).lower(),
        "amdgpu": str("amdgpu-vcn-h264-cap" in missing).lower(),
        # SOURCE_DATE_EPOCH for a feral-display package built in this run.
        "epoch": subprocess.run(["git", "show", "-s", "--format=%ct", "HEAD"],
                                check=True, capture_output=True, text=True).stdout.strip(),
    })


def cmd_collect(args):
    planned = json.loads(args.plan)
    directory = Path(args.dir)
    directory.mkdir(parents=True, exist_ok=True)
    this_run = os.environ["GITHUB_RUN_ID"]
    for name, entry in planned.items():
        run = str(entry["run"] or this_run)
        subprocess.run(["gh", "run", "download", run, "--repo", os.environ["GITHUB_REPOSITORY"],
                        "--name", entry["artifact"], "--dir", str(directory)], check=True)
    record = manifest(directory, planned)
    (directory / MANIFEST).write_text(json.dumps(record, indent=2) + "\n")
    print(json.dumps(record, indent=2))


def main():
    parser = argparse.ArgumentParser(description=__doc__.splitlines()[0])
    commands = parser.add_subparsers(dest="command", required=True)
    p = commands.add_parser("plan")
    p.add_argument("--snapshot", required=True)
    p.add_argument("--container", required=True)
    p.set_defaults(run=cmd_plan)
    p = commands.add_parser("collect")
    p.add_argument("--plan", required=True)
    p.add_argument("--dir", required=True)
    p.set_defaults(run=cmd_collect)
    args = parser.parse_args()
    args.run(args)


if __name__ == "__main__":
    sys.exit(main())
