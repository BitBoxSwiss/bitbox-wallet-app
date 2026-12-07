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


if __name__ == "__main__":
    unittest.main()
