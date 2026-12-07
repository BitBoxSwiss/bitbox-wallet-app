# SPDX-License-Identifier: Apache-2.0

import io
import os
from pathlib import Path
import shutil
import subprocess
import sys
import tarfile
import unittest
from unittest.mock import patch

from test_sign import PAYLOAD, QT, WindowsReleaseFixture, run_tool

sys.path.insert(0, str(QT / "windows-release"))
from release import authentihash, compare_signed, download_installer, extract_build  # noqa: E402


class WindowsVerificationTest(WindowsReleaseFixture):
    def setUp(self):
        super().setUp()
        (self.bundle / "windows/resource.txt").write_text("original asset\n")
        self.snapshot()

    def snapshot(self):
        self.reproduced = Path(shutil.make_archive(str(self.output / "reference"), "gztar", self.bundle))

    def release(self):
        result = self.package()
        self.assertEqual(result.returncode, 0, result.stdout)

    def verify(self, trust_signer=True):
        return subprocess.run([
            sys.executable, self.source / "windows-release/release.py", "verify", self.reproduced, self.installer,
        ], stdout=subprocess.PIPE, stderr=subprocess.STDOUT, text=True,
            env=self.verification_env() if trust_signer else None)

    # Matching signed contents pass without the signing key and report each payload comparison.
    def test_signed_installer_matches(self):
        self.release()
        result = self.verify()
        self.assertEqual(result.returncode, 0, result.stdout)
        for name in PAYLOAD:
            self.assertIn(f"Matched payload: {name} (Authenticode content; signature valid)", result.stdout)
        for name in ("resource.txt", "platforms/vendor.dll"):
            self.assertIn(f"Matched payload: {name} (exact bytes)", result.stdout)
        self.assertIn("All 5 payload files match the reproduced build.", result.stdout)
        self.assertIn("Matched uninstaller: uninstall.exe (Authenticode content; signature valid)", result.stdout)
        self.assertIn("Verification succeeded: installer, uninstaller and all payload contents match "
                      "the reproduced build.", result.stdout)

    # Verification rejects a missing, malformed or different revision before reading the installer.
    def test_invalid_revision(self):
        self.installer.write_bytes(b"not reached")
        revision = self.bundle / "REVISION"
        for value in (None, "not a revision", "0" * 40):
            with self.subTest(revision=value):
                revision.unlink(missing_ok=True)
                if value is not None:
                    revision.write_text(value)
                self.snapshot()
                result = self.verify()
                self.assertNotEqual(result.returncode, 0)
                self.assertRegex(result.stdout, "REVISION|does not match checkout")

    # Repackaging uses the trusted checkout even if the build archive includes packaging files.
    def test_ignores_archive_packaging_files(self):
        self.release()
        for name in ("setup.nsi", "icon.ico", "APP_VERSION", "release.py", "Dockerfile"):
            (self.bundle / name).write_text("invalid packaging input")
        self.snapshot()
        result = self.verify()
        self.assertEqual(result.returncode, 0, result.stdout)

    # Copy times and the reference tar's metadata must not change reconstructed NSIS instructions.
    def test_source_file_times_do_not_matter(self):
        self.release()
        for path in self.bundle.rglob("*"):
            os.utime(path, (123456789, 123456789))
        self.snapshot()
        result = self.verify()
        self.assertEqual(result.returncode, 0, result.stdout)

    # A release signer cannot bless application bytes absent from the source build.
    # Failures must not report a match for the altered file or overall verification success.
    def test_changed_signed_binary(self):
        with (self.bundle / "windows/libserver.dll").open("ab") as output:
            output.write(b"different code")
        self.release()
        result = self.verify()
        self.assertNotEqual(result.returncode, 0)
        self.assertIn("libserver.dll", result.stdout)
        self.assertNotIn("Matched payload: libserver.dll", result.stdout)
        self.assertNotIn("Verification succeeded:", result.stdout)

    # Assets need exact equality and inventory checking even though they are not PE files.
    def test_changed_missing_extra_assets(self):
        asset = self.bundle / "windows/resource.txt"
        for mutation in ("changed", "missing", "extra"):
            with self.subTest(mutation=mutation):
                asset.write_text("original asset\n")
                extra = self.bundle / "windows/extra.txt"
                extra.unlink(missing_ok=True)
                if mutation == "changed":
                    asset.write_text("different asset\n")
                elif mutation == "missing":
                    asset.unlink()
                else:
                    extra.write_text("extra\n")
                self.release()
                result = self.verify()
                self.assertNotEqual(result.returncode, 0)
                self.assertRegex(result.stdout, "File content differs|Installer inventory differs")

    # Installation and uninstallation logic must be verified, not just the extracted payload.
    def test_changed_installer_and_uninstaller_commands(self):
        recipe = self.source / "setup.nsi"
        original = recipe.read_text()
        for section in ("Section -Main SEC0000", "Section /o -un.Main UNSEC0000"):
            with self.subTest(section=section):
                recipe.write_text(original.replace(section, section + '\nDetailPrint "changed behavior"'))
                self.release()
                recipe.write_text(original)
                result = self.verify()
                self.assertNotEqual(result.returncode, 0)
                self.assertRegex(result.stdout, "Authenticode content differs|Unexpected signing layout")

    # A valid signature over a modified PE stub must fail even with unchanged payload and file size.
    def test_changed_installer_stub(self):
        self.release()
        unsigned = self.output / "modified.exe"
        run_tool("osslsigncode", "remove-signature", "-in", self.installer, "-out", unsigned)
        data = bytearray(unsigned.read_bytes())
        data[0x40] ^= 1
        unsigned.write_bytes(data)
        self.installer.unlink()
        run_tool("osslsigncode", "sign", "-certs", self.cert, "-key", self.key,
                 "-in", unsigned, "-out", self.installer)
        result = self.verify()
        self.assertNotEqual(result.returncode, 0)
        self.assertIn("Authenticode content differs", result.stdout)

    # Plugins added by the packaging machine are checked against the pinned distribution.
    def test_changed_signed_plugin(self):
        original = self.signer.read_text()
        self.addCleanup(self.signer.write_text, original)
        self.signer.write_text(original.replace(
            "osslsigncode sign", 'if [ "$name" = "System.dll" ]; then printf altered >> "$1"; fi\nosslsigncode sign'))
        self.release()
        result = self.verify()
        self.assertNotEqual(result.returncode, 0)
        self.assertIn("System.dll", result.stdout)

    # Additional vendor-signed plug-ins must match the trusted installer and uninstaller inputs exactly.
    def test_additional_presigned_plugin(self):
        plugin = self.create_vendor_plugin()
        original_plugin = plugin.read_bytes()
        unsigned = self.output / "altered-plugin.dll"
        altered = self.output / "altered-plugin-signed.dll"
        run_tool("osslsigncode", "remove-signature", "-in", plugin, "-out", unsigned)
        data = bytearray(unsigned.read_bytes())
        data[0x40] ^= 1
        unsigned.write_bytes(data)
        run_tool("osslsigncode", "sign", "-certs", self.vendor_cert, "-key", self.vendor_key,
                 "-in", unsigned, "-out", altered)
        recipe = self.source / "setup.nsi"
        original_recipe = recipe.read_text()
        for section in ("Section -Main SEC0000", "Section /o -un.Main UNSEC0000"):
            with self.subTest(section=section):
                recipe.write_text(f'!addplugindir /x86-unicode "{plugin.parent}"\n' +
                                  original_recipe.replace(section, section + "\nUserInfo::GetName"))
                plugin.write_bytes(original_plugin)
                self.release()
                result = self.verify()
                self.assertEqual(result.returncode, 0, result.stdout)

                plugin.write_bytes(altered.read_bytes())
                self.release()
                plugin.write_bytes(original_plugin)
                result = self.verify()
                self.assertNotEqual(result.returncode, 0)
                self.assertRegex(result.stdout, "Authenticode content differs|Unexpected signing layout")

    # Pre-signed third-party binaries must retain the exact approved vendor signature and bytes.
    def test_changed_vendor_binary(self):
        vendor = self.bundle / "windows/platforms/vendor.dll"
        vendor.write_bytes((self.bundle / "windows/libserver.dll").read_bytes())
        run_tool("osslsigncode", "sign", "-certs", self.vendor_cert, "-key", self.vendor_key,
                 "-in", vendor, "-out", vendor.with_suffix(".signed"))
        vendor.with_suffix(".signed").replace(vendor)
        self.release()
        result = self.verify()
        self.assertNotEqual(result.returncode, 0)
        self.assertIn("File content differs: platforms/vendor.dll", result.stdout)

    # An untrusted certificate and a damaged signature both fail verification.
    def test_invalid_or_untrusted_signature(self):
        self.release()
        result = self.verify(trust_signer=False)
        self.assertNotEqual(result.returncode, 0)
        self.assertIn("Signature verification failed", result.stdout)
        data = bytearray(self.installer.read_bytes())
        data[-32] ^= 0x80
        self.installer.write_bytes(data)
        result = self.verify()
        self.assertNotEqual(result.returncode, 0)

    # Authenticode includes the signer's zero alignment padding but must not ignore arbitrary overlays.
    def test_pe_alignment_and_overlay(self):
        data = (self.bundle / "windows/libserver.dll").read_bytes()
        unsigned = self.output / "unsigned.dll"
        signed = self.output / "signed.dll"
        for residue in range(8):
            with self.subTest(residue=residue), patch.dict(os.environ, self.verification_env()):
                unsigned.write_bytes(data + b"x" * residue)
                signed.unlink(missing_ok=True)
                run_tool("osslsigncode", "sign", "-certs", self.cert, "-key", self.key,
                         "-in", unsigned, "-out", signed)
                compare_signed(unsigned, signed)
                unsigned.write_bytes(unsigned.read_bytes() + b"nonzero")
                with self.assertRaises(ValueError):
                    compare_signed(unsigned, signed)
        signed.write_bytes(signed.read_bytes() + b"trailing data")
        with self.assertRaises(ValueError):
            authentihash(signed)

    # Reproduction archives cannot escape the staging directory or shadow another Windows path.
    def test_unsafe_build_archive(self):
        for names in (("../escape",), ("/absolute",), ("A", "a")):
            with self.subTest(names=names):
                archive = self.output / "bad.tar"
                with tarfile.open(archive, "w") as output:
                    for name in names:
                        member = tarfile.TarInfo(name)
                        member.size = 1
                        output.addfile(member, io.BytesIO(b"x"))
                with self.assertRaises(ValueError):
                    extract_build(archive, self.output / "bad-extracted")

    # A damaged reproduction archive fails with a useful error message.
    def test_invalid_archive(self):
        self.reproduced.write_bytes(b"not a tarball")
        self.installer.write_bytes(b"not reached")
        result = self.verify()
        self.assertNotEqual(result.returncode, 0)
        self.assertIn("could not be opened", result.stdout)

    # Local installers are copied so a later replacement cannot change the bytes being verified.
    def test_local_installer_snapshot(self):
        self.installer.write_bytes(b"initial installer")
        snapshot = download_installer(str(self.installer), self.output / "snapshot.exe")
        self.installer.write_bytes(b"replacement installer")
        self.assertEqual(snapshot.read_bytes(), b"initial installer")


if __name__ == "__main__":
    unittest.main()
