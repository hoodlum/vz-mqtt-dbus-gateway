#!/bin/sh
# Install a vz-mqtt-dbus-gateway release on the Venus and restart the gateway.
#
# Layout in $DIR:
#   vz-mqtt-dbus-gateway            symlink, the stable path that startup.sh runs
#   vz-mqtt-dbus-gateway-vX.Y.Z     the release binaries (the active one and the one before)
#
# Usage:
#   update.sh [-f] [vX.Y.Z]   install the latest release (or the given tag); -f reinstalls
#
# Roll back by hand: ln -sfn vz-mqtt-dbus-gateway-vX.Y.Z vz-mqtt-dbus-gateway
# and kill the gateway, or run update.sh with the older tag.
#
# The startup.sh loop restarts the gateway after the kill: ESS has no grid
# meter for about 10-15 s.
set -eu

REPO=hoodlum/vz-mqtt-dbus-gateway
DIR=${DIR:-/data/vz-mqtt-dbus-gateway}   # override for tests only
BIN=vz-mqtt-dbus-gateway
ARCH=linux_armv7
LINK="$DIR/$BIN"

FORCE=0
while getopts "f" opt; do
	case $opt in
	f) FORCE=1 ;;
	*) sed -n '8,9p' "$0"; exit 2 ;;
	esac
done
shift $((OPTIND - 1))

# point the link to $1 atomically (rename over the old link)
set_link() { # $1 = target, a file name in $DIR
	ln -sfn "$1" "$LINK.tmp"
	mv -f "$LINK.tmp" "$LINK"
}

restart() {
	if [ "${NO_RESTART:-0}" = 1 ]; then echo "NO_RESTART=1: not restarting"; return; fi
	PID=$(pidof "$BIN" || true)
	if [ -n "$PID" ]; then
		echo "killing $PID, startup.sh starts $(readlink "$LINK") in ~10 s"
		kill $PID
	else
		echo "gateway not running, startup.sh will start $(readlink "$LINK")"
	fi
}

# switch the link to $1; keep $1 and the version it replaces, remove older -v* binaries
switch_to() {
	OLD=$(readlink "$LINK" || true)
	set_link "$1"
	for f in "$DIR/$BIN"-v*; do
		[ -f "$f" ] || continue
		n=${f##*/}
		[ "$n" = "$1" ] || [ "$n" = "${OLD##*/}" ] || { echo "removing $n"; rm -f "$f"; }
	done
	echo "active: $1, before: ${OLD:-none}"
	restart
}

# one-time migration: a plain binary becomes a versioned file plus the link
if [ -f "$LINK" ] && [ ! -L "$LINK" ]; then
	V=$("$LINK" --version 2>/dev/null | awk '{print $2}')
	V=${V:-unknown}
	echo "migrating plain binary ($V) to $BIN-$V + symlink"
	cp -p "$LINK" "$DIR/$BIN-$V"
	set_link "$BIN-$V"
fi

TAG=${1:-}
if [ -z "$TAG" ]; then
	TAG=$(wget -qO- "https://api.github.com/repos/$REPO/releases/latest" |
		sed -n 's/.*"tag_name": *"\([^"]*\)".*/\1/p')
	[ -n "$TAG" ] || { echo "could not determine latest release"; exit 1; }
fi

CURRENT=$("$LINK" --version 2>/dev/null | awk '{print $2}' || true)
echo "installed: ${CURRENT:-unknown}, target: $TAG"
if [ "$CURRENT" = "$TAG" ] && [ "$FORCE" = 0 ]; then
	echo "already up to date (use -f to reinstall)"
	exit 0
fi

ASSET="${BIN}_${TAG#v}_${ARCH}.tar.gz"
URL="https://github.com/$REPO/releases/download/$TAG"
TMP=$(mktemp -d)
trap 'rm -rf "$TMP"' EXIT

cd "$TMP"
wget -q "$URL/$ASSET"
wget -q "$URL/checksums.txt"

# BusyBox sha256sum has no --ignore-missing
grep " $ASSET\$" checksums.txt > asset.sha256
sha256sum -c asset.sha256

tar xzf "$ASSET" "$BIN"
chmod 755 "$BIN"
./"$BIN" --version

# never overwrite the file of the running binary: write a new name, then rename
cp -p "$BIN" "$DIR/$BIN-$TAG.new"
mv -f "$DIR/$BIN-$TAG.new" "$DIR/$BIN-$TAG"

switch_to "$BIN-$TAG"
