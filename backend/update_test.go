// SPDX-License-Identifier: Apache-2.0

package backend

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/BitBoxSwiss/bitbox-wallet-app/backend/appupdate"
	"github.com/BitBoxSwiss/bitbox-wallet-app/backend/versioninfo"
	"github.com/BitBoxSwiss/bitbox-wallet-app/util/observable"
	"github.com/BitBoxSwiss/bitbox-wallet-app/util/observable/action"
	"github.com/BitBoxSwiss/bitbox02-api-go/util/semver"
	"github.com/stretchr/testify/require"
)

const releaseURL = "https://github.com/BitBoxSwiss/app/releases/download/"

// A newer installer alone is silent. An override changes the notification and
// release notes only on the target platform. Installer URLs stay in the backend.
func TestUpdateFile(t *testing.T) {
	const dmg = releaseURL + "v4.54.1/Wallet.dmg"
	const exe = releaseURL + "v4.54.2/Setup.exe"
	const feed = `{
		"current": "9.0.0", "version": "4.54.0", "description": "General",
		"downloads": {"macos": "` + dmg + `"},
		"platformOverrides": {"windows": {
			"version": "4.54.1", "description": "Fix", "descriptionTranslations": {"de": "Korrektur"},
			"url": "` + exe + `"
		}}
	}`
	general := semver.NewSemVer(4, 54, 0)
	update, err := decodeUpdateFileForPlatform(strings.NewReader(feed), "windows", general)
	require.NoError(t, err)
	require.NotNil(t, update)
	require.Equal(t, appupdate.DownloadURLs{Windows: exe}, update.downloads)
	data, err := json.Marshal(update)
	require.NoError(t, err)
	require.JSONEq(t, `{
		"current": "4.54.0", "version": "4.54.1",
		"description": "Fix", "descriptionTranslations": {"de": "Korrektur"}
	}`, string(data))

	update, err = decodeUpdateFileForPlatform(strings.NewReader(feed), "darwin", semver.NewSemVer(4, 53, 0))
	require.NoError(t, err)
	require.NotNil(t, update)
	require.Equal(t, general, update.NewVersion)
	require.Equal(t, dmg, update.downloads.MacOS)
	update, err = decodeUpdateFileForPlatform(strings.NewReader(feed), "darwin", general)
	require.NoError(t, err)
	require.Nil(t, update)
}

// Only an applicable override may affect the check. Ignore malformed metadata
// for other platforms, superseded releases and already installed versions.
func TestUpdateFileOverrides(t *testing.T) {
	const dmg = releaseURL + "v4.54.2/App.dmg"
	const feed = `{
		"version": "4.54.1", "descriptionTranslations": {"de": "Allgemein"},
		"platformOverrides": {
			"macos": {"version": "4.54.2", "url": "` + dmg + `"},
			"windows": {"version": "4.54.2", "url": 42},
			"linux": {"version": "4.54.0", "descriptionTranslations": false}
		}
	}`
	installed := semver.NewSemVer(4, 53, 0)
	update, err := decodeUpdateFileForPlatform(strings.NewReader(feed), "darwin", installed)
	require.NoError(t, err)
	require.NotNil(t, update)
	require.Equal(t, dmg, update.downloads.MacOS)
	require.Empty(t, update.DescriptionTranslations)

	update, err = decodeUpdateFileForPlatform(strings.NewReader(feed), "linux", installed)
	require.NoError(t, err)
	require.NotNil(t, update)
	require.Equal(t, "4.54.1", update.NewVersion.String())
	_, err = decodeUpdateFileForPlatform(strings.NewReader(feed), "windows", installed)
	require.Error(t, err)
	update, err = decodeUpdateFileForPlatform(strings.NewReader(feed), "windows", semver.NewSemVer(4, 54, 2))
	require.NoError(t, err)
	require.Nil(t, update)
}

// Each platform checks and keeps only its own installer URL, so a mistake in another
// platform's URL cannot withhold the announcement.
func TestUpdateFileOtherPlatformDownloads(t *testing.T) {
	const exe = releaseURL + "v4.54.0/Setup.exe"
	const feed = `{"version": "4.54.0", "downloads": {"macos": "invalid", "windows": "` + exe + `"}}`
	installed := semver.NewSemVer(4, 53, 0)
	for goos, want := range map[string]appupdate.DownloadURLs{"windows": {Windows: exe}, "linux": {}} {
		update, err := decodeUpdateFileForPlatform(strings.NewReader(feed), goos, installed)
		require.NoError(t, err, goos)
		require.NotNil(t, update, goos)
		require.Equal(t, want, update.downloads, goos)
	}
	_, err := decodeUpdateFileForPlatform(strings.NewReader(feed), "darwin", installed)
	require.Error(t, err)
}

// Reject malformed announcements and mismatched installers. A valid announcement
// without a download is still visible, but cannot start a native installation.
func TestUpdateFileValidation(t *testing.T) {
	for _, body := range []string{
		`{}`, `{"version":"65536.0.0"}`, `{"version":"4.054.0"}`,
		`{"version":"4.54.0","downloads":{"windows":"invalid"}}`,
		`{"version":"4.54.0","platformOverrides":{"windows":{"version":42}}}`,
		`{"version":"4.54.0","platformOverrides":{"windows":{"version":"4.54.1","url":"` + releaseURL + `v4.54.0/Setup.exe"}}}`,
	} {
		_, err := decodeUpdateFileForPlatform(strings.NewReader(body), "windows", semver.NewSemVer(4, 53, 0))
		require.Error(t, err, body)
	}
	update, err := decodeUpdateFileForPlatform(strings.NewReader(`{"version":"10.2.3"}`), "windows", versioninfo.Version)
	require.NoError(t, err)
	require.NotNil(t, update)
	_, err = update.Download(t.Context(), appupdate.NewDownloader(http.DefaultClient, "test"), appupdate.PackageWindows, t.TempDir())
	require.Error(t, err)
}

func TestUpdateCheckerRun(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	type call struct {
		count int
		query url.Values
	}
	calls := make(chan call, 2)
	releaseSecondCheck := make(chan struct{})
	callCount := 0
	checker := &updateChecker{
		check: func(_ context.Context, query url.Values) (*UpdateFile, error) {
			callCount++
			calls <- call{count: callCount, query: query}
			if callCount == 2 {
				<-releaseSecondCheck
			}
			return nil, nil
		},
	}
	done := make(chan struct{})
	go func() {
		checker.run(ctx, time.Millisecond)
		close(done)
	}()

	waitForCall := func() call {
		select {
		case call := <-calls:
			return call
		case <-time.After(time.Second):
			require.FailNow(t, "timed out waiting for update check")
			return call{}
		}
	}
	firstCall := waitForCall()
	require.Equal(t, 1, firstCall.count)
	require.Equal(t, "c=0", firstCall.query.Encode())
	secondCall := waitForCall()
	require.Equal(t, 2, secondCall.count)
	require.Equal(t, "c=1", secondCall.query.Encode())
	cancel()
	close(releaseSecondCheck)
	<-done
	require.Equal(t, 2, callCount)
}

func TestUpdateCheckInterval(t *testing.T) {
	require.Equal(t, time.Hour, updateCheckInterval)
}

func TestUpdateCheckerCheckAndSet(t *testing.T) {
	t.Run("success", func(t *testing.T) {
		events := make(chan observable.Event, 1)
		update := &UpdateFile{Description: "update available"}
		checker := &updateChecker{
			check: func(context.Context, url.Values) (*UpdateFile, error) {
				return update, nil
			},
		}
		checker.Observe(func(event observable.Event) {
			events <- event
		})

		checker.checkAndSet(context.Background(), nil)

		state := checker.get()
		require.Equal(t, uint64(1), state.Revision)
		require.Same(t, update, state.Update)
		event := <-events
		require.Equal(t, "update", event.Subject)
		require.Equal(t, action.Replace, event.Action)
		require.Equal(t, state, event.Object)
	})

	t.Run("no update clears cached update", func(t *testing.T) {
		events := make(chan observable.Event, 1)
		checker := &updateChecker{
			check: func(context.Context, url.Values) (*UpdateFile, error) {
				return nil, nil
			},
			latest:   &UpdateFile{Description: "old update"},
			revision: 4,
		}
		checker.Observe(func(event observable.Event) {
			events <- event
		})

		checker.checkAndSet(context.Background(), nil)

		state := checker.get()
		require.Equal(t, uint64(5), state.Revision)
		require.Nil(t, state.Update)
		require.Equal(t, state, (<-events).Object)
	})

	t.Run("error retains cached update", func(t *testing.T) {
		update := &UpdateFile{Description: "cached update"}
		events := make(chan observable.Event, 1)
		checker := &updateChecker{
			check: func(context.Context, url.Values) (*UpdateFile, error) {
				return nil, errors.New("offline")
			},
			latest:   update,
			revision: 4,
		}
		checker.Observe(func(event observable.Event) {
			events <- event
		})

		checker.checkAndSet(context.Background(), nil)

		state := checker.get()
		require.Equal(t, uint64(4), state.Revision)
		require.Same(t, update, state.Update)
		select {
		case event := <-events:
			t.Fatalf("unexpected event: %+v", event)
		default:
		}
	})
}

func TestCheckUpdate(t *testing.T) {
	var query url.Values
	update := &UpdateFile{Description: "update available"}
	backend := &Backend{
		updateChecker: &updateChecker{
			check: func(_ context.Context, checkQuery url.Values) (*UpdateFile, error) {
				query = checkQuery
				return update, nil
			},
		},
	}

	state := backend.CheckUpdate(context.Background())

	require.Equal(t, "about=1", query.Encode())
	require.Equal(t, uint64(1), state.Revision)
	require.Same(t, update, state.Update)
}

func TestNewUpdateRequestSetsUserAgent(t *testing.T) {
	backend := &Backend{environment: environment{}}

	query := url.Values{}
	query.Set("c", "0")
	request, err := newUpdateRequest(context.Background(), backend.userAgent(), query)

	require.NoError(t, err)
	require.Equal(t, updateFileURL+"?c=0", request.URL.String())
	require.Equal(t, "BitBoxApp/"+versioninfo.Version.String()+" (linux)", request.Header.Get("User-Agent"))
}
