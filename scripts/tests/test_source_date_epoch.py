#!/usr/bin/env python3
# SPDX-License-Identifier: Apache-2.0
import os
from pathlib import Path
import shutil
import subprocess
import tempfile
import unittest


REPO = Path(__file__).resolve().parents[2]


class SourceDateEpochTests(unittest.TestCase):
    def setUp(self):
        self.temporary = tempfile.TemporaryDirectory()
        self.addCleanup(self.temporary.cleanup)
        self.root = Path(self.temporary.name) / "checkout"
        self.root.mkdir()
        for name in ("Makefile", "env.mk.inc"):
            shutil.copyfile(REPO / name, self.root / name)
        self.env = {
            key: value for key, value in os.environ.items()
            if not key.startswith("GIT_")
            and key not in ("SOURCE_DATE_EPOCH", "MAKEFLAGS", "MFLAGS", "MAKELEVEL")
        }

    def make(self, *args, cwd=None):
        return subprocess.run(
            ["make", "--no-print-directory", *args], cwd=cwd or self.root,
            env=self.env, capture_output=True, text=True,
        )

    # Docker mounts only these two Makefiles; bootstrap and its recursive make must work without Git.
    def test_bootstrap_without_checkout(self):
        for goals in (("envinit",), ("gomobileinit",), ("dockerinit",), ("envinit", "gomobileinit")):
            with self.subTest(goals=goals):
                result = self.make("-n", *goals)
                self.assertEqual(result.returncode, 0, result.stderr)
                self.assertNotIn("source-date-epoch", result.stderr)

    # A default or mixed build must not bypass timestamp discovery just because it also bootstraps.
    def test_builds_still_require_timestamp(self):
        for goals in ((), ("qt-linux",), ("envinit", "qt-linux")):
            with self.subTest(goals=goals):
                result = self.make("-n", *goals)
                self.assertNotEqual(result.returncode, 0)
                self.assertIn("Could not determine the source date epoch", result.stderr)

    # Each build depth must use the checkout timestamp even with spaces or a command-line override.
    def test_checkout_with_spaces(self):
        renamed = self.root.with_name("BitBox App")
        self.root.rename(renamed)
        self.root = renamed
        (self.root / "APP_VERSION").write_text("1.2.3\n")
        (self.root / "scripts").mkdir()
        (self.root / "scripts/source-date-epoch.sh").write_text("printf '%s\\n' 1770000000\n")
        for directory in (Path("."), Path("frontends/qt"), Path("frontends/qt/server")):
            with self.subTest(directory=directory):
                cwd = self.root / directory
                cwd.mkdir(parents=True, exist_ok=True)
                include = os.path.relpath(self.root / "env.mk.inc", cwd)
                (cwd / "print-epoch.mk").write_text(
                    f"include {include}\n"
                    "print-epoch:\n"
                    '\t@printf "%s %s\\n" "$(APP_VERSION)" "$$SOURCE_DATE_EPOCH"\n'
                )
                for args in ((), ("SOURCE_DATE_EPOCH=0",)):
                    result = self.make("-f", "print-epoch.mk", "print-epoch", *args, cwd=cwd)
                    self.assertEqual(result.returncode, 0, result.stderr)
                    self.assertEqual(result.stdout, "1.2.3 1770000000\n")
                    self.assertEqual(result.stderr, "")

    # Inherited Git paths must not substitute a different repository's commit timestamp.
    def test_inherited_git_paths(self):
        def git(*args):
            return subprocess.run(
                ["git", *args], cwd=REPO, env=self.env, check=True,
                capture_output=True, text=True,
            ).stdout.strip()

        commits = [line.split() for line in git(
            "log", "--no-show-signature", "-50", "--format=%H %ct",
        ).splitlines()]
        epoch = commits[0][1]
        other_commit = next((commit for commit, timestamp in commits if timestamp != epoch), None)
        if other_commit is None:
            self.skipTest("Requires two existing commits with different timestamps")

        # Reuse existing objects so the fixture needs no new commits or signing configuration.
        foreign = self.root.parent / "foreign.git"
        git("clone", "--quiet", "--shared", "--bare", str(REPO), str(foreign))
        git("--git-dir", str(foreign), "update-ref", "HEAD", other_commit)
        (self.root / ".git").write_text(f"gitdir: {git('rev-parse', '--absolute-git-dir')}\n")
        shutil.copyfile(REPO / "APP_VERSION", self.root / "APP_VERSION")
        (self.root / "scripts").mkdir()
        shutil.copyfile(REPO / "scripts/source-date-epoch.sh", self.root / "scripts/source-date-epoch.sh")
        (self.root / "print-epoch.mk").write_text(
            "include env.mk.inc\n"
            "print-epoch:\n"
            '\t@printf "%s\\n" "$$SOURCE_DATE_EPOCH"\n'
        )
        empty_objects = self.root.parent / "empty-objects"
        empty_objects.mkdir()
        inherited = {
            "GIT_DIR": str(foreign),
            "GIT_WORK_TREE": str(foreign),
            "GIT_COMMON_DIR": str(foreign),
            "GIT_INDEX_FILE": str(foreign / "index"),
            "GIT_OBJECT_DIRECTORY": str(empty_objects),
            "GIT_ALTERNATE_OBJECT_DIRECTORIES": str(foreign / "objects"),
            "GIT_NAMESPACE": "foreign",
        }
        for overrides in ({"GIT_DIR": str(foreign)}, {"GIT_COMMON_DIR": str(foreign)}, inherited):
            with self.subTest(overrides=overrides):
                result = subprocess.run(
                    ["make", "--no-print-directory", "-f", "print-epoch.mk", "print-epoch"],
                    cwd=self.root, env={**self.env, **overrides}, capture_output=True, text=True,
                )
                self.assertEqual(result.returncode, 0, result.stderr)
                self.assertEqual(result.stdout, epoch + "\n")
                self.assertEqual(result.stderr, "")


if __name__ == "__main__":
    unittest.main()
