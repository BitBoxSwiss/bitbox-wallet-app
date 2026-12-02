#!/bin/sh
# SPDX-License-Identifier: Apache-2.0
set -e

# Keep Git's signature display settings out of the machine-readable timestamp.
timestamp=$(git -C "$(dirname "$0")/.." show --no-show-signature -s --format=%ct HEAD)
# Reproducible resources require a positive timestamp: RCC ignores an epoch of zero.
case "$timestamp" in
    ''|0*|*[!0-9]*)
        echo "Git did not return a positive commit timestamp." >&2
        exit 1
        ;;
esac
printf '%s\n' "$timestamp"
