package usage

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"
)

// The kept projection holds each session's days and models in lists of
// their own size: grown an item at a time they kept the room append had
// left them (five days took eight), which is most of what a start keeps
// for the Sessions page over ~720k calls (#2776).
func TestGatewayProjectionKeepsNoSpareRoom(t *testing.T) {
	pageHome(t)
	settleLogClock(t)
	const sessionCount, days = 3000, 5
	if err := os.MkdirAll(filepath.Dir(Path()), 0o700); err != nil {
		t.Fatal(err)
	}
	f, err := os.Create(Path())
	if err != nil {
		t.Fatal(err)
	}
	enc := json.NewEncoder(f)
	now := Clock()
	for d := range days {
		for i := range sessionCount {
			at := now.AddDate(0, 0, -d)
			for _, model := range []string{"m1", "m2", "m3", "m4", "m5"}[:1+i%5] {
				if err := enc.Encode(Record{Time: at, Agent: "pi", Session: fmt.Sprintf("s%d", i), Provider: "p", Model: model, Input: 10, Status: 200}); err != nil {
					t.Fatal(err)
				}
			}
		}
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	readLogSnapshot() // kept whether or not a projection is
	gatewayCache.Lock()
	gatewayCache.entry = nil
	gatewayCache.Unlock()
	e := gatewayProjection()
	tight := func(where string, s GatewaySession) {
		t.Helper()
		if cap(s.Daily) != len(s.Daily) || cap(s.Models) != len(s.Models) {
			t.Fatalf("%s %q: days len/cap %d/%d, models %d/%d", where, s.ID, len(s.Daily), cap(s.Daily), len(s.Models), cap(s.Models))
		}
	}
	items, models := 0, 0
	widths := map[int]bool{}
	for _, s := range e.sessions {
		items += len(s.Daily)
		models += len(s.Models)
		tight("projection", s)
		// Check each fixture width before the projection clips the lists.
		// Clipping protects callers from overwriting shared slots but
		// cannot free space append left in the backing array.
		if !widths[len(s.Models)] {
			widths[len(s.Models)] = true
			tight("built session", countedOn(s).session())
		}
	}
	if len(e.sessions) != sessionCount || items != sessionCount*days*3 || models != sessionCount*3 || len(widths) != 5 {
		t.Fatalf("%d sessions, %d days, %d models across %d widths", len(e.sessions), items, models, len(widths))
	}
}

// ForgetGatewaySessions hands back what the projection kept, and the next
// ask counts the log again to the same sessions: the app lets it go once
// no page has asked for a while, where it was kept for the process's life.
func TestForgetGatewaySessionsLetsGo(t *testing.T) {
	pageHome(t)
	settleLogClock(t)
	const sessionCount, days = 3000, 5
	if err := os.MkdirAll(filepath.Dir(Path()), 0o700); err != nil {
		t.Fatal(err)
	}
	f, err := os.Create(Path())
	if err != nil {
		t.Fatal(err)
	}
	enc := json.NewEncoder(f)
	now := Clock()
	for d := range days {
		for i := range sessionCount {
			if err := enc.Encode(Record{Time: now.AddDate(0, 0, -d), Agent: "pi", Session: fmt.Sprintf("s%d", i), Provider: "p", Model: "m", Input: 10, Status: 200}); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	// once before measuring: what a first count loads for good (the
	// catalog's prices, the log's snapshot) is not the projection's
	GatewaySessions(time.Time{}, nil)
	ForgetGatewaySessions()
	held := func() int64 {
		var m runtime.MemStats
		runtime.GC()
		runtime.ReadMemStats(&m)
		return int64(m.HeapAlloc)
	}
	before := held()
	first := GatewaySessions(time.Time{}, nil)
	if len(first) != sessionCount || !GatewaySessionsKept() {
		t.Fatalf("%d sessions, kept %v", len(first), GatewaySessionsKept())
	}
	sum := func(ss []GatewaySession) [32]byte {
		b, _ := json.Marshal(ss)
		return sha256.Sum256(b)
	}
	firstSum := sum(first)
	first = nil
	kept := held() - before
	if !ForgetGatewaySessions() || GatewaySessionsKept() {
		t.Fatal("a kept projection was not let go")
	}
	left := held() - before
	t.Logf("the projection kept %d bytes; %d after it was let go", kept, left)
	if kept < 1<<20 || left > kept/10 {
		t.Fatalf("kept %d bytes, %d after it was let go", kept, left)
	}
	if ForgetGatewaySessions() {
		t.Fatal("nothing kept, and yet something was let go")
	}
	builds := gatewayBuilds.Load()
	again := GatewaySessions(time.Time{}, nil)
	if n := gatewayBuilds.Load() - builds; n != 1 {
		t.Fatalf("the ask after counted the log %d times, want once", n)
	}
	if sum(again) != firstSum {
		t.Fatal("the sessions counted again differ from the ones let go")
	}
}
