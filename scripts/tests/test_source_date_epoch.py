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

    # A Git stub rejects inherited repository paths without relying on the checkout's history.
    def test_inherited_git_paths(self):
        git = self.root / "git"
        git.write_text(
            "#!/bin/sh\n"
            'if env | grep -q "^GIT_"; then exit 1; fi\n'
            "echo 1770000000\n"
        )
        git.chmod(0o755)
        env = {
            **self.env,
            "PATH": f"{self.root}{os.pathsep}{self.env['PATH']}",
            "GIT_DIR": "foreign",
            "GIT_WORK_TREE": "foreign",
            "GIT_COMMON_DIR": "foreign",
            "GIT_INDEX_FILE": "foreign/index",
            "GIT_NAMESPACE": "foreign",
            "GIT_OBJECT_DIRECTORY": "foreign/objects",
            "GIT_ALTERNATE_OBJECT_DIRECTORIES": "foreign/alternate",
        }
        epoch = subprocess.check_output(["sh", REPO / "scripts/source-date-epoch.sh"], env=env)
        self.assertEqual(epoch, b"1770000000\n")


if __name__ == "__main__":
    unittest.main()
