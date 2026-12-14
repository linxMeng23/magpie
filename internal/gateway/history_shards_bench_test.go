package gateway

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

const (
	shardDay  = "2026-12-07"
	shardRows = 441
)

// seedHistoryShards reconstructs the shape, not the contents, of #9416.
// Use real Route fields so decoding must retain the large candidate lists.
// Write one record at a time: don't build a second copy of the day in RAM.
func seedHistoryShards(t testing.TB, full, overlong bool) (int64, func()) {
	t.Helper()
	root := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", root)
	dir := HistoryDir()
	if rel, err := filepath.Rel(root, dir); err != nil || !filepath.IsLocal(rel) {
		t.Fatal("history directory is outside the temporary config")
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}

	n := 3
	if full {
		n = 1800
	}
	order := make([]Weighed, n)
	for i := range order {
		order[i] = Weighed{ID: fmt.Sprintf("acct-%04d", i), Provider: "fixture", Kind: "account", Model: "m"}
	}
	if full {
		// Pad an existing field equally across the candidates. This keeps
		// the stress case near 880 MB (decimal) as the schema evolves.
		plain, err := json.Marshal(order)
		if err != nil {
			t.Fatal(err)
		}
		name := strings.Repeat("x", max(0, (880_000_000/shardRows-len(plain))/n))
		for i := range order {
			order[i].Name = name
		}
	}

	start := time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC)
	var paths []string
	var size int64
	for part, suffix := range []string{"", ".1", ".2", ".3", ".4"} {
		path := filepath.Join(dir, shardDay+suffix+".jsonl")
		paths = append(paths, path)
		f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
		if err != nil {
			t.Fatal(err)
		}
		enc := json.NewEncoder(f)
		for i := part * shardRows / 5; i < (part+1)*shardRows/5; i++ {
			r := Route{ID: int64(i + 1), Time: start.Add(time.Duration(i) * time.Second), Model: "m", Provider: "fixture", Done: true, Status: 200, Order: order}
			if overlong && i == shardRows-2 {
				// A normal, uniquely identifiable row follows in this same file.
				r.Status = 500
				r.Error = strings.Repeat("e", (16<<20)+1)
			}
			if err := enc.Encode(r); err != nil {
				f.Close()
				t.Fatal(err)
			}
		}
		if err := f.Close(); err != nil {
			t.Fatal(err)
		}
		info, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}
		size += info.Size()
	}
	forget := func() {
		history.mu.Lock()
		defer history.mu.Unlock()
		for _, path := range paths {
			delete(history.counts, path)
		}
	}
	t.Cleanup(forget)
	return size, forget
}

func TestHistoryShardFixture(t *testing.T) {
	seedHistoryShards(t, false, false)
	files := historyFiles(HistoryDir())
	if len(files) != 5 {
		t.Fatalf("got %d shards, want 5", len(files))
	}
	seen := map[int64]bool{}
	for _, file := range files {
		count := 0
		readDay(file.path, func(line []byte) bool {
			var r Route
			if err := json.Unmarshal(line, &r); err != nil {
				t.Fatal(err)
			}
			if r.ID <= 0 || r.ID > shardRows || seen[r.ID] || len(r.Order) != 3 {
				t.Fatalf("invalid synthetic route: ID %d, %d candidates", r.ID, len(r.Order))
			}
			seen[r.ID] = true
			count++
			return true
		})
		if file.day != shardDay || count < 88 || count > 89 {
			t.Fatalf("got day %s with %d rows", file.day, count)
		}
	}
	if len(seen) != shardRows {
		t.Fatalf("got %d routes, want %d", len(seen), shardRows)
	}
}

// BenchmarkHistoryShards measures History(day), not the GUI's priced HTTP
// response. Cold means an empty day-count index, not an OS cache flush.
// Run with a fixed GOMAXPROCS and CPU quota, for example:
//
//	go test ./internal/gateway -run '^$' -bench '^BenchmarkHistoryShards$' -benchtime=100x -count=5
//
// Default: small synthetic rows. MAGPIE_HISTORY_STRESS=1 writes ~880 MB
// and replay may need several GiB of RAM; start with -benchtime=1x.
// MAGPIE_HISTORY_OVERLONG=1 replaces the penultimate row with a >16 MiB
// row. Compare next-row and cut: a silent scanner stop reports 0 for both.
func BenchmarkHistoryShards(b *testing.B) {
	full := os.Getenv("MAGPIE_HISTORY_STRESS") == "1"
	overlong := os.Getenv("MAGPIE_HISTORY_OVERLONG") == "1"
	size, forget := seedHistoryShards(b, full, overlong)
	for _, phase := range []string{"cold", "warm", "save-lock"} {
		b.Run(phase, func(b *testing.B) {
			History(shardDay)
			b.ReportAllocs()
			if phase == "save-lock" {
				benchmarkHistorySaveLock(b)
				return
			}
			var rows, next, cut int64
			for b.Loop() {
				if phase == "cold" {
					forget()
				}
				_, routes, truncated := History(shardDay)
				rows += int64(len(routes))
				for i := range routes {
					if routes[i].ID == shardRows {
						next++
						break
					}
				}
				if truncated {
					cut++
				}
			}
			b.ReportMetric(float64(size), "fixture-B")
			b.ReportMetric(float64(rows)/float64(b.N), "routes/op")
			b.ReportMetric(float64(next)/float64(b.N), "next-row/op")
			b.ReportMetric(float64(cut)/float64(b.N), "cut/op")
		})
	}
}

// Probe the mutex used by saveRoute 1 ms after launching a warm read.
// This measures lock acquisition only, not a file write or scheduling
// guarantee. The reader may already have finished; don't force contention.
func benchmarkHistorySaveLock(b *testing.B) {
	var waits []time.Duration
	for b.Loop() {
		done := make(chan struct{})
		go func() {
			History(shardDay)
			close(done)
		}()
		time.Sleep(time.Millisecond)
		start := time.Now()
		history.mu.Lock()
		wait := time.Since(start)
		history.mu.Unlock()
		waits = append(waits, wait)
		<-done
	}
	slices.Sort(waits)
	// Nearest rank, rounded up to a one-based index.
	b.ReportMetric(float64(waits[(95*len(waits)-1)/100])/float64(time.Millisecond), "p95-lock-ms")
}
