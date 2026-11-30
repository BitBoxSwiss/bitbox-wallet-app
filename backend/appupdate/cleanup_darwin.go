// SPDX-License-Identifier: Apache-2.0

package appupdate

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"time"

	"golang.org/x/sys/unix"
)

func cleanupInstaller(stage string) error {
	return DetachImage(stage)
}

// DetachImage releases the read-only mount during normal cleanup and crash recovery.
func DetachImage(stage string) error {
	mount := filepath.Join(stage, "mount")
	var parent, mounted unix.Stat_t
	if err := unix.Lstat(mount, &mounted); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return err
	}
	if err := unix.Lstat(stage, &parent); err != nil {
		return err
	}
	if parent.Dev == mounted.Dev {
		return nil
	}
	cmd := exec.Command("/usr/bin/hdiutil", "detach", mount)
	cmd.Stderr = os.Stderr
	if err := cmd.Start(); err != nil {
		return err
	}
	timer := time.AfterFunc(5*time.Second, func() { _ = cmd.Process.Kill() })
	defer timer.Stop()
	return cmd.Wait()
}
