//go:build linux && !nogui

package gui

import (
	"testing"
	"time"

	"github.com/godbus/dbus/v5"
)

// The portal can own its name but not yet have a value at login. Observe
// that first failed read, replace it without a SettingChanged, then check
// that the normal updates and bus shutdown still work.
func TestWatchTraySchemeReadsThePortalWhenItComesUp(t *testing.T) {
	addr := privateBus(t)
	read := make(chan struct{}, 2)
	starting := busConn(t, addr)
	if err := starting.ExportMethodTable(map[string]any{
		"Read": func(ns, key string) (dbus.Variant, *dbus.Error) {
			read <- struct{}{}
			return dbus.Variant{}, dbus.NewError("org.freedesktop.portal.Error.NotFound", []any{"Not ready"})
		},
	}, portalPath, "org.freedesktop.portal.Settings"); err != nil {
		t.Fatal(err)
	}
	if r, err := starting.RequestName(portalDest, dbus.NameFlagDoNotQueue); err != nil || r != dbus.RequestNameReplyPrimaryOwner {
		t.Fatalf("portal name: %v, %v", r, err)
	}

	conn := busConn(t, addr)
	changes := make(chan bool, 8)
	done := make(chan struct{})
	go func() {
		defer close(done)
		watchTraySchemeOn(conn, func(light bool) { changes <- light })
	}()
	select {
	case <-read:
	case <-time.After(5 * time.Second):
		t.Fatal("watcher did not read the portal")
	}
	if err := starting.Close(); err != nil {
		t.Fatal(err)
	}
	portal := servePortal(t, addr, &fakePortal{values: map[string]any{portalAppearance + " " + portalSchemeKey: uint32(2)}})
	check := func(want bool) {
		t.Helper()
		select {
		case got := <-changes:
			if got != want {
				t.Fatalf("followed light=%v, want %v", got, want)
			}
		case <-time.After(5 * time.Second):
			t.Fatalf("never followed light=%v", want)
		}
	}
	check(true)
	if err := portal.Emit(portalPath, "org.freedesktop.portal.Settings.SettingChanged", portalAppearance, portalSchemeKey, dbus.MakeVariant(uint32(1))); err != nil {
		t.Fatal(err)
	}
	check(false)
	if err := conn.Close(); err != nil {
		t.Fatal(err)
	}
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("tray scheme watcher still active after closing the bus")
	}
}

func TestFollowTraySchemeKeepsTheLastTintOnAnUnknownRead(t *testing.T) {
	ch := make(chan *dbus.Signal, 5)
	const name = "org.freedesktop.DBus.NameOwnerChanged"
	ch <- &dbus.Signal{Name: name, Body: []any{"another service", "", ":1.1"}}
	ch <- &dbus.Signal{Name: name, Body: []any{portalDest, ":1.2", ""}}
	ch <- &dbus.Signal{Name: name, Body: []any{portalDest, "", ":1.3"}}
	ch <- &dbus.Signal{Name: name, Body: []any{portalDest, ":1.3", ":1.4"}}
	ch <- &dbus.Signal{Name: "org.freedesktop.portal.Settings.SettingChanged",
		Body: []any{portalAppearance, portalSchemeKey, dbus.MakeVariant(uint32(1))}}
	close(ch)

	reads := 0
	var tints []bool
	followTrayScheme(ch, func() (light, known bool) {
		reads++
		return reads == 2, reads == 2 // absent, becomes light, then unknown
	}, func(light bool) {
		tints = append(tints, light)
	})
	if reads != 3 || len(tints) != 2 || !tints[0] || tints[1] {
		t.Fatalf("reads = %d, tints = %v; want 3 reads and [light, dark]", reads, tints)
	}
}
