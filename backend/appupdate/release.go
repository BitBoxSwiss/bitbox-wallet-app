// SPDX-License-Identifier: Apache-2.0

// Package appupdate downloads desktop release artifacts for the native installer.
package appupdate

import (
	"context"
	"errors"
	"io"
	"net/http"
	"os"
	"time"

	"github.com/BitBoxSwiss/bitbox-wallet-app/util/errp"
	"github.com/BitBoxSwiss/bitbox02-api-go/util/semver"
)

const (
	releaseDownloads = "https://github.com/BitBoxSwiss/bitbox-wallet-app/releases/download/v"
	maxArtifactSize  = 1 << 30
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

// Downloader uses the caller's HTTP transport, including its proxy configuration.
type Downloader struct {
	client       *http.Client
	userAgent    string
	downloadURL  string
	stallTimeout time.Duration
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
		case "github.com", "release-assets.githubusercontent.com", "objects.githubusercontent.com":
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
	return &Downloader{client: &copyClient, userAgent: userAgent, downloadURL: releaseDownloads, stallTimeout: stallTimeout}
}

// progressReader postpones the stall timer whenever data arrives.
type progressReader struct {
	reader  io.Reader
	stalled *time.Timer
	timeout time.Duration
}

func (r *progressReader) Read(p []byte) (int, error) {
	n, err := r.reader.Read(p)
	if n > 0 {
		r.stalled.Reset(r.timeout)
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

// Cleanup removes only the staging directory created for this download.
func (d *Download) Cleanup() error {
	if d.owner == nil {
		return nil
	}
	owner := d.owner
	d.owner = nil
	return removeDownload(d.dir, owner)
}

// Release leaves the download with the helper that acknowledged the handoff.
func (d *Download) Release() {
	if d.owner != nil {
		_ = d.owner.Close()
		d.owner = nil
	}
}

// Download fetches the exact version announced by the update feed. Failed and
// canceled downloads are removed; the caller owns successful downloads and cleanup.
func (d *Downloader) Download(ctx context.Context, currentVersion, newVersion string, pkg Package, stagingParent string) (*Download, error) {
	current, err := ParseVersion(currentVersion)
	if err != nil {
		return nil, err
	}
	next, err := ParseVersion(newVersion)
	if err != nil {
		return nil, err
	}
	if current.AtLeast(next) {
		return nil, errp.New("release must be newer than the installed version")
	}
	var suffix string
	switch pkg {
	case PackageDMG:
		suffix = "macOS.dmg"
	case PackageWindows:
		suffix = "win64-installer.exe"
	default:
		return nil, errp.New("unsupported release package")
	}
	name := "BitBox-" + newVersion + "-" + suffix
	// The timer runs while connecting and between reads of the response body.
	ctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	stalled := time.AfterFunc(d.stallTimeout, func() { cancel(errDownloadStalled) })
	defer stalled.Stop()
	// Report a stall as such instead of as the cancellation that ends the request.
	transferError := func(err error) error {
		if errors.Is(context.Cause(ctx), errDownloadStalled) {
			return errDownloadStalled
		}
		return err
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, d.downloadURL+newVersion+"/"+name, nil)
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
	result, err := newDownload(stagingParent, name, newVersion)
	if err != nil {
		return nil, err
	}
	complete := false
	defer func() {
		if !complete {
			_ = result.Cleanup()
		}
	}()
	file, err := os.OpenFile(result.Path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return nil, err
	}
	defer func() { _ = file.Close() }()
	body := &progressReader{reader: response.Body, stalled: stalled, timeout: d.stallTimeout}
	written, err := io.Copy(file, io.LimitReader(body, maxArtifactSize+1))
	if err != nil {
		return nil, errp.Wrap(transferError(err), "download release file")
	}
	if written == 0 || written > maxArtifactSize || (response.ContentLength >= 0 && written != response.ContentLength) {
		return nil, errp.New("release asset is empty, truncated or oversized")
	}
	if err := file.Sync(); err != nil {
		return nil, err
	}
	if err := file.Close(); err != nil {
		return nil, err
	}
	complete = true
	return result, nil
}

// ParseVersion accepts canonical release versions with three uint16 components.
func ParseVersion(value string) (*semver.SemVer, error) {
	version, err := semver.NewSemVerFromString(value)
	if err != nil || version.String() != value {
		return nil, errp.New("invalid stable release version")
	}
	return version, nil
}
