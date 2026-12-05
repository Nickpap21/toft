#!/usr/bin/env bash
# Installs a release of Docker Compose or buildx as a plugin of this user's
# docker, in ~/.docker/cli-plugins: the docker CLI looks there first, and
# the backend's tests link it into each Docker config they build with. CI
# runs it because a runner's own plugins are whatever its image has: the
# tests run on the releases the panel's image ships
# (backend/internal/dockerplugins/docker-plugins.pin), and builder.FirstUp builds a stack only with
# a Compose that keeps a service's variables out of the build's environment
# (not 2.38.0 to 2.39.2).
#
# Usage: scripts/docker-plugin.sh <compose|buildx>           the pinned release. Fails
#                                                            when a recorded sum, of
#                                                            either architecture, isn't
#                                                            the one the release publishes:
#                                                            CI builds no image, so a wrong
#                                                            arm64 sum would first show in
#                                                            a release's build.
#        scripts/docker-plugin.sh <compose|buildx> latest    the newest release, by the
#                                                            checksum it publishes
#        scripts/docker-plugin.sh <compose|buildx> current   installs nothing: fails when
#                                                            the pin isn't the newest release
# Linux on x86_64 only (a GitHub runner); needs curl and docker.
set -euo pipefail

usage='usage: docker-plugin.sh <compose|buildx> [latest|current]'
plugin=${1:?$usage}
mode=${2:-pinned}
# shellcheck source-path=SCRIPTDIR source=../backend/internal/dockerplugins/docker-plugins.pin
. "$(dirname "$0")/../backend/internal/dockerplugins/docker-plugins.pin"

# An asset's name has VERSION where the release's version goes.
case $plugin in
compose)
	releases=https://github.com/docker/compose/releases
	pinned=$compose_version sum=$compose_sum_amd64 sum_arm64=$compose_sum_arm64
	asset=docker-compose-linux-x86_64 asset_arm64=docker-compose-linux-aarch64
	installed() { docker compose version --short; }
	;;
buildx)
	releases=https://github.com/docker/buildx/releases
	pinned=$buildx_version sum=$buildx_sum_amd64 sum_arm64=$buildx_sum_arm64
	asset=buildx-vVERSION.linux-amd64 asset_arm64=buildx-vVERSION.linux-arm64
	# "github.com/docker/buildx v<version> <commit>"
	installed() { docker buildx version | cut -d' ' -f2 | cut -c2-; }
	;;
*)
	echo "$usage" >&2
	exit 2
	;;
esac

# The page of the newest release ends in its tag.
newest() {
	local tag
	tag=$(curl -fsSL -o /dev/null -w '%{url_effective}' "$releases/latest") || tag=
	tag=${tag##*/}
	tag=${tag#v}
	# curl prints the address it stopped at when it fails too: GitHub not
	# answering must not read as a release named "latest".
	if ! [[ $tag =~ ^[0-9]+\.[0-9]+\.[0-9]+$ ]]; then
		echo "can't read the newest $plugin release" >&2
		return 1
	fi
	echo "$tag"
}

case $mode in
pinned) version=$pinned ;;
latest) version=$(newest) ;;
current)
	version=$(newest)
	if [ "$version" != "$pinned" ]; then
		echo "the newest $plugin release is $version"
		echo "the panel's image and CI are on $pinned (backend/internal/dockerplugins/docker-plugins.pin)"
		exit 1
	fi
	echo "$plugin: the pin is the newest release."
	exit 0
	;;
*)
	echo "$usage" >&2
	exit 2
	;;
esac
asset=${asset//VERSION/$version}
asset_arm64=${asset_arm64//VERSION/$version}

# What the release publishes: a "<sha256> *<asset>" line for each asset.
published=$(curl -fsSL "$releases/download/v$version/checksums.txt")
published_sum() { awk -v asset="*$1" '$2 == asset { print $1 }' <<<"$published"; }
if [ "$mode" = latest ]; then
	sum=$(published_sum "$asset")
else
	for pair in "$asset=$sum" "$asset_arm64=$sum_arm64"; do
		if [ -z "${pair#*=}" ] || [ "$(published_sum "${pair%=*}")" != "${pair#*=}" ]; then
			echo "backend/internal/dockerplugins/docker-plugins.pin: the sum recorded for ${pair%=*} isn't the one $plugin $version publishes"
			exit 1
		fi
	done
fi

dir=$HOME/.docker/cli-plugins
mkdir -p "$dir"
tmp=$(mktemp "$dir/docker-$plugin.XXXXXX")
trap 'rm -f "$tmp"' EXIT
curl -fsSL -o "$tmp" "$releases/download/v$version/$asset"
echo "$sum  $tmp" | sha256sum -c - >/dev/null
chmod +x "$tmp"
mv "$tmp" "$dir/docker-$plugin"

got=$(installed)
if [ "$got" != "$version" ]; then
	echo "docker $plugin is $got after installing $version"
	exit 1
fi
echo "docker $plugin $got"
