#!/bin/sh
# Install adhoc from GitHub Releases.
#
#   curl -fsSL https://raw.githubusercontent.com/ChahwanSong/adhoc/dev/scripts/install.sh | sh
#
# Environment:
#   ADHOC_VERSION      release tag to install (default: latest release), e.g. v0.1.0
#   ADHOC_INSTALL_DIR  target directory (default: $HOME/.local/bin)
#   ADHOC_BASE_URL     download base (default: https://github.com/ChahwanSong/adhoc/releases/download);
#                      assets are fetched from <base>/<version>/<asset>
#
# Everything runs inside main() so a truncated download through `curl | sh`
# never executes a partial script.
set -eu

REPO="ChahwanSong/adhoc"

say() { printf 'adhoc-install: %s\n' "$*"; }
warn() { printf 'adhoc-install: warning: %s\n' "$*" >&2; }
die() {
	printf 'adhoc-install: error: %s\n' "$*" >&2
	exit 1
}

have() { command -v "$1" >/dev/null 2>&1; }

# fetch URL OUTFILE
fetch() {
	if have curl; then
		curl -fsSL --retry 3 -o "$2" "$1"
	elif have wget; then
		wget -q -O "$2" "$1"
	else
		die "curl or wget is required"
	fi
}

detect_arch() {
	case "$(uname -s)" in
	Linux) ;;
	*) die "unsupported OS: $(uname -s) (adhoc supports Linux, including WSL2)" ;;
	esac
	case "$(uname -m)" in
	x86_64 | amd64) echo amd64 ;;
	aarch64 | arm64) echo arm64 ;;
	*) die "unsupported architecture: $(uname -m) (supported: amd64, arm64)" ;;
	esac
}

# latest_version prints the tag of the latest GitHub release.
latest_version() {
	if have curl; then
		# The /releases/latest page redirects to /releases/tag/<tag>; this
		# avoids the API rate limit.
		url=$(curl -fsSLI -o /dev/null -w '%{url_effective}' "https://github.com/$REPO/releases/latest") ||
			die "cannot resolve the latest release (set ADHOC_VERSION)"
		tag=${url##*/}
	else
		tag=$(wget -q -O - "https://api.github.com/repos/$REPO/releases/latest" |
			sed -n 's/.*"tag_name"[[:space:]]*:[[:space:]]*"\([^"]*\)".*/\1/p' | head -n 1)
	fi
	case "$tag" in
	"" | latest | releases) die "no published release found (set ADHOC_VERSION)" ;;
	esac
	echo "$tag"
}

sha256_of() {
	if have sha256sum; then
		sha256sum "$1" | cut -d ' ' -f 1
	elif have shasum; then
		shasum -a 256 "$1" | cut -d ' ' -f 1
	else
		die "sha256sum or shasum is required to verify the download"
	fi
}

main() {
	have tar || die "tar is required"
	[ -n "${HOME:-}" ] || [ -n "${ADHOC_INSTALL_DIR:-}" ] || die "HOME is not set (or set ADHOC_INSTALL_DIR)"

	arch=$(detect_arch)
	version=${ADHOC_VERSION:-}
	if [ -z "$version" ]; then
		version=$(latest_version)
	fi
	case "$version" in
	v*) ;;
	*) version="v$version" ;;
	esac

	base=${ADHOC_BASE_URL:-"https://github.com/$REPO/releases/download"}
	asset="adhoc_${version}_linux_${arch}.tar.gz"
	dir=${ADHOC_INSTALL_DIR:-"$HOME/.local/bin"}

	tmp=$(mktemp -d "${TMPDIR:-/tmp}/adhoc-install.XXXXXX")
	trap 'rm -rf "$tmp"' EXIT
	trap 'exit 130' INT TERM

	say "downloading $asset ($version)"
	fetch "$base/$version/$asset" "$tmp/$asset" || die "download failed: $base/$version/$asset"
	fetch "$base/$version/checksums.txt" "$tmp/checksums.txt" || die "download failed: $base/$version/checksums.txt"

	want=$(awk -v f="$asset" '$2 == f || $2 == "*" f { print $1; exit }' "$tmp/checksums.txt")
	[ -n "$want" ] || die "$asset is not listed in checksums.txt"
	got=$(sha256_of "$tmp/$asset")
	[ "$want" = "$got" ] || die "checksum mismatch for $asset (want $want, got $got)"
	say "checksum ok"

	tar -xzf "$tmp/$asset" -C "$tmp" adhoc || die "archive does not contain adhoc"
	mkdir -p "$dir"
	# Copy next to the target and rename, so a running adhoc (daemon, sidebar)
	# keeps its old inode instead of failing with "text file busy".
	cp "$tmp/adhoc" "$dir/.adhoc.new.$$"
	chmod 0755 "$dir/.adhoc.new.$$"
	mv -f "$dir/.adhoc.new.$$" "$dir/adhoc"
	say "installed $dir/adhoc ($version)"

	case ":${PATH:-}:" in
	*":$dir:"*) ;;
	*) warn "$dir is not in PATH; add this to ~/.bashrc:  export PATH=\"$dir:\$PATH\"" ;;
	esac
	if ! have tmux; then
		warn "tmux is not installed; run:  sudo apt-get install -y tmux"
	else
		# adhoc needs tmux 3.3+ and is tested with 3.4 (Ubuntu 24.04).
		tv=$(tmux -V 2>/dev/null | sed -n 's/^tmux \([0-9][0-9]*\)\.\([0-9][0-9]*\).*/\1 \2/p')
		if [ -n "$tv" ]; then
			tmaj=${tv% *}
			tmin=${tv#* }
			if [ "$tmaj" -lt 3 ] || { [ "$tmaj" -eq 3 ] && [ "$tmin" -lt 4 ]; }; then
				warn "tmux $tmaj.$tmin found; adhoc needs tmux 3.3 or newer and is tested with 3.4"
			fi
		fi
	fi
	if [ -n "${WSL_DISTRO_NAME:-}" ]; then
		say "WSL: to keep sessions alive after closing the terminal, add to %UserProfile%\\.wslconfig:"
		say "  [general]"
		say "  instanceIdleTimeout=-1"
		say "then run 'wsl --shutdown' once from Windows."
	fi
}

main "$@"
