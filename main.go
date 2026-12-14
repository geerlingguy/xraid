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
	if *dump {
		Dump = os.Stderr
	}
	c := NewClient(addr, *user, *password)

	switch {
	case *jsonOut:
		s := Poll(c)
		enc := json.NewEncoder(os.Stdout)
		enc.SetIndent("", "  ")
		enc.Encode(s)
		exitFor(s)
	case *once:
		s := Poll(c)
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

const prefetchHelp = `Read prefetch: how far ahead each controller reads into its cache.
  1  1 stripe     small random reads (databases, many small files)
  2  8 stripes    general use (default)
  3  128 stripes  large sequential reads (video, disk images, backups)
  Esc  cancel`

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
	polling, repoll := false, false
	poll := func() {
		if polling {
			// Refresh again once the poll in flight finishes.
			repoll = true
			return
		}
		polling = true
		go func() { results <- Poll(c) }()
	}

	type result struct {
		notice string
		apply  func(*Snapshot)
	}
	actions := make(chan result)
	busy := false
	var quietUntil time.Time
	act := func(pending string, fn func() result) string {
		busy = true
		go func() { actions <- fn() }()
		return amber(pending)
	}

	ticker := time.NewTicker(interval)
	defer ticker.Stop()

	var snap *Snapshot
	var evs []Event
	var evErr error
	cols := termWidth()
	showLog, menu := false, false
	notice := ""
	help := "q quit  r refresh  l event log"
	if admin != nil {
		help += "  i identify light  p prefetch"
	}

	var frame []string
	draw := func() {
		var body string
		switch {
		case showLog:
			body = renderLog(evs, evErr, cols)
		case snap == nil:
			body = "Connecting to " + addr + "…\n"
		default:
			n := notice
			if menu {
				n = prefetchMenu(snap)
			}
			body = render(snap, addr, cols, n)
		}
		frame = paintFrame(strings.Split(body+dim(help), "\n"), frame)
	}

	poll()
	draw()
	for {
		select {
		case <-sig:
			return nil
		case <-winch:
			cols = termWidth()
			// Wrapped lines may have moved; repaint everything.
			frame = nil
			fmt.Print("\x1b[2J")
		case snap = <-results:
			polling = false
			if repoll {
				repoll = false
				poll()
			}
		case r := <-actions:
			busy = false
			notice = r.notice
			// Show the change now, and swallow key repeat from a held key.
			if r.apply != nil && snap != nil {
				r.apply(snap)
			}
			quietUntil = time.Now().Add(time.Second)
			poll()
		case <-ticker.C:
			poll()
		case k, ok := <-keys:
			if !ok {
				return nil
			}
			if menu {
				menu = false
				if n, ok := map[byte]int{'1': 1, '2': 8, '3': 128}[k]; ok {
					notice = act(fmt.Sprintf("Setting prefetch to %s…", stripes(int64(n))), func() result {
						if err := setPrefetch(admin, n); err != nil {
							return result{notice: red("Prefetch: " + err.Error())}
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
			case 'i', 'p':
				switch {
				case admin == nil:
					notice = amber("Restart with -admin-password to change settings.")
				case busy || time.Now().Before(quietUntil):
					// Ignore key repeat during and just after a change.
				case snap == nil || snap.Controllers[0] == nil:
					notice = amber("Waiting for status…")
				case k == 'p':
					menu, notice = true, ""
				default:
					on := snap.Controllers[0].ServiceID != "on"
					word := map[bool]string{true: "on", false: "off"}[on]
					notice = act("Turning identify light "+word+"…", func() result {
						if err := admin.SetServiceLight(on); err != nil {
							return result{notice: red("Identify light: " + err.Error())}
						}
						return result{green("Identify light turned " + word + "."), func(s *Snapshot) {
							if s.Controllers[0] != nil {
								s.Controllers[0].ServiceID = word
							}
						}}
					})
				}
			}
		}
		draw()
	}
}

func prefetchMenu(s *Snapshot) string {
	cur := ""
	if s.Controllers[0] != nil {
		cur = "  (now " + stripes(s.Controllers[0].Prefetch) + ")"
	}
	return bold(strings.Replace(prefetchHelp, "cache.", "cache."+cur, 1))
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

func termWidth() int {
	var rows, cols int
	if out, err := stty("size"); err == nil {
		fmt.Sscan(out, &rows, &cols)
	}
	if cols <= 0 {
		return 80
	}
	return cols
}

func isTerminal() bool {
	fi, err := os.Stdout.Stat()
	return err == nil && fi.Mode()&os.ModeCharDevice != 0
}
