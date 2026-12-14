package main

import (
	"bytes"
	"encoding/base64"
	"fmt"
	"io"
	"net"
	"net/http"
	"strings"
	"time"
)

// Controller targets for the Apple-Xsync header.
const (
	Top    = "top"
	Bottom = "bottom"
)

var cryptKey = [16]byte{0x5b, 0x6f, 0xaf, 0x5d, 0x9d, 0x5b, 0x0e, 0x13, 0x51, 0xf2, 0xda, 0x1d, 0xe7, 0xe8, 0xd6, 0x73}

// obfuscate encodes a password the way RAID Admin sends it in ACP-Password.
func obfuscate(password string) string {
	b := []byte(password)
	for i := range b {
		b[i] ^= cryptKey[i%16] ^ byte(85+i)
	}
	return base64.StdEncoding.EncodeToString(b)
}

// Dump, if set, receives every raw response for debugging.
var Dump io.Writer

// ACPError is a non-zero status returned by a controller.
type ACPError struct {
	Op     string
	Status int64
}

func (e *ACPError) Error() string {
	switch e.Status {
	case -16, -27, -28:
		return fmt.Sprintf("%s: authentication failed (status %d)", e.Op, e.Status)
	}
	return fmt.Sprintf("%s: controller returned status %d", e.Op, e.Status)
}

type Client struct {
	Addr     string // host or host:port
	User     string
	Password string
	http     *http.Client
}

func NewClient(addr, user, password string) *Client {
	if _, _, err := net.SplitHostPort(addr); err != nil {
		addr = net.JoinHostPort(addr, "80")
	}
	return &Client{
		Addr:     addr,
		User:     user,
		Password: password,
		http: &http.Client{
			Timeout: 15 * time.Second,
			// The controllers predate proxies and gzip; talk to them directly.
			Transport: &http.Transport{Proxy: nil, DisableCompression: true, MaxIdleConnsPerHost: 1},
		},
	}
}

// post sends a plist body to path on the given controller ("" = the one we're connected to).
func (c *Client) post(path, target string, body any) (map[string]any, error) {
	var payload []byte
	if body != nil {
		payload = encodePlist(body)
	}
	req, err := http.NewRequest("POST", "http://"+c.Addr+path, bytes.NewReader(payload))
	if err != nil {
		return nil, err
	}
	if host, port, _ := net.SplitHostPort(c.Addr); port == "80" {
		req.Host = host
	}
	// Set keys directly so Go doesn't canonicalize ACP-User to Acp-User.
	req.Header["Content-Type"] = []string{"application/xml"}
	req.Header["User-Agent"] = []string{"Apple-Xserve_RAID_Admin/1.6.0"}
	req.Header["ACP-User"] = []string{c.User}
	req.Header["ACP-Password"] = []string{obfuscate(c.Password)}
	if target != "" {
		req.Header["Apple-Xsync"] = []string{target}
	}

	resp, err := c.http.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("%s: HTTP %s", path, resp.Status)
	}
	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, err
	}
	if Dump != nil {
		fmt.Fprintf(Dump, "=== %s %s\n%s\n", path, target, raw)
	}
	v, err := decodePlist(bytes.NewReader(raw))
	if err != nil {
		return nil, fmt.Errorf("%s: bad plist: %w", path, err)
	}
	m, _ := v.(map[string]any)
	if m == nil {
		return nil, fmt.Errorf("%s: response is not a dict", path)
	}
	return m, nil
}

// command calls a {command: {params}} endpoint and returns the command's dict.
func (c *Client) command(path, target, cmd string, params map[string]any) (map[string]any, error) {
	if params == nil {
		params = map[string]any{}
	}
	m, err := c.post(path, target, map[string]any{cmd: params})
	if err != nil {
		return nil, err
	}
	if s, ok := m["status"].(int64); ok && s != 0 {
		return nil, &ACPError{cmd, s}
	}
	out := dict(m, cmd)
	if out == nil {
		return nil, fmt.Errorf("%s: missing %q in response", path, cmd)
	}
	if s, ok := out["status"].(int64); ok && s != 0 {
		return nil, &ACPError{cmd, s}
	}
	return out, nil
}

// perform calls an RPC method on /cgi-bin/perform and returns its outputs.
func (c *Client) perform(target, method string, inputs map[string]any) (map[string]any, error) {
	if inputs == nil {
		inputs = map[string]any{}
	}
	body := map[string]any{"requests": []any{orderedDict{{"method", method}, {"inputs", inputs}}}}
	m, err := c.post("/cgi-bin/perform", target, body)
	if err != nil {
		return nil, err
	}
	if s, ok := m["status"].(int64); ok && s != 0 {
		return nil, &ACPError{method, s}
	}
	rs := list(m["responses"])
	if len(rs) == 0 {
		return nil, fmt.Errorf("%s: empty responses", method)
	}
	r, _ := rs[0].(map[string]any)
	if m := str(r, "method"); m != "" && m != method {
		return nil, fmt.Errorf("%s: response is for %s", method, m)
	}
	if s, ok := r["status"].(int64); ok && s != 0 {
		return nil, &ACPError{method, s}
	}
	return dict(r, "outputs"), nil
}

// Properties reads four-char ACP properties; missing ones are left out.
func (c *Client) Properties(target string, codes ...string) (map[string]any, error) {
	req := make([]any, len(codes))
	for i, code := range codes {
		req[i] = code
	}
	m, err := c.post("/cgi-bin/acp-get", target, req)
	if err != nil {
		return nil, err
	}
	if s, ok := m["status"].(int64); ok && s != 0 {
		return nil, &ACPError{"acp-get", s}
	}
	out := map[string]any{}
	for _, code := range codes {
		if p := dict(m, code); p != nil && num(p, "status") <= 0 && p["data"] != nil {
			out[code] = p["data"]
		}
	}
	return out, nil
}

func (c *Client) Page(target string, id int) (map[string]any, error) {
	return c.command("/cgi-bin/rsp-action", target, "get-page", map[string]any{"page-id": id})
}

func (c *Client) SystemStatus(target string) (map[string]any, error) {
	out, err := c.perform(target, "/system/get-system-status", nil)
	return dict(out, "status"), err
}

func (c *Client) Device(target, name string, id int) (map[string]any, error) {
	p := map[string]any{"name": name}
	if id > 0 {
		p["id"] = id
	}
	return c.command("/cgi-bin/diagnostic-action", target, "get-device-properties", p)
}

func (c *Client) Temperature(target, sensor string) (int64, error) {
	out, err := c.command("/cgi-bin/diagnostic-action", target, "get-temperature", map[string]any{"name": sensor})
	if err != nil {
		return 0, err
	}
	return num(out, "temperature"), nil
}

func (c *Client) EventLog(target string) ([]Event, error) {
	return c.EventLogSince(target, time.Time{})
}

// EventLogSince returns entries from since onward (all of them if since is zero), like RAID Admin's incremental fetch.
func (c *Client) EventLogSince(target string, since time.Time) ([]Event, error) {
	var in map[string]any
	if !since.IsZero() {
		in = map[string]any{"date": since}
	}
	out, err := c.perform(target, "/system/get-event-log", in)
	if err != nil {
		return nil, err
	}
	var evs []Event
	for _, e := range list(out["entries"]) {
		if s, ok := e.(string); ok {
			if ev, ok := parseEvent(s, target); ok {
				evs = append(evs, ev)
			}
		}
	}
	return evs, nil
}

// Management actions (need the admin user).

func (c *Client) SetServiceLight(on bool) error {
	state := "off"
	if on {
		state = "on"
	}
	_, err := c.command("/cgi-bin/acp-action", Top, "led", map[string]any{"name": "service", "state": state})
	return err
}

// SetPrefetch sets read prefetch in stripes (1, 8 or 128).
func (c *Client) SetPrefetch(target string, stripes int) error {
	exp, ok := map[int]int{1: 0, 8: 3, 128: 7}[stripes]
	if !ok {
		return fmt.Errorf("prefetch must be 1, 8 or 128 stripes")
	}
	_, err := c.perform(target, "/raid/set-prefetch-size", map[string]any{"size": exp})
	return err
}

func (e Event) key() string { return fmt.Sprint(e.Time.Unix(), e.Seq, e.Message) }

type Event struct {
	Time       time.Time
	Seq        int
	Priority   int
	Controller string
	Message    string
}

// parseEvent reads "YYYY-MM-DD HH:MM:SS,seq,priority,type,message" (GMT).
func parseEvent(s, controller string) (Event, bool) {
	f := strings.SplitN(s, ",", 5)
	if len(f) < 5 {
		return Event{}, false
	}
	t, err := time.Parse("2006-01-02 15:04:05", f[0])
	if err != nil {
		return Event{}, false
	}
	var seq, pri int
	fmt.Sscan(f[1], &seq)
	fmt.Sscan(f[2], &pri)
	return Event{t, seq, pri, controller, strings.TrimSpace(f[4])}, true
}

// Array operations (need the admin user). IDs are the controller's own (1-7).

// VerifyArray starts or stops a read-only parity check.
func (c *Client) VerifyArray(target string, array int64, start bool) error {
	flag := 2
	if start {
		flag = 1
	}
	_, err := c.perform(target, "/raid/array/verify-check-data", map[string]any{"array-id": int(array), "flag": flag})
	return err
}

// RebuildParity rewrites an array's parity data; it can't be stopped.
func (c *Client) RebuildParity(target string, array int64) error {
	_, err := c.command("/cgi-bin/rsp-action", target, "recalculate-check-data", map[string]any{"array-id": int(array), "action": "start"})
	return err
}

// ExpandArray adds count of the controller's spare drives to an array.
func (c *Client) ExpandArray(target string, array int64, count int) error {
	_, err := c.perform(target, "/raid/array/expand", map[string]any{"array-id": int(array), "count": count})
	return err
}

// MakeAvailable clears old RAID metadata from an orphaned drive so it can be a spare.
func (c *Client) MakeAvailable(target string, drive int64) error {
	_, err := c.perform(target, "/raid/delete-broken-raid-member", map[string]any{"drive-id": int(drive)})
	return err
}

// ResetMonitor clears a controller's error status and silences its alarm, like RAID Admin's Clear Error Status.
func (c *Client) ResetMonitor(target string) error {
	_, err := c.perform(target, "/system/monitor-reset", nil)
	return err
}

// Companion addresses the controller we're not connected to.
const Companion = "companion"

// PowerState reports whether the RAID is on (true) or in standby.
func (c *Client) PowerState() (bool, error) {
	out, err := c.command("/cgi-bin/acp-action", "", "power-state-get", nil)
	if err != nil {
		return true, err
	}
	return num(out, "power-state") != 0, nil
}

// SetPower shuts the RAID down to standby or powers it on, in the order RAID Admin uses.
func (c *Client) SetPower(on bool) error {
	action := map[bool]string{true: "on", false: "off"}[on]
	if _, err := c.command("/cgi-bin/acp-action", Companion, "power", map[string]any{"action": action}); err != nil {
		return err
	}
	if on {
		// RAID Admin waits before powering on the primary controller.
		time.Sleep(5 * time.Second)
	}
	_, err := c.command("/cgi-bin/acp-action", "", "power", map[string]any{"action": action})
	return err
}
