#!/usr/bin/env python3
"""Tests for scripts/package-set.py: the input hash and the reuse rule."""
import contextlib
import importlib.util
import io
import tempfile
import unittest
from pathlib import Path
from unittest import mock

spec = importlib.util.spec_from_file_location("package_set", Path(__file__).with_name("package-set.py"))
package_set = importlib.util.module_from_spec(spec)
spec.loader.exec_module(package_set)

REPO = 42


def objects(overrides=None):
    table = dict(overrides or {})
    return lambda path: table.get(path, "0" * 40)


def candidate(**fields):
    base = {"id": 1, "expired": False, "created_at": "2026-12-01T00:00:00Z", "run_id": 100,
            "repository_id": REPO, "head_repository_id": REPO, "event": "push"}
    base.update(fields)
    return base


class InputHash(unittest.TestCase):
    def test_same_inputs_same_hash(self):
        a = package_set.input_hash("feral-controld", "2026/07/13", "img", objects())
        b = package_set.input_hash("feral-controld", "2026/07/13", "img", objects())
        self.assertEqual(a, b)

    def test_every_input_changes_the_hash(self):
        for name, paths in package_set.INPUTS.items():
            base = package_set.input_hash(name, "2026/07/13", "img", objects())
            for path in paths + package_set.SHARED:
                changed = package_set.input_hash(name, "2026/07/13", "img", objects({path: "1" * 40}))
                self.assertNotEqual(base, changed, f"{name}: {path} is not part of the hash")
            self.assertNotEqual(base, package_set.input_hash(name, "2025/11/25", "img", objects()))
            self.assertNotEqual(base, package_set.input_hash(name, "2026/07/13", "other", objects()))

    def test_one_service_does_not_rebuild_another(self):
        changed = objects({"components/feral-watchdog": "1" * 40})
        self.assertEqual(package_set.input_hash("feral-controld", "s", "i", objects()),
                         package_set.input_hash("feral-controld", "s", "i", changed))

    def test_display_follows_the_controld_package_it_imports(self):
        changed = objects({"components/feral-controld/contentpath": "1" * 40})
        self.assertNotEqual(package_set.input_hash("feral-display", "s", "i", objects()),
                            package_set.input_hash("feral-display", "s", "i", changed))

    def test_recipe_and_this_script_are_inputs(self):
        self.assertIn("packages/go-service", package_set.INPUTS["feral-controld"])
        self.assertIn("scripts/package-set.py", package_set.SHARED)
        self.assertIn(".github/workflows/build-packages.yaml", package_set.SHARED)

    def test_version_is_a_valid_pkgver(self):
        entry = package_set.describe("feral-display", "s", "i", objects())
        self.assertRegex(entry["version"], r"^[0-9][0-9a-f.]*$")
        self.assertEqual(entry["artifact"], "pkg-feral-display-" + entry["hash"])


class Select(unittest.TestCase):
    def test_nothing_to_reuse(self):
        self.assertIsNone(package_set.select([], REPO))

    def test_newest_wins(self):
        old = candidate(run_id=1, created_at="2026-12-01T00:00:00Z")
        new = candidate(run_id=2, created_at="2026-12-02T00:00:00Z")
        self.assertEqual(package_set.select([old, new], REPO)["run_id"], 2)

    def test_any_branch_counts(self):
        # Branch is not a field at all: a Development image reuses a build from
        # any branch of this repository. Staging never gets here (Plan below).
        self.assertEqual(package_set.select([candidate(event="workflow_dispatch")], REPO)["run_id"], 100)

    def test_rejected_candidates(self):
        for reason, fields in {
            "expired": {"expired": True},
            "pull request run": {"event": "pull_request"},
            "pull request review run": {"event": "pull_request_review"},
            "fork head": {"head_repository_id": 7},
            "other repository": {"repository_id": 7},
        }.items():
            self.assertIsNone(package_set.select([candidate(**fields)], REPO), reason)


class Plan(unittest.TestCase):
    def test_reuses_what_exists_and_builds_the_rest(self):
        controld = package_set.describe("feral-controld", "2026/07/13", "img", objects())["artifact"]

        def find(name):
            return [candidate(run_id=7)] if name == controld else []

        planned = package_set.plan(list(package_set.INPUTS), "2026/07/13", "img", REPO, find, objects(),
                                   reuse=True)
        self.assertEqual(planned["feral-controld"]["run"], 7)
        self.assertIsNone(planned["feral-display"]["run"])
        self.assertEqual(set(planned), set(package_set.INPUTS))

    def test_latest_snapshot_is_never_reused(self):
        def find(name):
            self.fail("the latest snapshot must not even look for a build")

        planned = package_set.plan(["feral-controld"], "latest", "img", REPO, find, objects(), reuse=True)
        self.assertIsNone(planned["feral-controld"]["run"])

    def run_plan_command(self, environment, branch):
        """cmd_plan with a reusable build of every package on offer."""
        outputs = {}
        args = mock.Mock(snapshot="2026/07/13", container="img", environment=environment, version="1.0.0")
        env = {"GITHUB_REPOSITORY": "o/r", "GITHUB_REPOSITORY_ID": str(REPO), "GITHUB_REF_NAME": branch}
        with mock.patch.dict(package_set.os.environ, env), \
                mock.patch.object(package_set, "github_finder", lambda _: lambda name: [candidate(run_id=7)]), \
                mock.patch.object(package_set, "git_output", lambda *a: "T"), \
                mock.patch.object(package_set, "write_outputs", outputs.update), \
                contextlib.redirect_stdout(io.StringIO()):
            package_set.cmd_plan(args)
        return outputs

    def test_staging_builds_every_package_itself(self):
        # Production ships the Staging set, so it must hold nothing built on
        # another branch; nor may any other image of these two branches.
        for environment, branch in (("Staging", "staging"), ("Staging", "develop"), ("Development", "staging"),
                                    ("Development", "release")):
            with self.subTest(environment=environment, branch=branch):
                outputs = self.run_plan_command(environment, branch)
                self.assertEqual(package_set.json.loads(outputs["go"]), package_set.GO_SERVICES)
                self.assertEqual((outputs["display"], outputs["amdgpu"]), ("true", "true"))
                self.assertEqual({e["run"] for e in package_set.json.loads(outputs["plan"]).values()}, {None})

    def test_development_still_reuses(self):
        outputs = self.run_plan_command("Development", "develop")
        self.assertEqual((outputs["go"], outputs["display"], outputs["amdgpu"]), ("[]", "false", "false"))


def staging(**fields):
    return candidate(event="workflow_dispatch", head_branch="staging", tree="T", **fields)


class SelectStagingSet(unittest.TestCase):
    def test_no_staging_run(self):
        self.assertIsNone(package_set.select_staging_set([], REPO, "T"))

    def test_newest_matching_run_wins(self):
        old = staging(run_id=1, created_at="2026-12-01T00:00:00Z")
        new = staging(run_id=2, created_at="2026-12-02T00:00:00Z")
        self.assertEqual(package_set.select_staging_set([old, new], REPO, "T")["run_id"], 2)

    def test_an_older_run_with_the_right_tree_beats_a_newer_one_without(self):
        right = staging(run_id=1, created_at="2026-12-01T00:00:00Z")
        other = {**staging(run_id=2, created_at="2026-12-02T00:00:00Z"), "tree": "U"}
        self.assertEqual(package_set.select_staging_set([right, other], REPO, "T")["run_id"], 1)

    def test_rejected_candidates(self):
        for reason, fields in {
            "different source tree": {"tree": "U"},
            "expired": {"expired": True},
            "not the staging branch": {"head_branch": "develop"},
            "a branch that only selected environment=Staging": {"head_branch": "feature/x"},
            "push run": {"event": "push"},
            "pull request run": {"event": "pull_request"},
            "fork head": {"head_repository_id": 7},
            "other repository": {"repository_id": 7},
        }.items():
            self.assertIsNone(package_set.select_staging_set([{**staging(), **fields}], REPO, "T"), reason)


class CheckStagingSet(unittest.TestCase):
    def setUp(self):
        self.tmp = tempfile.TemporaryDirectory()
        self.addCleanup(self.tmp.cleanup)
        self.dir = Path(self.tmp.name)
        self.planned = {"feral-controld": {"hash": "abc", "run": None}}
        (self.dir / "feral-controld-0.abc-1-x86_64.pkg.tar.zst").write_bytes(b"controld")
        record = package_set.manifest(self.dir, self.planned, {"commit": "C", "tree": "T"})
        (self.dir / package_set.MANIFEST).write_text(package_set.json.dumps(record))

    def test_accepts_the_set_staging_recorded(self):
        record = package_set.check_staging_set(self.dir, self.planned)
        self.assertEqual(record["feral-controld"]["version"], "0.abc-1")

    def test_different_inputs_fail(self):
        # Same tree, different pacman snapshot: the hash differs.
        with self.assertRaises(SystemExit):
            package_set.check_staging_set(self.dir, {"feral-controld": {"hash": "zzz", "run": None}})

    def test_a_changed_file_fails(self):
        (self.dir / "feral-controld-0.abc-1-x86_64.pkg.tar.zst").write_bytes(b"something else")
        with self.assertRaises(SystemExit):
            package_set.check_staging_set(self.dir, self.planned)

    def test_a_missing_file_fails(self):
        (self.dir / "feral-controld-0.abc-1-x86_64.pkg.tar.zst").unlink()
        with self.assertRaises(SystemExit):
            package_set.check_staging_set(self.dir, self.planned)

    def test_a_different_package_list_fails(self):
        with self.assertRaises(SystemExit):
            package_set.check_staging_set(self.dir, {**self.planned, "feral-watchdog": {"hash": "d", "run": None}})


class Manifest(unittest.TestCase):
    def test_records_file_version_and_digest(self):
        with tempfile.TemporaryDirectory() as tmp:
            Path(tmp, "feral-controld-0.abc-1-x86_64.pkg.tar.zst").write_bytes(b"controld")
            Path(tmp, "amdgpu-vcn-h264-cap-6.18.38.2-1-x86_64.pkg.tar.zst").write_bytes(b"amdgpu")
            planned = {"feral-controld": {"hash": "abc", "run": None},
                       "amdgpu-vcn-h264-cap": {"hash": "def", "run": 9}}
            record = package_set.manifest(tmp, planned)["packages"]
            self.assertEqual(record["feral-controld"]["version"], "0.abc-1")
            self.assertEqual(record["amdgpu-vcn-h264-cap"]["version"], "6.18.38.2-1")
            self.assertEqual(record["amdgpu-vcn-h264-cap"]["run"], 9)
            self.assertEqual(len(record["feral-controld"]["sha256"]), 64)

    def test_a_missing_or_doubled_package_fails(self):
        with tempfile.TemporaryDirectory() as tmp:
            with self.assertRaises(SystemExit):
                package_set.manifest(tmp, {"feral-controld": {"hash": "a", "run": None}})
            Path(tmp, "feral-controld-0.a-1-x86_64.pkg.tar.zst").write_bytes(b"1")
            Path(tmp, "feral-controld-0.b-1-x86_64.pkg.tar.zst").write_bytes(b"2")
            with self.assertRaises(SystemExit):
                package_set.manifest(tmp, {"feral-controld": {"hash": "a", "run": None}})

    def test_a_name_that_is_a_prefix_of_another_is_not_confused(self):
        with tempfile.TemporaryDirectory() as tmp:
            Path(tmp, "feral-display-0.a-1-x86_64.pkg.tar.zst").write_bytes(b"1")
            Path(tmp, "feral-display-extra-0.a-1-x86_64.pkg.tar.zst").write_bytes(b"2")
            _, version = package_set.package_file(tmp, "feral-display")
            self.assertEqual(version, "0.a-1")


if __name__ == "__main__":
    unittest.main()
