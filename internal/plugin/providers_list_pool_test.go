package plugin

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/yetone/magpie/internal/catalog"
)

// Observe the real host's plugin entry point, not a replacement scheduler.
// A file gate holds reads in flight while another RPC joins or cancels.
type listingProbe struct {
	t           *testing.T
	ctx         context.Context
	trace, gate string
}

func listMemoryForTest(t *testing.T, limit int64) {
	t.Helper()
	old := heavyMemLimit
	heavyMemLimit = func() (int64, string) { return limit, "test" }
	t.Cleanup(func() { heavyMemLimit = old })
}

func startListingProbe(t *testing.T, limit int64, budget time.Duration, counts ...int) *listingProbe {
	t.Helper()
	listMemoryForTest(t, limit)
	oldBudget := pluginListWait
	pluginListWait = budget
	t.Cleanup(func() { pluginListWait = oldBudget })
	sandbox(t)
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	t.Cleanup(cancel)
	dir := t.TempDir()
	f := &listingProbe{t, ctx, filepath.Join(dir, "trace"), filepath.Join(dir, "open")}
	rows := map[string]any{}
	for i, n := range counts {
		id := fmt.Sprintf("probe%d", i)
		spec := filepath.Join(dir, id+".mjs")
		js := fmt.Sprintf(`import fs from "node:fs";
const id=%q, trace=%q, gate=%q
export default async () => ({
  config(c) { c.provider ??= {}; c.provider[id] = { name: id, models: { [id+"#001"]: { name: "static default" } } } },
  auth: { provider: id, methods: [{ type: "api", label: "API key" }] },
  provider: { id, async models(p, {auth, signal, refresh}) {
    const name = (auth.accountId || auth.key) + (refresh ? "-manual" : "")
    const note = kind => fs.appendFileSync(trace, kind + name + "\n")
    note("+")
    try {
      while (!fs.existsSync(gate) && !signal.aborted) await Bun.sleep(5)
      if (signal.aborted) throw new Error("cancelled")
      if (fs.existsSync(gate+".fail-first") && name === id) throw new Error("unavailable")
      await Bun.sleep(2)
      return { [name]: { name } }
    } finally { note("-") }
  } }
})`, id, f.trace, f.gate)
		if err := os.WriteFile(spec, []byte(js), 0600); err != nil {
			t.Fatal(err)
		}
		if _, err := Add(ctx, spec); err != nil {
			t.Fatal(err)
		}
		for j := 0; j < n; j++ {
			key := id
			if j > 0 {
				key += fmt.Sprintf("#%03d", j)
			}
			rows[key] = map[string]any{"type": "api", "accountId": key, "key": "test-" + key}
		}
	}
	b, err := json.Marshal(rows)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(AuthPath(), b, 0600); err != nil {
		t.Fatal(err)
	}
	return f
}

func (f *listingProbe) release() {
	f.t.Helper()
	if err := os.WriteFile(f.gate, nil, 0600); err != nil {
		f.t.Fatal(err)
	}
}

func (f *listingProbe) events() []string {
	b, _ := os.ReadFile(f.trace)
	return strings.Fields(string(b))
}

func (f *listingProbe) call(ctx context.Context, args map[string]any) <-chan error {
	ch := make(chan error, 1)
	go func() {
		var ps []Provider
		ch <- Call(ctx, "providers", args, &ps)
	}()
	return ch
}

func (f *listingProbe) check(wantPeak, wantReads int) {
	f.t.Helper()
	live := map[string]int{}
	reads := map[string]bool{}
	peak, n := 0, 0
	for _, ev := range f.events() {
		account := ev[1:]
		id, _, _ := strings.Cut(strings.TrimSuffix(account, "-manual"), "#")
		if ev[0] == '+' {
			if reads[account] {
				f.t.Fatalf("read %q more than once", account)
			}
			reads[account] = true
			live[id]++
			if live[id] > 2 {
				f.t.Fatalf("more than two concurrent reads for %s", id)
			}
			n++
			peak = max(peak, n)
		} else {
			live[id]--
			n--
		}
	}
	if n != 0 || peak != wantPeak || len(reads) != wantReads {
		f.t.Fatalf("listing active=%d peak=%d reads=%d, want 0/%d/%d", n, peak, len(reads), wantPeak, wantReads)
	}
	f.t.Logf("listing peak=%d reads=%d", peak, len(reads))
}

func TestAccountListingBound(t *testing.T) {
	for _, n := range []int{1, 20, 315} {
		t.Run(fmt.Sprint(n), func(t *testing.T) {
			f := startListingProbe(t, 0, 20*time.Second, n)
			f.release()
			ps, err := Providers(f.ctx)
			if err != nil || len(ps) != 1 || len(ps[0].Accounts) != n || len(ps[0].Models) != n {
				t.Fatalf("list %d accounts: %v, got %d providers", n, err, len(ps))
			}
			for j, a := range ps[0].Accounts {
				if a.AccountID != ps[0].Models[j].ID || n > 1 && !slices.Equal(a.Models, []string{a.Key}) {
					t.Fatalf("lost account order/scope at %d: %+v, model %q", j, a, ps[0].Models[j].ID)
				}
			}
			f.check(min(n, 2), n)
		})
	}
	t.Run("low-memory", func(t *testing.T) {
		f := startListingProbe(t, 1<<30, 20*time.Second, 10, 10)
		f.release()
		if _, err := Providers(f.ctx); err != nil {
			t.Fatal(err)
		}
		f.check(1, 20)
		// A single slot still alternates providers.
		e := f.events()
		if strings.HasPrefix(e[2], e[0]) {
			t.Fatalf("first two reads: %v", e[:3])
		}
	})
}

func TestOverlappingAccountListings(t *testing.T) {
	f := startListingProbe(t, 0, 20*time.Second, 20, 1, 1)
	catalog.Reset()
	t.Cleanup(catalog.Reset)
	if err := os.MkdirAll(filepath.Dir(catalog.CachePath()), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(catalog.CachePath(), []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(f.ctx)
	defer cancel()
	first := f.call(ctx, map[string]any{"off": []string{"probe1", "probe2"}})
	waitFor(t, "first two accounts", func() bool { return len(f.events()) >= 2 })
	// probe1 and probe2 are barriers: their reads can only start once
	// the host received the second and third calls, respectively.
	same := f.call(f.ctx, map[string]any{"off": []string{"probe2"}})
	waitFor(t, "second provider", func() bool { return slices.Contains(f.events(), "+probe1") })
	another := f.call(f.ctx, map[string]any{"off": []string{"probe1"}, "refresh": []string{"probe0"}})
	waitFor(t, "third provider", func() bool { return slices.Contains(f.events(), "+probe2") })
	cancel()
	if err := <-first; !errors.Is(err, context.Canceled) {
		t.Fatalf("cancel: %v", err)
	}
	f.release()
	for _, ch := range []<-chan error{same, another} {
		if err := <-ch; err != nil {
			t.Fatal(err)
		}
	}
	f.check(4, 42) // two reads per probe0 account (ordinary + manual), not three
}

func TestAccountListingStopsQueuedReads(t *testing.T) {
	t.Run("cancel", func(t *testing.T) {
		f := startListingProbe(t, 0, 20*time.Second, 20)
		ctx, cancel := context.WithCancel(f.ctx)
		defer cancel()
		ch := f.call(ctx, nil)
		waitFor(t, "first two reads", func() bool { return len(f.events()) >= 2 })
		cancel()
		if err := <-ch; !errors.Is(err, context.Canceled) {
			t.Fatal(err)
		}
		waitFor(t, "both reads aborted", func() bool { return len(f.events()) >= 4 })
		f.check(2, 2)
	})
	t.Run("deadline", func(t *testing.T) {
		f := startListingProbe(t, 0, time.Second, 20)
		var ps []Provider
		if err := Call(f.ctx, "providers", nil, &ps); err != nil {
			t.Fatal(err)
		}
		if len(ps) != 1 || !ps[0].FellBack || len(ps[0].Accounts) != 20 {
			t.Fatalf("got %+v", ps)
		}
		for _, a := range ps[0].Accounts {
			if !a.FellBack || !strings.Contains(a.ListError, "didn't finish") {
				t.Fatalf("deadline: %+v", a)
			}
		}
		waitFor(t, "both reads timed out", func() bool { return len(f.events()) >= 4 })
		f.check(2, 2)
	})
}

// The new listing gets one provider's account right, but the second
// account, which is the only one serving "rare", ran out of time.
func TestPartialListRetainsOnlyNeededModels(t *testing.T) {
	last := []Provider{{
		ID: "co", Spec: "plug", Models: []Model{{ID: "old"}, {ID: "common", Name: "old"}, {ID: "rare", Name: "kept"}},
		Accounts: []Account{{Key: "co", Models: []string{"old", "common"}}, {Key: "co#2", AccountID: "two", Models: []string{"common", "rare"}}},
	}}
	run := func(who string) Provider {
		return keepListed([]Provider{{
			ID: "co", Spec: "plug", Models: []Model{{ID: "common", Name: "fresh"}},
			Accounts: []Account{{Key: "co", Models: []string{"common"}}, {Key: "co#2", AccountID: who, FellBack: true, ListError: "deadline"}},
		}}, last)[0]
	}
	got := run("two")
	if !slices.Equal(modelIDs(got.Models), []string{"common", "rare"}) || got.Models[0].Name != "fresh" || got.Models[1].Name != "kept" {
		t.Fatalf("partial listing: %+v", got)
	}
	a := got.Accounts[1]
	if !a.ListKept || a.FellBack || !strings.Contains(a.KeptWhy, "deadline") || !strings.Contains(a.KeptWhy, "failed at") {
		t.Fatalf("missing refresh status: %+v", a)
	}
	if b, err := json.Marshal(got); err != nil || strings.Contains(string(b), "deadline") {
		t.Fatalf("transient error persisted: %s (%v)", b, err)
	}
	if changed := run("replacement"); len(changed.Models) != 1 || changed.Accounts[1].ListKept {
		t.Fatalf("reused key inherited catalog: %+v", changed)
	}
}

func TestAccountListingPrefersLiveModel(t *testing.T) {
	f := startListingProbe(t, 0, time.Second*10, 2)
	if err := os.WriteFile(f.gate+".fail-first", nil, 0600); err != nil {
		t.Fatal(err)
	}
	f.release()
	var ps []Provider
	if err := Call(f.ctx, "providers", nil, &ps); err != nil {
		t.Fatal(err)
	}
	if len(ps) != 1 || len(ps[0].Models) != 1 || ps[0].Models[0].Name != "probe0#001" || !ps[0].Accounts[0].FellBack || ps[0].FellBack {
		t.Fatalf("a fallback shadowed a live account: %+v", ps)
	}
}

// Replacing a sign-in behind a queued slot must neither ask it in the
// old listing nor publish the previous owner's models under the new key.
func TestAccountListingRejectsReusedSlot(t *testing.T) {
	f := startListingProbe(t, 0, time.Second*10, 3)
	write := func(key string) {
		b, err := json.Marshal(map[string]any{
			"probe0":     map[string]string{"type": "api", "key": "first"},
			"probe0#001": map[string]string{"type": "api", "key": "second"},
			"probe0#002": map[string]string{"type": "api", "key": key},
		})
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(AuthPath(), b, 0600); err != nil {
			t.Fatal(err)
		}
	}
	write("original")
	ch := f.call(f.ctx, nil)
	waitFor(t, "first two accounts", func() bool { return len(f.events()) >= 2 })
	write("different")
	f.release()
	if err := <-ch; err == nil || !strings.Contains(err.Error(), "account changed") {
		t.Fatalf("stale result: %v", err)
	}
	f.check(2, 2)
	last := []Provider{{ID: "co", Models: []Model{{ID: "private"}}, Accounts: []Account{{Key: "co#2", Models: []string{"private"}}}}}
	current := []Provider{{ID: "co", Models: []Model{{ID: "fresh"}}, Accounts: []Account{{Key: "co#2", FellBack: true}}}}
	got := keepListed(current, last)[0]
	if got.Accounts[0].ListKept || !slices.Equal(modelIDs(got.Models), []string{"fresh"}) {
		t.Fatalf("anonymous replacement inherited a private model: %+v", got)
	}
}
