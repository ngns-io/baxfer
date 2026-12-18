#!/bin/bash
#
# Generate the version details Windows shows in a file's Properties > Details
#
# Writes cmd/baxfer/rsrc_windows_amd64.syso from cmd/baxfer/winres.json. The
# Go linker includes it automatically in windows/amd64 builds.
#
# Usage: ./scripts/windows-resources.sh <version>
#
# Example:
#   ./scripts/windows-resources.sh v0.1.0

set -euo pipefail

VERSION="${1:?usage: $0 <version>}"

cd "$(dirname "$0")/../cmd/baxfer"

go run github.com/tc-hib/go-winres@v0.3.3 make \
    --in winres.json \
    --out rsrc \
    --arch amd64 \
    --file-version "${VERSION}" \
    --product-version "${VERSION}"
