#!/bin/sh
# SPDX-License-Identifier: Apache-2.0
set -eu

# Usage: sh prepare-rpm.sh STAGING_DIR
: "${SOURCE_DATE_EPOCH:?missing commit timestamp; build through make}"
staging_dir=$1

# RPM clamping preserves older mtimes, so normalize all staged files for reproducibility.
find "$staging_dir" -exec touch -h -d "@$SOURCE_DATE_EPOCH" {} +
