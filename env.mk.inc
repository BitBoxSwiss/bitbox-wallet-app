# SPDX-License-Identifier: Apache-2.0

LIBNAME=libserver
MACOS_MIN_VERSION := 12.0

ENV_MK_PATH := $(abspath $(lastword $(MAKEFILE_LIST)))
ENV_MK_ROOT := $(dir $(ENV_MK_PATH))

APP_VERSION := $(strip $(shell cat "$(ENV_MK_ROOT)APP_VERSION"))
GO_VERSION_LDFLAGS := -X github.com/BitBoxSwiss/bitbox-wallet-app/backend/versioninfo.versionString=$(APP_VERSION)

# Reproducibility
# Bootstrap-only invocations must also work without checkout files or Git metadata.
ifneq ($(filter-out envinit gomobileinit dockerinit,$(or $(MAKECMDGOALS),default)),)
# Use the commit timestamp for build-time metadata in these known consumers:
# - genassets.sh/rcc: embedded resource timestamps.
# - FPM .deb packaging: archive entry timestamps and generated metadata.
# - rpmbuild .rpm packaging: build time and file timestamp clamping.
export SOURCE_DATE_EPOCH := $(shell sh "$(ENV_MK_ROOT)scripts/source-date-epoch.sh")
ifeq ($(SOURCE_DATE_EPOCH),)
$(error Could not determine the source date epoch)
endif
endif

# Ignore per-user Go settings written with go env -w.
export GOENV := off
# Always use this checkout's vendored modules, even inside a larger Go workspace.
export GOWORK := off

# -s omits symbols and debug information (and implies -w).
# Go's build ID can differ between machines even when the linked code is identical.
GO_RELEASE_LDFLAGS := -s $(GO_VERSION_LDFLAGS) -buildid=
