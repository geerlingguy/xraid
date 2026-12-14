package main

import (
	"fmt"
	"regexp"
	"sort"
	"strconv"
	"time"
)

type Snapshot struct {
	Time        time.Time
	Standby     bool
	Name        string
	Version     string
	Serial      string
	Uptime      int64
	IP          string
	AmbientC    int64
	KeyLock     string
	PowerSupply [2]string
	Controllers [2]*Controller
	Errors      []string
}

type Controller struct {
	Target          string
	Firmware        string
	Model           string
	Serial          string
	MemoryMB        int64
	WriteCache      bool
	AutoRebuild     bool
	Prefetch        int64 // stripes
	CacheHit        int64
	AmbientC        int64
	State           string
	ServiceID       string
	FCLink          string
	FCSpeed         string
	FCTopology      string
	WWPN            string
	LinkFails       int64
	CRCErrors       int64
	BatteryPct      int64
	BatteryCharging bool
	BatteryPresent  bool
	BatteryFailed   bool
	BlowerRPM       int64
	Monitor         map[string]string
	Arrays          []Array
	Slots           [8]*Slot // index 1-7
}

type Array struct {
	ID        int64
	Level     string
	Status    string
	SizeGB    float64
	Members   []int64
	Operation string
	Progress  int64
}

type Slot struct {
	ID        int64
	Model     string
	Firmware  string
	SizeGB    float64
	BadBlocks int64
	Remapped  int64
	Online    bool
	Member    bool
	Rebuild   bool
	Smart     string
	Orphan    bool
	Errors    int // serious disk errors logged in the last day
}

func sectorsToGB(s int64) float64 { return float64(s) * 512 / 1e9 }

// Poll gathers everything for one dashboard refresh. Pass the same EventLogCache
// between polls to fetch only new log entries; nil fetches the whole log.
func Poll(c *Client, ec *EventLogCache) *Snapshot {
	if ec == nil {
		ec = &EventLogCache{}
	}
	s := &Snapshot{Time: time.Now(), AmbientC: -1}
	fail := func(what string, err error) {
		if err != nil {
			s.Errors = append(s.Errors, fmt.Sprintf("%s: %v", what, err))
		}
	}

	props, err := c.Properties("", "syPN", "syNm", "syVs", "sySN", "syUT", "laIP")
	if err != nil {
		// Without the basics (usually a bad password), skip the rest.
		fail("properties", err)
		return s
	}
	s.Name = fmt.Sprint(firstOf(props, "syPN", "syNm"))
	s.Version = fmt.Sprint(firstOf(props, "syVs"))
	s.Serial = fmt.Sprint(firstOf(props, "sySN"))
	s.IP = fmt.Sprint(firstOf(props, "laIP"))
	if u, ok := props["syUT"].(int64); ok {
		s.Uptime = u
	}

	// In standby only the management side answers; skip the rest.
	if on, err := c.PowerState(); err == nil && !on {
		s.Standby = true
		return s
	}

	if t, err := c.Temperature(Top, "ambient"); err == nil {
		s.AmbientC = t
	} else {
		fail("ambient temperature", err)
	}

	if d, err := c.Device(Top, "keylock", 0); err == nil {
		s.KeyLock = str(d, "state")
	} else {
		fail("keylock", err)
	}
	for i := 1; i <= 2; i++ {
		if d, err := c.Device(Top, "power-supply", i); err == nil {
			s.PowerSupply[i-1] = str(d, "state")
		} else {
			fail(fmt.Sprintf("power supply %d", i), err)
		}
	}

	for i, target := range []string{Top, Bottom} {
		s.Controllers[i] = pollController(c, target, fail)
		if err := ec.update(c, target); err != nil {
			fail(target+" event log", err)
		}
		ec.markErrors(s.Controllers[i], s.Time)
	}
	if s.Serial == "" && s.Controllers[0] != nil {
		s.Serial = s.Controllers[0].Serial
	}
	return s
}

func pollController(c *Client, target string, fail func(string, error)) *Controller {
	rc := &Controller{Target: target, Monitor: map[string]string{}, AmbientC: -1}
	label := func(what string) string { return target + " " + what }

	if p, err := c.Page(target, 0); err == nil {
		rc.Firmware = str(p, "firmware-version")
		rc.Model = str(p, "model-name")
		rc.Serial = str(p, "serial-number")
		rc.MemoryMB = num(p, "memory-size")
		rc.WriteCache = truthy(p, "write-buffer-enabled")
		rc.AutoRebuild = truthy(p, "auto-rebuild-enabled")
		if e := num(p, "prefetch-size"); e >= 0 {
			rc.Prefetch = 1 << e
		}
		rc.CacheHit = num(p, "cache-hit-ratio")
		rc.WWPN = str(p, "fibre-channel-mac-address")
		rc.LinkFails = num(p, "link-failure-count")
		rc.CRCErrors = num(p, "invalid-crc-count")
		if hi := list(p["host-interfaces"]); len(hi) > 0 {
			h, _ := hi[0].(map[string]any)
			rc.FCSpeed = str(h, "actual-speed")
			rc.FCTopology = str(h, "actual-topology")
		}
	} else {
		fail(label("page 0"), err)
	}

	if p, err := c.Page(target, 1); err == nil {
		for _, a := range list(p["arrays"]) {
			rc.Arrays = append(rc.Arrays, parseArray(a))
		}
		for _, sl := range list(p["slots"]) {
			m, _ := sl.(map[string]any)
			id := nativeSlot(num(m, "id"))
			if id == 0 {
				continue
			}
			st := dict(m, "status")
			slot := rc.slot(id)
			slot.Online = truthy(st, "online")
			slot.Member = truthy(st, "array-member")
			slot.Rebuild = truthy(st, "rebuilding")
		}
	} else {
		fail(label("page 1"), err)
	}

	if p, err := c.Page(target, 16); err == nil {
		for _, sl := range list(p["slots"]) {
			m, _ := sl.(map[string]any)
			id := nativeSlot(num(m, "id"))
			if id == 0 {
				continue
			}
			slot := rc.slot(id)
			slot.Model = str(m, "disk-vendor-id")
			slot.Firmware = str(m, "disk-firmware-version")
			slot.SizeGB = sectorsToGB(num(m, "disk-sector-capacity"))
			slot.BadBlocks = num(m, "disk-bad-block-count")
			slot.Remapped = num(m, "disk-remap-count")
		}
	} else {
		fail(label("page 16"), err)
	}

	// Like RAID Admin, only check for orphans when a drive isn't in an array.
	if rc.hasUnassigned() {
		if p, err := c.Page(target, 32); err == nil {
			for _, sl := range list(p["slots"]) {
				m, _ := sl.(map[string]any)
				if id := nativeSlot(num(m, "id")); id != 0 && num(m, "reason") > 0 && rc.Slots[id] != nil {
					rc.Slots[id].Orphan = true
				}
			}
		} else {
			fail(label("page 32"), err)
		}
	}

	if st, err := c.SystemStatus(target); err == nil {
		r := dict(st, "raid-controller")
		rc.FCLink = str(r, "fibre-link-state")
		rc.State = str(r, "state")
		rc.ServiceID = str(dict(st, "enclosure"), "service-id")
		for k, v := range dict(st, "monitor") {
			rc.Monitor[k] = fmt.Sprint(v)
		}
		for _, sm := range list(st["smart"]) {
			m, _ := sm.(map[string]any)
			id := nativeSlot(num(m, "drive-id"))
			if id != 0 && rc.Slots[id] != nil {
				rc.Slots[id].Smart = str(m, "state")
			}
		}
	} else {
		fail(label("system status"), err)
	}

	if d, err := c.Device(target, "battery", 0); err == nil {
		rc.BatteryPresent = truthy(d, "present")
		rc.BatteryCharging = truthy(d, "charging")
		rc.BatteryPct = num(d, "charge-percentage")
		// A failed battery reports junk percentages; the monitor flag is authoritative.
		rc.BatteryFailed = rc.Monitor["battery"] == "bad" || rc.BatteryPct < 0 || rc.BatteryPct > 100
	} else {
		fail(label("battery"), err)
	}
	if t, err := c.Temperature(target, "ambient"); err == nil {
		rc.AmbientC = t
	} else {
		fail(label("ambient temperature"), err)
	}
	if d, err := c.Device(target, "blower", 0); err == nil {
		rc.BlowerRPM = num(d, "rpm")
	} else {
		fail(label("blower"), err)
	}
	return rc
}

func (rc *Controller) hasUnassigned() bool {
	for _, sl := range rc.Slots {
		if sl != nil && sl.Model != "" && !sl.Member {
			return true
		}
	}
	return false
}

// Spares are installed drives outside any array that aren't orphaned.
func (rc *Controller) Spares() []int64 {
	var ids []int64
	for id, sl := range rc.Slots {
		if sl != nil && sl.Model != "" && sl.Online && !sl.Member && !sl.Orphan {
			ids = append(ids, int64(id))
		}
	}
	return ids
}

func (rc *Controller) Orphans() []int64 {
	var ids []int64
	for id, sl := range rc.Slots {
		if sl != nil && sl.Model != "" && sl.Orphan {
			ids = append(ids, int64(id))
		}
	}
	return ids
}

func (rc *Controller) slot(id int64) *Slot {
	if rc.Slots[id] == nil {
		rc.Slots[id] = &Slot{ID: id}
	}
	return rc.Slots[id]
}

func parseArray(v any) Array {
	m, _ := v.(map[string]any)
	a := Array{
		ID:       num(m, "id"),
		Level:    str(m, "raid-level"),
		Status:   str(m, "raid-status"),
		SizeGB:   sectorsToGB(num(m, "sector-capacity")),
		Progress: -1,
	}
	for _, mem := range list(m["members"]) {
		mm, _ := mem.(map[string]any)
		if id := nativeSlot(num(mm, "slot-id")); id != 0 {
			a.Members = append(a.Members, id)
		}
	}
	sort.Slice(a.Members, func(i, j int) bool { return a.Members[i] < a.Members[j] })
	prog := dict(m, "progress")
	for _, op := range []string{"initialize", "add-member", "verify", "expand", "background-read-write"} {
		if p := num(prog, op); p >= 0 && p <= 100 {
			a.Operation, a.Progress = op, p
			break
		}
	}
	return a
}

func firstOf(m map[string]any, keys ...string) any {
	for _, k := range keys {
		if v, ok := m[k]; ok && v != "" {
			return v
		}
	}
	return ""
}

// nativeSlot maps a slot ID to 1-7 within its controller (0 if invalid).
func nativeSlot(id int64) int64 {
	if id > 7 && id <= 14 {
		id -= 7
	}
	if id < 1 || id > 7 {
		return 0
	}
	return id
}

// EventLogCache keeps controller log entries between polls.
type EventLogCache struct {
	events map[string][]Event // by controller target
}

func (ec *EventLogCache) update(c *Client, target string) error {
	if ec.events == nil {
		ec.events = map[string][]Event{}
	}
	old := ec.events[target]
	var since time.Time
	seen := map[string]bool{}
	for _, e := range old {
		since = e.Time
		seen[e.key()] = true
	}
	evs, err := c.EventLogSince(target, since)
	if err != nil {
		return err
	}
	sort.SliceStable(evs, func(i, j int) bool { return evs[i].Time.Before(evs[j].Time) })
	for _, e := range evs {
		if !seen[e.key()] {
			old = append(old, e)
		}
	}
	// A week is plenty for the 24-hour error window.
	cutoff := time.Now().Add(-7 * 24 * time.Hour)
	for len(old) > 0 && old[0].Time.Before(cutoff) {
		old = old[1:]
	}
	ec.events[target] = old
	return nil
}

var diskEvent = regexp.MustCompile(`^Disk (\d+) (Reported An Error|Failed|SMART Failure|Temperature Problem|Inserted|Removed)`)

// markErrors counts each drive's serious errors from the last day,
// ignoring any from before the drive was last inserted.
func (ec *EventLogCache) markErrors(rc *Controller, now time.Time) {
	if rc == nil {
		return
	}
	window := now.Add(-24 * time.Hour)
	for _, e := range ec.events[rc.Target] {
		m := diskEvent.FindStringSubmatch(e.Message)
		if m == nil {
			continue
		}
		id, _ := strconv.ParseInt(m[1], 10, 64)
		sl := rc.Slots[nativeSlot(id)]
		if nativeSlot(id) == 0 || sl == nil {
			continue
		}
		switch {
		case m[2] == "Inserted" || m[2] == "Removed":
			sl.Errors = 0
		case e.Time.After(window):
			sl.Errors++
		}
	}
}
