package main

import (
	"fmt"
	"regexp"
	"sort"
	"strings"
	"time"
	"unicode/utf8"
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
func grey(s string) string  { return paint("90", s) }

// status colors a state word: good, warning, or bad.
func status(s string) string {
	switch strings.ToLower(s) {
	case "ok", "okay", "online", "up", "on", "drive-tested-ok", "locked", "unlocked", "master":
		return green(s)
	case "degraded", "predictive-failure", "charging", "rebuilding", "spare", "orphaned":
		return amber(s)
	case "", "-":
		return dim("-")
	}
	return red(s)
}

var ansi = regexp.MustCompile(`\x1b\[[0-9;]*m`)

// width is the number of terminal cells s takes up.
func width(s string) int { return utf8.RuneCountInString(ansi.ReplaceAllString(s, "")) }

func pad(s string, w int) string { return s + strings.Repeat(" ", max(w-width(s), 0)) }

// box draws lines inside a rounded border w cells wide.
func box(title, right string, lines []string, w int) []string {
	fill := w - 5 - width(title)
	if right != "" {
		fill -= width(right) + 3
	}
	top := dim("╭─ ") + bold(title) + " " + dim(strings.Repeat("─", max(fill, 1)))
	if right != "" {
		top += " " + right + " " + dim("─")
	}
	out := []string{top + dim("╮")}
	for _, l := range lines {
		out = append(out, dim("│")+" "+pad(l, w-4)+" "+dim("│"))
	}
	return append(out, dim("╰"+strings.Repeat("─", w-2)+"╯"))
}

// beside joins two columns of lines with a gap.
func beside(a, b []string, gap int) []string {
	wa := 0
	for _, l := range a {
		wa = max(wa, width(l))
	}
	var out []string
	for i := 0; i < max(len(a), len(b)); i++ {
		var l, r string
		if i < len(a) {
			l = a[i]
		}
		if i < len(b) {
			r = b[i]
		}
		out = append(out, pad(l, wa+gap)+r)
	}
	return out
}

const panelWidth = 58

func render(s *Snapshot, addr string, termWidth int, notice string) string {
	var out []string
	full := panelWidth
	sideBySide := termWidth >= panelWidth*2+2
	if sideBySide {
		full = panelWidth*2 + 2
	}

	out = append(out, box("Xserve RAID", dim(s.Time.Format("15:04:05")), header(s, addr, full-4), full)...)
	if s.Standby {
		how := "Press o to power it on."
		if !canManage {
			how = "To power it on, restart xraid with -admin-password and press o, or press the power button on the back of the RAID."
		}
		out = append(out, box("Powered off", "", wrap("The RAID is in standby: its drives and arrays are offline, but the management port still answers. "+how, full-4), full)...)
	}
	out = append(out, frontPanel(s)...)

	var panels [2][]string
	for i, rc := range s.Controllers {
		switch {
		case s.Standby:
			panels[i] = standbyLines(i)
		case rc != nil:
			panels[i] = controllerLines(rc, i)
		}
	}
	// Equal heights keep side-by-side panels tidy.
	for len(panels[0]) < len(panels[1]) {
		panels[0] = append(panels[0], "")
	}
	for len(panels[1]) < len(panels[0]) {
		panels[1] = append(panels[1], "")
	}
	for i, rc := range s.Controllers {
		title := []string{"Upper controller", "Lower controller"}[i]
		switch {
		case s.Standby:
			panels[i] = box(title, amber("standby"), panels[i], panelWidth)
		case rc != nil:
			panels[i] = box(title, status(rc.State), panels[i], panelWidth)
		}
	}
	if sideBySide {
		out = append(out, beside(panels[0], panels[1], 2)...)
	} else {
		out = append(out, panels[0]...)
		out = append(out, panels[1]...)
	}

	for _, e := range s.Errors {
		out = append(out, red("! "+trunc(e, max(termWidth-2, 20))))
	}
	if notice != "" {
		out = append(out, notice)
	}
	return strings.Join(out, "\n") + "\n"
}

func header(s *Snapshot, addr string, inner int) []string {
	name := s.Name
	if name == "" || name == "Xserve RAID" {
		name = addr
	} else {
		name += dim("  " + addr)
	}
	identify := "-"
	if s.Controllers[0] != nil && s.Controllers[0].ServiceID != "" {
		identify = s.Controllers[0].ServiceID
		if identify == "on" {
			identify = paint("1;34", "on")
		}
	}
	items := []string{
		bold(name),
		dim("Firmware ") + orDash(s.Version),
		dim("Serial ") + orDash(s.Serial),
		dim("Uptime ") + uptime(s.Uptime),
		dim("Power ") + powerItem(s),
		dim("Ambient ") + temp(s.AmbientC),
		dim("Drive lock ") + status(s.KeyLock),
		dim("Identify ") + identify,
	}
	// Pack items into as few lines as fit.
	var lines []string
	line := ""
	for _, it := range items {
		switch {
		case line == "":
			line = it
		case width(line)+3+width(it) <= inner:
			line += "   " + it
		default:
			lines = append(lines, line)
			line = it
		}
	}
	return append(lines, line)
}

// bayColor picks a drive bay's color from its state.
func bayColor(sl *Slot) func(string) string {
	switch {
	case sl == nil || sl.Model == "":
		return grey
	case !sl.Online || sl.Errors > 0 || (sl.Smart != "" && sl.Smart != "drive-tested-ok"):
		return red
	case sl.Rebuild || sl.Orphan || !sl.Member:
		return amber
	}
	return green
}

// frontPanel draws the 14 drive bays as seen from the front.
func frontPanel(s *Snapshot) []string {
	rows := make([]string, 4)
	for c, rc := range s.Controllers {
		if c == 1 {
			for i := range rows {
				rows[i] += "  "
			}
		}
		for id := 1; id <= 7; id++ {
			var sl *Slot
			if rc != nil {
				sl = rc.Slots[id]
			}
			p := bayColor(sl)
			fill := "▓▓▓"
			if sl == nil || sl.Model == "" {
				fill = "   "
			}
			rows[0] += p("┌───┐")
			rows[1] += p("│") + fmt.Sprintf("%2d ", id+c*7) + p("│")
			rows[2] += p("│" + fill + "│")
			rows[3] += p("└───┘")
		}
	}
	for i := range rows {
		rows[i] = " " + rows[i]
	}
	label := dim(pad("  Upper controller", 38) + "Lower controller")
	legend := "  " + green("■") + " online   " + amber("■") + " spare/rebuilding/orphaned   " + red("■") + " fault   " + grey("■") + " empty"
	return append(rows, label, legend)
}

// canManage is set when xraid has the admin password, for hints.
var canManage bool

// standbyLines is a dimmed placeholder panel for a powered-off RAID.
func standbyLines(i int) []string {
	kv := func(k string) string { return dim(fmt.Sprintf("%-9s -", k)) }
	lines := []string{kv("Firmware"), kv("Ambient"), kv("Cache"), kv("Battery"), kv("FC link"), kv("WWPN"), kv("Spares"),
		"", dim(fmt.Sprintf("%-9s offline", "Arrays")), "",
		dim(fmt.Sprintf("%-4s%-16s%-10s%6s %6s  %s", "Bay", "Drive", "Firmware", "Size", "Remap", "Status"))}
	for id := 1; id <= 7; id++ {
		lines = append(lines, grey(fmt.Sprintf("%-4d-", id+i*7)))
	}
	return lines
}

func controllerLines(rc *Controller, i int) []string {
	kv := func(k, v string) string { return dim(fmt.Sprintf("%-9s", k)) + " " + v }

	fc := status(rc.FCLink)
	if rc.FCSpeed != "" {
		fc += dim(" · " + rc.FCSpeed + " " + rc.FCTopology)
	}
	lines := []string{
		kv("Firmware", orDash(rc.Firmware)) + dim("   Serial ") + orDash(rc.Serial),
		kv("Ambient", temp(rc.AmbientC)) + dim("   Blower ") + rpm(rc.BlowerRPM),
		kv("Cache", fmt.Sprintf("%d MB", rc.MemoryMB)) + dim("  Write ") + onOff(rc.WriteCache) + dim("  Prefetch ") + stripes(rc.Prefetch),
		kv("Battery", battery(rc)),
		kv("FC link", fc),
		kv("WWPN", orDash(rc.WWPN)) + dim(fmt.Sprintf("   Errors %d/%d", max(rc.LinkFails, 0), max(rc.CRCErrors, 0))),
	}
	spares := dim("none")
	if ids := rc.Spares(); len(ids) > 0 {
		spares = "bays " + slotList(ids, i)
	}
	rebuild := map[bool]string{true: green("on"), false: amber("off")}[rc.AutoRebuild]
	lines = append(lines, kv("Spares", spares+dim("   Auto-rebuild ")+rebuild))
	if bad := badMonitors(rc.Monitor); bad != "" {
		lines = append(lines, kv("Alerts", red(bad)))
	}

	lines = append(lines, "")
	if len(rc.Arrays) == 0 {
		lines = append(lines, dim("No arrays"))
	}
	for _, a := range rc.Arrays {
		l := kv(fmt.Sprintf("Array %d", a.ID), fmt.Sprintf("RAID %s  %s  %.0f GB  bays %s", a.Level, status(a.Status), a.SizeGB, slotList(a.Members, i)))
		lines = append(lines, l)
		if a.Operation != "" {
			lines = append(lines, kv("", amber(fmt.Sprintf("%s %d%%", a.Operation, a.Progress))))
		}
	}

	lines = append(lines, "", dim(fmt.Sprintf("%-4s%-16s%-10s%6s %6s  %s", "Bay", "Drive", "Firmware", "Size", "Remap", "Status")))
	for id := 1; id <= 7; id++ {
		sl := rc.Slots[id]
		n := id + i*7
		if sl == nil || sl.Model == "" {
			lines = append(lines, grey(fmt.Sprintf("%-4dempty", n)))
			continue
		}
		remap := fmt.Sprintf("%6d", max(sl.Remapped, 0))
		if sl.Remapped > 0 {
			remap = amber(remap)
		}
		lines = append(lines, fmt.Sprintf("%s%-16s%-10s%3.0f GB %s  %s",
			bayColor(sl)(fmt.Sprintf("%-4d", n)), trunc(model(sl.Model), 15), trunc(sl.Firmware, 9), sl.SizeGB,
			remap, status(slotState(sl))))
	}

	return lines
}

func renderLog(evs []Event, err error, termWidth int) string {
	var lines []string
	if err != nil {
		lines = append(lines, red(err.Error()))
	}
	for _, e := range evs {
		ctrl := map[string]string{Top: "upper", Bottom: "lower"}[e.Controller]
		line := fmt.Sprintf("%s  %-5s  %s", e.Time.Local().Format("2006-01-02 15:04:05"), ctrl, e.Message)
		switch {
		case e.Priority <= 2:
			line = red(line)
		case e.Priority <= 4:
			line = amber(line)
		}
		lines = append(lines, line)
	}
	w := min(max(termWidth, 60), panelWidth*2+2)
	return strings.Join(box("Event log", dim("newest first"), lines, w), "\n") + "\n"
}

// model drops the vendor word when the full name is too long.
func model(s string) string {
	s = strings.TrimSpace(s)
	if f := strings.Fields(s); len(s) > 15 && len(f) > 1 {
		return strings.Join(f[1:], " ")
	}
	return s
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
	return fmt.Sprintf("%d stripe%s", n, map[bool]string{true: "", false: "s"}[n == 1])
}

func rpm(n int64) string {
	if n <= 0 {
		return "-"
	}
	return fmt.Sprintf("%d rpm", n)
}

func temp(c int64) string {
	if c <= 0 || c > 150 {
		return "-"
	}
	return fmt.Sprintf("%d°C/%d°F", c, c*9/5+32)
}

func battery(rc *Controller) string {
	switch {
	case !rc.BatteryPresent:
		return dim("not installed")
	case rc.BatteryFailed:
		return red("failed")
	case rc.BatteryCharging:
		return amber(fmt.Sprintf("%d%% charging", rc.BatteryPct))
	case rc.BatteryPct < 50:
		return red(fmt.Sprintf("%d%%", rc.BatteryPct))
	}
	return green(fmt.Sprintf("%d%%", rc.BatteryPct))
}

// slotState summarizes a drive; a SMART problem takes priority.
func slotState(sl *Slot) string {
	switch {
	case sl.Smart != "" && sl.Smart != "drive-tested-ok" && sl.Smart != "slot-is-empty":
		return sl.Smart
	case !sl.Online:
		return "offline"
	case sl.Errors > 0:
		if sl.Errors > 99 {
			return "99+ errors"
		}
		return fmt.Sprintf("%d error%s", sl.Errors, map[bool]string{true: "", false: "s"}[sl.Errors == 1])
	case sl.Rebuild:
		return "rebuilding"
	case sl.Orphan:
		return "orphaned"
	case !sl.Member:
		return "spare"
	}
	return "online"
}

func badMonitors(m map[string]string) string {
	var bad []string
	for k, v := range m {
		if v != "ok" {
			bad = append(bad, k+"="+v)
		}
	}
	sort.Strings(bad)
	return strings.Join(bad, " ")
}

// slotList shows array members as front-panel bay numbers (1-14).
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
	d := (time.Duration(sec) * time.Second).Truncate(time.Minute).String()
	return strings.TrimSuffix(d, "0s")
}

func trunc(s string, n int) string {
	s = strings.TrimSpace(s)
	if utf8.RuneCountInString(s) > n {
		return string([]rune(s)[:n])
	}
	return s
}

func powerItem(s *Snapshot) string {
	if s.Standby {
		return amber("off (standby)")
	}
	return status(s.PowerSupply[0]) + " " + status(s.PowerSupply[1])
}
