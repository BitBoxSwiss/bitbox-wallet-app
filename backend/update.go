// SPDX-License-Identifier: Apache-2.0

package backend

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"runtime"
	"strconv"
	"time"

	"github.com/BitBoxSwiss/bitbox-wallet-app/backend/appupdate"
	"github.com/BitBoxSwiss/bitbox-wallet-app/backend/versioninfo"
	"github.com/BitBoxSwiss/bitbox-wallet-app/util/errp"
	"github.com/BitBoxSwiss/bitbox-wallet-app/util/locker"
	"github.com/BitBoxSwiss/bitbox-wallet-app/util/logging"
	"github.com/BitBoxSwiss/bitbox-wallet-app/util/observable"
	"github.com/BitBoxSwiss/bitbox-wallet-app/util/observable/action"
	"github.com/BitBoxSwiss/bitbox-wallet-app/util/socksproxy"
	"github.com/BitBoxSwiss/bitbox-wallet-app/util/useragent"
	"github.com/BitBoxSwiss/bitbox02-api-go/util/semver"
)

const (
	updateFileURL       = "https://bitboxapp.shiftcrypto.io/desktop.json"
	updateCheckInterval = time.Hour
)

type updateCheckFunc func(context.Context, url.Values) (*UpdateFile, error)

type updateChecker struct {
	observable.Implementation

	check updateCheckFunc

	latest     *UpdateFile
	revision   uint64
	checkLock  locker.Locker
	latestLock locker.Locker
	cancel     context.CancelFunc
}

// UpdateFile describes an available release and the locally installed version.
type UpdateFile struct {
	// CurrentVersion stores the current version and is not loaded from the server.
	CurrentVersion *semver.SemVer `json:"current"`

	// NewVersion stores the new version and may not be nil.
	NewVersion *semver.SemVer `json:"version"`

	// Description gives additional information on the release in English.
	Description string `json:"description"`

	// DescriptionTranslations optionally provides release descriptions keyed by language tag.
	DescriptionTranslations map[string]string `json:"descriptionTranslations,omitempty"`

	// Native downloads use this platform's URL from the announcement, never frontend input.
	downloads appupdate.DownloadURLs
}

// Download fetches the requested installer from this update announcement.
func (update *UpdateFile) Download(
	ctx context.Context,
	downloader *appupdate.Downloader,
	pkg appupdate.Package,
	stagingParent string,
) (*appupdate.Download, error) {
	if update == nil || update.NewVersion == nil {
		return nil, errp.New("no update available")
	}
	return downloader.Download(ctx, versioninfo.Version.String(), update.NewVersion.String(), pkg, update.downloads, stagingParent)
}

// UpdateState is the revisioned result of the latest successful update check.
type UpdateState struct {
	Revision uint64      `json:"revision"`
	Update   *UpdateFile `json:"update"`
}

func newUpdateChecker(proxy *socksproxy.SocksProxy, userAgent string) *updateChecker {
	return &updateChecker{
		check: func(ctx context.Context, query url.Values) (*UpdateFile, error) {
			return checkForUpdate(ctx, proxy, userAgent, query)
		},
	}
}

// checkForUpdate checks whether a newer version of this application has been released.
// It returns the retrieved update file if a newer version has been released and nil otherwise.
func checkForUpdate(
	ctx context.Context,
	proxy *socksproxy.SocksProxy,
	userAgent string,
	query url.Values,
) (*UpdateFile, error) {
	client, err := proxy.GetHTTPClient()
	if err != nil {
		return nil, errp.WithStack(err)
	}

	request, err := newUpdateRequest(ctx, userAgent, query)
	if err != nil {
		return nil, errp.WithStack(err)
	}
	response, err := client.Do(request)
	if err != nil {
		return nil, errp.WithStack(err)
	}
	defer func() {
		_ = response.Body.Close()
	}()
	if response.StatusCode != http.StatusOK {
		return nil, errp.Newf("expected 200 OK, got %d", response.StatusCode)
	}
	return decodeUpdateFileForPlatform(response.Body, runtime.GOOS, versioninfo.Version)
}

func decodeUpdateFileForPlatform(body io.Reader, goos string, current *semver.SemVer) (*UpdateFile, error) {
	type announcement struct {
		Version                 string            `json:"version"`
		Description             string            `json:"description"`
		DescriptionTranslations map[string]string `json:"descriptionTranslations"`
	}
	var feed struct {
		announcement
		Downloads         appupdate.DownloadURLs     `json:"downloads"`
		PlatformOverrides map[string]json.RawMessage `json:"platformOverrides"`
	}
	if err := json.NewDecoder(body).Decode(&feed); err != nil {
		return nil, errp.WithStack(err)
	}
	if feed.Version == "" {
		return nil, errp.New("update response is missing its version")
	}
	next, err := appupdate.ParseVersion(feed.Version)
	if err != nil {
		return nil, err
	}
	// Read only the matching override's version so unrelated or stale metadata
	// cannot prevent a general release from reaching this platform.
	if goos == "darwin" {
		goos = "macos"
	}
	var selectedOverride json.RawMessage
	if raw, ok := feed.PlatformOverrides[goos]; ok {
		var header struct {
			Version string `json:"version"`
		}
		if err := json.Unmarshal(raw, &header); err != nil {
			return nil, errp.WithStack(err)
		}
		platformVersion, err := appupdate.ParseVersion(header.Version)
		if err != nil {
			return nil, err
		}
		if platformVersion.AtLeast(next) {
			next = platformVersion
			selectedOverride = raw
		}
	}
	if current.AtLeast(next) {
		return nil, nil
	}
	// Keep only the installer this platform can use, so that a mistake in another
	// platform's URL cannot withhold the announcement here.
	platformDownload := func(macOS, windows string) appupdate.DownloadURLs {
		switch goos {
		case "macos":
			return appupdate.DownloadURLs{MacOS: macOS}
		case "windows":
			return appupdate.DownloadURLs{Windows: windows}
		default:
			return appupdate.DownloadURLs{}
		}
	}
	downloads := platformDownload(feed.Downloads.MacOS, feed.Downloads.Windows)
	if selectedOverride != nil {
		var override struct {
			announcement
			URL string `json:"url"`
		}
		if err := json.Unmarshal(selectedOverride, &override); err != nil {
			return nil, errp.WithStack(err)
		}
		feed.announcement = override.announcement
		downloads = platformDownload(override.URL, override.URL)
	}
	if err := downloads.Validate(feed.Version); err != nil {
		return nil, err
	}
	return &UpdateFile{
		CurrentVersion:          current,
		NewVersion:              next,
		Description:             feed.Description,
		DescriptionTranslations: feed.DescriptionTranslations,
		downloads:               downloads,
	}, nil
}

func newUpdateRequest(ctx context.Context, userAgent string, query url.Values) (*http.Request, error) {
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, updateFileURL, nil)
	if err != nil {
		return nil, err
	}
	request.URL.RawQuery = query.Encode()
	request.Header.Set("User-Agent", userAgent)
	return request, nil
}

func (backend *Backend) userAgent() string {
	platform := useragent.PlatformFromRuntime()
	if backend.environment != nil {
		if environmentPlatform := backend.environment.UserAgentPlatform(); environmentPlatform != "" {
			platform = environmentPlatform
		}
	}
	return useragent.String(versioninfo.Version.String(), platform)
}

func (checker *updateChecker) start() {
	ctx, cancel := context.WithCancel(context.Background())
	checker.cancel = cancel
	go checker.run(ctx, updateCheckInterval)
}

func (checker *updateChecker) stop() {
	if checker.cancel != nil {
		checker.cancel()
		checker.cancel = nil
	}
}

// run checks immediately and waits for the interval after each attempt before retrying.
func (checker *updateChecker) run(ctx context.Context, interval time.Duration) {
	for count := uint64(0); ; count++ {
		query := url.Values{}
		query.Set("c", strconv.FormatUint(count, 10))
		checker.checkAndSet(ctx, query)

		timer := time.NewTimer(interval)
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-timer.C:
		}
	}
}

func (checker *updateChecker) checkAndSet(ctx context.Context, query url.Values) UpdateState {
	defer checker.checkLock.Lock()()
	if ctx.Err() != nil {
		return checker.get()
	}

	updateFile, err := checker.check(ctx, query)
	if ctx.Err() != nil {
		return checker.get()
	}
	if err != nil {
		logging.Get().WithGroup("update").WithError(err).Warn("Check for update failed.")
		return checker.get()
	}
	return checker.set(updateFile)
}

func (checker *updateChecker) set(updateFile *UpdateFile) UpdateState {
	unlock := checker.latestLock.Lock()
	checker.latest = updateFile
	checker.revision++
	state := UpdateState{
		Revision: checker.revision,
		Update:   checker.latest,
	}
	unlock()

	checker.Notify(observable.Event{
		Subject: "update",
		Action:  action.Replace,
		Object:  state,
	})
	return state
}

func (checker *updateChecker) get() UpdateState {
	defer checker.latestLock.RLock()()
	return UpdateState{
		Revision: checker.revision,
		Update:   checker.latest,
	}
}

// GetUpdate returns the result of the latest successful update check.
func (backend *Backend) GetUpdate() UpdateState {
	return backend.updateChecker.get()
}

// CheckUpdate refreshes and returns the update state after an explicit check from the About page.
func (backend *Backend) CheckUpdate(ctx context.Context) UpdateState {
	query := url.Values{}
	query.Set("about", "1")
	return backend.updateChecker.checkAndSet(ctx, query)
}
