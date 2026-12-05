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
	color = !*noColor && os.Getenv("NO_COLOR") == ""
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
		fmt.Print(render(s, addr, ""))
		exitFor(s)
	case *events:
		evs, err := allEvents(c)
		fmt.Print(renderLog(evs, err))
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

	results := make(chan *Snapshot)
	polling := false
	poll := func() {
		if !polling {
			polling = true
			go func() { results <- Poll(c) }()
		}
	}
	ticker := time.NewTicker(interval)
	defer ticker.Stop()

	var snap *Snapshot
	var evs []Event
	var evErr error
	showLog := false
	notice := ""
	help := dim("q quit  r refresh  l event log")
	if admin != nil {
		help += dim("  i identify light  p cycle prefetch")
	}

	draw := func() {
		var body string
		switch {
		case showLog:
			body = renderLog(evs, evErr)
		case snap == nil:
			body = "Connecting to " + addr + "…\n"
		default:
			body = render(snap, addr, notice)
		}
		// Clear each line's leftovers from a longer previous frame.
		out := strings.ReplaceAll(body+"\n"+help, "\n", "\x1b[K\n")
		fmt.Print("\x1b[H" + out + "\x1b[J")
	}

	poll()
	draw()
	for {
		select {
		case <-sig:
			return nil
		case snap = <-results:
			polling = false
			draw()
		case <-ticker.C:
			poll()
		case k, ok := <-keys:
			if !ok {
				return nil
			}
			notice = ""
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
			case 'i':
				notice = toggleIdentify(admin, snap)
				poll()
			case 'p':
				notice = cyclePrefetch(admin, snap)
				poll()
			}
			draw()
		}
	}
}

func toggleIdentify(admin *Client, s *Snapshot) string {
	if admin == nil {
		return "Restart with -admin-password to change settings."
	}
	on := s == nil || s.Controllers[0] == nil || s.Controllers[0].ServiceID != "on"
	if err := admin.SetServiceLight(on); err != nil {
		return "Identify light: " + err.Error()
	}
	return fmt.Sprintf("Identify light turned %s.", map[bool]string{true: "on", false: "off"}[on])
}

// cyclePrefetch moves both controllers to the next of 1, 8, 128 stripes.
func cyclePrefetch(admin *Client, s *Snapshot) string {
	if admin == nil {
		return "Restart with -admin-password to change settings."
	}
	if s == nil || s.Controllers[0] == nil {
		return "No status yet."
	}
	next := map[int64]int{1: 8, 8: 128, 128: 1}[s.Controllers[0].Prefetch]
	if next == 0 {
		next = 8
	}
	for _, t := range []string{Top, Bottom} {
		if err := admin.SetPrefetch(t, next); err != nil {
			return "Prefetch: " + err.Error()
		}
	}
	return fmt.Sprintf("Prefetch set to %d stripe(s) on both controllers.", next)
}

// rawTerminal turns off line buffering and echo using stty (Linux and macOS).
func rawTerminal() (func(), error) {
	stty := func(args ...string) (string, error) {
		cmd := exec.Command("stty", args...)
		cmd.Stdin = os.Stdin
		out, err := cmd.Output()
		return strings.TrimSpace(string(out)), err
	}
	saved, err := stty("-g")
	if err != nil {
		return nil, fmt.Errorf("not a terminal (use -once or -json): %w", err)
	}
	if _, err := stty("-icanon", "-echo", "min", "1"); err != nil {
		return nil, err
	}
	return func() { stty(saved) }, nil
}
