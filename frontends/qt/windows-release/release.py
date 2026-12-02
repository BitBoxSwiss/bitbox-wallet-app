#!/usr/bin/env python3
# SPDX-License-Identifier: Apache-2.0

import argparse
import hashlib
import io
import os
from pathlib import Path
import re
import shutil
import struct
import subprocess
import sys
import tarfile
import tempfile
import urllib.parse
import urllib.request


APP_BINARIES = ("BitBox.exe", "libserver.dll", "breez_sdk_spark_bindings.dll")
NSIS_PLUGINS = ("nsDialogs.dll", "StartMenu.dll", "System.dll")
NSIS_DIR = Path("/usr/share/nsis")
# Source-file times and the signer's clock must not affect NSIS's File commands.
PACKAGING_EPOCH = 946684800


def safe_name(name):
    name = name.replace("\\", "/")
    if (not name or name.startswith("/") or ":" in name
            or any(ord(char) < 32 for char in name)
            or any(part in ("", ".", "..") for part in name.split("/"))):
        raise ValueError(f"Unsafe archive path {name!r}")
    return name


def files(directory):
    result = {}
    folded = set()
    for path in directory.rglob("*"):
        if path.is_symlink() or not (path.is_dir() or path.is_file()):
            raise ValueError(f"Not a regular file or directory: {path}")
        name = safe_name(path.relative_to(directory).as_posix())
        if name.casefold() in folded:
            raise ValueError(f"Duplicate Windows path {name}")
        folded.add(name.casefold())
        if path.is_file():
            result[name] = path
    return result


def extract_build(archive, destination):
    with tarfile.open(archive) as source:
        seen = set()
        for member in source:
            name = member.name.removeprefix("./").rstrip("/")
            if member.isdir() and name in ("", "."):
                continue
            name = safe_name(name)
            if not (member.isfile() or member.isdir()) or name.casefold() in seen:
                raise ValueError(f"Invalid or duplicate build archive entry {name}")
            seen.add(name.casefold())
            member.name = name
            source.extract(member, destination, filter="data")
    files(destination)


def sha256(path):
    with path.open("rb") as source:
        return hashlib.file_digest(source, "sha256").hexdigest()


def require_revision(bundle):
    revision_file = bundle / "REVISION"
    if revision_file.is_symlink() or not revision_file.is_file():
        raise ValueError(f"Not a regular file: {revision_file}")
    revision = revision_file.read_text(encoding="ascii").strip()
    expected = subprocess.check_output(
        ["git", "-C", Path(__file__).resolve().parent, "rev-parse", "HEAD"], text=True).strip()
    if revision != expected:
        raise ValueError(f"Build revision {revision!r} does not match checkout {expected}")


def require_toolchain():
    recipe = Path("/opt/bitbox-packaging")
    source = Path(__file__).resolve().parent
    for name in ("Dockerfile", "requirements.txt"):
        if not (recipe / name).is_file() or sha256(recipe / name) != sha256(source / name):
            raise ValueError("Use the image built by frontends/qt/windows-release/docker.sh image for this commit")
    for tool in ("osslsigncode", "makensis", "7z"):
        if shutil.which(tool) is None:
            raise ValueError(f"Missing required tool {tool}")


def app_version():
    version = (Path(__file__).resolve().parents[3] / "APP_VERSION").read_text(encoding="ascii").strip()
    if not re.fullmatch(r"[0-9]+\.[0-9]+\.[0-9]+", version) or any(
            int(part) > 65535 for part in version.split(".")):
        raise ValueError(f"Invalid Windows app version {version!r}")
    return version


def verify_signature(path):
    result = subprocess.run(["osslsigncode", "verify", "-in", path],
                            stdout=subprocess.PIPE, stderr=subprocess.STDOUT, text=True)
    if result.returncode:
        raise ValueError(f"Signature verification failed for {path}\n{result.stdout.rstrip()}")


def windows_binaries(directory):
    return sorted(
        path for path in directory.rglob("*")
        if path.is_file() and path.suffix.lower() in {".exe", ".dll"}
    )


def has_embedded_signature(path):
    # Distinguish an unsigned PE from a malformed certificate table before
    # deciding which binaries to submit to the release signer.
    with path.open("rb") as image:
        try:
            if image.read(2) != b"MZ":
                raise ValueError
            image.seek(0x3C)
            pe_offset, = struct.unpack("<I", image.read(4))
            image.seek(pe_offset)
            signature, optional_size = struct.unpack("<4s16xH2x", image.read(24))
            header = image.read(optional_size)
            if signature != b"PE\0\0" or len(header) != optional_size:
                raise ValueError
            # PE32 and PE32+ have different data-directory offsets. Entry 4
            # contains the certificate table's file offset and size.
            magic, = struct.unpack_from("<H", header)
            directory_offset = {0x10B: 96, 0x20B: 112}[magic]
            count, = struct.unpack_from("<I", header, directory_offset - 4)
            if directory_offset + count * 8 > len(header):
                raise ValueError
            if count <= 4 or struct.unpack_from("<II", header, directory_offset + 4 * 8) == (0, 0):
                return False
        except (KeyError, ValueError, struct.error):
            raise ValueError(f"Invalid PE header in {path}") from None

    # Decode the embedded signature without checking upstream certificate chains.
    with tempfile.TemporaryDirectory() as temporary:
        result = subprocess.run([
            "osslsigncode", "extract-signature", "-pem", "-in", path,
            "-out", Path(temporary) / "signature.pem",
        ], stdout=subprocess.PIPE, stderr=subprocess.STDOUT, text=True)
    if result.returncode:
        raise ValueError(f"Unreadable embedded signature in {path}\n{result.stdout.rstrip()}")
    return True


def sign(path, signer=None):
    print(f"Signing {path.name}", flush=True)
    if signer is None:
        sign_digicert(path)
    else:
        subprocess.run([signer, path], check=True)
    verify_signature(path)


def unsigned_payload(payload):
    approved = {payload / name for name in APP_BINARIES}
    for path in sorted(approved):
        if not path.is_file():
            raise ValueError(f"Missing required binary {path}")
    unsigned = []
    for path in windows_binaries(payload):
        if has_embedded_signature(path):
            continue
        if path not in approved:
            raise ValueError(f"Unexpected unsigned binary {path.relative_to(payload)}")
        unsigned.append(path)
    return unsigned


def check_embedded_plugins(installer, uninstaller, signed_plugins):
    found = set()
    # The uninstaller has its own plug-in payload inside the outer NSIS archive.
    for executable in (installer, uninstaller):
        extracted = executable.with_suffix(".contents")
        subprocess.run(["7z", "x", "-y", f"-o{extracted}", executable, "$PLUGINSDIR/*"], check=True)
        embedded = extracted / "$PLUGINSDIR"
        for path in windows_binaries(embedded):
            name = path.relative_to(embedded).as_posix()
            if name in NSIS_PLUGINS:
                if path.read_bytes() != (signed_plugins / name).read_bytes():
                    raise ValueError(f"{executable.name} contains a different copy of {name}")
                found.add(name)
            elif not has_embedded_signature(path):
                raise ValueError(f"Unexpected unsigned NSIS plug-in {name} in {executable.name}")
    for name in NSIS_PLUGINS:
        if name not in found:
            raise ValueError(f"Missing embedded NSIS plug-in {name}")


def build_installer(bundle, work, process_file, hook):
    version = app_version()
    qt = Path(__file__).resolve().parents[1]
    shutil.copyfile(qt / "setup.nsi", work / "setup.nsi")
    shutil.copyfile(qt / "resources/win/icon.ico", work / "icon.ico")
    source_payload = bundle / "windows"
    for path in (source_payload, *source_payload.rglob("*")):
        if path.is_symlink() or not (path.is_dir() or path.is_file()):
            raise ValueError(f"Not a regular file or directory: {path}")
    payload = work / "windows"
    shutil.copytree(source_payload, payload)
    unsigned = unsigned_payload(payload)
    signed_plugins = work / "signed-plugins"
    signed_plugins.mkdir()
    for name in NSIS_PLUGINS:
        shutil.copyfile(NSIS_DIR / "Plugins/x86-unicode" / name, signed_plugins / name)
    for path in unsigned:
        process_file(path, "windows/" + path.relative_to(payload).as_posix())
    for name in NSIS_PLUGINS:
        process_file(signed_plugins / name, "plugins/" + name)
    for directory in (payload, signed_plugins):
        for path in directory.rglob("*"):
            os.utime(path, (PACKAGING_EPOCH, PACKAGING_EPOCH))
    # Ignore machine-local NSIS settings and use the same locale and data files
    # for release signing and independent reconstruction.
    env = {**os.environ, "NSISDIR": str(NSIS_DIR), "TZ": "UTC", "LC_ALL": "C.UTF-8",
           "SOURCE_DATE_EPOCH": str(PACKAGING_EPOCH)}
    subprocess.run([
        "makensis", "-NOCONFIG", f"-DVERSION={version}.0", "-DBINDIR=windows", "-DICONFILE=icon.ico",
        '-X!addplugindir /x86-unicode "signed-plugins"',
        f"-X!uninstfinalize '{hook}' = 0", "setup.nsi",
    ], cwd=work, env=env, check=True)
    installer = work / "BitBox-installer.exe"
    check_embedded_plugins(installer, work / "uninstall.exe", signed_plugins)
    return installer


def sign_digicert(path, *, replace_process=False):
    for key, message in (
        ("SM_HOST", "Set SM_HOST in signing.env"),
        ("SM_CERT_ALIAS", "Set SM_CERT_ALIAS to the KeyLocker certificate alias or ID"),
        ("SM_API_KEY", "Set SM_API_KEY in signing.env"),
        ("SM_CLIENT_CERT_PASSWORD", "Set SM_CLIENT_CERT_PASSWORD in signing.env"),
    ):
        if not os.environ.get(key):
            if replace_process:
                print(message, file=sys.stderr)
                sys.exit(2)
            raise ValueError(message)
    if not os.environ["SM_HOST"].startswith("https://"):
        raise ValueError("SM_HOST must use HTTPS")
    # Jsign 7.6 separates the API key, certificate path and password with pipes.
    if "|" in os.environ["SM_API_KEY"] + os.environ["SM_CLIENT_CERT_PASSWORD"]:
        raise ValueError("Jsign does not support | in the API key or client certificate password")

    # Keep the credentials out of process arguments and command output.
    env = {**os.environ, "JSIGN_STOREPASS":
           os.environ["SM_API_KEY"] + "|/run/secrets/client.p12|" + os.environ["SM_CLIENT_CERT_PASSWORD"]}
    command = [
        "jsign", "--storetype", "DIGICERTONE", "--keystore", os.environ["SM_HOST"],
        "--storepass", "env:JSIGN_STOREPASS", "--alias", os.environ["SM_CERT_ALIAS"],
        "--alg", "SHA-256", "--tsmode", "RFC3161", "--tsaurl", "http://timestamp.digicert.com", path,
    ]
    if replace_process:
        # A standalone signing command exposes Jsign's exit status and signals directly.
        try:
            os.execvpe(command[0], command, env)
        except OSError as error:
            print(error, file=sys.stderr)
            sys.exit(127 if isinstance(error, FileNotFoundError) else 126)
    subprocess.run(command, env=env, check=True)


def package(signer, bundle):
    require_revision(bundle)
    require_toolchain()
    destination = Path.cwd() / f"BitBox-{app_version()}-win64-installer.exe"
    # Build beside the destination so publishing the verified installer is atomic.
    with tempfile.TemporaryDirectory(dir=destination.parent, prefix=".bitbox-windows-") as temporary:
        work = Path(temporary)
        # Fixed names keep host paths out of NSIS's shell command. The callback
        # resolves the signer's real path so it can find its own configuration.
        (work / "release.py").symlink_to(Path(__file__).resolve())
        hook = 'python3 release.py sign-uninstaller "%1"'
        if signer is not None:
            (work / "sign-file").symlink_to(signer)
            hook += " --signer ./sign-file"
        installer = build_installer(bundle, work, lambda path, name: sign(path, signer), hook)
        sign(installer, signer)
        installer.replace(destination)
    print(f"Created {destination}")


def extract_nsis(installer, destination):
    # Validate paths before extraction; an installer is untrusted input even
    # when its signature verifies. Never run its installation instructions.
    listing = subprocess.check_output(
        ["7z", "l", "-tNsis", "-slt", "-ba", "-sccUTF-8", "--", installer], text=True)
    seen = set()
    for block in listing.strip().split("\n\n"):
        fields = {}
        for line in block.splitlines():
            key, separator, value = line.partition(" = ")
            if not separator or key in fields:
                raise ValueError("Invalid NSIS archive listing")
            fields[key] = value
        name = safe_name(fields.get("Path", ""))
        if name.casefold() in seen or fields.get("Symbolic Link") or fields.get("Hard Link"):
            raise ValueError(f"Invalid or duplicate installer entry {name}")
        seen.add(name.casefold())
    subprocess.run(["7z", "x", "-tNsis", "-y", f"-o{destination}", "--", installer],
                   check=True, stdout=subprocess.PIPE, stderr=subprocess.STDOUT)
    return files(destination)


def pe_data(path):
    data = path.read_bytes()
    try:
        if data[:2] != b"MZ":
            raise ValueError
        pe, = struct.unpack_from("<I", data, 0x3C)
        if data[pe:pe + 4] != b"PE\0\0":
            raise ValueError
        sections, = struct.unpack_from("<H", data, pe + 6)
        optional_size, = struct.unpack_from("<H", data, pe + 20)
        optional = pe + 24
        magic, = struct.unpack_from("<H", data, optional)
        directories = {0x10B: 96, 0x20B: 112}[magic]
        count, = struct.unpack_from("<I", data, optional + directories - 4)
        if count < 5 or directories + count * 8 > optional_size:
            raise ValueError
        cert, cert_size = struct.unpack_from("<II", data, optional + directories + 32)
        headers_size, = struct.unpack_from("<I", data, optional + 60)
        table = optional + optional_size
        if not sections or table + sections * 40 > headers_size or headers_size > len(data):
            raise ValueError
        end = cert if cert else len(data)
        if cert_size:
            if cert % 8 or cert < headers_size or cert + cert_size != len(data):
                raise ValueError
            offset = cert
            while offset < len(data):
                size, revision, kind = struct.unpack_from("<IHH", data, offset)
                if size < 8 or revision != 0x200 or kind != 2 or offset + size > len(data):
                    raise ValueError
                offset += (size + 7) & ~7
            if offset != len(data):
                raise ValueError
        elif cert:
            raise ValueError
        ranges = []
        for index in range(sections):
            size, start = struct.unpack_from("<II", data, table + index * 40 + 16)
            if size:
                if start < headers_size or start + size > end:
                    raise ValueError
                ranges.append((start, start + size))
        ranges.sort()
        if any(a[1] > b[0] for a, b in zip(ranges, ranges[1:])):
            raise ValueError
    except (ValueError, KeyError, struct.error):
        raise ValueError(f"Malformed PE or certificate table: {path}") from None
    return data, cert


def authentihash(path):
    import lief

    data, cert = pe_data(path)
    if not cert:
        # Signers align the certificate table to eight bytes. LIEF hashes the
        # bytes present in the input, so include this padding for unsigned PEs.
        data += b"\0" * (-len(data) % 8)
    binary = lief.PE.parse(io.BytesIO(data))
    if binary is None:
        raise ValueError(f"Cannot parse PE: {path}")
    digest = binary.authentihash_sha256
    if len(digest) != 32:
        raise ValueError(f"Cannot compute Authenticode hash: {path}")
    return digest


def compare_signed(original, released):
    data, cert = pe_data(original)
    _, released_cert = pe_data(released)
    if cert or released_cert != ((len(data) + 7) & ~7):
        raise ValueError(f"Unexpected signing layout: {released}")
    if authentihash(original) != authentihash(released):
        raise ValueError(f"Authenticode content differs: {original.name}")
    verify_signature(released)


def download_installer(value, destination):
    parsed = urllib.parse.urlsplit(value)
    if parsed.scheme not in ("https", "http"):
        shutil.copyfile(Path(value).resolve(strict=True), destination)
        return destination
    if parsed.scheme != "https":
        raise ValueError("Installer downloads require HTTPS")
    with urllib.request.urlopen(value, timeout=60) as response:
        if urllib.parse.urlsplit(response.url).scheme != "https":
            raise ValueError("Installer download redirected away from HTTPS")
        with destination.open("wb") as output:
            shutil.copyfileobj(response, output)
    return destination


def verify_uninstaller(original):
    released = Path.cwd() / "released-uninstall.exe"
    compare_signed(original, released)
    print("Matched uninstaller: uninstall.exe (Authenticode content; signature valid)", flush=True)
    # Compare the freshly generated uninstaller before substituting the signed
    # copy. Otherwise a matching application payload could hide modified logic.
    shutil.copyfile(released, Path.cwd() / "uninstall.exe")
    shutil.copyfile(released, original)


def verify_release(archive, released, work):
    require_toolchain()
    bundle = work / "build"
    extract_build(archive, bundle)
    require_revision(bundle)
    extracted = work / "released"
    contents = extract_nsis(released, extracted)
    expected = files(bundle / "windows")
    actual = {name: path for name, path in contents.items()
              if name != "uninstall.exe" and not name.startswith("$PLUGINSDIR/")}
    if actual.keys() != expected.keys():
        raise ValueError(f"Installer inventory differs: missing={sorted(expected.keys() - actual.keys())}, "
                         f"extra={sorted(actual.keys() - expected.keys())}")
    for name, original in expected.items():
        if original.suffix.lower() not in (".exe", ".dll") or has_embedded_signature(original):
            if sha256(original) != sha256(actual[name]):
                raise ValueError(f"File content differs: {name}")
            print(f"Matched payload: {name} (exact bytes)", flush=True)
        else:
            compare_signed(original, actual[name])
            print(f"Matched payload: {name} (Authenticode content; signature valid)", flush=True)
    print(f"All {len(expected)} payload files match the reproduced build.", flush=True)

    uninstaller = contents.get("uninstall.exe")
    if uninstaller is None:
        raise ValueError("Missing signed uninstall.exe")
    uninstaller_contents = extract_nsis(uninstaller, work / "released-uninstaller")
    plugins = {}
    for container, entries in (("installer", contents), ("uninstaller", uninstaller_contents)):
        for name, path in entries.items():
            if not name.startswith("$PLUGINSDIR/"):
                continue
            plugin = name.removeprefix("$PLUGINSDIR/")
            # Graphics and additional pre-signed plug-ins come from the trusted
            # packaging inputs. Their exact bytes are covered by the final
            # installer/uninstaller comparison; never reuse them from the release.
            if path.suffix.lower() not in (".exe", ".dll") or plugin not in NSIS_PLUGINS:
                continue
            compare_signed(NSIS_DIR / "Plugins/x86-unicode" / plugin, path)
            if plugin in plugins and sha256(plugins[plugin]) != sha256(path):
                raise ValueError(f"Different signed copies of NSIS plug-in {plugin}")
            plugins[plugin] = path
            print(f"Matched {container} plug-in: {name} (Authenticode content; signature valid)", flush=True)
    if plugins.keys() != set(NSIS_PLUGINS):
        raise ValueError("Missing NSIS plug-ins")

    staging = work / "repackaged"
    staging.mkdir()
    (staging / "released-uninstall.exe").symlink_to(uninstaller)
    script = Path(__file__).resolve()
    (staging / script.name).symlink_to(script)
    hook = 'python3 release.py verify-uninstaller "%1"'

    def reuse_signed(path, name):
        if name.startswith("windows/"):
            candidate = actual[name.removeprefix("windows/")]
        else:
            candidate = plugins[name.removeprefix("plugins/")]
        shutil.copyfile(candidate, path)

    rebuilt = build_installer(bundle, staging, reuse_signed, hook)
    compare_signed(rebuilt, released)
    print("Matched installer (Authenticode content; signature valid)", flush=True)


def main():
    parser = argparse.ArgumentParser(description="Sign and verify BitBox Windows releases.")
    commands = parser.add_subparsers(dest="command", required=True)
    signing = commands.add_parser("sign", help="sign and package a Windows build")
    signing.add_argument("build", type=Path, help="Windows build tarball or extracted directory")
    signing.add_argument("--signer", type=Path, help="external signer instead of DigiCert KeyLocker")
    verification = commands.add_parser("verify", help="compare an installer with a reproduced build")
    verification.add_argument("build", type=Path, help="independently reproduced build tarball")
    verification.add_argument("installer", help="released installer file or HTTPS URL")
    native = commands.add_parser("sign-file", help="sign one file using DigiCert KeyLocker")
    native.add_argument("file")
    signing_hook = commands.add_parser("sign-uninstaller", help="internal NSIS signing callback")
    signing_hook.add_argument("file", type=Path)
    signing_hook.add_argument("--signer", type=Path)
    verification_hook = commands.add_parser("verify-uninstaller", help="internal NSIS verification callback")
    verification_hook.add_argument("file", type=Path)
    args = parser.parse_args()

    if args.command in ("sign", "sign-uninstaller"):
        signer = args.signer
        if signer is not None:
            signer = signer.resolve(strict=True)
            if not signer.is_file() or not os.access(signer, os.X_OK):
                raise ValueError(f"Signer is not executable: {signer}")
        if args.command == "sign-uninstaller":
            # NSIS passes an extensionless temporary PE. smctl expects an EXE filename.
            named = Path.cwd() / "uninstall.exe"
            shutil.copyfile(args.file, named)
            sign(named, signer)
            shutil.copyfile(named, args.file)
        elif args.build.is_dir():
            package(signer, args.build)
        else:
            with tempfile.TemporaryDirectory(prefix="bitbox-sign-") as temporary:
                bundle = Path(temporary)
                extract_build(args.build, bundle)
                package(signer, bundle)
    elif args.command == "verify":
        with tempfile.TemporaryDirectory(prefix="bitbox-verify-") as temporary:
            work = Path(temporary)
            # Keep the installer stable throughout extraction and comparison.
            installer = download_installer(args.installer, work / "installer.exe")
            verify_release(args.build, installer, work)
        print("Verification succeeded: installer, uninstaller and all payload contents match "
              "the reproduced build.")
    elif args.command == "verify-uninstaller":
        verify_uninstaller(args.file)
    elif args.command == "sign-file":
        if not Path(args.file).is_file():
            parser.error(f"Not a file: {args.file}")
        sign_digicert(args.file, replace_process=True)
    return 0


if __name__ == "__main__":
    try:
        sys.exit(main())
    except (OSError, ValueError, tarfile.TarError, subprocess.SubprocessError) as error:
        sys.exit(str(error))
