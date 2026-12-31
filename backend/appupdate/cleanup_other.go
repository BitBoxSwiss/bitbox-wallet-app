// SPDX-License-Identifier: Apache-2.0

//go:build !darwin

package appupdate

func cleanupInstaller(string) error { return nil }
