# Xserve RAID management protocol

How RAID Admin 1.5.1 talks to Xserve RAID controllers, worked out by reading the decompiled `RAID_Admin.jar`. This doc describes the protocol only; no Apple code is reused.

## Transport

- Plain HTTP/1.1 `POST` to TCP port **80** on a controller's management IP.
- Body is an Apple **XML property list** (standard `plist version="1.0"` with DOCTYPE).
- `Content-Type: application/xml`, `Content-Length` set, `User-Agent: Apple-Xserve_RAID_Admin/1.5.1`.
- Connections are kept alive by default. Responses are read by `Content-Length`.

## Headers

| Header | Value |
|---|---|
| `ACP-User` | `guest` (monitoring) or `admin` (management) |
| `ACP-Password` | Obfuscated password (see below) |
| `Apple-Xsync` | `top` or `bottom` — which RAID controller handles the request; `companion` for the one you're not connected to. Omit to address the controller you're connected to. |
| `Content-Encoding` | `acp-crypt` only if the body is obfuscated (RAID Admin's GUI doesn't do this; its CLI does by default) |

**One management IP reaches both controllers.** The controllers sync with each other ("xsync"), so `Apple-Xsync: bottom` sent to the top controller's IP returns the bottom controller's data.

### Password obfuscation

Not encryption. Each byte of the UTF-8 password is XORed with a 16-byte key and with `(85 + i) & 0xFF`, then the result is base64-encoded:

```
KEY = 5b 6f af 5d 9d 5b 0e 13 51 f2 da 1d e7 e8 d6 73
out[i] = in[i] ^ KEY[i % 16] ^ ((85 + i) & 0xFF)
header = base64(out)
```

Defaults: `public` → `fkyaaa1i`, `private` → `fkuRc6V1MA==`.

The same XOR stream (restarting per message) is used for `acp-crypt` bodies.

## Endpoints

| Path | Body shape | Used for |
|---|---|---|
| `/cgi-bin/acp-get` | array of four-char property codes | read config properties |
| `/cgi-bin/acp-set` | dict `{code: value}` | write config properties |
| `/cgi-bin/acp-action` | dict `{command: {params}}` | LEDs, power |
| `/cgi-bin/rsp-action` | dict `{command: {params}}` | controller pages, RTC, FC speed |
| `/cgi-bin/diagnostic-action` | dict `{command: {params}}` | temperatures, device properties, tests |
| `/cgi-bin/perform` | dict `{requests: [{method, inputs}]}` | RPC-style system and RAID methods |
| `/cgi-bin/noop` | empty | keepalive |

### Response status

Most responses carry an integer `status`: `0` is success. Seen elsewhere:

- `-16`, `-27`, `-28`: authentication failures (wrong user/password)
- `-10`: unknown property
- `-400`: command not found (RAID Admin's CLI)

Command-style responses look like `{command: {status, ...outputs}}`. RPC responses look like `{responses: [{method, status, outputs: {...}}]}`.

## Reading data

### Properties (`acp-get`)

Request body: `<array><string>syNm</string>...</array>`.
Response: `{ "syNm": {data: <value>, status?: int}, ... }`, or a root `status` on auth failure.

Useful codes:

| Code | Meaning |
|---|---|
| `syNm` | system name |
| `syPN` | presentation name |
| `syDN` | DNS name |
| `syCt` | contact |
| `syLo` | location |
| `syDs` | description |
| `syVs` | firmware/system version |
| `sySN` | serial number |
| `syUT` | uptime (seconds) |
| `laMA` | LAN MAC address |
| `laIP` / `laSM` / `laRA` | IP / subnet mask / router |
| `laCV` | IP config method (bitflags: `0x200`, `0x400`, `0x2000`) |
| `laIS` | interface state: low byte = speed (1/2/3), `0x100` = link up, `0x200` = full duplex |
| `ntpC` | NTP server |
| `smtp` | SMTP server |

### System status (RPC)

`/cgi-bin/perform`, method `/system/get-system-status`, no inputs. Send once per controller.

`outputs.status` contains:

- `raid-controller`: `fibre-link-state` (`up`/`down`), `state` (`on`/`off`)
- `enclosure`: `xsync-state` (`master`/...), `service-id` (`on`/`off`)
- `monitor`: dict of `ok`/`bad` flags: `emu-temperature`, `blower-speed`, `blower-temperature`, `raid-controller-temperature`, `ambient-temperature`, `drive-temperature`, `battery`, `power-supply`, `raid-communication`, `smart`
- `smart`: array of `{drive-id, state, status, smart-data}`; states include `drive-tested-ok`, `threshold-exceeded`, `slot-is-empty`
- `ups`: `battery-in-use`, `battery-is-low`, `line-power-is-down`

### Controller pages (`rsp-action`, command `get-page`)

Body: `{get-page: {page-id: N}}`. Response: `{get-page: {status, id, ...}}`.

**Page 0 — controller info:** `firmware-version`, `model-name`, `serial-number`, `production-id`, `memory-size`, `cache-hit-ratio`, `write-buffer-enabled`, `prefetch-size`, `stripe-size`, `access-mode`, `auto-rebuild-enabled`, `rebuild-rate`, `bgrw-threshold`, `synchronize-cache-mode`, `slow-read-bypass-mode`, `fibre-channel-mac-address` (WWPN), FC error counters (`link-failure-count`, `loss-of-sync-count`, `loss-of-signal-count`, `invalid-crc-count`, `invalid-transmission-word-count`, `protocol-error-count`), and `host-interfaces` (array with `topology`, `actual-topology`, `speed`, `actual-speed`, `max-speed`, `hard-loop-id`, `hard-loop-id-enabled`, `lun-map`).

**Page 1 — RAID info:** `cpu-temperature`, `arrays` (each: `id`, `raid-level` as `"0"`/`"1"`/`"3"`/`"5"`/`"0+1"`/`"JBOD"`, `raid-status` `online`/`offline`/`degraded`, `sector-capacity`, `stripe-size`, `member-count`, `members` [`{slot-id}`], `raid-type`, `bgrw-status`, `progress` {`initialize`, `add-member`, `verify`, `expand`, `background-read-write`} as 0–100, `slices` [`{id, size}`]), and `slots` (each: `id`, `status` {`online`, `array-member`, `rebuilding`, `disk-cache-enabled`}).

**Page 16 — drive slots:** `slots` array of `{id, disk-vendor-id, disk-firmware-version, disk-sector-capacity, disk-bad-block-count, disk-remap-count}` for populated slots.

**Page 32 — orphaned RAID members** (only when relevant): `slots` with `reason` ≠ 0.

Slot IDs are 1–7 on each controller.

Seen on real hardware (firmware 1.5.1): `cpu-temperature` reads `0`, and the system-level serial (`sySN`) is empty; RAID Admin shows each controller's ambient temperature and page 0 `serial-number` instead.

### Device properties (`diagnostic-action`, command `get-device-properties`)

Body: `{get-device-properties: {name: <device>, id?: N}}`.

| `name` | Response fields |
|---|---|
| `power-supply` (id 1/2) | `id`, `state`: `okay`/`predictive-failure`/`failed` |
| `battery` | `present`, `charging`, `charge-percentage` (junk, e.g. `57452`, when the battery has failed; check the system-status `monitor.battery` flag) |
| `blower` | `present`, `rpm` |
| `keylock` | `state`: `locked`/`unlocked` |
| `drive-id-N` | `handle-state`: `open`/`closed` |

### Temperatures

`diagnostic-action`, `{get-temperature: {name: ambient}}` → `temperature` (°C). Send per controller with `Apple-Xsync`; each reports its own sensor. Other sensor names: `emu`, `controller`, `blower`, `battery-pack`, `drive-id-1`…`drive-id-7`.

### Clock

`rsp-action`, `{get-rtc: {}}` → `rtc` (plist date).

### Event log

`perform`, method `/system/get-event-log`, optional input `date`. `outputs.entries` is an array of strings:

```
YYYY-MM-DD HH:MM:SS,<sequence>,<priority>,<type>,<message>
```

Timestamps are GMT.

`date` (a plist date) asks for entries from that time onward. RAID Admin polls incrementally by passing the time of the last entry it already has, per controller.

Disk messages start with `Disk <id>`, where `id` is the controller's own slot (1–7). The serious ones: `Reported An Error. COMMAND:0x.. ERROR:0x.. STATUS:0x.. LBA:..` (ATA error registers; `ERROR:0x40` is an uncorrectable read), `Failed To Respond…`, `Failed To Recover After Reset…`, `SMART Failure`, `Temperature Problem Occurred`, and `Failed`. Others include `Inserted`, `Removed`, `Online`, `Offline`, `Block Reassigned`, and `Slow Read Detected`. The controller keeps a drive "online" through read errors, so xraid counts these messages to flag failing drives.

## Writing (management, user `admin`)

All `perform` methods unless noted.

| Action | Method / command | Inputs |
|---|---|---|
| Read prefetch | `/raid/set-prefetch-size` | `size` as log2 of stripes: `0`=1, `3`=8, `7`=128 (page 0 `prefetch-size` uses the same encoding) |
| Controller write cache | `/raid/cache-control` | `state`: `enable`/`disable` |
| Drive write cache | `/raid/drive/cache-control` | `drive-id`, `state` |
| FC topology | `/raid/fibre/topology-control` | `topology`: `auto`/`arbitrated-loop`/`point-to-point` |
| FC speed | `rsp-action` `set-fibre-channel-speed` | `host-interface-id`, `speed`: `auto-negotiated`/`1Gb/sec`/`2Gb/sec` |
| Service ID light | `acp-action` `led` | `name: service`, `state: on/off` |
| Set clock | `rsp-action` `set-rtc` | `rtc` (date) |
| Clear event log | `/system/clear-event-log` | — |
| Clear error status / silence alarm | `/system/monitor-reset` | — (RAID Admin sends it to both controllers) |
| Power state | `acp-action` `power-state-get` | — → `power-state`: `1` on, `0` standby |
| Shut down / power on | `acp-action` `power` | `action`: `off`/`on`. RAID Admin sends it to `Apple-Xsync: companion` first, then with no `Apple-Xsync` (the connected controller); for power on it waits 5 seconds between the two |
| Verify parity | `/raid/array/verify-check-data` | `array-id`, `flag`: `1` start, `2` stop |
| Rebuild parity | `rsp-action` `recalculate-check-data` | `array-id`, `action: start` (can't be stopped) |
| Expand array | `/raid/array/expand` | `array-id`, `count` (number of spare drives; the controller picks which) |
| Make orphaned drive available | `/raid/delete-broken-raid-member` | `drive-id` |
| Create/delete arrays | `/raid/array/create`, `delete-array` | see jar |
| Firmware update | separate request type | not documented here |

Array and drive IDs are each controller's own (1–7); send with `Apple-Xsync` for that controller.

### Spares and orphans

There's no "make spare" command. Any clean drive outside an array is a hot spare; page 0 `auto-rebuild-enabled` controls whether the controller rebuilds onto one when a member fails. A drive holding RAID metadata from another array is an orphan: page 32 lists it with a non-zero `reason`, and `delete-broken-raid-member` clears it. RAID Admin only reads page 32 when some installed drive isn't an array member.

Array creation, deletion, and firmware updates aren't implemented in xraid.
