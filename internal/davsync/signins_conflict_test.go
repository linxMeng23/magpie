package davsync

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"github.com/yetone/magpie/internal/backup"
	"github.com/yetone/magpie/internal/plugin"
)

// A colliding record id must not look like a deletion on either side (#9863).
// Check the actual sealed file as well as the sign-ins here.
func TestSyncSignInsConflict(t *testing.T) {
	for _, side := range []string{"on this computer", "on the server"} {
		t.Run(side, func(t *testing.T) {
			ctx := context.Background()
			newComputer(t).use(t)
			fake := &fakeDAV{files: map[string][]byte{}, etags: map[string]string{}, dirs: map[string]bool{"/dav": true}, cond: true, putETag: true}
			srv := httptest.NewServer(fake)
			defer srv.Close()
			cfg := Config{URL: srv.URL + "/dav/", User: "me", Password: "pw", Passphrase: "correct horse", SignIns: true}
			if err := Configure(cfg); err != nil {
				t.Fatal(err)
			}
			const file = "/dav/magpie/magpie.magpie-backup"
			server := func() []byte {
				fake.mu.Lock()
				defer fake.mu.Unlock()
				return bytes.Clone(fake.files[file])
			}
			local := func() []byte {
				b, err := os.ReadFile(plugin.AuthPath())
				if err != nil {
					t.Fatal(err)
				}
				return b
			}
			first := json.RawMessage(`{"type":"oauth","access":"token-one","accountId":"private@example.test","expires":10}`)
			other := json.RawMessage(`{"type":"oauth","access":"token-two","metadata":{"email":"PRIVATE@example.test"},"expires":20}`)
			if err := plugin.EditAuth(func(m map[string]json.RawMessage) (bool, error) {
				m["acme"] = first
				return true, nil
			}); err != nil {
				t.Fatal(err)
			}
			if err := Now(ctx); err != nil {
				t.Fatal(err)
			}
			if side == "on this computer" {
				if err := plugin.EditAuth(func(m map[string]json.RawMessage) (bool, error) {
					m["acme#private-key"] = other
					return true, nil
				}); err != nil {
					t.Fatal(err)
				}
			} else {
				b, err := backup.Open(server(), cfg.Passphrase)
				if err != nil {
					t.Fatal(err)
				}
				b.SignIns.Plugins["acme#private-key"] = other
				sealed, err := backup.Seal(b, cfg.Passphrase)
				if err != nil {
					t.Fatal(err)
				}
				fake.mu.Lock()
				fake.files[file], fake.etags[file] = sealed, `"conflict"`
				fake.mu.Unlock()
			}
			here, there := local(), server()
			check := func(err error) {
				t.Helper()
				if err == nil || !strings.Contains(err.Error(), side) || !strings.Contains(err.Error(), "acme (2)") {
					t.Errorf("want the affected subscription, count and side, got %v", err)
					return
				}
				for _, secret := range []string{"private", "@", "token-", "#"} {
					if strings.Contains(strings.ToLower(err.Error()), secret) {
						t.Fatalf("sign-in detail disclosed in error: %v", err)
					}
				}
			}
			_, err := Preview(ctx)
			check(err)
			check(Now(ctx))
			if !strings.Contains(Status().Error, "acme (2)") {
				t.Error("the conflict wasn't shown in sync status")
			}
			if !bytes.Equal(here, local()) || !bytes.Equal(there, server()) {
				t.Fatal("sync took an ambiguous sign-in for a removal")
			}
			_, err = Restore(ctx)
			check(err)
			if !bytes.Equal(here, local()) || !bytes.Equal(there, server()) {
				t.Fatal("restore changed sign-ins despite the conflict")
			}
			// Leaving the affected subscription out must let the others sync.
			cfg.SignInsExcept = []string{"acme"}
			if err := Configure(cfg); err != nil {
				t.Fatal(err)
			}
			if err := plugin.EditAuth(func(m map[string]json.RawMessage) (bool, error) {
				m["other"] = first
				return true, nil
			}); err != nil {
				t.Fatal(err)
			}
			if err := SyncNow(ctx); err != nil {
				t.Fatal(err)
			}
			b, err := backup.Open(server(), cfg.Passphrase)
			if err != nil {
				t.Fatal(err)
			}
			p := b.SignIns.Plugins
			if p["other"] == nil || p["acme"] == nil || (p["acme#private-key"] != nil) != (side == "on the server") {
				t.Fatal("sync didn't preserve the server's excluded sign-ins alongside the new subscription")
			}
			if got := bytes.Contains(local(), []byte("private-key")); got != (side == "on this computer") {
				t.Fatal("sync changed this computer's excluded sign-ins")
			}
		})
	}
}

// The first snapshot goes up without merging; check it as well.
func TestSyncSignInsConflictFirstUpload(t *testing.T) {
	newComputer(t).use(t)
	ctx := context.Background()
	fake := &fakeDAV{files: map[string][]byte{}, etags: map[string]string{}, dirs: map[string]bool{"/dav": true}}
	srv := httptest.NewServer(fake)
	defer srv.Close()
	cfg := Config{URL: srv.URL + "/dav/", User: "me", Password: "pw", Passphrase: "correct horse", SignIns: true}
	if err := Configure(cfg); err != nil {
		t.Fatal(err)
	}
	if err := plugin.EditAuth(func(m map[string]json.RawMessage) (bool, error) {
		m["acme"] = json.RawMessage(`{"accountId":"user","key":"one"}`)
		m["acme#second"] = json.RawMessage(`{"accountId":"USER","key":"two"}`)
		return true, nil
	}); err != nil {
		t.Fatal(err)
	}
	for _, run := range []func(context.Context) error{Now, Upload} {
		if err := run(ctx); err == nil || !strings.Contains(err.Error(), "acme (2)") {
			t.Fatalf("expected a local sign-in conflict, got %v", err)
		}
	}
	fake.mu.Lock()
	puts := fake.puts
	fake.mu.Unlock()
	if puts != 0 {
		t.Fatal("uploaded a conflicting snapshot")
	}
	cfg.SignIns = false
	if err := Configure(cfg); err != nil {
		t.Fatal(err)
	}
	if err := Now(ctx); err != nil {
		t.Fatal(err)
	}
	fake.mu.Lock()
	puts = fake.puts
	fake.mu.Unlock()
	if puts != 1 {
		t.Fatalf("sign-ins off: got %d uploads, want 1", puts)
	}
}
