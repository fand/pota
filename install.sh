#!/bin/sh
# Install the latest pota release.
#   curl -fsSL https://raw.githubusercontent.com/fand/pota/main/install.sh | sh
# Set POTA_INSTALL_DIR to change where it goes (default ~/.local/bin).
set -eu

repo=fand/pota
dir=${POTA_INSTALL_DIR:-$HOME/.local/bin}

os=$(uname -s | tr '[:upper:]' '[:lower:]')
case $os in
  darwin | linux) ;;
  *) echo "pota: unsupported OS: $os" >&2; exit 1 ;;
esac
case $(uname -m) in
  x86_64 | amd64) arch=amd64 ;;
  arm64 | aarch64) arch=arm64 ;;
  *) echo "pota: unsupported CPU: $(uname -m)" >&2; exit 1 ;;
esac

name=pota_${os}_${arch}.tar.gz
base=${POTA_BASE_URL:-https://github.com/$repo/releases/latest/download}
tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT

echo "downloading $name..."
curl -fsSL -o "$tmp/$name" "$base/$name"
curl -fsSL -o "$tmp/checksums.txt" "$base/checksums.txt"

# verify the archive
(
  cd "$tmp"
  grep " $name\$" checksums.txt > sum.txt
  if command -v sha256sum >/dev/null; then
    sha256sum -c sum.txt >/dev/null
  else
    shasum -a 256 -c sum.txt >/dev/null
  fi
) || { echo "pota: checksum mismatch" >&2; exit 1; }

tar -xzf "$tmp/$name" -C "$tmp" pota
mkdir -p "$dir"
# rename into place, so a running daemon keeps its old binary
mv "$tmp/pota" "$dir/.pota.new"
mv "$dir/.pota.new" "$dir/pota"
echo "installed: $dir/pota"

case ":$PATH:" in
  *":$dir:"*) ;;
  *) echo "note: $dir is not in PATH" ;;
esac
