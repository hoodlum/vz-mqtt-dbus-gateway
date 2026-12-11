# Operations

## Configuration (flags)

| Flag | Default | On the Venus | Meaning |
|---|---|---|---|
| `--server` | `192.168.178.3:1883` | `192.168.178.3:1883` | MQTT broker `host:port` (TCP, no TLS) |
| `--topic` | `/smartmeter1/power` | `/smartmeter1/power` | Topic to subscribe to |
| `--qos` | `0` | default | Subscription QoS |
| `--clientid` | `vz-mqtt-dbus-bridge` | `vz-mqtt-dbus-gateway` | MQTT client ID. Must be unique on the broker; a second client with the same ID kicks the first one off. |
| `--username`, `--password` | empty | not set | Broker credentials, only sent when set (fixed in v1.0.1) |
| `--publish_statics` | `false` | `true` | Emit the static D-Bus paths once after startup (`ItemsChanged` on `/` and `PropertiesChanged` per path) |
| `--force-exit` | `false` | not set | Exit with status 1 when the watchdog fires. Not needed since v1.0.1. |
| `--syslog` | empty | `192.168.178.3:514` | Forward logs as RFC 5424 over UDP |
| `--log-level` | `$LOG_LEVEL`, else `info` | default | `debug`, `info`, `warn`, `error`, `fatal`, `panic`; invalid values fall back to `info` |
| `--version` | | | Print version, commit, build date, Go version and platform, then exit |

## Runtime on the Venus

| | |
|---|---|
| Host | `venus.local`, SSH as `root` with the key `c:\Work.001\Cloud\sst77\sst77.id_rsa` |
| Directory | `/data/vz-mqtt-dbus-gateway/` (`/data` survives Venus OS firmware updates) |
| Binary | `vz-mqtt-dbus-gateway`, a symlink to the release binary `vz-mqtt-dbus-gateway-vX.Y.Z` (see [Deployment](#deployment-on-the-venus)); optionally `vz-mqtt-dbus-gateway-debug` (from `deploy-armv7.bat`) |
| Start chain | `/data/rc.local` (run at boot by Venus OS) → `/data/vz-mqtt-dbus-gateway/startup.sh` → symlink → binary |
| Supervisor | `startup.sh`: `while true; do <binary> <flags>; sleep 10; done` |
| Local log | `/data/vz-mqtt-dbus-gateway/vz-mqtt-dbus-gateway.log` (output redirect outside the binary) |
| Remote log | syslog UDP `192.168.178.3:514`, app name `vz-mqtt-dbus-gateway` |

The `startup.sh` on the Venus (as of 2026-10-10; the copy in `bin/` is outdated):

```sh
#tr!/bin/sh

while true; do
  #export GOMEMLIMIT="20MiB"
  #echo $GOMEMLIMIT
  #export LOG_LEVEL="debug"
  /data/vz-mqtt-dbus-gateway/vz-mqtt-dbus-gateway --server=192.168.178.3:1883 --syslog=192.168.178.3:514 --topic="/smartmeter1/power" --clientid="vz-mqtt-dbus-gateway" --publish_statics=true
  sleep 10
done
```

The first line is a broken shebang (`#tr!`). That's harmless because the script is started with `sh`. Read `/data/rc.local` and `startup.sh` on the Venus before changing them; the owner edits them directly.

## Build

| Purpose | Command | Result |
|---|---|---|
| Tests | `go test ./...` | |
| Vet (host and target) | `go vet ./...` and `GOOS=linux GOARCH=arm GOARM=7 CGO_ENABLED=0 go vet ./...` | |
| Manual armv7 build | `sh build.sh` | `dist/vz-mqtt-dbus-gateway`, version from `git describe` (e.g. `v1.0.1-2-gabc1234-dirty`) |
| Local debug deploy | `deploy-armv7.bat` (gitignored, local only) | builds **without** ldflags → version `dev-<commit>`, copies to `/data/vz-mqtt-dbus-gateway/vz-mqtt-dbus-gateway-debug` |
| Vulnerability check | `go install golang.org/x/vuln/cmd/govulncheck@latest`, then `GOOS=linux GOARCH=arm GOARM=7 govulncheck ./...` | Install it natively first; `go run` with `GOOS=linux` produces a binary that can't run on Windows |

`.gitattributes` forces LF for `*.sh`; otherwise `build.sh` breaks in Windows checkouts.

## CI and release

- `.github/workflows/ci.yml`
  - Job `build` on every push and PR: Go `1.26`, `go test -v ./...`, `sh build.sh`.
  - Job `release` on `v*` tags (after `build`): GoReleaser v2 → GitHub release with `vz-mqtt-dbus-gateway_<version>_linux_armv7.tar.gz`, `..._linux_amd64.tar.gz`, `checksums.txt`.
- `.github/workflows/gitleaks.yml`: secret scan on every push and PR.
- `.goreleaser.yaml`: ldflags `-s -w -X main.version={{ .Tag }} -X main.commit={{ .ShortCommit }} -X main.date={{ .CommitDate }}`, `-trimpath`, `mod_timestamp` from the commit (reproducible).

### Release steps

1. Run the checks: tests, vet (both), `goreleaser check`, `govulncheck`.
2. Run a dry run in a throwaway clone with a local test tag: `goreleaser release --clean --skip=publish`. Install GoReleaser with `GOBIN=<temp dir> go install github.com/goreleaser/goreleaser/v2@latest`.
3. Add a section to `CHANGELOG.md` (format: `## vX.Y.Z (date)`, subsections `Fixes`, `Features`, `Security`, `Build`, `Breaking changes`) and commit it.
4. Create the tag with the changelog section as the message: `git tag -a vX.Y.Z --cleanup=verbatim -F <file>`. Without `--cleanup=verbatim`, git drops the Markdown headings (lines starting with `#`).
5. After approval: `git push origin main vX.Y.Z`, then `gh run watch`.
6. Download the armv7 tarball and verify it with `sha256sum -c --ignore-missing checksums.txt`.

SemVer: removing or renaming a flag, or changing the D-Bus contract, is a breaking change (major bump).

## Deployment on the Venus

Only after approval. ESS has no grid meter for about 10–15 s.

### Layout (since 2026-12-11, v1.1.0)

```
/data/vz-mqtt-dbus-gateway/
├── startup.sh                      restart loop, runs the symlink below
├── update.sh                       copy of bin/update.sh from this repository
├── vz-mqtt-dbus-gateway  ->  vz-mqtt-dbus-gateway-v1.1.0
├── vz-mqtt-dbus-gateway-v1.1.0     the active release binary
└── vz-mqtt-dbus-gateway.log
```

`startup.sh` always runs the symlink, so its path never changes. Each release lives in its own file named after the tag. A switch only replaces the link (atomic rename); the file of the running binary is never written, so there is no "Text file busy".

### Update with `update.sh`

```sh
cd /data/vz-mqtt-dbus-gateway
./update.sh              # latest GitHub release
./update.sh v1.1.0       # a given release (also for rollback)
./update.sh -f           # reinstall the installed version
```

The script (`bin/update.sh` in this repository, copied to the Venus by hand):

1. Finds the latest release tag via the GitHub API (or takes the given one); stops if it's already installed (unless `-f`).
2. Downloads the `linux_armv7` tarball and `checksums.txt` into a temporary folder and verifies the checksum.
3. Writes the binary as `vz-mqtt-dbus-gateway-<tag>` (via a temporary name), points the symlink at it, and deletes older `-v*` binaries except the one that was active before.
4. Kills the gateway; `startup.sh` starts the new version after 10 s.

A plain binary (the layout before 2026-12-11) is migrated once: it's copied to `vz-mqtt-dbus-gateway-<its version>` and replaced by the symlink. For tests, `DIR=<folder>` and `NO_RESTART=1` run the script in another folder without killing anything.

The Venus needs internet access for the download. If the script on the Venus changes, copy `bin/update.sh` there again and keep a backup of the old one.

### Rollback

Either install the older release with `./update.sh vX.Y.Z` (downloads it again), or, if its binary is still in the folder:

```sh
cd /data/vz-mqtt-dbus-gateway
ln -sfn vz-mqtt-dbus-gateway-vX.Y.Z vz-mqtt-dbus-gateway
kill $(pidof vz-mqtt-dbus-gateway)      # startup.sh starts it after 10 s
```

Never point the link at a file you haven't checked (`./<file> --version`): if the target is missing or broken, `startup.sh` fails every 10 s and ESS has no grid meter.

### Testing a dev build

`deploy-armv7.bat` (local, gitignored) copies a build to `vz-mqtt-dbus-gateway-debug`. A second instance can't run next to the production one (the D-Bus name is taken). To test it without touching ESS, run it against a private `dbus-daemon` in `/tmp` with `DBUS_SYSTEM_BUS_ADDRESS` and its own `--clientid` (done on 2026-12-11 for v1.1.0). To run it in production, point the symlink at it, which is an exception to the "CI releases only" rule and needs the owner's approval.

## Health checks

```sh
ps | grep [v]z-mqtt                                                       # binary and startup.sh running
tail -20 /data/vz-mqtt-dbus-gateway/vz-mqtt-dbus-gateway.log
dbus -y com.victronenergy.grid.cgwacs_vzTWO /Mgmt/ProcessVersion GetValue # expected version
dbus -y com.victronenergy.grid.cgwacs_vzTWO /Ac/Power GetValue            # twice, a few seconds apart: must change
```

Normal startup log (the goroutine lines can appear in a different order):

```
Gateway: starting vz-mqtt-dbus-gateway v1.0.1 (commit f60b885, built 2026-10-09T22:37:53Z, go1.26.8, linux/arm)
DBUS: connected to Systembus
DBUS: Names = [... com.victronenergy.grid.cgwacs_vzTWO]
DBUS: Registered as a meter
Watchdog: Started
Gateway: Starting MQTT gateway
MQTT: Connected to 192.168.178.3:1883
MQTT: Subscribed to /smartmeter1/power, starting Dispatcher
```

Expected sequence after a broker restart (since v1.0.1):

```
MQTT: connection lost: EOF                              (or a ping timeout, up to ~30 s)
Gateway: MQTT gateway stopped, retrying in 5 seconds
Watchdog: triggered, marking data as invalid            (after 10 s without data)
DBUS: Invalidating data
Gateway: Starting MQTT gateway
MQTT: Connected to 192.168.178.3:1883
```

## Troubleshooting

| Symptom | Likely cause | Check |
|---|---|---|
| `Watchdog: triggered` repeats, no `connection lost` | Publisher silent, or the topic or format changed | `mosquitto_sub -h 192.168.178.3 -t /smartmeter1/power -v` |
| `name cgwacs_* already taken`, restart loop | A second instance is running (e.g. the `-debug` binary) | `ps`, `dbus -y \| grep grid` |
| Repeated `connection lost` right after connecting | Duplicate MQTT client ID | Broker log, `--clientid` |
| The gateway goes quiet without `connection lost` | Connection loss not detected | Report it: this case is expected to be handled since v1.0.1 |
| hub4control restarts | Grid meter missing or invalid | Gateway log, `dbus -y` |
