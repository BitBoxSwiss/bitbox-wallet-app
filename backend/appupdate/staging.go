// SPDX-License-Identifier: Apache-2.0

package appupdate

import (
	"crypto/rand"
	"errors"
	"os"
	"path/filepath"
	"strings"
)

// HoldDownload keeps staging live in the helper while the wallet hands it off.
// The OS releases each process's lease automatically if it exits unexpectedly.
func HoldDownload(dir string) (*os.File, error) {
	lease, err := lockFile(dir+".lock", os.O_RDWR, false)
	if err != nil {
		return nil, err
	}
	// Cleanup removes staging before it releases its exclusive lock, so a lease granted
	// after that would guard nothing.
	if _, err := os.Lstat(dir); err != nil {
		err = errors.Join(err, lease.Close())
		if errors.Is(err, os.ErrNotExist) {
			// This handle may be what kept cleanup from deleting the sidecar.
			err = errors.Join(err, removeDownload(dir))
		}
		return nil, err
	}
	return lease, nil
}

func newDownload(staging, name, version string) (*Download, error) {
	// Create and lock the sidecar before the download directory becomes visible to cleanup.
	dir := filepath.Join(staging, "bitbox-update-"+rand.Text())
	owner, err := lockFile(dir+".lock", os.O_CREATE|os.O_EXCL|os.O_RDWR, false)
	if err != nil {
		return nil, err
	}
	if err := os.Mkdir(dir, 0700); err != nil {
		return nil, errors.Join(err, owner.Close(), os.Remove(dir+".lock"))
	}
	return &Download{Path: filepath.Join(dir, name), Version: version, dir: dir, owner: owner}, nil
}

// CleanupAbandonedDownloads removes inactive attempts from this private staging root.
func CleanupAbandonedDownloads(staging string) error {
	entries, err := os.ReadDir(staging)
	if err != nil {
		return err
	}
	var failures error
	for _, entry := range entries {
		name := entry.Name()
		if !entry.IsDir() || !strings.HasPrefix(name, "bitbox-update-") {
			continue
		}
		if err := removeDownload(filepath.Join(staging, name)); err != nil {
			failures = errors.Join(failures, err)
		}
	}
	return failures
}

func removeDownload(dir string) error {
	lease, err := lockFile(dir+".lock", os.O_RDWR, true)
	if lockBusy(err) || errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	// Keep the lease file beside the payload until even a busy mount or mapped Windows helper is gone.
	err = cleanupInstaller(filepath.Join(dir, "installer"))
	if err == nil {
		err = os.RemoveAll(dir)
	}
	if err := errors.Join(err, lease.Close()); err != nil {
		return err
	}
	// A helper waiting for its lease still has the sidecar open. HoldDownload removes it
	// when that helper finds staging gone.
	if err := os.Remove(dir + ".lock"); !errors.Is(err, os.ErrNotExist) && !sidecarOpen(err) {
		return err
	}
	return nil
}

func lockFile(path string, flags int, exclusive bool) (*os.File, error) {
	f, err := os.OpenFile(path, flags, 0600)
	if err != nil {
		return nil, err
	}
	if err := lockDownloadFile(f, exclusive); err != nil {
		_ = f.Close()
		return nil, err
	}
	return f, nil
}
