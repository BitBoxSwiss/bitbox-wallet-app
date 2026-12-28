// SPDX-License-Identifier: Apache-2.0

//go:build !android

package mobileserver

import (
	"github.com/BitBoxSwiss/bitbox-wallet-app/backend"
	"github.com/BitBoxSwiss/bitbox-wallet-app/backend/bridgecommon"
)

type fileEnvironment interface {
	GetSaveFilename(string) string
}

func withFileExports(files fileEnvironment, env *bridgecommon.BackendEnvironment) backend.Environment {
	env.GetSaveFilenameFunc = files.GetSaveFilename
	return env
}
