"""Fake Xserve RAID controller for testing xraid: python3 testdata/mock.py [port]. Logs requests to requests.log."""
import base64, datetime, http.server, os, plistlib, sys, time

KEY = [91, 111, 175, 93, 157, 91, 14, 19, 81, 242, 218, 29, 231, 232, 214, 115]

def deobf(s):
    b = bytearray(base64.b64decode(s))
    return bytes(x ^ ((KEY[i % 16] ^ (85 + i)) & 0xff) for i, x in enumerate(b)).decode()

PASSWORDS = {"guest": "public", "admin": "private"}
state = {"service": "off", "power": 1, "power_log": [], "prefetch": {"top": 3, "bottom": 3},
         # Upper bay 6 is a clean spare; lower bay 6 (front bay 13) is orphaned.
         "members": {"top": [1, 2, 3, 4, 5], "bottom": [1, 2, 3, 4, 5]},
         "installed": {"top": 6, "bottom": 6}, "orphans": {"top": [], "bottom": [6]},
         "verify": {"top": 255, "bottom": 255}}

def slots_page16(ctrl):
    n = 5
    remaps = {"top": [8192, 256, 10752, 256, 1024, 0], "bottom": [0] * 6}[ctrl]
    return [{"id": i, "disk-vendor-id": "Hitachi HDT722525DLAT8", "disk-firmware-version": "V48BJ91A",
             "disk-sector-capacity": 490234752, "disk-bad-block-count": 0,
             "disk-remap-count": remaps[i - 1]} for i in range(1, state["installed"][ctrl] + 1)]

def page(ctrl, pid):
    if pid == 0:
        return {"id": 0, "firmware-version": "1.2/1.19f" if ctrl == "top" else "1.5.1/1.51c",
                "model-name": "Xserve RAID", "serial-number": "QP0000TEST1", "memory-size": 512,
                "write-buffer-enabled": ctrl == "bottom", "prefetch-size": state["prefetch"][ctrl],
                "auto-rebuild-enabled": True,
                "cache-hit-ratio": 91, "fibre-channel-mac-address": "20:00:00:30:65:12:34:56",
                "link-failure-count": 1, "invalid-crc-count": 0,
                "host-interfaces": [{"id": 1, "type": "fibre-channel", "topology": "auto",
                                     "actual-topology": "point-to-point", "speed": "auto-negotiated",
                                     "actual-speed": "2Gb/sec", "max-speed": "2Gb/sec"}]}
    if pid == 1:
        return {"id": 1, "cpu-temperature": 41,
                "arrays": [{"id": 1, "raid-level": "5", "raid-status": "online", "sector-capacity": 1960939008,
                            "stripe-size": 64, "member-count": len(state["members"][ctrl]),
                            "members": [{"slot-id": i} for i in state["members"][ctrl]],
                            "progress": {"initialize": 255, "verify": state["verify"][ctrl]}}],
                "slots": [{"id": i, "status": {"online": i <= state["installed"][ctrl],
                                               "array-member": i in state["members"][ctrl],
                                               "rebuilding": False, "disk-cache-enabled": True}}
                          for i in range(1, 8)]}
    if pid == 32:
        return {"id": 32, "slots": [{"id": i, "reason": 1 if i in state["orphans"][ctrl] else 0}
                                    for i in range(1, 8)]}
    if pid == 16:
        return {"id": 16, "slots": slots_page16(ctrl)}
    return {"id": pid}

class H(http.server.BaseHTTPRequestHandler):
    protocol_version = "HTTP/1.1"

    def log_message(self, *a):
        pass

    def reply(self, obj):
        body = plistlib.dumps(obj, fmt=plistlib.FMT_XML)
        self.send_response(200)
        self.send_header("Content-Type", "text/xml")
        self.send_header("Content-Length", str(len(body)))
        self.end_headers()
        self.wfile.write(body)

    def do_POST(self):
        # MOCK_DELAY simulates the real controller's slow responses.
        time.sleep(float(os.environ.get("MOCK_DELAY", 0)))
        n = int(self.headers.get("Content-Length", 0))
        raw = self.rfile.read(n)
        hdrs = [(k, v) for k, v in self.headers.items()]
        with open("requests.log", "a") as f:
            f.write(f"--- {self.path}\n")
            for k, v in hdrs:
                f.write(f"{k}: {v}\n")
            f.write(raw.decode(errors="replace") + "\n")

        user = self.headers.get("ACP-User")
        pw = self.headers.get("ACP-Password")
        if self.headers.get("Content-Encoding") == "acp-crypt":
            return self.reply({"status": -400})
        if user not in PASSWORDS or pw is None or deobf(pw) != PASSWORDS[user]:
            return self.reply({"status": -16})
        ctrl = self.headers.get("Apple-Xsync", "top")
        req = plistlib.loads(raw) if raw else None

        if self.path == "/cgi-bin/acp-action" and "power-state-get" in req:
            return self.reply({"power-state-get": {"power-state": state["power"]}})
        if self.path == "/cgi-bin/acp-action" and "power" in req:
            if user != "admin":
                return self.reply({"power": {"status": -16}})
            state["power_log"].append((self.headers.get("Apple-Xsync"), req["power"]["action"], time.time()))
            state["power"] = 1 if req["power"]["action"] == "on" else 0
            return self.reply({"power": {}})
        # In standby the data side doesn't answer.
        if state["power"] == 0 and self.path in ("/cgi-bin/rsp-action", "/cgi-bin/diagnostic-action", "/cgi-bin/perform"):
            return self.reply({"status": -6})
        if self.path == "/cgi-bin/acp-get":
            vals = {"syPN": "Test RAID", "syNm": "xserve-raid", "syVs": "1.5.1", "sySN": "QP0000TEST1",
                    "syUT": 123456, "laIP": "192.168.0.111"}
            return self.reply({k: {"data": vals[k]} if k in vals else {"status": -10} for k in req})
        if self.path == "/cgi-bin/rsp-action" and "recalculate-check-data" in req:
            if user != "admin":
                return self.reply({"recalculate-check-data": {"status": -16}})
            return self.reply({"recalculate-check-data": {}})
        if self.path == "/cgi-bin/rsp-action" and "get-page" in req:
            return self.reply({"get-page": page(ctrl, req["get-page"]["page-id"])})
        if self.path == "/cgi-bin/diagnostic-action":
            if "get-temperature" in req:
                return self.reply({"get-temperature": {"temperature": 29}})
            p = req["get-device-properties"]
            name = p["name"]
            out = {"keylock": {"state": "unlocked"},
                   "power-supply": {"id": p.get("id", 1), "state": "okay"},
                   "battery": {"present": True, "charging": ctrl == "top", "charge-percentage": 63 if ctrl == "top" else 57452},
                   "blower": {"present": True, "rpm": 3150}}.get(name, {})
            return self.reply({"get-device-properties": out})
        if self.path == "/cgi-bin/acp-action" and "led" in req:
            if user != "admin":
                return self.reply({"led": {"status": -16}})
            state["service"] = req["led"]["state"]
            return self.reply({"led": {}})
        if self.path == "/cgi-bin/perform":
            r = req["requests"][0]
            m = r["method"]
            if m == "/system/get-system-status":
                out = {"status": {"raid-controller": {"fibre-link-state": "down", "state": "on"},
                                  "enclosure": {"xsync-state": "master" if ctrl == "top" else "companion",
                                                "service-id": state["service"]},
                                  "monitor": {"emu-temperature": "ok", "battery": "bad" if ctrl == "bottom" else "ok"},
                                  "smart": [{"drive-id": i, "state": "drive-tested-ok", "status": 0} for i in range(1, 6)],
                                  "ups": {"battery-in-use": False, "battery-is-low": False, "line-power-is-down": False}}}
            elif m == "/system/get-event-log":
                since = r["inputs"].get("date")
                state["log_requests"].append((ctrl, since))
                out = {"entries": [e for t, e in EVENTS[ctrl] if since is None or t >= since]}
            elif m in ("/raid/array/verify-check-data", "/raid/array/expand", "/raid/delete-broken-raid-member"):
                if user != "admin":
                    return self.reply({"responses": [{"method": m, "status": -16}]})
                inp = r["inputs"]
                if m.endswith("verify-check-data"):
                    state["verify"][ctrl] = 37 if inp["flag"] == 1 else 255
                elif m.endswith("expand"):
                    spares = [i for i in range(1, state["installed"][ctrl] + 1)
                              if i not in state["members"][ctrl] and i not in state["orphans"][ctrl]]
                    state["members"][ctrl] += spares[:inp["count"]]
                else:
                    state["orphans"][ctrl].remove(inp["drive-id"])
                out = {}
            elif m == "/raid/set-prefetch-size":
                if user != "admin":
                    return self.reply({"responses": [{"method": m, "status": -16}]})
                state["prefetch"][ctrl] = r["inputs"]["size"]
                out = {}
            else:
                out = {}
            return self.reply({"responses": [{"method": m, "status": 0, "outputs": out}]})
        return self.reply({"status": -400})

def _events():
    # Upper bay 3: recent read errors. Upper bay 1: an error 3 days ago (outside the window).
    # Lower bay 9 (drive 2): errors, then replaced, so they no longer count.
    now = datetime.datetime.now(datetime.timezone.utc).replace(tzinfo=None, microsecond=0)
    err = "Reported An Error. COMMAND:0x25 ERROR:0x40 STATUS:0x51 LBA:0xD80"
    spec = {"top": [(72 * 60, 1, err), (30, 3, err), (25, 3, err), (20, 3, err), (10, 0, "RAID Set 1 Verify Started")],
            "bottom": [(120, 2, err), (110, 2, "Failed"), (100, 2, "Removed"), (90, 2, "Inserted"), (80, 2, "Online")]}
    out = {}
    for ctrl, rows in spec.items():
        out[ctrl] = []
        for seq, (mins, disk, msg) in enumerate(rows):
            t = now - datetime.timedelta(minutes=mins)
            text = msg if disk == 0 else f"Disk {disk} {msg}"
            out[ctrl].append((t, f"{t:%Y-%m-%d %H:%M:%S},{seq},3,1,{text}"))
    return out

EVENTS = _events()
state["log_requests"] = []

port = int(sys.argv[1]) if len(sys.argv) > 1 else 80
http.server.ThreadingHTTPServer(("127.0.0.1", port), H).serve_forever()
