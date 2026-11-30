// SPDX-License-Identifier: Apache-2.0

// Package appupdate downloads desktop release artifacts for the native installer.
package appupdate

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/url"
	"os"
	"path"
	"regexp"
	"strings"
	"time"

	"github.com/BitBoxSwiss/bitbox-wallet-app/util/errp"
	"github.com/BitBoxSwiss/bitbox02-api-go/util/semver"
)

const (
	maxArtifactSize = 1 << 30
	// A download may take as long as its caller allows while data keeps arriving.
	stallTimeout = time.Minute
)

var errDownloadStalled = errp.New("release download stalled")

// Package identifies the native desktop installer format.
type Package string

const (
	// PackageDMG is the universal macOS disk image.
	PackageDMG Package = "dmg"
	// PackageWindows is the 64-bit Windows installer.
	PackageWindows Package = "windows"
)

// DownloadURLs holds the optional native installers announced in desktop.json.
type DownloadURLs struct {
	MacOS   string `json:"macos,omitempty"`
	Windows string `json:"windows,omitempty"`
}

// The release tag, with or without a leading v, identifies the installer version.
// Only the extension of the asset name is checked, since the name is never used locally.
var releasePath = regexp.MustCompile(`^/BitBoxSwiss/[\w-][\w.-]*/releases/download/v?([0-9.]+)/([^/]+)$`)

// A platform may ship a newer patch without announcing another update to users
// already on this release. The native installer must verify the exact tagged version.
func installerVersion(rawURL, extension string, announced *semver.SemVer) (string, error) {
	if rawURL == "" {
		return "", nil
	}
	u, err := url.Parse(rawURL)
	if err != nil || u.Scheme != "https" || u.Host != "github.com" || u.User != nil ||
		u.RawPath != "" || strings.ContainsAny(rawURL, "?#") {
		return "", errp.New("invalid release download URL")
	}
	match := releasePath.FindStringSubmatch(u.Path)
	if match == nil || !strings.EqualFold(path.Ext(match[2]), extension) {
		return "", errp.New("invalid release asset path")
	}
	tag, err := ParseVersion(match[1])
	if err != nil {
		return "", err
	}
	version := announced.String()
	series := version[:strings.LastIndexByte(version, '.')+1]
	if !strings.HasPrefix(match[1], series) || !tag.AtLeast(announced) {
		return "", errp.New("installer must match the announced release or a newer patch")
	}
	return match[1], nil
}

func (urls DownloadURLs) installerVersions(announced *semver.SemVer) (macOS, windows string, err error) {
	macOS, err = installerVersion(urls.MacOS, ".dmg", announced)
	if err != nil {
		return "", "", errp.Wrap(err, "invalid macOS release download URL")
	}
	windows, err = installerVersion(urls.Windows, ".exe", announced)
	if err != nil {
		return "", "", errp.Wrap(err, "invalid Windows release download URL")
	}
	return macOS, windows, nil
}

// Validate checks each supplied URL. A feed can announce an update without offering native installation.
func (urls DownloadURLs) Validate(version string) error {
	announced, err := ParseVersion(version)
	if err != nil {
		return err
	}
	_, _, err = urls.installerVersions(announced)
	return err
}

// Downloader uses the caller's HTTP transport, including its proxy configuration.
type Downloader struct {
	client    *http.Client
	userAgent string
}

// NewDownloader restricts redirects to GitHub's HTTPS release servers.
func NewDownloader(client *http.Client, userAgent string) *Downloader {
	copyClient := *client
	// A limit on the whole exchange would abort slow transfers that still make progress.
	// The caller's context bounds a download, and Download aborts a stalled connection.
	copyClient.Timeout = 0
	copyClient.CheckRedirect = func(request *http.Request, via []*http.Request) error {
		if len(via) >= 10 {
			return errp.New("too many release download redirects")
		}
		switch request.URL.Host {
		case "github.com":
			if len(via) == 0 || request.URL.EscapedPath() != via[0].URL.EscapedPath() {
				return errp.New("unexpected GitHub release redirect")
			}
		case "release-assets.githubusercontent.com", "objects.githubusercontent.com":
		default:
			return errp.New("unexpected release download host")
		}
		if request.URL.Scheme != "https" || request.URL.User != nil {
			return errp.New("insecure release download redirect")
		}
		if client.CheckRedirect != nil {
			return client.CheckRedirect(request, via)
		}
		return nil
	}
	return &Downloader{client: &copyClient, userAgent: userAgent}
}

// progressReader postpones the stall timer whenever data arrives.
type progressReader struct {
	reader  io.Reader
	stalled *time.Timer
}

func (r *progressReader) Read(p []byte) (int, error) {
	n, err := r.reader.Read(p)
	if err != nil {
		r.stalled.Stop()
	} else if n > 0 {
		r.stalled.Reset(stallTimeout)
	}
	return n, err
}

// Download owns a private staging directory. The native installer must verify the
// artifact's code signature, publisher and version before closing the running app.
type Download struct {
	Path    string
	Version string
	dir     string
	owner   *os.File
}

// Cleanup releases the wallet's lease and removes staging unless the helper still holds it.
func (d *Download) Cleanup() error {
	if d.owner == nil {
		return nil
	}
	owner := d.owner
	d.owner = nil
	if err := owner.Close(); err != nil {
		return err
	}
	return removeDownload(d.dir)
}

// Release leaves the download with the helper that acknowledged the handoff.
func (d *Download) Release() {
	if d.owner != nil {
		_ = d.owner.Close()
		d.owner = nil
	}
}

// Download fetches the selected package from the announcement. The caller owns
// successful downloads and cleanup. Failed and canceled downloads are removed.
func (d *Downloader) Download(
	ctx context.Context,
	currentVersion, announcedVersion string,
	pkg Package,
	urls DownloadURLs,
	stagingParent string,
) (*Download, error) {
	current, err := ParseVersion(currentVersion)
	if err != nil {
		return nil, err
	}
	announced, err := ParseVersion(announcedVersion)
	if err != nil {
		return nil, err
	}
	if current.AtLeast(announced) {
		return nil, errp.New("release must be newer than the installed version")
	}
	macOSVersion, windowsVersion, err := urls.installerVersions(announced)
	if err != nil {
		return nil, err
	}
	var downloadURL, version, suffix string
	switch pkg {
	case PackageDMG:
		downloadURL, version, suffix = urls.MacOS, macOSVersion, "-macOS.dmg"
	case PackageWindows:
		downloadURL, version, suffix = urls.Windows, windowsVersion, "-win64-installer.exe"
	default:
		return nil, errp.New("unsupported release package")
	}
	if downloadURL == "" {
		return nil, errp.New("missing release download URL")
	}
	// The native installer expects a stable local name. Never use a remote path for staging.
	localName := "BitBox-" + version + suffix
	// The timer runs while connecting and between reads of the response body.
	requestCtx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	stalled := time.AfterFunc(stallTimeout, func() { cancel(errDownloadStalled) })
	defer stalled.Stop()
	// Report a stall as such instead of as the cancellation that ends the request.
	transferError := func(err error) error {
		if errors.Is(context.Cause(requestCtx), errDownloadStalled) {
			return errDownloadStalled
		}
		return err
	}
	request, err := http.NewRequestWithContext(requestCtx, http.MethodGet, downloadURL, nil)
	if err != nil {
		return nil, err
	}
	request.Header.Set("User-Agent", d.userAgent)
	response, err := d.client.Do(request)
	if err != nil {
		return nil, errp.Wrap(transferError(err), "request release")
	}
	defer func() { _ = response.Body.Close() }()
	if response.StatusCode != http.StatusOK {
		return nil, errp.Newf("release request returned HTTP %d", response.StatusCode)
	}
	if response.ContentLength == 0 || response.ContentLength > maxArtifactSize {
		return nil, errp.New("invalid release asset size")
	}
	result, err := newDownload(stagingParent, localName, version)
	if err != nil {
		return nil, err
	}
	body := &progressReader{reader: response.Body, stalled: stalled}
	if err := result.save(ctx, body, response.ContentLength); err != nil {
		_ = result.Cleanup()
		return nil, errp.Wrap(transferError(err), "download release file")
	}
	return result, nil
}

// Close the file before cleanup on Windows and honor cancellation through the final sync.
func (d *Download) save(ctx context.Context, body io.Reader, size int64) (err error) {
	file, err := os.OpenFile(d.Path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, file.Close(), ctx.Err()) }()
	written, err := io.Copy(file, io.LimitReader(body, maxArtifactSize+1))
	if err != nil {
		return err
	}
	if written == 0 || written > maxArtifactSize || (size >= 0 && written != size) {
		return errp.New("release asset is empty, truncated or oversized")
	}
	return file.Sync()
}

// ParseVersion accepts canonical release versions with three uint16 components.
func ParseVersion(value string) (*semver.SemVer, error) {
	version, err := semver.NewSemVerFromString(value)
	if err != nil || version.String() != value {
		return nil, errp.New("invalid stable release version")
	}
	return version, nil
}
