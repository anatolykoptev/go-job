#!/usr/bin/env bash
# Shared by the public Ubuntu ARM64 jobs that run Go tests. The renderer
# checks require an actual PDF toolchain and the same fonts as production.
# The image takes IBM Plex from Ubuntu 24.04. Its Typst package follows
# Alpine releases, so compare the versions before changing this pin (#410).
set -euo pipefail
sudo apt-get update -qq
sudo apt-get install -y -qq pandoc poppler-utils fonts-ibm-plex

work=$(mktemp -d)
trap 'rm -f "$work/typst.tar.xz"; rmdir "$work"' EXIT
TYPST_VERSION=v0.14.2
TYPST_SHA256=491b101aa40a3a7ea82a3f8a6232cabb4e6a7e233810082e5ac812d43fdcd47a
curl -fsSL --retry 3 -o "$work/typst.tar.xz" \
  "https://github.com/typst/typst/releases/download/${TYPST_VERSION}/typst-aarch64-unknown-linux-musl.tar.xz"
echo "${TYPST_SHA256}  $work/typst.tar.xz" | sha256sum -c -
sudo tar -xJf "$work/typst.tar.xz" --strip-components=1 -C /usr/local/bin \
  typst-aarch64-unknown-linux-musl/typst

# A change in glyph advances invalidates the geometry comparison. Poppler
# measures both widths in the ratio, so its version can vary independently.
FONTS_VERSION=$(dpkg-query -W -f="\${Version}" fonts-ibm-plex)
echo "fonts-ibm-plex ${FONTS_VERSION}"
[ "${FONTS_VERSION}" = "6.1.1-1" ] || {
  echo "::error::fonts-ibm-plex is ${FONTS_VERSION}, expected 6.1.1-1 — glyph metrics may have"
  echo "::error::moved. Re-measure internal/pdfrender/reference_test.go's ratio before bumping."
  exit 1
}
typst --version
pandoc --version | sed -n '1p'
