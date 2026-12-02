# SPDX-License-Identifier: Apache-2.0

import json
import os
from pathlib import Path
import subprocess
import sys
import tempfile
import unittest


QT = Path(__file__).resolve().parents[2]
RELEASE = QT / "windows-release"
IMAGE = "sha256:" + "a" * 64


class DockerSigningTest(unittest.TestCase):
    def setUp(self):
        temporary = tempfile.TemporaryDirectory()
        self.addCleanup(temporary.cleanup)
        self.root = Path(temporary.name)
        self.calls = self.root / "calls.jsonl"
        self.bin = self.root / "bin"
        self.bin.mkdir()
        tool = self.bin / "tool"
        tool.write_text("""#!/usr/bin/env python3
import json
import os
from pathlib import Path
import sys

name = Path(sys.argv[0]).name
args = sys.argv[1:]
with open(os.environ["TOOL_CALLS"], "a") as output:
    output.write(json.dumps({"tool": name, "args": args,
                             "storepass": os.environ.get("JSIGN_STOREPASS")}) + "\\n")
if name == "docker" and args[0] == "build":
    if os.environ.get("BUILD_EXIT"):
        sys.exit(int(os.environ["BUILD_EXIT"]))
    if os.environ.get("ROTATE_CREDENTIALS"):
        link = Path(os.environ["CREDENTIALS_LINK"])
        link.unlink()
        link.symlink_to(os.environ["ROTATE_CREDENTIALS"])
    Path(args[args.index("--iidfile") + 1]).write_text("sha256:" + "a" * 64)
else:
    if os.environ.get("TOOL_SIGNAL"):
        os.kill(os.getpid(), int(os.environ["TOOL_SIGNAL"]))
    sys.exit(int(os.environ.get("TOOL_EXIT", "0")))
""")
        tool.chmod(0o700)
        for name in ("docker", "jsign"):
            (self.bin / name).symlink_to(tool)
        self.env = {**os.environ, "PATH": str(self.bin) + os.pathsep + os.environ["PATH"],
                    "TOOL_CALLS": str(self.calls), "SM_HOST": "https://clientauth.one.nl.digicert.com",
                    "SM_CERT_ALIAS": "certificate-alias", "SM_API_KEY": "test-api-key",
                    "SM_CLIENT_CERT_PASSWORD": 'a password with $dollars "quotes" and `backticks`'}
        self.input = self.root / "input file.exe"
        self.input.write_bytes(b"input for the fake signing tool")
        self.credentials = self.root / "signing credentials"
        self.credentials.mkdir(mode=0o700)
        (self.credentials / "signing.env").write_text("SM_API_KEY=test-api-key\n")
        (self.credentials / "client.p12").write_bytes(b"client certificate")

    def run_script(self, name, *args, env=None):
        return subprocess.run([RELEASE / name, *args], cwd=self.root, env=self.env if env is None else env,
                              text=True, stdout=subprocess.PIPE, stderr=subprocess.STDOUT)

    def recorded(self):
        return [json.loads(line) for line in self.calls.read_text().splitlines()]

    # CI can build the image alone and consume its immutable ID on stdout.
    def test_image(self):
        result = self.run_script("docker.sh", "image")
        self.assertEqual(result.returncode, 0, result.stdout)
        self.assertEqual(result.stdout.strip(), IMAGE)
        build, = self.recorded()
        self.assertEqual(build["args"][0], "build")

    # Verification preserves punctuation in paths and mixed-case HTTPS URLs without signing credentials.
    def test_verify(self):
        archive = self.root / "build, input.tar.gz"
        archive.write_bytes(b"archive")
        local = self.root / 'installer, signed:"release".exe'
        local.write_bytes(b"installer")
        for installer in (local, "https://example.com/installer.exe", "HTTPS://example.com/installer.exe"):
            with self.subTest(installer=installer):
                self.calls.unlink(missing_ok=True)
                result = self.run_script("docker.sh", "verify", archive, installer)
                self.assertEqual(result.returncode, 0, result.stdout)
                build, run = self.recorded()
                self.assertEqual(build["args"][0], "build")
                args = run["args"]
                self.assertEqual(args[0], "run")
                self.assertIn(IMAGE, args)
                self.assertNotIn("--env-file", args)
                mounts = [args[i + 1] for i, value in enumerate(args) if value in ("-v", "--mount")]
                expected = [f"{QT.parents[1]}:/source:ro", f"{archive}:/input/build.tar.gz:ro"]
                if installer == local:
                    expected.append(f'type=bind,"source={self.root}/installer, signed:""release"".exe",'
                                    'target=/input/installer.exe,readonly')
                    installer = "/input/installer.exe"
                self.assertCountEqual(mounts, expected)
                self.assertEqual(args[-5:], ["python3", "/source/frontends/qt/windows-release/release.py",
                                             "verify", "/input/build.tar.gz", installer])

    # The signer uses native KeyLocker and timestamping while passing literal credentials outside argv.
    def test_native_jsign(self):
        result = self.run_script("release.py", "sign-file", self.input)
        self.assertEqual(result.returncode, 0, result.stdout)
        call, = self.recorded()
        self.assertEqual(call["tool"], "jsign")
        args = call["args"]
        for flag, value in (("--storetype", "DIGICERTONE"), ("--keystore", self.env["SM_HOST"]),
                            ("--alias", self.env["SM_CERT_ALIAS"]), ("--storepass", "env:JSIGN_STOREPASS"),
                            ("--alg", "SHA-256"), ("--tsmode", "RFC3161"),
                            ("--tsaurl", "http://timestamp.digicert.com")):
            self.assertEqual(args[args.index(flag) + 1], value)
        self.assertEqual(args[-1], str(self.input))
        self.assertEqual(call["storepass"], self.env["SM_API_KEY"] + "|/run/secrets/client.p12|" +
                         self.env["SM_CLIENT_CERT_PASSWORD"])
        for secret in (self.env["SM_API_KEY"], self.env["SM_CLIENT_CERT_PASSWORD"]):
            self.assertNotIn(secret, " ".join(args))
            self.assertNotIn(secret, result.stdout)

    # Preserve ./ so Jsign treats a filename beginning with a hyphen as a path, not an option.
    def test_relative_signing_path(self):
        (self.root / "-file.exe").write_bytes(b"input")
        result = self.run_script("release.py", "sign-file", "./-file.exe")
        self.assertEqual(result.returncode, 0, result.stdout)
        call, = self.recorded()
        self.assertEqual(call["args"][-1], "./-file.exe")

    # Missing credentials, unsupported pipe characters and insecure endpoints fail without invoking Jsign.
    def test_invalid_configuration(self):
        cases = [(name, "") for name in ("SM_HOST", "SM_CERT_ALIAS", "SM_API_KEY", "SM_CLIENT_CERT_PASSWORD")]
        cases += [("SM_API_KEY", "key|invalid"), ("SM_CLIENT_CERT_PASSWORD", "password|invalid"),
                  ("SM_HOST", "http://example.com")]
        for name, value in cases:
            with self.subTest(name=name, value=value):
                result = self.run_script("release.py", "sign-file", self.input,
                                         env={**self.env, name: value})
                self.assertEqual(result.returncode, 1 if value else 2)
                self.assertFalse(self.calls.exists())
                if value:
                    self.assertNotIn(value, result.stdout)

    # A failed Jsign invocation propagates its exit status to the packaging script.
    def test_signing_failure(self):
        result = self.run_script("release.py", "sign-file", self.input, env={**self.env, "TOOL_EXIT": "23"})
        self.assertEqual(result.returncode, 23)

    # Standalone signing preserves shell failure statuses when Jsign is missing or not executable.
    def test_unavailable_jsign(self):
        (self.bin / "python3").symlink_to(sys.executable)
        jsign = self.bin / "jsign"
        jsign.unlink()
        env = {**self.env, "PATH": str(self.bin)}
        result = self.run_script("release.py", "sign-file", self.input, env=env)
        self.assertEqual(result.returncode, 127)
        jsign.write_text("not executable")
        jsign.chmod(0o600)
        result = self.run_script("release.py", "sign-file", self.input, env=env)
        self.assertEqual(result.returncode, 126)

    # A terminated standalone Jsign remains a signal termination for the caller.
    def test_signing_signal(self):
        result = self.run_script("release.py", "sign-file", self.input, env={**self.env, "TOOL_SIGNAL": "15"})
        self.assertEqual(result.returncode, -15)

    # The launcher handles spaced paths, uses the built image ID and mounts only the required inputs/output.
    def test_launcher(self):
        result = self.run_script("docker.sh", "sign", self.input, self.credentials)
        self.assertEqual(result.returncode, 0, result.stdout)
        build, run = self.recorded()
        self.assertEqual(build["args"][0], "build")
        args = run["args"]
        self.assertEqual(args[0], "run")
        self.assertIn(IMAGE, args)
        self.assertEqual(args[args.index("--user") + 1], f"{os.getuid()}:{os.getgid()}")
        self.assertEqual(args[args.index("--env-file") + 1], str(self.credentials / "signing.env"))
        mounts = [args[i + 1] for i, value in enumerate(args) if value == "--mount"]
        self.assertCountEqual(mounts, [
            f"type=bind,source={QT.parents[1]},target=/source,readonly",
            f"type=bind,source={self.input},target=/input/build.tar.gz,readonly",
            f"type=bind,source={self.credentials}/client.p12,target=/run/secrets/client.p12,readonly",
            f"type=bind,source={self.root},target=/output",
        ])
        self.assertEqual(args[args.index("--workdir") + 1], "/output")
        self.assertEqual(args[-4:], ["python3", "/source/frontends/qt/windows-release/release.py",
                                    "sign", "/input/build.tar.gz"])

    # Rotating a credentials symlink during the image build must not change the selected signing identity.
    def test_credentials_selected_before_build(self):
        link = self.root / "current credentials"
        link.symlink_to(self.credentials)
        rotated = self.root / "rotated credentials"
        rotated.mkdir()
        result = self.run_script("docker.sh", "sign", self.input, link, env={
            **self.env, "CREDENTIALS_LINK": str(link), "ROTATE_CREDENTIALS": str(rotated)})
        self.assertEqual(result.returncode, 0, result.stdout)
        _, run = self.recorded()
        args = run["args"]
        self.assertEqual(args[args.index("--env-file") + 1], str(self.credentials / "signing.env"))
        self.assertIn(f"type=bind,source={self.credentials}/client.p12,target=/run/secrets/client.p12,readonly",
                      args)

    # Invalid input paths are rejected before building an image or starting a container.
    def test_launcher_missing_files(self):
        for path in (self.input, self.credentials / "signing.env", self.credentials / "client.p12"):
            with self.subTest(path=path):
                data = path.read_bytes()
                path.unlink()
                result = self.run_script("docker.sh", "sign", self.input, self.credentials)
                path.write_bytes(data)
                self.assertNotEqual(result.returncode, 0)
                self.assertFalse(self.calls.exists())

    # Image build failures prevent docker run, and container failures reach the caller.
    def test_launcher_failure(self):
        result = self.run_script("docker.sh", "sign", self.input, self.credentials,
                                 env={**self.env, "BUILD_EXIT": "19"})
        self.assertEqual(result.returncode, 19)
        self.assertEqual(len(self.recorded()), 1)
        self.calls.unlink()
        result = self.run_script("docker.sh", "sign", self.input, self.credentials,
                                 env={**self.env, "TOOL_EXIT": "29"})
        self.assertEqual(result.returncode, 29)


if __name__ == "__main__":
    unittest.main()
