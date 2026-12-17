package agent

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/yetone/magpie/internal/gateway"
	"github.com/yetone/magpie/internal/settings"
)

// wxj783428795 (#10460): with HTTPS on in Settings and Codex's config
// already naming this machine's gateway over https://localhost, connecting
// Codex rewrote both of its addresses to plain http://127.0.0.1, so every
// reconnect undid the user's HTTPS setup by hand. Connecting, disconnecting
// and connecting again keeps the https address on both routes.
func TestCodexKeepsLocalHTTPSGateway(t *testing.T) {
	t.Setenv("MAGPIE_ADDR", "")
	https := "https://localhost:3591"
	home, read := codexHome(t, `{"auth_mode":"chatgpt","tokens":{"access_token":"at","refresh_token":"rt","id_token":"x.e30.x","account_id":"acc"}}`,
		"model = \"gpt-5.5\"\n"+
			"openai_base_url = \""+https+"/backend-api/codex\"\n\n"+
			"[model_providers.magpie]\n"+
			"name = \"magpie\"\n"+
			"base_url = \""+https+"/v1\"\n"+
			"wire_api = \"responses\"\n"+
			"experimental_bearer_token = \"magpie\"\n")
	s := settings.Load()
	s.Port, s.HTTPS = 3591, true
	if err := settings.Save(s); err != nil {
		t.Fatal(err)
	}
	keeps := func(when string) {
		t.Helper()
		cfg := read()
		if !strings.Contains(cfg, `openai_base_url = "`+https+`/backend-api/codex"`) ||
			!strings.Contains(cfg, `base_url = "`+https+`/v1"`) ||
			strings.Contains(cfg, "http://127.0.0.1:3591") {
			t.Fatalf("%s:\n%s", when, cfg)
		}
		if c := codex(home).Check(); c != "" {
			t.Fatalf("%s: check: %s\n%s", when, c, cfg)
		}
	}
	cx := codex(home)
	if err := cx.Connect(); err != nil {
		t.Fatal(err)
	}
	if !codex(home).Wired() {
		t.Fatalf("connected, yet not wired:\n%s", read())
	}
	keeps("connected")
	if err := codex(home).Sync(); err != nil {
		t.Fatal(err)
	}
	keeps("after a sync")
	if err := codex(home).Unwire(); err != nil {
		t.Fatal(err)
	}
	if codex(home).Wired() {
		t.Fatalf("disconnected, yet wired:\n%s", read())
	}
	if err := codex(home).Connect(); err != nil {
		t.Fatal(err)
	}
	if !codex(home).Wired() {
		t.Fatalf("reconnected, yet not wired:\n%s", read())
	}
	keeps("reconnected")
}

// The https address is kept only where it is this gateway: TLS on, a
// loopback host, the gateway's own port, and no userinfo, query or
// fragment. Anything else keeps today's behavior: another machine's
// address is kept as it was (#816, #1985), and the rest falls back to
// gateway.URL(). An old local key in the path is magpie's own, not a
// proxy's route, so it is dropped and the current key written once
// (codexURL) instead of stacking.
func TestCodexLocalHTTPSGatewayOnlyThisGateway(t *testing.T) {
	t.Setenv("MAGPIE_ADDR", "")
	home, _ := codexHome(t, "", "")
	cfg := filepath.Join(home, ".codex", "config.toml")
	oldKey := "local-" + strings.Repeat("ab", 24)
	for _, c := range []struct {
		name string
		url  string
		tls  bool
		want string // "" for gateway.URL()
	}{
		{"localhost", "https://localhost:3591/backend-api/codex", true, "https://localhost:3591"},
		{"loopback ip", "https://127.0.0.1:3591/backend-api/codex", true, "https://127.0.0.1:3591"},
		{"ipv6 loopback", "https://[::1]:3591/backend-api/codex", true, "https://[::1]:3591"},
		{"old local key", "https://localhost:3591/" + oldKey + "/backend-api/codex", true, "https://localhost:3591"},
		{"tls off", "https://localhost:3591/backend-api/codex", false, ""},
		{"another port", "https://localhost:3592/backend-api/codex", true, ""},
		{"userinfo", "https://user@localhost:3591/backend-api/codex", true, ""},
		{"query", "https://localhost:3591?x=1/backend-api/codex", true, ""},
		{"fragment", "https://localhost:3591#x/backend-api/codex", true, ""},
		{"plain http loopback", "http://localhost:3591/backend-api/codex", true, ""},
		{"another machine", "https://192.168.1.20:3591/backend-api/codex", true, "https://192.168.1.20:3591"},
	} {
		t.Run(c.name, func(t *testing.T) {
			s := settings.Load()
			s.Port, s.HTTPS = 3591, c.tls
			if err := settings.Save(s); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(cfg, []byte("openai_base_url = \""+c.url+"\"\n"), 0o644); err != nil {
				t.Fatal(err)
			}
			want := c.want
			if want == "" {
				want = gateway.URL()
			}
			if got := codexKeptGateway(cfg); got != want {
				t.Errorf("kept %q, want %q", got, want)
			}
		})
	}
}
