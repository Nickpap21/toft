# Puts the Docker Compose and buildx Toft pins (docker-plugins.pin) on the
# server it runs on, in root's own plugin directory, and fails when docker
# then answers with another version of either.
#
# The docker CLI looks for a plugin in its config directory before the
# system's (the packages Docker's own install brought), and every docker
# command of Toft's on a server has root's: so Toft's builds and deploys
# run these two, whatever the packages are. Toft manages the two files; an
# upgrade of the packages doesn't move them.
#
# Run by the provisioner, and on a server before each of its builds and
# compose deploys (never on the panel's own: its image has them), as root,
# by sh.
# One that has both downloads nothing. The pin's six variables are set
# above this text (Pin.Install): nothing else is read from outside.
#
# With the argument "check" it changes nothing: it prints "pinned" when
# the server has both and docker answers with them, and fails when not.
#
# Prints lines for the log when it installs. A failure's reason is on
# stderr.
set -eu
unset DOCKER_CONFIG

case $(uname -m) in
x86_64)
	compose_asset=docker-compose-linux-x86_64 compose_sum=$compose_sum_amd64
	buildx_asset=buildx-v$buildx_version.linux-amd64 buildx_sum=$buildx_sum_amd64
	;;
aarch64 | arm64)
	compose_asset=docker-compose-linux-aarch64 compose_sum=$compose_sum_arm64
	buildx_asset=buildx-v$buildx_version.linux-arm64 buildx_sum=$buildx_sum_arm64
	;;
*)
	echo "Toft has no Docker Compose and buildx for this server's architecture ($(uname -m)): x86_64 and aarch64 only." >&2
	exit 1
	;;
esac

dir=$HOME/.docker/cli-plugins
tmp=
trap '[ -z "$tmp" ] || rm -f "$tmp"' EXIT
# A deploy that is cancelled ends this with a signal, and sh runs the line
# above only on an exit.
trap 'exit 143' HUP INT TERM

# is <sum> <file>: the file is there with that sha256.
is() { echo "$1  $2" | sha256sum -c - >/dev/null 2>&1; }

# put <file> <name> <version> <sum> <address>. The download lands beside
# the file under a name docker doesn't read as a plugin, and takes its
# place in one step once its sum is the pin's: a command that is running
# the old file keeps it, and a wrong download changes nothing.
put() {
	file=$dir/$1
	! is "$4" "$file" || return 0
	if [ "$mode" = check ]; then
		echo "$file isn't the $2 $3 Toft pins." >&2
		exit 1
	fi
	if ! command -v curl >/dev/null 2>&1; then
		echo "curl isn't installed on this server, and Toft downloads $2 $3 with it. Install curl, then try again." >&2
		exit 1
	fi
	if [ -e "$file" ]; then
		echo "Replacing $file with $2 $3: Toft manages this file."
	else
		echo "Installing $2 $3 in $dir, for Toft's builds and deploys."
	fi
	mkdir -p "$dir"
	tmp=$(mktemp "$dir/.$1.XXXXXX")
	if ! out=$(curl -fsSL --connect-timeout 20 --max-time 600 -o "$tmp" "$5" 2>&1); then
		echo "Couldn't download $2 $3 to this server from $5: $out. The server has to reach github.com, and the host its downloads come from, once for each version Toft pins; try again when it does." >&2
		exit 1
	fi
	if ! is "$4" "$tmp"; then
		echo "What this server downloaded from $5 isn't the $2 $3 Toft pins: its sha256 differs. Nothing was installed." >&2
		exit 1
	fi
	chmod 755 "$tmp"
	mv -f "$tmp" "$file"
	tmp=
}

mode=${1:-install}
put docker-compose "Docker Compose" "$compose_version" "$compose_sum" \
	"https://github.com/docker/compose/releases/download/v$compose_version/$compose_asset"
put docker-buildx "Docker buildx" "$buildx_version" "$buildx_sum" \
	"https://github.com/docker/buildx/releases/download/v$buildx_version/$buildx_asset"

# Which plugins docker has, asked as a deploy asks it. Another answer means
# it found one somewhere before root's directory.
got=$(docker compose version --short 2>&1) || true
if [ "$got" != "$compose_version" ]; then
	echo "docker compose on this server answers \"$got\", not the $compose_version Toft installed in $dir." >&2
	exit 1
fi
# "github.com/docker/buildx v<version> <commit>"
got=$(docker buildx version 2>&1) || true
if [ "$(echo "$got" | cut -d' ' -f2)" != "v$buildx_version" ]; then
	echo "docker buildx on this server answers \"$got\", not the $buildx_version Toft installed in $dir." >&2
	exit 1
fi
[ "$mode" != check ] || echo pinned
