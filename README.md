# xraid

Terminal dashboard for Apple's Xserve RAID, talking to the controllers over their management Ethernet port. A modern stand-in for RAID Admin's monitoring side, as a single binary for Linux and macOS.

It shows, for both controllers: firmware, serial, ambient temperature, cache, write cache, prefetch, Fibre Channel link/speed/topology/WWPN and error counters, cache battery, blower, arrays (level, status, size, rebuild/verify progress), and every drive bay (model, firmware, size, remapped blocks, SMART, and recent errors from the event log). Plus power supplies, drive lock, identify light, and the event log.

With the management password it can also shut the RAID down to standby or power it back on, toggle the identify light, set read prefetch, and run array maintenance: verify or rebuild parity, expand an array with spare drives, and make an orphaned drive available. Creating or deleting arrays and firmware updates are left to Apple's RAID Admin.

## Setup

1. Connect at least one controller's Ethernet port to your network. One IP reaches both controllers.
2. Download the binary for your platform from the [latest release](https://github.com/geerlingguy/xraid/releases) (or build it, below), and make it executable:

   ```
   chmod +x xraid-darwin-arm64
   ```

   On macOS, builds aren't signed or notarized, so a browser download is blocked until you remove the quarantine attribute:

   ```
   xattr -d com.apple.quarantine xraid-darwin-arm64
   ```

3. Run it with the controller's IP:

```
./xraid 192.168.0.111
```

Defaults are the factory monitoring login (`guest` / `public`). To enable the management keys:

```
./xraid -admin-password private 192.168.0.111
```

## Usage

```
xraid [flags] <controller-ip>

  -user string            monitoring user (default "guest")
  -password string        password for -user (default "public")
  -admin-password string  management password; enables i and p keys
  -interval duration      refresh interval (default 10s)
  -once                   print status once and exit
  -json                   print status as JSON once and exit
  -events                 print the event log once and exit
  -dump                   print raw controller responses to stderr (for bug reports)
  -clear-alarm            silence the alarm and clear error status, then exit
  -no-color               disable colors (also honors NO_COLOR)
```

`-once`, `-json`, and `-events` exit non-zero if anything failed, so they work in scripts and monitoring.

Keys: `h` or `?` help, `q` quit, `r` refresh, `l` event log, `c` silence the alarm (clears error status on both controllers), `o` power (shut down to standby, or power on), `i` toggle identify light, `p` set read prefetch (a menu explains the 1, 8 and 128 stripe options; applies to both controllers), `a` arrays and drives.

The `a` menu lists each array and any orphaned drives. For an array it offers verify parity (read-only, stoppable), rebuild parity, and expand with spare drives. Anything that writes to drives asks you to type `yes` first.

A drive turns red with an error count when it has logged read errors, timeouts, or failures in the last 24 hours, even if the controller still reports it online. Errors from before a drive was last inserted don't count, so a replacement starts clean.

If the RAID is shut down (standby), xraid still connects, since the management port stays up. It shows the layout with empty placeholders and a note on how to power it on.

Hot spares need no setup: any clean drive outside an array is a spare, and with auto-rebuild on the controller rebuilds onto it when a member fails. To replace a failed drive, swap it; the new drive becomes a spare and the rebuild starts on its own. A drive that still has RAID data from another array shows as orphaned until you make it available.

The dashboard shows a front-panel view of all 14 drive bays (green online, amber spare/rebuilding, red fault, grey empty), with the upper and lower controllers side by side on terminals 118+ columns wide and stacked otherwise.

## Builds

```
make
```

Runs the tests, then builds Linux (amd64, arm64, armv6 for any Raspberry Pi) and macOS (arm64, amd64; macOS 11+) into `dist/`. No dependencies outside Go's standard library.

CI does the same on every push and pull request (binaries are attached to each run as an artifact). Pushing a tag like `v0.1.0` publishes a release with the binaries.

On Mac OS X 10.6/10.7, use Apple's RAID Admin 1.5.1, which runs there natively. Its jar also runs on modern Java (tested on 21), including a hidden CLI: `java -jar RAID_Admin.jar -a <ip> -c top -u guest -p public -x off get system-status`.

## Testing

`testdata/mock.py` is a fake controller:

```
python3 testdata/mock.py 8080 &
./xraid -once 127.0.0.1:8080
go test ./...
```

## Protocol

See [PROTOCOL.md](PROTOCOL.md). It was worked out by reading the decompiled RAID Admin 1.5.1 jar; this project contains no Apple code.
