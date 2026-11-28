#!/usr/bin/env bash
# Build release assets into dist/:
#   adhoc_<version>_linux_amd64.tar.gz, adhoc_<version>_linux_arm64.tar.gz, checksums.txt
#
# Usage: scripts/release.sh <version>     e.g. scripts/release.sh v0.1.0
#
# It only builds and verifies. Publishing (tag + GitHub release) is left to
# the maintainer; the command to do so is printed at the end.
set -euo pipefail

die() {
	printf 'release: error: %s\n' "$*" >&2
	exit 1
}

[[ $# -eq 1 ]] || die "usage: $0 <version>   (e.g. v0.1.0)"
version=$1
[[ $version == v* ]] || version="v$version"
[[ $version =~ ^v[0-9]+\.[0-9]+\.[0-9]+(-[0-9A-Za-z.-]+)?$ ]] || die "invalid version: $1 (want vX.Y.Z[-pre])"

root=$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)
cd "$root"

# The project toolchain lives in ~/.local/go when go is not on PATH.
if ! command -v go >/dev/null 2>&1 && [[ -x $HOME/.local/go/bin/go ]]; then
	PATH="$HOME/.local/go/bin:$PATH"
fi
command -v go >/dev/null 2>&1 || die "go is not installed"
command -v sha256sum >/dev/null 2>&1 || die "sha256sum is required"

if [[ -n $(git status --porcelain 2>/dev/null) ]]; then
	printf 'release: warning: working tree is dirty; the binaries will not match a clean %s checkout\n' "$version" >&2
fi

make dist VERSION="$version"

for arch in amd64 arm64; do
	tarball="dist/adhoc_${version}_linux_${arch}.tar.gz"
	[[ -f $tarball ]] || die "missing $tarball"
	members=$(tar -tzf "$tarball")
	[[ $members == adhoc ]] || die "$tarball should contain only 'adhoc', got: $members"
done
[[ -f dist/checksums.txt ]] || die "missing dist/checksums.txt"
(cd dist && sha256sum --quiet -c checksums.txt) || die "checksum verification failed"

# The host binary must report the version it was stamped with.
case "$(uname -m)" in
x86_64) host=amd64 ;;
aarch64) host=arm64 ;;
*) host="" ;;
esac
if [[ -n $host ]]; then
	tmp=$(mktemp -d)
	trap 'rm -rf "$tmp"' EXIT
	tar -xzf "dist/adhoc_${version}_linux_${host}.tar.gz" -C "$tmp"
	if ! "$tmp/adhoc" version | grep -qF -- "$version"; then
		die "'adhoc version' does not print $version"
	fi
fi

echo
ls -l dist
echo
echo "release: built $version. To publish:"
echo "  git tag $version && git push origin $version"
echo "  gh release create $version dist/*.tar.gz dist/checksums.txt --title $version --target dev"
