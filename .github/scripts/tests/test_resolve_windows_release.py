# SPDX-License-Identifier: Apache-2.0

import importlib.util
from pathlib import Path
import unittest


spec = importlib.util.spec_from_file_location(
    "resolve_windows_release", Path(__file__).resolve().parents[1] / "resolve-windows-release.py")
resolver = importlib.util.module_from_spec(spec)
spec.loader.exec_module(resolver)

REPOSITORY = "BitBoxSwiss/bitbox-wallet-app"
COMMIT = "a" * 40
URL = f"https://github.com/{REPOSITORY}/releases/download/v1.2.3/BitBox-1.2.3-win64-installer.exe"
LATEST_URL = f"https://github.com/{REPOSITORY}/releases/latest"
RELEASE = {"tag_name": "v1.2.3",
           "assets": [{"name": "BitBox-1.2.3-win64-installer.exe", "browser_download_url": URL}]}


class ReleaseResolutionTest(unittest.TestCase):
    # Release-page verification selects the one signed Windows asset and resolves its actual tag.
    def test_release_page(self):
        responses = {
            "releases/tags/v1.2.3": {"assets": [
                {"name": "unrelated.tar.gz"},
                {"name": "BitBox-1.2.3-win64-installer.exe", "browser_download_url": URL},
            ]},
            "commits/refs%2Ftags%2Fv1.2.3": {"sha": COMMIT},
        }
        result = resolver.resolve(REPOSITORY, f"https://github.com/{REPOSITORY}/releases/tag/v1.2.3", "",
                                  lambda repo, resource: responses[resource])
        self.assertEqual(result, (COMMIT, URL))

    # Latest-release pages resolve to an installer and tag, with or without an explicit source reference.
    def test_latest_release(self):
        responses = {"releases/latest": RELEASE, "commits/" + COMMIT: {"sha": COMMIT},
                     "commits/refs%2Ftags%2Fv1.2.3": {"sha": COMMIT}}
        for url in (LATEST_URL, LATEST_URL + "/"):
            for source_ref in ("", COMMIT):
                with self.subTest(url=url, source_ref=source_ref):
                    result = resolver.resolve(REPOSITORY, url, source_ref,
                                              lambda repo, resource: responses[resource])
                    self.assertEqual(result, (COMMIT, URL))

    # Direct asset URLs validate the release and asset before resolving an unambiguous tag reference.
    def test_direct_asset(self):
        calls = []

        def get(repo, resource):
            calls.append((repo, resource))
            return {"releases/tags/v1.2.3": RELEASE, "commits/refs%2Ftags%2Fv1.2.3": {"sha": COMMIT}}[resource]

        self.assertEqual(resolver.resolve(REPOSITORY, URL, "", get), (COMMIT, URL))
        self.assertEqual(calls, [(REPOSITORY, "releases/tags/v1.2.3"),
                                 (REPOSITORY, "commits/refs%2Ftags%2Fv1.2.3")])

    # A branch or SHA in a download URL cannot select source code without an actual release.
    def test_missing_release(self):
        for ref in ("topic-branch", COMMIT):
            with self.subTest(ref=ref):
                calls = []

                def get(repo, resource):
                    calls.append(resource)
                    if resource.startswith("releases/tags/"):
                        raise ValueError("Release not found")
                    return {"sha": COMMIT}

                with self.assertRaisesRegex(ValueError, "Release not found"):
                    resolver.resolve(REPOSITORY, URL.replace("v1.2.3", ref), "", get)
                self.assertEqual(calls, ["releases/tags/" + ref])

    # An existing release must contain the requested installer before any source lookup.
    def test_missing_direct_asset(self):
        calls = []

        def get(repo, resource):
            calls.append(resource)
            return RELEASE

        with self.assertRaisesRegex(ValueError, "exactly one matching"):
            resolver.resolve(REPOSITORY, URL.replace("BitBox-1.2.3-", "BitBox-9.9.9-"), COMMIT, get)
        self.assertEqual(calls, ["releases/tags/v1.2.3"])

    # External URLs need an explicit reference; URL text never determines a trusted source commit.
    def test_external_url(self):
        url = "https://example.com/installer.exe"
        with self.assertRaisesRegex(ValueError, "explicit source_ref"):
            resolver.resolve(REPOSITORY, url, "")
        result = resolver.resolve(REPOSITORY, url, COMMIT, lambda repo, resource: {"sha": COMMIT})
        self.assertEqual(result, (COMMIT, url))

    # A user-specified source reference must agree with the release tag, including for latest-release URLs.
    def test_conflicting_reference(self):
        responses = {"releases/tags/v1.2.3": RELEASE, "releases/latest": RELEASE,
                     "commits/" + COMMIT: {"sha": COMMIT},
                     "commits/refs%2Ftags%2Fv1.2.3": {"sha": "b" * 40}}
        for url in (URL, LATEST_URL):
            with self.subTest(url=url), self.assertRaisesRegex(ValueError, "does not match"):
                resolver.resolve(REPOSITORY, url, COMMIT,
                                 lambda repo, resource: responses[resource])

    # An explicit source reference is accepted when it identifies the validated release's tag commit.
    def test_matching_reference(self):
        responses = {"releases/tags/v1.2.3": RELEASE, "commits/" + COMMIT: {"sha": COMMIT},
                     "commits/refs%2Ftags%2Fv1.2.3": {"sha": COMMIT}}
        self.assertEqual(resolver.resolve(REPOSITORY, URL, COMMIT,
                                         lambda repo, resource: responses[resource]), (COMMIT, URL))

    # Tag and latest-release pages reject missing or ambiguous installers before resolving source code.
    def test_missing_or_ambiguous_installer(self):
        for count in (0, 2):
            for url in (f"https://github.com/{REPOSITORY}/releases/tag/v1.2.3", LATEST_URL):
                with self.subTest(count=count, url=url), self.assertRaisesRegex(ValueError, "exactly one"):
                    resolver.resolve(REPOSITORY, url, "", lambda repo, resource: {
                        **RELEASE, "assets": RELEASE["assets"] * count})

    # Non-HTTPS inputs and newline injection in inputs or API results cannot reach Actions outputs.
    def test_invalid_urls(self):
        for url in ("http://example.com/a.exe", "file:///a.exe", URL + "\ncommit=bad"):
            with self.subTest(url=url), self.assertRaises(ValueError):
                resolver.resolve(REPOSITORY, url, COMMIT)
            with self.subTest(asset_url=url), self.assertRaises(ValueError):
                resolver.resolve(REPOSITORY, f"https://github.com/{REPOSITORY}/releases/tag/v1.2.3", "",
                                 lambda repo, resource: {"assets": [
                                     {"name": "BitBox-1.2.3-win64-installer.exe", "browser_download_url": url},
                                 ]})


if __name__ == "__main__":
    unittest.main()
