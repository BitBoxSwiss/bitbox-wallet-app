# SPDX-License-Identifier: Apache-2.0

import hashlib
import os
from pathlib import Path
import subprocess
import tempfile
import unittest


QT = Path(__file__).resolve().parents[1]
EPOCH = 1770000000


def run_tool(*command, env):
    result = subprocess.run(command, env=env, text=True,
                            stdout=subprocess.PIPE, stderr=subprocess.STDOUT)
    if result.returncode:
        raise AssertionError(result.stdout)
    return result.stdout


class RpmReproducibilityTests(unittest.TestCase):
    # Older and newer input mtimes and local time zones must produce the same RPM, without a changelog.
    def test_rpm_timestamps(self):
        with tempfile.TemporaryDirectory() as temporary:
            root = Path(temporary)
            stage = root / "stage"
            applications = stage / "usr/share/applications"
            applications.mkdir(parents=True)
            (applications / "bitbox.desktop").write_text("[Desktop Entry]\nName=BitBox\n")
            outside = root / "outside"
            outside.write_text("Do not change symlink targets outside the staging directory.\n")
            os.utime(outside, (1600000000, 1600000000))
            (stage / "external-link").symlink_to("../outside")
            nodes = [stage, *stage.rglob("*")]
            digests = []

            for mtime, tz in ((1610000000, "Pacific/Honolulu"), (1800000000, "Asia/Tokyo")):
                with self.subTest(mtime=mtime, tz=tz):
                    for node in nodes:
                        os.utime(node, (mtime, mtime), follow_symlinks=False)
                    env = {**os.environ, "SOURCE_DATE_EPOCH": str(EPOCH), "TZ": tz}
                    run_tool("sh", QT / "prepare-rpm.sh", stage, env=env)
                    for node in nodes:
                        self.assertEqual(node.lstat().st_mtime, EPOCH)
                    self.assertEqual(outside.stat().st_mtime, 1600000000)

                    package = root / f"{mtime}.rpm"
                    run_tool(
                        "fpm", "--after-install", QT / "resources/deb-afterinstall.sh",
                        "-s", "dir", "-t", "rpm", "-n", "bitbox", "-v", "1.2.3", "-C", stage,
                        "--rpm-changelog", "/dev/null",
                        "--rpm-rpmbuild-define", "use_source_date_epoch_as_buildtime 1",
                        "--rpm-rpmbuild-define", "clamp_mtime_to_source_date_epoch 1",
                        "-p", package, env=env,
                    )
                    metadata = run_tool(
                        "rpm", "-qp", "--qf",
                        "%{BUILDTIME}\n[%{FILEMTIMES} ]\n%{CHANGELOGTIME}\n%{CHANGELOGTEXT}\n",
                        package, env=env,
                    ).splitlines()
                    self.assertEqual(int(metadata[0]), EPOCH)
                    self.assertEqual({int(value) for value in metadata[1].split()}, {EPOCH})
                    self.assertEqual(metadata[2:], ["(none)", "(none)"])
                    digests.append(hashlib.sha256(package.read_bytes()).hexdigest())

            self.assertEqual(len(digests), 2)
            self.assertEqual(digests[0], digests[1])


if __name__ == "__main__":
    unittest.main()
