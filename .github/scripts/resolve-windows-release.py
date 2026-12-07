#!/usr/bin/env python3
# SPDX-License-Identifier: Apache-2.0

import json
import os
from pathlib import Path
import re
import subprocess
import urllib.parse


def api(repository, resource):
    return json.loads(subprocess.check_output(
        ["gh", "api", f"repos/{repository}/{resource}"], text=True))


def https_url(url):
    parsed = urllib.parse.urlsplit(url)
    if (parsed.scheme != "https" or not parsed.hostname or parsed.username is not None
            or any(c.isspace() for c in url)):
        raise ValueError("Provide an HTTPS release page or installer URL")
    return parsed


def resolve(repository, url, source_ref, get=api):
    parsed = https_url(url)
    tag = None
    asset_name = None
    release = None
    prefix = f"/{repository}/releases/"
    if parsed.hostname == "github.com" and parsed.path.startswith(prefix):
        path = parsed.path.removeprefix(prefix)
        if path.rstrip("/") == "latest":
            release = get(repository, "releases/latest")
            tag = release["tag_name"]
        elif path.startswith("tag/"):
            tag = urllib.parse.unquote(path.removeprefix("tag/"))
        elif path.startswith("download/"):
            parts = path.removeprefix("download/").rsplit("/", 1)
            if len(parts) != 2 or not parts[1].endswith(".exe"):
                raise ValueError("Invalid GitHub installer URL")
            tag = urllib.parse.unquote(parts[0])
            asset_name = urllib.parse.unquote(parts[1])
    if tag:
        if release is None:
            release = get(repository, "releases/tags/" + urllib.parse.quote(tag, safe=""))
        installers = [asset for asset in release["assets"]
                      if re.fullmatch(r"BitBox-[0-9.]+-win64-installer\.exe", asset["name"])
                      and (asset_name is None or asset["name"] == asset_name)]
        if len(installers) != 1:
            raise ValueError("Release must contain exactly one matching BitBox-<version>-win64-installer.exe")
        url = installers[0]["browser_download_url"]
        https_url(url)
    if not tag and not source_ref:
        raise ValueError("An explicit source_ref is required for a URL without a release tag")
    commit = get(repository, "commits/" + urllib.parse.quote(source_ref or "refs/tags/" + tag, safe=""))["sha"]
    if not re.fullmatch(r"[0-9a-f]{40}", commit):
        raise ValueError("GitHub returned an invalid source commit")
    if tag and source_ref:
        tagged = get(repository, "commits/" + urllib.parse.quote("refs/tags/" + tag, safe=""))["sha"]
        if tagged != commit:
            raise ValueError("source_ref does not match the release tag")
    return commit, url


def main():
    repository = os.environ["GITHUB_REPOSITORY"]
    event = json.loads(Path(os.environ["GITHUB_EVENT_PATH"]).read_text())
    if os.environ["GITHUB_EVENT_NAME"] == "release":
        url, source_ref = event["release"]["html_url"], ""
    else:
        url = os.environ["INSTALLER_URL"]
        source_ref = os.environ.get("SOURCE_REF", "")
    commit, url = resolve(repository, url, source_ref)
    with Path(os.environ["GITHUB_OUTPUT"]).open("a") as output:
        output.write(f"commit={commit}\ninstaller_url={url}\n")
    print(f"Rebuilding {commit}\nVerifying {url}")


if __name__ == "__main__":
    main()
