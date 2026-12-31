// SPDX-License-Identifier: Apache-2.0

package mobileserver

import (
	"io"

	"github.com/BitBoxSwiss/bitbox-wallet-app/backend"
	"github.com/BitBoxSwiss/bitbox-wallet-app/backend/bridgecommon"
)

// GoWriteCloserInterface lets Go stream an export into an Android document provider.
type GoWriteCloserInterface interface {
	io.WriteCloser
}

type fileEnvironment interface {
	CreateDocument(name string) (GoWriteCloserInterface, error)
}

type androidEnvironment struct {
	*bridgecommon.BackendEnvironment
	files fileEnvironment
}

func withFileExports(files fileEnvironment, env *bridgecommon.BackendEnvironment) backend.Environment {
	return &androidEnvironment{env, files}
}

func (env *androidEnvironment) CreateDocument(name string) (io.WriteCloser, error) {
	return env.files.CreateDocument(name)
}
