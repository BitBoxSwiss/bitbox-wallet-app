#!/usr/bin/env bash
# SPDX-License-Identifier: Apache-2.0
set -euo pipefail

release=$(cd "$(dirname "$0")" && pwd)
repo=$(cd "$release/../../.." && pwd)

build_image() (
    # Command substitutions do not inherit errexit.
    set -e
    work=$(mktemp -d)
    trap 'rm -rf "$work"' EXIT
    # Keep the build context small and independent of application build artifacts.
    cp "$release/Dockerfile" "$release/requirements.txt" "$work/"
    docker build --platform linux/amd64 --iidfile "$work/image-id" "$work" >&2
    # Run the resulting immutable image ID, never a mutable local tag.
    cat "$work/image-id"
)

usage() {
    echo "Usage: $0 image | sign <build.tar.gz> <credentials-directory> | verify <build.tar.gz> <installer-file-or-url>" >&2
    exit 2
}

if [ "$#" -eq 1 ] && [ "$1" = image ]; then
    build_image
    exit
fi
[ "$#" -eq 3 ] || usage
case "$1" in
    sign) inputs=("$2" "$3/signing.env" "$3/client.p12") ;;
    verify)
        inputs=("$2")
        case "${3,,}" in
            https://*|http://*) ;;
            *) inputs+=("$3") ;;
        esac
        ;;
    *) usage ;;
esac
for path in "${inputs[@]}"; do
    if [ ! -f "$path" ] || [ ! -r "$path" ]; then
        echo "Not a readable file: $path" >&2
        exit 1
    fi
done

archive=$(realpath -- "$2")
if [ "$1" = sign ]; then
    credentials=$(realpath -- "$3")
fi
image=$(build_image)
if [ "$1" = sign ]; then
    exec docker run --rm --platform linux/amd64 --user "$(id -u):$(id -g)" \
        --env-file "$credentials/signing.env" -e XDG_CACHE_HOME=/tmp/.cache \
        --mount "type=bind,source=$repo,target=/source,readonly" \
        --mount "type=bind,source=$archive,target=/input/build.tar.gz,readonly" \
        --mount "type=bind,source=$credentials/client.p12,target=/run/secrets/client.p12,readonly" \
        --mount "type=bind,source=$PWD,target=/output" \
        --workdir /output "$image" \
        python3 /source/frontends/qt/windows-release/release.py sign /input/build.tar.gz
else
    installer=$3
    mounts=()
    case "${installer,,}" in
        https://*|http://*) ;;
        *)
            installer=$(realpath -- "$installer")
            # Quote the CSV field so installer paths may contain commas, colons or quotes.
            mounts=(--mount "type=bind,\"source=${installer//\"/\"\"}\",target=/input/installer.exe,readonly")
            installer=/input/installer.exe
            ;;
    esac
    exec docker run --rm --platform linux/amd64 --user "$(id -u):$(id -g)" \
        -v "$repo:/source:ro" -v "$archive:/input/build.tar.gz:ro" \
        "${mounts[@]}" "$image" \
        python3 /source/frontends/qt/windows-release/release.py verify /input/build.tar.gz "$installer"
fi
