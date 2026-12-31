// SPDX-License-Identifier: Apache-2.0

// Package export writes wallet exports to the destination selected by the user.
package export

import (
	"io"
	"os"
	"path/filepath"

	"github.com/BitBoxSwiss/bitbox-wallet-app/util/config"
	"github.com/BitBoxSwiss/bitbox-wallet-app/util/errp"
)

// Environment supports saving to a filesystem path and opening the completed file.
type Environment interface {
	GetSaveFilename(suggestedFilename string) string
	SystemOpen(string) error
}

// Android's document picker provides a stream, which may have no filesystem path.
// A nil stream without an error means the user canceled the picker.
type documentCreator interface {
	CreateDocument(name string) (io.WriteCloser, error)
}

// Save prompts once and waits for the destination to close. Only path-based exports
// need a separate open or share action after writing.
func Save(env Environment, name string, openAfterSave bool, write func(io.Writer) error) error {
	if picker, ok := env.(documentCreator); ok {
		doc, err := picker.CreateDocument(name)
		if err != nil {
			return err
		}
		if doc == nil {
			return errp.ErrUserAbort
		}
		return writeAndClose(doc, write)
	}

	dir, err := config.ExportsDir()
	if err != nil {
		return err
	}
	path := env.GetSaveFilename(filepath.Join(dir, name))
	if path == "" {
		return errp.ErrUserAbort
	}
	file, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE, config.PrivateFileMode)
	if err != nil {
		return err
	}
	if err := writeAndClose(file, func(w io.Writer) error {
		if err := config.EnsurePrivateFile(path); err != nil {
			return err
		}
		if err := file.Truncate(0); err != nil {
			return err
		}
		return write(w)
	}); err != nil {
		return err
	}
	if openAfterSave {
		return env.SystemOpen(path)
	}
	return nil
}

func writeAndClose(dst io.WriteCloser, write func(io.Writer) error) (err error) {
	defer func() {
		if closeErr := dst.Close(); err == nil {
			err = closeErr
		}
	}()
	return write(dst)
}
