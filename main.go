package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"sort"
	"strings"
	"syscall"
	"time"
)

var version = "dev"

func main() {
	user := flag.String("user", "guest", "monitoring user (guest) or admin")
	password := flag.String("password", "public", "password for -user")
	adminPassword := flag.String("admin-password", "", "management password; enables i and p keys")
	interval := flag.Duration("interval", 10*time.Second, "refresh interval")
	once := flag.Bool("once", false, "print status once and exit")
	jsonOut := flag.Bool("json", false, "print status as JSON once and exit")
	events := flag.Bool("events", false, "print the event log once and exit")
	dump := flag.Bool("dump", false, "print raw controller responses to stderr")
	clearAlarm := flag.Bool("clear-alarm", false, "silence the alarm and clear error status, then exit")
	noColor := flag.Bool("no-color", false, "disable colors")
	showVersion := flag.Bool("version", false, "print version")
	flag.Usage = func() {
		fmt.Fprintf(os.Stderr, "Usage: xraid [flags] <controller-ip>\n\nMonitor an Apple Xserve RAID over its management Ethernet port.\n\n")
		flag.PrintDefaults()
	}
	flag.Parse()

	if *showVersion {
		fmt.Println("xraid", version)
		return
	}
	if flag.NArg() < 1 {
		flag.Usage()
		os.Exit(2)
	}
	addr := flag.Arg(0)
	// Allow flags after the address too.
	flag.CommandLine.Parse(flag.Args()[1:])
	if flag.NArg() > 0 {
		flag.Usage()
		os.Exit(2)
	}
	color = !*noColor && os.Getenv("NO_COLOR") == "" && isTerminal()
	canManage = *adminPassword != ""
	if *dump {
		Dump = os.Stderr
	}
	c := NewClient(addr, *user, *password)

	switch {
	case *clearAlarm:
		cl := c
		if *adminPassword != "" {
			cl = NewClient(addr, "admin", *adminPassword)
		}
		for _, t := range []string{Top, Bottom} {
			if err := cl.ResetMonitor(t); err != nil {
				fmt.Fprintln(os.Stderr, "clear alarm:", err)
				os.Exit(1)
			}
		}
		fmt.Println("Alarm cleared.")
	case *jsonOut:
		s := Poll(c, nil)
		enc := json.NewEncoder(os.Stdout)
		enc.SetIndent("", "  ")
		enc.Encode(s)
		exitFor(s)
	case *once:
		s := Poll(c, nil)
		fmt.Print(render(s, addr, termWidth(), ""))
		exitFor(s)
	case *events:
		evs, err := allEvents(c)
		fmt.Print(renderLog(evs, err, termWidth()))
		if err != nil {
			os.Exit(1)
		}
	default:
		var admin *Client
		if *adminPassword != "" {
			admin = NewClient(addr, "admin", *adminPassword)
		}
		if err := runTUI(c, admin, addr, *interval); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
	}
}

func exitFor(s *Snapshot) {
	if len(s.Errors) > 0 {
		os.Exit(1)
	}
}

// allEvents merges both controllers' logs, newest first.
func allEvents(c *Client) ([]Event, error) {
	var all []Event
	var errs []string
	for _, t := range []string{Top, Bottom} {
		evs, err := c.EventLog(t)
		if err != nil {
			errs = append(errs, t+": "+err.Error())
		}
		all = append(all, evs...)
	}
	sort.Slice(all, func(i, j int) bool { return all[i].Time.After(all[j].Time) })
	if len(errs) > 0 {
		return all, fmt.Errorf("%s", strings.Join(errs, "; "))
	}
	return all, nil
}

func runTUI(c, admin *Client, addr string, interval time.Duration) error {
	restore, err := rawTerminal()
	if err != nil {
		return err
	}
	fmt.Print("\x1b[?1049h\x1b[?25l") // alternate screen, hide cursor
	defer func() {
		fmt.Print("\x1b[?25h\x1b[?1049l")
		restore()
	}()

	keys := make(chan byte)
	go func() {
		b := make([]byte, 1)
		for {
			if n, err := os.Stdin.Read(b); err != nil || n == 0 {
				close(keys)
				return
			}
			keys <- b[0]
		}
	}()
	sig := make(chan os.Signal, 1)
	signal.Notify(sig, os.Interrupt, syscall.SIGTERM)
	winch := make(chan os.Signal, 1)
	signal.Notify(winch, syscall.SIGWINCH)

	results := make(chan *Snapshot)
	events := &EventLogCache{}
	polling, repoll := false, false
	poll := func() {
		if polling {
			// Refresh again once the poll in flight finishes.
			repoll = true
			return
		}
		polling = true
		go func() { results <- Poll(c, events) }()
	}

	ui := &tui{admin: admin, mon: c}
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	clock := time.NewTicker(time.Second)
	defer clock.Stop()

	var evs []Event
	var evErr error
	rows, cols := termSize()
	showLog := false
	help := "q quit  r refresh  l log  h help  c silence"
	if admin != nil {
		help += "  i identify  p prefetch  a arrays  o power"
	}

	var frame []string
	draw := func() {
		var body string
		switch {
		case showLog:
			body = renderLog(evs, evErr, cols)
		case ui.snap == nil:
			body = "Connecting to " + addr + "…\n"
		default:
			body = render(ui.snap, addr, cols, "")
		}
		// Keep the menu or message and key help on screen; trim the body to fit above them.
		var footer []string
		switch {
		case ui.menu != nil && !showLog:
			footer = ui.menu.render(cols)
		case ui.notice != "":
			footer = []string{ui.notice}
		}
		keyLine := help
		if width(keyLine) > cols {
			keyLine = compactHelp(help)
		}
		footer = append(footer, dim(keyLine))
		lines := strings.Split(strings.TrimRight(body, "\n"), "\n")
		lines = lines[:min(len(lines), max(rows-len(footer), 0))]
		frame = paintFrame(append(lines, footer...), frame)
	}

	poll()
	draw()
	for {
		select {
		case <-sig:
			return nil
		case <-winch:
			rows, cols = termSize()
			// Wrapped lines may have moved; repaint everything.
			frame = nil
			fmt.Print("\x1b[2J")
		case snap := <-results:
			ui.snap = snap
			polling = false
			if repoll {
				repoll = false
				poll()
			}
		case r := <-ui.actions:
			ui.busy = false
			ui.setNotice(r.notice)
			// Show the change now, and swallow key repeat from a held key.
			if r.apply != nil && ui.snap != nil {
				r.apply(ui.snap)
			}
			ui.quietUntil = time.Now().Add(time.Second)
			poll()
		case <-ticker.C:
			poll()
		case <-clock.C:
			if ui.notice == "" || ui.busy || time.Since(ui.noticeAt) < 5*time.Second {
				continue
			}
			ui.notice = ""
		case k, ok := <-keys:
			if !ok {
				return nil
			}
			if ui.menu != nil {
				ui.menuKey(k)
				break
			}
			switch k {
			case 'q', 'Q', 3:
				return nil
			case 'r':
				poll()
			case 'l':
				showLog = !showLog
				if showLog {
					evs, evErr = allEvents(c)
				}
			case 'c':
				if !ui.busy {
					ui.clearAlarm()
				}
			case 'h', '?':
				showLog = false
				ui.helpMenu()
			case 'i', 'p', 'a':
				if ui.ready() {
					if ui.snap.Standby {
						ui.setNotice(amber("The RAID is in standby; press o to power it on."))
						break
					}
					map[byte]func(){'i': ui.toggleIdentify, 'p': ui.prefetchMenu, 'a': ui.arrayMenu}[k]()
				}
			case 'o':
				if ui.ready() {
					ui.powerMenu()
				}
			}
		}
		draw()
	}
}

// tui holds interactive state shared by the menus and actions.
type tui struct {
	admin      *Client
	mon        *Client
	snap       *Snapshot
	menu       *menu
	notice     string
	noticeAt   time.Time
	busy       bool
	quietUntil time.Time
	actions    chan result
}

type result struct {
	notice string
	apply  func(*Snapshot)
}

func (t *tui) setNotice(s string) { t.notice, t.noticeAt = s, time.Now() }

// ready reports whether a management action can start now.
func (t *tui) ready() bool {
	switch {
	case t.admin == nil:
		t.setNotice(amber("Restart with -admin-password to change settings."))
	case t.busy || time.Now().Before(t.quietUntil):
		// Ignore key repeat during and just after a change.
		return false
	case t.snap == nil || (t.snap.Controllers[0] == nil && !t.snap.Standby):
		t.setNotice(amber("Waiting for status…"))
	default:
		return true
	}
	return false
}

// act runs fn in the background, showing pending until it finishes.
func (t *tui) act(pending string, fn func() result) {
	if t.actions == nil {
		t.actions = make(chan result)
	}
	t.busy = true
	t.setNotice(amber(pending))
	go func() { t.actions <- fn() }()
}

func failed(what string, err error) result { return result{notice: red(what + ": " + err.Error())} }

// menu is a boxed list of choices, optionally ending in a typed confirmation.
type menu struct {
	title     string
	lines     []string
	keys      map[byte]func()
	confirm   string // word to type before onConfirm runs
	typed     string
	onConfirm func()
	anyKey    bool // any key closes it (help)
}

func (m *menu) render(cols int) []string {
	w := min(max(cols, panelWidth), panelWidth*2+2)
	var lines []string
	for _, l := range m.lines {
		lines = append(lines, wrap(l, w-4)...)
	}
	if m.confirm != "" {
		lines = append(lines, "", fmt.Sprintf("Type %s and press Return to continue: %s▏", bold(m.confirm), m.typed))
	}
	right := "Esc cancel"
	if m.anyKey {
		right = "any key closes"
	}
	return box(m.title, dim(right), lines, w)
}

// wrap breaks plain text at word boundaries; colored lines are left alone.
func wrap(s string, w int) []string {
	if width(s) <= w || strings.Contains(s, "\x1b") {
		return []string{s}
	}
	var out []string
	line := ""
	for _, word := range strings.Fields(s) {
		if line != "" && width(line)+1+width(word) > w {
			out = append(out, line)
			line = ""
		}
		if line != "" {
			line += " "
		}
		line += word
	}
	return append(out, line)
}

func (t *tui) menuKey(k byte) {
	m := t.menu
	switch {
	case k == 27:
		t.menu = nil
	case m.confirm != "" && (k == '\r' || k == '\n'):
		t.menu = nil
		if strings.EqualFold(m.typed, m.confirm) {
			m.onConfirm()
		} else {
			t.setNotice(dim("Cancelled."))
		}
	case m.confirm != "" && (k == 127 || k == 8):
		if m.typed != "" {
			m.typed = m.typed[:len(m.typed)-1]
		}
	case m.confirm != "" && k >= ' ' && k < 127:
		m.typed += string(k)
	case m.anyKey:
		t.menu = nil
	case m.confirm == "":
		if f, ok := m.keys[k]; ok {
			t.menu = nil
			f()
		}
	}
}

// clearAlarm resets both controllers' error status, which silences the alarm.
func (t *tui) clearAlarm() {
	cl := t.admin
	if cl == nil {
		cl = t.mon
	}
	t.act("Clearing alarm…", func() result {
		for _, target := range []string{Top, Bottom} {
			if err := cl.ResetMonitor(target); err != nil {
				if e, ok := err.(*ACPError); ok && t.admin == nil && (e.Status == -16 || e.Status == -27 || e.Status == -28) {
					return result{notice: amber("Clearing the alarm needs -admin-password.")}
				}
				return failed("Clear alarm", err)
			}
		}
		return result{notice: green("Alarm cleared. It sounds again if the error comes back.")}
	})
}

func (t *tui) toggleIdentify() {
	on := t.snap.Controllers[0].ServiceID != "on"
	word := map[bool]string{true: "on", false: "off"}[on]
	t.act("Turning identify light "+word+"…", func() result {
		if err := t.admin.SetServiceLight(on); err != nil {
			return failed("Identify light", err)
		}
		return result{green("Identify light turned " + word + "."), func(s *Snapshot) {
			if s.Controllers[0] != nil {
				s.Controllers[0].ServiceID = word
			}
		}}
	})
}

func (t *tui) prefetchMenu() {
	m := &menu{
		title: "Read prefetch",
		lines: []string{
			"How far ahead each controller reads into its cache (now " + stripes(t.snap.Controllers[0].Prefetch) + ").",
			"",
			bold("1") + "  1 stripe     small random reads (databases, many small files)",
			bold("2") + "  8 stripes    general use (default)",
			bold("3") + "  128 stripes  large sequential reads (video, disk images, backups)",
		},
		keys: map[byte]func(){},
	}
	for k, n := range map[byte]int{'1': 1, '2': 8, '3': 128} {
		m.keys[k] = func() {
			t.act(fmt.Sprintf("Setting prefetch to %s…", stripes(int64(n))), func() result {
				if err := setPrefetch(t.admin, n); err != nil {
					return failed("Prefetch", err)
				}
				return result{green(fmt.Sprintf("Prefetch set to %s on both controllers.", stripes(int64(n)))), func(s *Snapshot) {
					for _, rc := range s.Controllers {
						if rc != nil {
							rc.Prefetch = int64(n)
						}
					}
				}}
			})
		}
	}
	t.menu = m
}

func (t *tui) helpMenu() {
	key := func(k, desc string) string { return fmt.Sprintf("  %s  %s", bold(fmt.Sprintf("%-3s", k)), desc) }
	lines := []string{
		bold("Keys"),
		key("r", "refresh now (it also refreshes on its own every -interval)"),
		key("l", "event log from both controllers; press l again to return"),
		key("c", "silence the alarm and clear error status on both controllers"),
		key("h ?", "this help"),
		key("q", "quit"),
		"",
		bold("Management") + dim("  (start xraid with -admin-password to enable)"),
		key("i", "toggle the identify light on the front panel"),
		key("p", "set read prefetch (1, 8 or 128 stripes) on both controllers"),
		key("a", "arrays and drives: parity checks, expansion, orphaned drives"),
		key("o", "power: shut down to standby, or power on from standby"),
		"",
		bold("Drive bays"),
		"  " + green("■") + " online  " + amber("■") + " spare/rebuilding/orphaned  " + red("■") + " errors/offline/SMART  " + grey("■") + " empty",
		"",
		bold("Spares"),
		"Any clean drive outside an array is a hot spare. With auto-rebuild on, the controller rebuilds onto it when an array member fails. To replace a failed drive, swap it; the new drive becomes a spare and the rebuild starts on its own. A drive with RAID data from another array shows as orphaned until you make it available (a menu).",
		"",
		bold("Drive errors"),
		"A drive turns red with an error count when it has logged read errors, timeouts, or failures in the last 24 hours. Errors from before the drive was last inserted don't count. See the event log (l) for details.",
		"",
		bold("Remap"),
		"Remapped block count reported by each drive. A count that keeps rising points to a failing drive.",
		"",
		"Command line: -once prints status, -json prints it as JSON, -events prints the event log, -dump shows raw controller responses.",
	}
	t.menu = &menu{title: "Help", lines: lines, anyKey: true}
}

func (t *tui) powerMenu() {
	if t.snap.Standby {
		t.menu = &menu{
			title: "Power",
			lines: []string{"The RAID is in standby.", "", bold("o") + "  Power on   the drives take a minute or so to spin up"},
			keys: map[byte]func(){'o': func() {
				t.act("Powering on (takes a few seconds)…", func() result {
					if err := t.admin.SetPower(true); err != nil {
						return failed("Power on", err)
					}
					return result{notice: green("Power-on sent. The drives take a minute or so to spin up.")}
				})
			}},
		}
		return
	}
	lines := []string{
		"Shutting down puts the RAID in standby: the arrays go offline to the host, but the management port stays up so you can power it back on here. Unplug both power cords afterward to turn it fully off.",
		"",
		"Eject the RAID's volumes on the host first.",
	}
	for i, rc := range t.snap.Controllers {
		for _, a := range rc.arrays() {
			if a.Operation != "" {
				lines = append(lines, red(fmt.Sprintf("%s array %d is busy (%s %d%%). Shutting down interrupts it.", sides[i], a.ID, a.Operation, a.Progress)))
			}
		}
	}
	lines = append(lines, "", bold("s")+"  Shut down")
	t.menu = &menu{title: "Power", lines: lines, keys: map[byte]func(){'s': func() {
		t.confirm("Shut down the Xserve RAID", []string{"Both controllers go to standby. Hosts lose access to the arrays until it's powered on again."}, func() {
			t.act("Shutting down…", func() result {
				if err := t.admin.SetPower(false); err != nil {
					return failed("Shut down", err)
				}
				return result{notice: green("Shutdown sent. The RAID is going to standby.")}
			})
		})
	}}}
}

// arrays is nil-safe for a controller that didn't answer.
func (rc *Controller) arrays() []Array {
	if rc == nil {
		return nil
	}
	return rc.Arrays
}

// compactHelp shortens the key line to just the keys for narrow terminals.
func compactHelp(help string) string {
	var keys []string
	for _, f := range strings.Split(help, "  ") {
		if k, _, ok := strings.Cut(f, " "); ok && k != "h" {
			keys = append(keys, k)
		}
	}
	return strings.Join(keys, " ") + "   h help"
}

var sides = []string{"Upper", "Lower"}

func (t *tui) arrayMenu() {
	m := &menu{
		title: "Arrays and drives",
		lines: []string{
			"Clean drives outside an array are hot spares automatically: when an array member fails, the controller rebuilds onto a spare (if auto-rebuild is on). To replace a failed drive, swap it; the new drive becomes a spare and the rebuild starts on its own.",
			"",
		},
		keys: map[byte]func(){},
	}
	key := byte('1')
	for i, rc := range t.snap.Controllers {
		if rc == nil {
			continue
		}
		for _, a := range rc.Arrays {
			i, rc, a := i, rc, a
			m.lines = append(m.lines, fmt.Sprintf("%s  %s array %d   RAID %s  %s  %.0f GB  bays %s",
				bold(string(key)), sides[i], a.ID, a.Level, status(a.Status), a.SizeGB, slotList(a.Members, i)))
			m.keys[key] = func() { t.arrayActions(i, rc, a) }
			key++
		}
	}
	okey := byte('a')
	for i, rc := range t.snap.Controllers {
		if rc == nil {
			continue
		}
		for _, id := range rc.Orphans() {
			i, rc, id := i, rc, id
			bay := id + int64(i*7)
			m.lines = append(m.lines, fmt.Sprintf("%s  Make orphaned drive in bay %d available (erases its old RAID data)", bold(string(okey)), bay))
			m.keys[okey] = func() {
				t.confirm(fmt.Sprintf("Make bay %d available", bay), []string{
					fmt.Sprintf("Bay %d holds a drive with RAID data from another array. This erases that RAID information so the drive can be a spare or join an array.", bay),
				}, func() {
					t.act(fmt.Sprintf("Making bay %d available…", bay), func() result {
						if err := t.admin.MakeAvailable(rc.Target, id); err != nil {
							return failed("Make available", err)
						}
						return result{notice: green(fmt.Sprintf("Bay %d is now available as a spare.", bay))}
					})
				})
			}
			okey++
		}
	}
	if key == '1' && okey == 'a' {
		m.lines = append(m.lines, dim("No arrays or orphaned drives."))
	}
	t.menu = m
}

func (t *tui) arrayActions(i int, rc *Controller, a Array) {
	name := fmt.Sprintf("%s array %d", sides[i], a.ID)
	busy := a.Operation != ""
	m := &menu{
		title: name,
		lines: []string{fmt.Sprintf("RAID %s  %s  %.0f GB  bays %s", a.Level, status(a.Status), a.SizeGB, slotList(a.Members, i)), ""},
		keys:  map[byte]func(){},
	}
	if busy {
		m.lines = append(m.lines, amber(fmt.Sprintf("Busy: %s %d%%. Other operations wait until it finishes.", a.Operation, a.Progress)), "")
	}
	if a.Operation == "verify" {
		m.lines = append(m.lines, bold("s")+"  Stop verify")
		m.keys['s'] = func() {
			t.act("Stopping verify…", func() result {
				if err := t.admin.VerifyArray(rc.Target, a.ID, false); err != nil {
					return failed("Stop verify", err)
				}
				return result{notice: green("Verify stopped.")}
			})
		}
	}
	parity := a.Level != "0" && a.Level != "JBOD"
	if !busy && parity {
		m.lines = append(m.lines,
			bold("v")+"  Verify parity     read-only check; results appear in the event log",
			bold("r")+"  Rebuild parity    rewrites parity data; takes hours and can't be stopped")
		m.keys['v'] = func() {
			t.act("Starting verify…", func() result {
				if err := t.admin.VerifyArray(rc.Target, a.ID, true); err != nil {
					return failed("Verify", err)
				}
				return result{notice: green("Verify started; progress shows on the array line.")}
			})
		}
		m.keys['r'] = func() {
			t.confirm("Rebuild parity on "+name, []string{
				"Rewrites all parity data for this array. It takes several hours and can't be stopped once started. Use it when a verify reports parity errors.",
			}, func() {
				t.act("Starting parity rebuild…", func() result {
					if err := t.admin.RebuildParity(rc.Target, a.ID); err != nil {
						return failed("Rebuild parity", err)
					}
					return result{notice: green("Parity rebuild started.")}
				})
			})
		}
	}
	spares := rc.Spares()
	switch {
	case busy:
	case a.Level == "0+1" || a.Level == "JBOD":
		m.lines = append(m.lines, dim("Expand: RAID "+a.Level+" arrays can't be expanded."))
	case a.Status != "online":
		m.lines = append(m.lines, dim("Expand: only possible while the array is online (not degraded)."))
	case len(spares) == 0:
		m.lines = append(m.lines, dim("Expand: no spare drives on this controller. Insert a drive to add one."))
	default:
		m.lines = append(m.lines, fmt.Sprintf("%s  Expand array      add spare drives (bays %s); erases data on them", bold("e"), slotList(spares, i)))
		m.keys['e'] = func() { t.expandMenu(i, rc, a, spares) }
	}
	t.menu = m
}

func (t *tui) expandMenu(i int, rc *Controller, a Array, spares []int64) {
	name := fmt.Sprintf("%s array %d", sides[i], a.ID)
	m := &menu{
		title: "Expand " + name,
		lines: []string{"How many spare drives to add? The controller picks which spares to use.", ""},
		keys:  map[byte]func(){},
	}
	for n := 1; n <= len(spares); n++ {
		n := n
		k := byte('0' + n)
		m.lines = append(m.lines, fmt.Sprintf("%s  Add %d drive%s", bold(string(k)), n, map[bool]string{true: "", false: "s"}[n == 1]))
		m.keys[k] = func() {
			t.confirm(fmt.Sprintf("Expand %s by %d", name, n), []string{
				fmt.Sprintf("Adds %d spare drive(s) to %s. Data on the added drives is erased; the array's existing data is kept. Expansion runs in the background and takes hours. Afterward, check Disk Utility on the host for the added capacity.", n, name),
			}, func() {
				t.act("Starting expansion…", func() result {
					if err := t.admin.ExpandArray(rc.Target, a.ID, n); err != nil {
						return failed("Expand", err)
					}
					return result{notice: green("Expansion started; progress shows on the array line.")}
				})
			})
		}
	}
	t.menu = m
}

// confirm asks the user to type yes before running fn.
func (t *tui) confirm(title string, lines []string, fn func()) {
	t.menu = &menu{title: title, lines: lines, confirm: "yes", onConfirm: fn}
}

// setPrefetch applies the same prefetch to both controllers.
func setPrefetch(admin *Client, n int) error {
	for _, t := range []string{Top, Bottom} {
		if err := admin.SetPrefetch(t, n); err != nil {
			return err
		}
	}
	return nil
}

// paintFrame writes only the lines that differ from prev and returns the new frame.
func paintFrame(lines, prev []string) []string {
	var b strings.Builder
	for i, l := range lines {
		if i < len(prev) && prev[i] == l {
			continue
		}
		fmt.Fprintf(&b, "\x1b[%d;1H%s\x1b[K", i+1, l)
	}
	if len(lines) < len(prev) {
		fmt.Fprintf(&b, "\x1b[%d;1H\x1b[J", len(lines)+1)
	}
	fmt.Print(b.String())
	return lines
}

func stty(args ...string) (string, error) {
	cmd := exec.Command("stty", args...)
	cmd.Stdin = os.Stdin
	out, err := cmd.Output()
	return strings.TrimSpace(string(out)), err
}

// rawTerminal turns off line buffering and echo using stty (Linux and macOS).
func rawTerminal() (func(), error) {
	saved, err := stty("-g")
	if err != nil {
		return nil, fmt.Errorf("not a terminal (use -once or -json): %w", err)
	}
	if _, err := stty("-icanon", "-echo", "min", "1"); err != nil {
		return nil, err
	}
	return func() { stty(saved) }, nil
}

func termSize() (rows, cols int) {
	if out, err := stty("size"); err == nil {
		fmt.Sscan(out, &rows, &cols)
	}
	if rows <= 0 || cols <= 0 {
		return 24, 80
	}
	return rows, cols
}

func termWidth() int {
	_, cols := termSize()
	return cols
}

func isTerminal() bool {
	fi, err := os.Stdout.Stat()
	return err == nil && fi.Mode()&os.ModeCharDevice != 0
}
