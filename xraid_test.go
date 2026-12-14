package main

import (
	"bytes"
	"reflect"
	"testing"
	"time"
)

func TestObfuscate(t *testing.T) {
	// Values produced by RAID Admin 1.5.1 for the factory passwords.
	for pw, want := range map[string]string{"public": "fkyaaa1i", "private": "fkuRc6V1MA=="} {
		if got := obfuscate(pw); got != want {
			t.Errorf("obfuscate(%q) = %q, want %q", pw, got, want)
		}
	}
}

func TestPlistRoundTrip(t *testing.T) {
	when := time.Date(2026, 12, 5, 12, 0, 0, 0, time.UTC)
	in := map[string]any{
		"s": "a & b", "i": 42, "t": true, "f": false, "d": when, "b": []byte{1, 2, 3},
		"a":     []any{"x", 1},
		"empty": map[string]any{},
	}
	out, err := decodePlist(bytes.NewReader(encodePlist(in)))
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]any{
		"s": "a & b", "i": int64(42), "t": true, "f": false, "d": when, "b": []byte{1, 2, 3},
		"a":     []any{"x", int64(1)},
		"empty": map[string]any{},
	}
	if !reflect.DeepEqual(out, want) {
		t.Errorf("round trip:\n got %#v\nwant %#v", out, want)
	}
}

func TestOrderedDict(t *testing.T) {
	got := string(encodePlist(orderedDict{{"method", "/x"}, {"inputs", map[string]any{}}}))
	want := "<dict>\n\t<key>method</key>\n\t<string>/x</string>\n\t<key>inputs</key>\n\t<dict/>\n</dict>\n"
	if !bytes.Contains([]byte(got), []byte(want)) {
		t.Errorf("got:\n%s", got)
	}
}

func TestParseEvent(t *testing.T) {
	ev, ok := parseEvent("2026-08-02 21:35:10,412,3,1,Write cache disabled, battery low", Top)
	if !ok || ev.Seq != 412 || ev.Priority != 3 || ev.Message != "Write cache disabled, battery low" {
		t.Errorf("got %+v, %v", ev, ok)
	}
	if _, ok := parseEvent("garbage", Top); ok {
		t.Error("parsed garbage")
	}
}

func TestNativeSlot(t *testing.T) {
	for in, want := range map[int64]int64{0: 0, 1: 1, 7: 7, 8: 1, 14: 7, 15: 0} {
		if got := nativeSlot(in); got != want {
			t.Errorf("nativeSlot(%d) = %d, want %d", in, got, want)
		}
	}
}

func TestWrap(t *testing.T) {
	got := wrap("one two three four five", 9)
	want := []string{"one two", "three", "four five"}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("wrap = %q, want %q", got, want)
	}
	if got := wrap("\x1b[1mlong colored line\x1b[0m", 5); len(got) != 1 {
		t.Errorf("colored line was wrapped: %q", got)
	}
}

func TestMarkErrors(t *testing.T) {
	now := time.Date(2026, 12, 14, 12, 0, 0, 0, time.UTC)
	ev := func(ago time.Duration, msg string) Event { return Event{Time: now.Add(-ago), Message: msg} }
	ec := &EventLogCache{events: map[string][]Event{Top: {
		ev(72*time.Hour, "Disk 1 Reported An Error. COMMAND:0x25"), // outside the window
		ev(3*time.Hour, "Disk 2 Failed To Respond. Retrying."),
		ev(2*time.Hour, "Disk 2 Removed"),
		ev(time.Hour, "Disk 2 Inserted"), // replaced: earlier errors don't count
		ev(time.Hour, "Disk 3 Reported An Error. COMMAND:0x25"),
		ev(time.Minute, "Disk 3 Reported An Error. COMMAND:0x25"),
		ev(time.Minute, "Disk 4 Block Reassigned"), // not serious
	}}}
	rc := &Controller{Target: Top}
	for id := int64(1); id <= 4; id++ {
		rc.Slots[id] = &Slot{ID: id, Model: "x"}
	}
	ec.markErrors(rc, now)
	for id, want := range map[int64]int{1: 0, 2: 0, 3: 2, 4: 0} {
		if got := rc.Slots[id].Errors; got != want {
			t.Errorf("slot %d errors = %d, want %d", id, got, want)
		}
	}
}
