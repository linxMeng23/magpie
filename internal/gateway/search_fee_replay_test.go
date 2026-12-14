package gateway

import (
	"bytes"
	"encoding/csv"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/tidwall/gjson"
	"github.com/yetone/magpie/internal/provider"
	"github.com/yetone/magpie/internal/settings"
	"github.com/yetone/magpie/internal/usage"
)

type nativeFeeCase struct {
	name     string
	searches int
	stream   bool
	input    int
	// Cost of tokens, then total invoice in USD. Only the token
	// control and mixed case have a nonzero price per token.
	tokens, invoice float64
}

// #9956, #9961: compare a synthetic invoice to the real gateway, ledger,
// CSV and provider-key cap. No search rates are installed: the invoice
// is a fixture, not a tariff inferred from a protocol or a count of rows.
// Run with -v for the differences. MAGPIE_TEST_ASSERT_SEARCH_FEES=1
// additionally requires the gateway to match the simulated invoice; use
// this as a red/green check when adding native fee support.
func TestNativeSearchFeeReplay(t *testing.T) {
	for _, proto := range []provider.Protocol{provider.Responses, provider.Anthropic} {
		for _, tc := range []nativeFeeCase{
			{"none", 0, false, 100, 0, 0},
			{"one", 1, false, 100, 0, .01},
			{"two", 2, false, 100, 0, .02},
			{"past-display-limit", 21, false, 100, 0, .21},
			{"repeated-stream-usage", 2, true, 100, 0, .02},
			{"mixed", 2, false, 100, .00011, .02011},
			{"tokens-alone", 0, false, 200000, .20001, .20001},
		} {
			t.Run(string(proto)+"/"+tc.name, func(t *testing.T) {
				checkNativeFeeReplay(t, proto, tc)
			})
		}
	}
}

func checkNativeFeeReplay(t *testing.T, proto provider.Protocol, tc nativeFeeCase) {
	fresh(t)
	path, model, tool := "/v1/responses", "gpt-5.4-mini", "web_search"
	input := `"input":"search","tools":[{"type":"web_search"}]`
	if proto == provider.Anthropic {
		path, model, tool = "/v1/messages", "claude-haiku-5-5", "web_search_20250305"
		input = `"messages":[{"role":"user","content":"search"}],"max_tokens":100,"tools":[{"type":"web_search_20250305","name":"web_search"}]`
	}
	var hits atomic.Int32
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != path || r.Method != http.MethodPost {
			http.NotFound(w, r)
			return
		}
		b, err := io.ReadAll(r.Body)
		if err != nil || gjson.GetBytes(b, "tools.0.type").String() != tool || gjson.GetBytes(b, "stream").Bool() != tc.stream {
			t.Errorf("wrong native request: %s (%v)", b, err)
		}
		n := tc.searches
		if hits.Add(1) > 1 {
			n = 0
		}
		contentType, reply := nativeFeeReply(proto, model, n, tc.input, tc.stream)
		w.Header().Set("Content-Type", contentType)
		io.WriteString(w, reply)
	}))
	defer up.Close()
	searchesOn(t, proto, up.URL)
	keyID := provider.KeyID("dummy-9956")
	// Keep the reset away from these two requests, even on the
	// first of a month.
	day := 7
	if time.Now().UTC().Day() <= 15 {
		day = 23
	}
	limit := provider.SpendCap{USD: .01, Period: provider.SpendMonth, Monthly: &provider.SpendMonthlyReset{Day: day, Zone: "UTC"}}
	p := provider.Provider{ID: "fixture", Name: "Fixture", Key: "dummy-9956", Models: []string{model}, KeySpendCaps: map[string]provider.SpendCap{keyID: limit}}
	if proto == provider.Anthropic {
		p.Anthropic = up.URL
	} else {
		p.Responses = up.URL + "/v1"
	}
	if err := provider.Save(p); err != nil {
		t.Fatal(err)
	}
	rate := 0.0
	if tc.tokens > 0 {
		rate = 1
	}
	st := settings.Load()
	st.ModelPrices = map[string]settings.ModelPrice{"fixture/" + model: {Input: &rate, Output: &rate, CacheRead: new(0.0), CacheWrite: new(0.0)}}
	if err := settings.Save(st); err != nil {
		t.Fatal(err)
	}

	h := New().Handler()
	post := func() *httptest.ResponseRecorder {
		body := fmt.Sprintf(`{"model":"fixture/%s","stream":%t,%s}`, model, tc.stream, input)
		req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		h.ServeHTTP(w, req)
		return w
	}
	start, _ := limit.Window(time.Now())
	if initial := usage.KeySpent(keyID, start); initial != 0 {
		t.Fatalf("non-empty fixture: %v", initial)
	}
	if first := post(); first.Code != 200 || hits.Load() != 1 {
		t.Fatalf("first request: HTTP %d, hits=%d, %s", first.Code, hits.Load(), first.Body)
	}
	display, _ := searchRows(t)
	if len(display) != min(tc.searches, 20) {
		t.Fatalf("%d display rows for %d searches", len(display), tc.searches)
	}
	live := usage.KeySpent(keyID, start)
	// This sandbox contains only the first request. A different
	// start forces a fresh spend calculation from the usage log.
	replay := usage.KeySpent(keyID, time.Time{})
	rows, totals, _ := usage.Ledger(usage.All, usage.Filter{})
	if totals.Input != tc.input || totals.Output != 10 || totals.Unpriced != 0 {
		t.Fatalf("unexpected token accounting: in=%d out=%d unpriced=%d", totals.Input, totals.Output, totals.Unpriced)
	}
	csvUSD := nativeFeeCSV(t, rows)
	const eps = 1e-8
	for name, got := range map[string]float64{"ledger": totals.Cost, "replay": replay, "CSV": csvUSD} {
		if math.IsNaN(got-live) || math.Abs(got-live) > eps {
			t.Fatalf("%s=$%.6f, live spend=$%.6f", name, got, live)
		}
	}
	next := post()
	wantStatus, wantHits := http.StatusOK, int32(2)
	if live >= limit.USD {
		wantStatus, wantHits = http.StatusTooManyRequests, 1
	}
	if next.Code != wantStatus || hits.Load() != wantHits || next.Code == 429 && !strings.Contains(next.Body.String(), "spend cap") {
		t.Fatalf("spend=$%.6f: HTTP %d, upstream hits=%d, %s", live, next.Code, hits.Load(), next.Body)
	}
	t.Logf("mock invoice=$%.6f, live/replayed/CSV=$%.6f, gap=$%.6f, next HTTP %d, upstream hits=%d", tc.invoice, live, tc.invoice-live, next.Code, hits.Load())
	// Only the opt-in acceptance check assumes a search tariff. The
	// controls without any searches must match even without one.
	if (tc.searches == 0 || os.Getenv("MAGPIE_TEST_ASSERT_SEARCH_FEES") == "1") && math.Abs(live-tc.invoice) > eps {
		t.Errorf("settled $%.6f, want mock invoice $%.6f", live, tc.invoice)
	}
}

func nativeFeeCSV(t *testing.T, rows []usage.Row) float64 {
	t.Helper()
	var buf bytes.Buffer
	if err := usage.WriteCSV(&buf, rows); err != nil {
		t.Fatal(err)
	}
	data, err := csv.NewReader(&buf).ReadAll()
	if err != nil || len(data) != len(rows)+1 {
		t.Fatalf("CSV rows=%d, err=%v", len(data), err)
	}
	i := slices.Index(data[0], "cost_usd")
	if i < 0 {
		t.Fatal("CSV lacks cost_usd")
	}
	var total float64
	priced := 0
	for _, r := range data[1:] {
		if r[i] == "" {
			continue
		}
		v, err := strconv.ParseFloat(r[i], 64)
		if err != nil {
			t.Fatal(err)
		}
		total += v
		priced++
	}
	if priced == 0 {
		t.Fatal("CSV has no priced requests")
	}
	return total
}

func nativeFeeReply(proto provider.Protocol, model string, searches, input int, stream bool) (string, string) {
	if proto == provider.Anthropic {
		u := fmt.Sprintf(`{"input_tokens":%d,"output_tokens":10,"server_tool_use":{"web_search_requests":%d}}`, input, searches)
		if !stream {
			return "application/json", fmt.Sprintf(`{"id":"m","type":"message","role":"assistant","model":%q,"content":[{"type":"text","text":"ok"}],"stop_reason":"end_turn","usage":%s}`, model, u)
		}
		end := `event: message_delta` + "\n" + `data: {"type":"message_delta","delta":{"stop_reason":"end_turn"},"usage":` + u + `}`
		return "text/event-stream", sse(
			fmt.Sprintf("event: message_start\n"+`data: {"type":"message_start","message":{"id":"m","type":"message","role":"assistant","model":%q,"content":[],"usage":{"input_tokens":%d,"output_tokens":1}}}`, model, input),
			"event: content_block_start\n"+`data: {"type":"content_block_start","index":0,"content_block":{"type":"text","text":""}}`,
			"event: content_block_delta\n"+`data: {"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"ok"}}`,
			"event: content_block_stop\n"+`data: {"type":"content_block_stop","index":0}`,
			end, end, "event: message_stop\n"+`data: {"type":"message_stop"}`)
	}
	var output, events []string
	events = append(events, fmt.Sprintf(`data: {"type":"response.created","response":{"id":"r","model":%q}}`, model))
	for i := range searches {
		item := fmt.Sprintf(`{"id":"ws_%d","type":"web_search_call","status":"completed","action":{"type":"search","query":"fixture"}}`, i)
		output = append(output, item)
		events = append(events, fmt.Sprintf(`data: {"type":"response.output_item.done","output_index":%d,"item":%s}`, i, item))
	}
	output = append(output, `{"type":"message","role":"assistant","content":[{"type":"output_text","text":"ok"}]}`)
	response := fmt.Sprintf(`{"id":"r","object":"response","status":"completed","model":%q,"output":[%s],"usage":{"input_tokens":%d,"output_tokens":10}}`, model, strings.Join(output, ","), input)
	if !stream {
		return "application/json", response
	}
	end := `data: {"type":"response.completed","response":` + response + `}`
	events = append(events, `data: {"type":"response.output_text.delta","delta":"ok"}`, end, end)
	return "text/event-stream", sse(events...)
}
