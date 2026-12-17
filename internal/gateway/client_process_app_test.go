package gateway

import (
	"context"
	"net/http/httptest"
	"net/netip"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/yetone/magpie/internal/access"
	"github.com/yetone/magpie/internal/clientapp"
	"github.com/yetone/magpie/internal/usage"
)

// installed is curl installed as the app "Local Notes" the way this
// system registers one: inside a Mac app bundle, or started by a Linux
// desktop entry in the user's applications folder. Windows reads a
// Start menu shortcut and the program's version information
// (clientapp's TestStartMenu and TestExeApp); its CI only compiles the
// tests.
func installed(t *testing.T) string {
	t.Helper()
	bin, err := exec.LookPath("curl")
	if err != nil {
		t.Skip("no curl to install as an app")
	}
	b, err := os.ReadFile(bin)
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	var exe string
	switch runtime.GOOS {
	case "darwin":
		app := filepath.Join(dir, "Local Notes.app", "Contents")
		exe = filepath.Join(app, "MacOS", "localnotes")
		writeAt(t, filepath.Join(app, "Info.plist"), `<?xml version="1.0" encoding="UTF-8"?>
<plist version="1.0"><dict><key>CFBundleExecutable</key><string>localnotes</string><key>CFBundleName</key><string>Local Notes</string></dict></plist>`)
	case "linux":
		exe = filepath.Join(dir, "opt", "localnotes", "localnotes")
		data := filepath.Join(dir, "share")
		t.Setenv("XDG_DATA_HOME", data)
		writeAt(t, filepath.Join(data, "applications", "localnotes.desktop"), "[Desktop Entry]\nType=Application\nName=Local Notes\nExec="+exe+" %U\n")
	default:
		t.Skipf("on %s, the app is read from a Start menu shortcut, tested in clientapp", runtime.GOOS)
	}
	if err := os.MkdirAll(filepath.Dir(exe), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(exe, b, 0o755); err != nil {
		t.Fatal(err)
	}
	if runtime.GOOS == "darwin" { // a system program copied elsewhere is killed unless signed again
		if out, err := exec.Command("codesign", "--force", "--sign", "-", exe).CombinedOutput(); err != nil {
			t.Skipf("codesign: %v %s", err, out)
		}
	}
	return exe
}

func writeAt(t *testing.T, p, s string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(s), 0o644); err != nil {
		t.Fatal(err)
	}
}

// The whole way, with nothing faked but the app being installed: the
// process holding the connection is found from its port, its app read
// from what the system registered, the call recorded by the app's name,
// and the name kept as the client's look.
func TestInstalledAppNamesItsCalls(t *testing.T) {
	fresh(t)
	exe := installed(t)
	url := processServerOf(t, clientapp.Of) // the real app, not the test's
	out, err := exec.Command(exe, "-sS", "--noproxy", "*", "-o", nullDev(), "-w", "%{http_code}",
		"-H", "Authorization: Bearer "+Token, "-H", "Content-Type: application/json", "-H", "User-Agent: python-httpx/0.28.1",
		"--data", chatReq, url+"/v1/chat/completions").Output()
	if err != nil || strings.TrimSpace(string(out)) != "200" {
		t.Fatalf("%s: %v %s", exe, err, out)
	}
	if got := agents(0); !slices.Equal(got, []string{"Local-Notes-python-httpx"}) {
		t.Fatalf("recorded as %q, want [Local-Notes-python-httpx]", got)
	}
	if got := clientapp.Found()["Local-Notes"]; got.Name != "Local Notes" {
		t.Errorf("kept as %v, want the name Local Notes", got)
	}
}

// A library's call whose key's name clientWord refuses is named after the
// app that holds the connection and the library ("Orca-Agents-curl"), so
// an unattributed script's calls cannot be read as an agent of the app's
// name (yetone/magpie#10315: the reporter's two keys, "baocut" whose name
// won, and "cursor", whose name reads as an agent magpie knows and was
// dropped). What the app names alone stays the answer with no library in
// the User-Agent.
func TestLibraryCallCarriesTheAppAndTheLibrary(t *testing.T) {
	fresh(t)
	wasConn := appOfConn
	appOfConn = func(netip.AddrPort, netip.AddrPort) string { return "Orca-Agents" }
	t.Cleanup(func() { appOfConn = wasConn })
	wasAgents := usage.PluginAgents
	usage.PluginAgents = func() []usage.Known { return []usage.Known{{ID: "cursor", Names: []string{"cursor"}}} }
	t.Cleanup(func() { usage.PluginAgents = wasAgents })

	key := func(name string) access.Identity { return access.Identity{KeyID: "k1", KeyName: name} }
	for _, c := range []struct {
		name, ua string
		who      access.Identity
		want     string
	}{
		{name: "a key named as an agent, a library's User-Agent", ua: "curl/8.7.1", who: key("cursor"), want: "Orca-Agents-curl"},
		{name: "the same key, no User-Agent", who: key("cursor"), want: "Orca-Agents"},
		{name: "a key of its own, a library's User-Agent", ua: "curl/8.7.1", who: key("baocut"), want: "baocut"},
	} {
		r := httptest.NewRequest("POST", "http://127.0.0.1:3425/v1/chat/completions", nil)
		r.RemoteAddr = "127.0.0.1:50000"
		if c.ua != "" {
			r.Header.Set("User-Agent", c.ua)
		}
		ctx := context.WithValue(r.Context(), connCallerKey{}, &connCaller{})
		r = r.WithContext(access.WithIdentity(ctx, c.who))
		if got := agentOf(r); got != c.want {
			t.Errorf("%s: %q, want %q", c.name, got, c.want)
		}
	}
}
