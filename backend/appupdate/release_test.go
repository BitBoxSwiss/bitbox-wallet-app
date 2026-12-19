// SPDX-License-Identifier: Apache-2.0

package appupdate

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/require"
)

const releaseURL = "https://github.com/BitBoxSwiss/app/releases/download/"

var testURLs = DownloadURLs{
	MacOS:   releaseURL + "v4.54.0/universal.dmg",
	Windows: releaseURL + "4.54.1/Desktop%20Setup.EXE",
}

type responseBody func(*http.Request) io.Reader

func (body responseBody) RoundTrip(r *http.Request) (*http.Response, error) {
	return &http.Response{StatusCode: http.StatusOK, ContentLength: -1, Body: io.NopCloser(body(r))}, nil
}

type readFunc func([]byte) (int, error)

func (read readFunc) Read(p []byte) (int, error) { return read(p) }

// Both platforms stage a private file named after the actual installer version.
// A slow transfer can outlast the client and stall timeouts while it makes progress.
func TestDownload(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		for _, test := range []struct {
			pkg                Package
			url, version, name string
		}{
			{PackageDMG, testURLs.MacOS, "4.54.0", "BitBox-4.54.0-macOS.dmg"},
			{PackageWindows, testURLs.Windows, "4.54.1", "BitBox-4.54.1-win64-installer.exe"},
		} {
			body := responseBody(func(r *http.Request) io.Reader {
				require.Equal(t, test.url, r.URL.String())
				require.Equal(t, "test", r.UserAgent())
				data := strings.NewReader("abc")
				return readFunc(func(p []byte) (int, error) {
					time.Sleep(stallTimeout / 2)
					require.NoError(t, r.Context().Err())
					return data.Read(p[:1])
				})
			})
			d := NewDownloader(&http.Client{Transport: body, Timeout: time.Second}, "test")
			root := t.TempDir()
			download, err := d.Download(t.Context(), "4.53.0", "4.54.0", test.pkg, testURLs, root)
			require.NoError(t, err)
			require.Equal(t, test.version, download.Version)
			require.Equal(t, filepath.Join(download.dir, test.name), download.Path)
			data, err := os.ReadFile(download.Path)
			require.NoError(t, err)
			require.Equal(t, "abc", string(data))
			if runtime.GOOS != "windows" {
				for path, mode := range map[string]os.FileMode{download.dir: 0700, download.Path: 0600} {
					info, err := os.Stat(path)
					require.NoError(t, err)
					require.Equal(t, mode, info.Mode().Perm())
				}
			}
			require.NoError(t, download.Cleanup())
			require.NoDirExists(t, download.dir)
		}
	})
}

// Reject downgrades, installed announcements (even with a newer patch),
// unsupported packages and missing URLs before making a request.
func TestDownloadRejectsInvalidRelease(t *testing.T) {
	d := NewDownloader(&http.Client{Transport: responseBody(func(*http.Request) io.Reader {
		t.Fatal("unexpected download")
		return nil
	})}, "test")
	for _, test := range []struct {
		current, announced string
		pkg                Package
		urls               DownloadURLs
	}{
		{"4.53.0", "4.54.0-rc1", PackageDMG, testURLs},
		{"4.54.1", "4.54.0", PackageDMG, testURLs},
		{"4.54.0", "4.54.0", PackageWindows, testURLs},
		{"4.53.0", "4.54.0", "apk", testURLs},
		{"4.53.0", "4.54.0", PackageWindows, DownloadURLs{}},
		{"4.53.0", "4.54.0", PackageWindows, DownloadURLs{Windows: testURLs.MacOS}},
	} {
		_, err := d.Download(t.Context(), test.current, test.announced, test.pkg, test.urls, t.TempDir())
		require.Error(t, err, test)
	}
}

// Native installers require a direct BitBoxSwiss release URL with a canonical
// tag in the announced series and the correct extension. The rest of the asset
// name is unrestricted because it is never used locally.
func TestDownloadURLs(t *testing.T) {
	for _, name := range []string{"app.dmg", "My%20App.DMG", "100%25.dmg", "..%5Capp.dmg", "a%0Ab.dmg"} {
		require.NoError(t, DownloadURLs{MacOS: releaseURL + "v4.54.1/" + name}.Validate("4.54.1"), name)
	}
	const asset = "/BitBoxSwiss/app/releases/download/v4.54.1/app.dmg"
	for _, raw := range []string{
		"http://github.com" + asset,
		"https://github.com.example.com" + asset,
		"https://user@github.com" + asset,
		"https://github.com/Other/app/releases/download/v4.54.1/app.dmg",
		"https://github.com/BitBoxSwiss/app/../../Other/app/releases/download/v4.54.1/app.dmg",
		releaseURL + "v4.54.0/app.dmg",
		releaseURL + "v4.54.01/app.dmg",
		releaseURL + "v4.54.65536/app.dmg",
		releaseURL + "v4.54.1-rc1/app.dmg",
		releaseURL + "v4.55.0/app.dmg",
		releaseURL + "v4.54.1/subdir%2Fapp.dmg",
		releaseURL + "v4.54.1/subdir/app.dmg",
		testURLs.Windows,
		"https://github.com" + asset + ".asc",
		"https://github.com" + asset + "?download=1",
		"https://github.com" + asset + "#fragment",
	} {
		require.Error(t, DownloadURLs{MacOS: raw}.Validate("4.54.1"), raw)
	}
}

// A partial transfer, stall or cancellation on the final read must leave no file or lease.
func TestFailedDownload(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		check := func(want error, finish func(*http.Request) error) {
			t.Helper()
			body := responseBody(func(r *http.Request) io.Reader {
				return readFunc(func(p []byte) (int, error) {
					return copy(p, "partial"), finish(r)
				})
			})
			root := t.TempDir()
			d := NewDownloader(&http.Client{Transport: body}, "test")
			_, err := d.Download(ctx, "4.53.0", "4.54.0", PackageDMG, testURLs, root)
			require.ErrorIs(t, err, want)
			entries, err := os.ReadDir(root)
			require.NoError(t, err)
			require.Empty(t, entries)
		}
		check(io.ErrUnexpectedEOF, func(*http.Request) error { return io.ErrUnexpectedEOF })
		check(errDownloadStalled, func(r *http.Request) error {
			<-r.Context().Done()
			return r.Context().Err()
		})
		check(context.Canceled, func(*http.Request) error {
			cancel()
			return io.EOF
		})
	})
}

// Neither explicit cleanup nor startup recovery can remove an installer held by the helper.
func TestCleanupWithHelperLease(t *testing.T) {
	root := t.TempDir()
	download, err := newDownload(root, "artifact", "1.0.0")
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(download.Path, nil, 0600))
	helper, err := HoldDownload(download.dir)
	require.NoError(t, err)
	require.NoError(t, download.Cleanup())
	require.NoError(t, CleanupAbandonedDownloads(root))
	require.FileExists(t, download.Path)
	require.NoError(t, helper.Close())
	require.NoError(t, CleanupAbandonedDownloads(root))
	require.NoDirExists(t, download.dir)
	require.NoFileExists(t, download.dir+".lock")
}

// A helper that has the sidecar open keeps Windows from deleting it. Cleanup must still
// succeed, and the helper removes the sidecar when it finds that staging is gone.
func TestCleanupWithOpenSidecar(t *testing.T) {
	download, err := newDownload(t.TempDir(), "artifact", "1.0.0")
	require.NoError(t, err)
	helper, err := os.OpenFile(download.dir+".lock", os.O_RDWR, 0)
	require.NoError(t, err)
	require.NoError(t, download.Cleanup())
	require.NoDirExists(t, download.dir)
	require.NoError(t, helper.Close())
	_, err = HoldDownload(download.dir)
	require.ErrorIs(t, err, os.ErrNotExist)
	require.NoFileExists(t, download.dir+".lock")
}

// A helper waiting for cleanup's exclusive lock must reject a lease once staging is gone
// and remove the sidecar that its open handle kept cleanup from deleting.
func TestHoldDownloadAfterCleanup(t *testing.T) {
	download, err := newDownload(t.TempDir(), "artifact", "1.0.0")
	require.NoError(t, err)
	download.Release()
	cleanup, err := lockFile(download.dir+".lock", os.O_RDWR, true)
	require.NoError(t, err)
	held := make(chan error, 1)
	go func() {
		lease, err := HoldDownload(download.dir)
		if lease != nil {
			_ = lease.Close()
		}
		held <- err
	}()
	select {
	case err := <-held:
		t.Fatalf("helper lease did not wait for cleanup: %v", err)
	case <-time.After(100 * time.Millisecond):
	}
	require.NoError(t, os.Remove(download.dir))
	require.NoError(t, cleanup.Close())
	require.ErrorIs(t, <-held, os.ErrNotExist)
	require.NoFileExists(t, download.dir+".lock")
}

// Only the requested asset and GitHub's HTTPS release servers are valid redirects.
func TestDownloadRedirectPolicy(t *testing.T) {
	d := NewDownloader(http.DefaultClient, "test")
	via := []*http.Request{httptest.NewRequest(http.MethodGet, testURLs.MacOS, nil)}
	check := func(raw string) error {
		return d.client.CheckRedirect(httptest.NewRequest(http.MethodGet, raw, nil), via)
	}
	require.NoError(t, check(testURLs.MacOS+"?download=1"))
	require.NoError(t, check("https://release-assets.githubusercontent.com/file?signature=abc"))
	require.NoError(t, check("https://objects.githubusercontent.com/file"))
	for _, raw := range []string{
		"http://release-assets.githubusercontent.com/file", "https://github.com.evil.invalid/file",
		"https://user@objects.githubusercontent.com/file", releaseURL + "v4.53.0/universal.dmg",
	} {
		require.Error(t, check(raw), raw)
	}
}
