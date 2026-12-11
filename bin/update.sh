#!/bin/sh
# Install a vz-mqtt-dbus-gateway release on the Venus and restart the gateway.
#
# Layout in $DIR:
#   vz-mqtt-dbus-gateway            symlink, the path startup.sh runs
#   vz-mqtt-dbus-gateway-vX.Y.Z     the release binaries (current and previous)
#   vz-mqtt-dbus-gateway.previous   symlink to the version before the last switch
#
# Usage:
#   update.sh [-f] [vX.Y.Z]   install the latest release (or the given tag); -f reinstalls
#   update.sh -r              switch back to the previous version
#
# The startup.sh loop restarts the gateway after the kill: ESS has no grid
# meter for about 10-15 s.
set -eu

REPO=hoodlum/vz-mqtt-dbus-gateway
DIR=${DIR:-/data/vz-mqtt-dbus-gateway}   # override for tests only
BIN=vz-mqtt-dbus-gateway
ARCH=linux_armv7
LINK="$DIR/$BIN"
PREV="$DIR/$BIN.previous"

FORCE=0
ROLLBACK=0
while getopts "fr" opt; do
	case $opt in
	f) FORCE=1 ;;
	r) ROLLBACK=1 ;;
	*) sed -n '9,11p' "$0"; exit 2 ;;
	esac
done
shift $((OPTIND - 1))

# replace a symlink atomically (rename over the old one)
set_link() { # $1 = target (file name in $DIR), $2 = link path
	ln -sfn "$1" "$2.tmp"
	mv -f "$2.tmp" "$2"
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

# switch the link to $1, remember the old target, keep only these two versions
switch_to() {
	OLD=$(readlink "$LINK" || true)
	set_link "$1" "$LINK"
	if [ -n "$OLD" ] && [ "$OLD" != "$1" ]; then
		set_link "$OLD" "$PREV"
	fi
	KEEP_PREV=$(readlink "$PREV" 2>/dev/null || true)
	for f in "$DIR/$BIN"-v*; do
		[ -f "$f" ] || continue
		n=${f##*/}
		[ "$n" = "${1##*/}" ] || [ "$n" = "${KEEP_PREV##*/}" ] || { echo "removing $n"; rm -f "$f"; }
	done
	echo "active: $1, previous: ${KEEP_PREV:-none}"
	restart
}

# one-time migration: a plain binary becomes a versioned file plus the link
if [ -f "$LINK" ] && [ ! -L "$LINK" ]; then
	V=$("$LINK" --version 2>/dev/null | awk '{print $2}')
	V=${V:-unknown}
	echo "migrating plain binary ($V) to $BIN-$V + symlink"
	cp -p "$LINK" "$DIR/$BIN-$V"
	set_link "$BIN-$V" "$LINK"
fi

if [ "$ROLLBACK" = 1 ]; then
	T=$(readlink "$PREV" 2>/dev/null || true)
	case $T in /*) P=$T ;; *) P=$DIR/$T ;; esac
	[ -n "$T" ] && [ -f "$P" ] || { echo "no previous version"; exit 1; }
	switch_to "$T"
	exit 0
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
