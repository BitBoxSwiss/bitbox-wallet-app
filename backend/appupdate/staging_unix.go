// SPDX-License-Identifier: Apache-2.0

//go:build !windows

package appupdate

import (
	"errors"
	"os"

	"golang.org/x/sys/unix"
)

func lockDownloadFile(f *os.File, exclusive bool) error {
	mode := unix.LOCK_SH
	if exclusive {
		mode = unix.LOCK_EX | unix.LOCK_NB
	}
	for {
		err := unix.Flock(int(f.Fd()), mode)
		if !errors.Is(err, unix.EINTR) {
			return err
		}
	}
}

func lockBusy(err error) bool { return errors.Is(err, unix.EWOULDBLOCK) }

// Open handles never prevent deleting a file here.
func sidecarOpen(error) bool { return false }
