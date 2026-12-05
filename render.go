package main

import (
	"fmt"
	"strings"
	"time"
)

var color = true

func paint(code, s string) string {
	if !color || s == "" {
		return s
	}
	return "\x1b[" + code + "m" + s + "\x1b[0m"
}

func bold(s string) string  { return paint("1", s) }
func dim(s string) string   { return paint("2", s) }
func green(s string) string { return paint("32", s) }
func amber(s string) string { return paint("33", s) }
func red(s string) string   { return paint("31", s) }

// status colors a state word: good, warning, or bad.
func status(s string) string {
	switch strings.ToLower(s) {
	case "ok", "okay", "online", "up", "on", "drive-tested-ok", "locked", "unlocked", "master":
		return green(s)
	case "degraded", "predictive-failure", "charging", "rebuilding":
		return amber(s)
	case "spare":
		return s
	case "", "-":
		return dim("-")
	}
	return red(s)
}

func cToF(c int64) string {
	if c < 0 || c > 150 {
		return "-"
	}
	return fmt.Sprintf("%d°C/%d°F", c, c*9/5+32)
}

func render(s *Snapshot, addr string, notice string) string {
	var b strings.Builder
	w := func(format string, a ...any) { fmt.Fprintf(&b, format+"\n", a...) }

	w("%s  %s  %s", bold("Xserve RAID"), s.Name, dim(addr))
	w("Firmware %s  Serial %s  Uptime %s  Ambient %s  Drive lock %s",
		orDash(s.Version), orDash(s.Serial), uptime(s.Uptime), cToF(s.AmbientC), status(s.KeyLock))
	identify := "-"
	if s.Controllers[0] != nil && s.Controllers[0].ServiceID != "" {
		identify = s.Controllers[0].ServiceID
	}
	w("Power supplies: left %s  right %s  Identify light %s", status(s.PowerSupply[0]), status(s.PowerSupply[1]), identify)
	w("")

	for i, rc := range s.Controllers {
		if rc == nil {
			continue
		}
		side := []string{"Top controller (slots 1-7)", "Bottom controller (slots 8-14)"}[i]
		w("%s  %s", bold(side), status(rc.State))
		w("  Firmware %s  Cache %d MB  Write cache %s  Prefetch %s  CPU %s",
			orDash(rc.Firmware), rc.MemoryMB, onOff(rc.WriteCache), stripes(rc.Prefetch), cToF(rc.CPUTempC))
		w("  FC link %s  %s %s  WWPN %s  Link failures %d  CRC errors %d",
			status(rc.FCLink), orDash(rc.FCSpeed), orDash(rc.FCTopology), orDash(rc.WWPN), max(rc.LinkFails, 0), max(rc.CRCErrors, 0))
		w("  Battery %s  Blower %s", battery(rc), rpm(rc.BlowerRPM))
		if bad := badMonitors(rc.Monitor); bad != "" {
			w("  Monitor: %s", red(bad))
		}

		if len(rc.Arrays) == 0 {
			w("  %s", dim("No arrays"))
		}
		for _, a := range rc.Arrays {
			op := ""
			if a.Operation != "" {
				op = amber(fmt.Sprintf("  %s %d%%", a.Operation, a.Progress))
			}
			w("  Array %d: RAID %s  %s  %.0f GB  slots %s%s",
				a.ID, a.Level, status(a.Status), a.SizeGB, slotList(a.Members, i), op)
		}

		w("  %s", dim(fmt.Sprintf("%-5s %-22s %-8s %9s %6s %6s  %-8s %s", "Slot", "Drive", "FW", "Size", "Bad", "Remap", "State", "SMART")))
		for id := 1; id <= 7; id++ {
			sl := rc.Slots[id]
			n := id + i*7
			if sl == nil || sl.Model == "" {
				w("  %-5d %s", n, dim("empty"))
				continue
			}
			state := "spare"
			switch {
			case sl.Rebuild:
				state = "rebuilding"
			case !sl.Online:
				state = "offline"
			case sl.Member:
				state = "online"
			}
			w("  %-5d %-22s %-8s %6.0f GB %6d %6d  %-8s %s",
				n, trunc(sl.Model, 22), trunc(sl.Firmware, 8), sl.SizeGB, max(sl.BadBlocks, 0), max(sl.Remapped, 0),
				padStatus(state, 8), status(smart(sl.Smart)))
		}
		w("")
	}

	for _, e := range s.Errors {
		w("%s %s", red("!"), e)
	}
	if notice != "" {
		w("%s", amber(notice))
	}
	w("%s", dim(fmt.Sprintf("Updated %s", s.Time.Format("15:04:05"))))
	return b.String()
}

func renderLog(evs []Event, err error) string {
	var b strings.Builder
	fmt.Fprintln(&b, bold("Event log")+dim("  (times local; newest first)"))
	if err != nil {
		fmt.Fprintln(&b, red(err.Error()))
	}
	for _, e := range evs {
		line := fmt.Sprintf("%s  %-6s %s", e.Time.Local().Format("2006-01-02 15:04:05"), e.Controller, e.Message)
		switch {
		case e.Priority <= 2:
			line = red(line)
		case e.Priority <= 4:
			line = amber(line)
		}
		fmt.Fprintln(&b, line)
	}
	return b.String()
}

func orDash(s string) string {
	if s == "" {
		return "-"
	}
	return s
}

func onOff(b bool) string {
	if b {
		return green("on")
	}
	return amber("off")
}

func stripes(n int64) string {
	if n <= 0 {
		return "-"
	}
	return fmt.Sprintf("%d stripe(s)", n)
}

func rpm(n int64) string {
	if n <= 0 {
		return "-"
	}
	return fmt.Sprintf("%d rpm", n)
}

func battery(rc *Controller) string {
	if !rc.BatteryPresent {
		return dim("not installed")
	}
	s := fmt.Sprintf("%d%%", rc.BatteryPct)
	if rc.BatteryCharging {
		return amber(s + " charging")
	}
	if rc.BatteryPct < 50 {
		return red(s)
	}
	return green(s)
}

func smart(s string) string {
	switch s {
	case "drive-tested-ok":
		return "ok"
	case "slot-is-empty", "":
		return "-"
	}
	return s
}

func badMonitors(m map[string]string) string {
	var bad []string
	for k, v := range m {
		if v != "ok" {
			bad = append(bad, k+"="+v)
		}
	}
	return strings.Join(bad, " ")
}

// slotList shows array members as front-panel slot numbers (1-14).
func slotList(ids []int64, ctrl int) string {
	parts := make([]string, len(ids))
	for i, id := range ids {
		parts[i] = fmt.Sprint(id + int64(ctrl*7))
	}
	return strings.Join(parts, ",")
}

func uptime(sec int64) string {
	if sec <= 0 {
		return "-"
	}
	return (time.Duration(sec) * time.Second).Truncate(time.Minute).String()
}

func trunc(s string, n int) string {
	s = strings.TrimSpace(s)
	if len(s) > n {
		return s[:n]
	}
	return s
}

// padStatus pads before coloring so escape codes don't break alignment.
func padStatus(s string, n int) string {
	return status(s) + strings.Repeat(" ", max(n-len(s), 0))
}
