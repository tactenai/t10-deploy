#!/bin/sh
# Installs t10-deploy: downloads the archive for this machine from a GitHub
# release, checks it against the release's checksums.txt, and only then puts the
# binary in place.
#
#   sh install.sh [--version vX.Y.Z] [--dir DIR]
#
# --version defaults to the latest release; scripts in a repo name theirs.
# DIR defaults to ~/.local/bin. T10_DEPLOY_BASE_URL replaces the release
# download address (a mirror, or a folder the tests serve).
set -eu

version=""
dir="${HOME}/.local/bin"
explicit_dir=""
while [ $# -gt 0 ]; do
	case "$1" in
	--version) version=${2:?--version needs a tag}; shift 2 ;;
	--dir) dir=${2:?--dir needs a folder}; explicit_dir=1; shift 2 ;;
	*) echo "install.sh: unknown argument $1" >&2; exit 2 ;;
	esac
done

repo=tactenai/t10-deploy
if [ -z "$version" ]; then
	version=$(curl -fsSL "https://api.github.com/repos/$repo/releases/latest" | sed -n 's/.*"tag_name": *"\([^"]*\)".*/\1/p' | head -1)
	[ -n "$version" ] || { echo "install.sh: couldn't find the latest release; pass --version" >&2; exit 1; }
fi
base=${T10_DEPLOY_BASE_URL:-https://github.com/$repo/releases/download/$version}

case "$(uname -s)" in
Darwin) os=darwin ;;
Linux) os=linux ;;
*) echo "install.sh: $(uname -s) isn't supported here; on Windows download the .zip from the release page" >&2; exit 1 ;;
esac
case "$(uname -m)" in
x86_64 | amd64) arch=amd64 ;;
arm64 | aarch64) arch=arm64 ;;
*) echo "install.sh: $(uname -m) isn't supported" >&2; exit 1 ;;
esac

name=t10-deploy_${version}_${os}_${arch}.tar.gz
tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT
curl -fsSL -o "$tmp/$name" "$base/$name"
curl -fsSL -o "$tmp/checksums.txt" "$base/checksums.txt"

want=$(awk -v n="$name" '$2 == n { print $1 }' "$tmp/checksums.txt")
[ -n "$want" ] || { echo "install.sh: checksums.txt has no entry for $name" >&2; exit 1; }
if command -v sha256sum >/dev/null 2>&1; then
	have=$(sha256sum "$tmp/$name" | awk '{print $1}')
else
	have=$(shasum -a 256 "$tmp/$name" | awk '{print $1}')
fi
if [ "$have" != "$want" ]; then
	echo "install.sh: checksum of $name doesn't match checksums.txt; nothing installed" >&2
	exit 1
fi

tar -xzf "$tmp/$name" -C "$tmp" t10-deploy
mkdir -p "$dir"
mv "$tmp/t10-deploy" "$dir/t10-deploy"
chmod +x "$dir/t10-deploy"
echo "installed $("$dir/t10-deploy" version) in $dir"
[ -n "$explicit_dir" ] || case ":$PATH:" in *":$dir:"*) ;; *) echo "add $dir to your PATH" ;; esac
