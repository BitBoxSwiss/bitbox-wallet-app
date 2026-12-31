#!/bin/sh
# SPDX-License-Identifier: Apache-2.0
set -eu

# Usage: sh prepare-rpm.sh STAGING_DIR VERSION OUTPUT
: "${SOURCE_DATE_EPOCH:?missing commit timestamp; build through make}"
staging_dir=$1
version=$2
output=$3

# RPM clamping preserves older mtimes, so normalize all staged files for reproducibility.
find "$staging_dir" -exec touch -h -d "@$SOURCE_DATE_EPOCH" {} +

# Suppress FPM's build-day changelog for reproducibility.
fpm --after-install "$(dirname "$0")/resources/deb-afterinstall.sh" \
    -s dir -t rpm -n bitbox -v "$version" -C "$staging_dir" -p "$output" \
    --rpm-changelog /dev/null \
    --rpm-rpmbuild-define 'use_source_date_epoch_as_buildtime 1' \
    --rpm-rpmbuild-define 'clamp_mtime_to_source_date_epoch 1'
