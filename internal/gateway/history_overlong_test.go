package gateway

import (
	"bytes"
	"compress/gzip"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// A request too large for the line reader must not hide the normal one
// following it in the same file (#9416). Count that request once, even
// when the day is compressed and the first read only counts its rows.
func TestHistoryPastOverlongRoute(t *testing.T) {
	for _, ext := range []string{".jsonl", ".jsonl.gz"} {
		t.Run(ext, func(t *testing.T) {
			t.Setenv("XDG_CONFIG_HOME", t.TempDir())
			at := time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC)
			day := at.Format(dayForm)
			if err := os.MkdirAll(HistoryDir(), 0o700); err != nil {
				t.Fatal(err)
			}
			path := filepath.Join(HistoryDir(), day+".1"+ext)
			file, err := os.Create(path)
			if err != nil {
				t.Fatal(err)
			}
			defer file.Close()
			var out io.Writer = file
			if ext == ".jsonl.gz" {
				out = gzip.NewWriter(file)
			}
			write := func(s string) {
				t.Helper()
				if _, err := io.WriteString(out, s); err != nil {
					t.Fatal(err)
				}
			}
			write("{\"id\":1,\"model\":\"first\"}\r\n   \n{\"id\":2,\"error\":\"")
			chunk := strings.Repeat("x", 64<<10)
			for range 256 {
				write(chunk)
			}
			write("\"}\r\n{\"id\":3,\"model\":\"last\"}") // no final newline
			if z, ok := out.(*gzip.Writer); ok {
				if err := z.Close(); err != nil {
					t.Fatal(err)
				}
			}
			if err := file.Close(); err != nil {
				t.Fatal(err)
			}
			for _, query := range []string{"", day, day} {
				days, rows, cut := History(query)
				if len(days) != 1 || days[0].Requests != 3 {
					t.Errorf("%q: days %+v, want three requests", query, days)
				}
				if query == "" {
					if len(rows) != 0 || cut {
						t.Errorf("listing alone returned %d rows, cut %v", len(rows), cut)
					}
					continue
				}
				if len(rows) != 2 || rows[0].ID != 1 || rows[1].ID != 3 || !cut {
					t.Errorf("got %d rows, cut %v; want rows 1 and 3, cut true", len(rows), cut)
				}
			}
			if r, ok := HistoryRoute(3, at); !ok || r.Model != "last" {
				t.Error("the request after the overlong one was not found by ID")
			}
		})
	}
}

// Exercise the boundary with a small buffer. The row at the limit is
// skipped; its tail (even valid JSON) must not appear as another record.
func TestHistoryLineLimit(t *testing.T) {
	const chunk = "12345678"
	input := "1234567\n" + chunk + "\n" + chunk + chunk + "{}\r\n" +
		strings.Repeat(" ", 20) + "\n" + strings.Repeat(" ", 16) + "x\n{}\nlast"
	var got []string
	err := scanHistoryLines(strings.NewReader(input), len(chunk), func(line []byte) bool {
		if line == nil {
			got = append(got, "skipped")
		} else {
			got = append(got, string(line))
		}
		return true
	})
	if err != nil || strings.Join(got, ",") != "1234567,skipped,skipped,skipped,{},last" {
		t.Fatalf("lines %q, error %v", got, err)
	}
	n := 0
	err = scanHistoryLines(strings.NewReader(chunk+chunk), len(chunk), func(line []byte) bool {
		n++
		if line != nil {
			t.Errorf("overlong final record: got %q", line)
		}
		return true
	})
	if err != nil || n != 1 {
		t.Errorf("overlong record at EOF: got %d lines, error %v", n, err)
	}
}

func TestHistoryIncompleteOnlyForSelectedDay(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	if err := os.MkdirAll(HistoryDir(), 0o700); err != nil {
		t.Fatal(err)
	}
	for name, body := range map[string]string{
		"2026-10-01.jsonl.gz": "bad header",
		"2026-10-02.jsonl":    "{\n",
		"2026-10-03.jsonl":    strings.Repeat("{\"id\":1}\n", historyMax+1),
		"2026-10-04.jsonl":    "{\"id\":2}\n",
	} {
		if err := os.WriteFile(filepath.Join(HistoryDir(), name), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	for _, tc := range []struct {
		day             string
		rows            int
		cut, incomplete bool
	}{
		{"", 0, false, false},
		{"2026-10-01", 0, true, true},
		{"2026-10-02", 0, true, true},
		{"2026-10-03", historyMax, true, false},
		{"2026-10-04", 1, false, false},
	} {
		_, rows, cut, incomplete := HistoryWithStatus(tc.day)
		if len(rows) != tc.rows || cut != tc.cut || incomplete != tc.incomplete {
			t.Errorf("day %q: %d rows, cut %v, incomplete %v", tc.day, len(rows), cut, incomplete)
		}
	}
}

// A bad trailer is noticed only after all rows were delivered. Don't
// throw those rows away or make the error stick after a same-size repair.
func TestHistoryRetriesFailedIndex(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	if err := os.MkdirAll(HistoryDir(), 0o700); err != nil {
		t.Fatal(err)
	}
	const day = "2026-10-05"
	path := filepath.Join(HistoryDir(), day+".jsonl.gz")
	var buf bytes.Buffer
	w := gzip.NewWriter(&buf)
	if _, err := io.WriteString(w, "{\"id\":1}\n"); err != nil {
		t.Fatal(err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	data := buf.Bytes()
	for _, broken := range []bool{true, false} {
		data[len(data)-8] ^= 1 // flip then restore the CRC
		if err := os.WriteFile(path, data, 0o600); err != nil {
			t.Fatal(err)
		}
		_, rows, cut, incomplete := HistoryWithStatus(day)
		if len(rows) != 1 || cut != broken || incomplete != broken {
			t.Fatalf("broken %v: %d rows, cut %v, incomplete %v", broken, len(rows), cut, incomplete)
		}
		history.mu.Lock()
		_, cached := history.counts[path]
		history.mu.Unlock()
		if cached == broken {
			t.Errorf("broken %v: cached %v", broken, cached)
		}
	}
}
