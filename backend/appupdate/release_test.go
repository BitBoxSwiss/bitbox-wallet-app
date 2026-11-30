// SPDX-License-Identifier: Apache-2.0

package appupdate

import (
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func testDownloader(t *testing.T, handler http.HandlerFunc) *Downloader {
	t.Helper()
	server := httptest.NewServer(handler)
	t.Cleanup(server.Close)
	d := NewDownloader(server.Client(), "updater-test")
	d.downloadURL = server.URL + "/download/v"
	return d
}

// Both platforms fetch only the announced version, keep downloads private, and clean up
// only their own staging directory. Native signature verification belongs to the installer.
func TestDownload(t *testing.T) {
	for pkg, name := range map[Package]string{
		PackageDMG: "BitBox-4.54.0-macOS.dmg", PackageWindows: "BitBox-4.54.0-win64-installer.exe",
	} {
		t.Run(string(pkg), func(t *testing.T) {
			d := testDownloader(t, func(w http.ResponseWriter, r *http.Request) {
				require.Equal(t, "/download/v4.54.0/"+name, r.URL.Path)
				_, _ = w.Write([]byte("installer contents"))
			})
			parent := t.TempDir()
			sentinel := filepath.Join(parent, "unrelated")
			require.NoError(t, os.WriteFile(sentinel, nil, 0600))
			download, err := d.Download(t.Context(), "4.53.0", "4.54.0", pkg, parent)
			require.NoError(t, err)
			data, err := os.ReadFile(download.Path)
			require.NoError(t, err)
			require.Equal(t, "installer contents", string(data))
			if runtime.GOOS != "windows" {
				for path, mode := range map[string]os.FileMode{download.dir: 0700, download.Path: 0600} {
					info, err := os.Stat(path)
					require.NoError(t, err)
					require.Equal(t, mode, info.Mode().Perm())
				}
			}
			require.NoError(t, download.Cleanup())
			require.NoDirExists(t, download.dir)
			require.FileExists(t, sentinel)
		})
	}
}

// Downgrades, ambiguous versions and unsupported packages are rejected before network I/O.
func TestDownloadRejectsVersions(t *testing.T) {
	d := testDownloader(t, func(http.ResponseWriter, *http.Request) { t.Error("unexpected download") })
	for _, version := range []string{"4.54.0", "4.53.0", "4.55.0-rc1", "65536.0.0", "../4.55.0"} {
		_, err := d.Download(t.Context(), "4.54.0", version, PackageDMG, t.TempDir())
		require.Error(t, err, version)
	}
	_, err := d.Download(t.Context(), "4.53.0", "4.54.0", Package("apk"), t.TempDir())
	require.Error(t, err)
}

// If the connection closes mid-transfer, the partially written installer and its lease are removed.
func TestInterruptedDownload(t *testing.T) {
	d := testDownloader(t, func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Length", "100")
		_, _ = w.Write([]byte("partial"))
	})
	dir := t.TempDir()
	_, err := d.Download(t.Context(), "4.53.0", "4.54.0", PackageDMG, dir)
	require.ErrorIs(t, err, io.ErrUnexpectedEOF)
	entries, err := os.ReadDir(dir)
	require.NoError(t, err)
	require.Empty(t, entries)
}

// A connection that stops delivering data is aborted after the stall timeout instead of
// occupying the download until the caller's deadline. The partial installer and its lease
// are removed.
func TestStalledDownload(t *testing.T) {
	d := testDownloader(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Length", "100")
		_, _ = w.Write([]byte("partial"))
		w.(http.Flusher).Flush()
		<-r.Context().Done()
	})
	d.stallTimeout = 50 * time.Millisecond
	dir := t.TempDir()
	_, err := d.Download(t.Context(), "4.53.0", "4.54.0", PackageDMG, dir)
	require.ErrorIs(t, err, errDownloadStalled)
	entries, err := os.ReadDir(dir)
	require.NoError(t, err)
	require.Empty(t, entries)
}

// A transfer that keeps delivering data outlasts both the stall timeout and a total timeout
// configured on the caller's client, so only the caller's context limits its duration. This
// protects large installers on slow connections, which a limit on the whole transfer cuts off.
func TestSlowDownload(t *testing.T) {
	const chunks = 30
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		for range chunks {
			_, _ = w.Write([]byte("chunk"))
			w.(http.Flusher).Flush()
			time.Sleep(20 * time.Millisecond)
		}
	}))
	t.Cleanup(server.Close)
	client := server.Client()
	client.Timeout = 100 * time.Millisecond
	d := NewDownloader(client, "updater-test")
	d.downloadURL = server.URL + "/download/v"
	d.stallTimeout = 500 * time.Millisecond
	download, err := d.Download(t.Context(), "4.53.0", "4.54.0", PackageDMG, t.TempDir())
	require.NoError(t, err)
	data, err := os.ReadFile(download.Path)
	require.NoError(t, err)
	require.Len(t, data, chunks*len("chunk"))
	require.NoError(t, download.Cleanup())
}

// Startup reclaims the payload only after both the wallet and helper release their leases.
func TestCleanupAbandonedDownloads(t *testing.T) {
	root := t.TempDir()
	download, err := newDownload(root, "artifact", "1.0.0")
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(download.Path, []byte("partial"), 0600))
	helper, err := HoldDownload(download.dir)
	require.NoError(t, err)
	download.Release()
	require.NoError(t, CleanupAbandonedDownloads(root))
	require.FileExists(t, download.Path)
	require.NoError(t, helper.Close())
	require.NoError(t, CleanupAbandonedDownloads(root))
	require.NoDirExists(t, download.dir)
}

// GitHub's HTTPS CDN is allowed; redirecting to HTTP, credentials or a local host is not.
func TestDownloadRedirectPolicy(t *testing.T) {
	d := NewDownloader(http.DefaultClient, "test")
	for _, url := range []string{"https://release-assets.githubusercontent.com/file", "https://objects.githubusercontent.com/file"} {
		r, err := http.NewRequest(http.MethodGet, url, nil)
		require.NoError(t, err)
		require.NoError(t, d.client.CheckRedirect(r, nil))
	}
	for _, url := range []string{"http://github.com/file", "https://github.com.evil.invalid/file", "http://127.0.0.1/file", "https://user:pass@github.com/file"} {
		r, err := http.NewRequest(http.MethodGet, url, nil)
		require.NoError(t, err)
		require.Error(t, d.client.CheckRedirect(r, nil))
	}
}
