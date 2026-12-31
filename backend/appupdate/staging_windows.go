// SPDX-License-Identifier: Apache-2.0

package appupdate

import (
	"errors"
	"os"

	"golang.org/x/sys/windows"
)

func lockDownloadFile(f *os.File, exclusive bool) error {
	var flags uint32
	if exclusive {
		flags = windows.LOCKFILE_EXCLUSIVE_LOCK | windows.LOCKFILE_FAIL_IMMEDIATELY
	}
	return windows.LockFileEx(windows.Handle(f.Fd()), flags, 0, 1, 0, &windows.Overlapped{})
}

func lockBusy(err error) bool { return errors.Is(err, windows.ERROR_LOCK_VIOLATION) }

// Windows refuses to delete a file that another handle still has open.
func sidecarOpen(err error) bool { return errors.Is(err, windows.ERROR_SHARING_VIOLATION) }
