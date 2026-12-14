package agent

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/yetone/magpie/internal/edit"
)

const guardedOpenClawConfig = `{"agents":{"defaults":{"model":"native/start","models":{}}}}`

func TestOpenClawEditedPrimary(t *testing.T) {
	for _, body := range []string{guardedOpenClawConfig, openClawConfig} {
		home, path := openClawHomeWith(t, body)
		a := openClaw(home)
		if err := a.Pick("model", "magpie/kimi/k2"); err != nil {
			t.Fatal(err)
		}
		k := openClawModel
		if body == openClawConfig {
			k += ".primary"
		}
		if err := edit.SetJSON(path, edit.KV{Path: k, Value: "magpie/kimi/k2.5-vision"}); err != nil {
			t.Fatal(err)
		}
		before := readFile(path)
		if err := a.Disconnect(); err == nil || !strings.Contains(err.Error(), openClawModel) {
			t.Errorf("expected a primary conflict, got %v", err)
		}
		if readFile(path) != before {
			t.Fatal("Disconnect discarded an external pick or removed the provider it needs")
		}
		if err := edit.SetJSON(path, edit.KV{Path: k, Value: "magpie/kimi/k2"}); err != nil {
			t.Fatal(err)
		}
		if err := a.Disconnect(); err != nil {
			t.Fatal(err)
		}
		if readFile(path) != body {
			t.Fatal("retry did not restore the original")
		}
	}
}

func TestOpenClawReadOnly(t *testing.T) {
	home, path := openClawHomeWith(t, guardedOpenClawConfig)
	a := openClaw(home)
	for _, pick := range []string{"magpie/kimi/k2", ""} {
		before := readFile(path)
		if err := os.Chmod(path, 0o444); err != nil {
			t.Fatal(err)
		}
		err := a.Field("model").Set(pick)
		if e := os.Chmod(path, 0o600); e != nil {
			t.Fatal(e)
		}
		if err == nil || readFile(path) != before {
			t.Fatalf("read-only edit %q did not fail safely: %v", pick, err)
		}
		if err := a.Field("model").Set(pick); err != nil {
			t.Fatal(err)
		}
	}
	if readFile(path) != guardedOpenClawConfig {
		t.Fatal("retry discarded the original")
	}
}

// A non-cooperating writer changes the file while Magpie is planning its
// edit, after the plan is complete, or while a failed stash update rolls back.
// None of those writes may be reverted to the stale snapshot.
func TestOpenClawConcurrentChange(t *testing.T) {
	const external = `{"agents":{"defaults":{"model":"native/external"}},"other":"keep"}`
	for _, stage := range []string{"planning", "commit", "rollback"} {
		t.Run(stage, func(t *testing.T) {
			home, path := openClawHomeWith(t, guardedOpenClawConfig)
			f := openClaw(home).Field("model")
			if stage == "rollback" {
				if err := f.Set("magpie/kimi/k2"); err != nil {
					t.Fatal(err)
				}
			}
			injected := false
			err := edit.Filtered(func(p string, data []byte) []byte {
				target := filepath.Base(stashPath())
				if stage == "commit" {
					target = filepath.Base(path)
				}
				if !injected && filepath.Base(p) == target {
					injected = true
					if err := os.WriteFile(path, []byte(external), 0o600); err != nil {
						t.Fatal(err)
					}
				}
				return data
			}, func() error {
				if stage == "rollback" {
					ok, err := failRestoreOnce(t, stashPath(), "{", func() error { return f.Set("") })
					if !ok {
						t.Fatal("could not inject a failed stash write")
					}
					return err
				}
				return f.Set("magpie/kimi/k2")
			})
			if !injected || err == nil || readFile(path) != external {
				t.Fatalf("external edit not protected: injected=%v, err=%v, preserved=%v", injected, err, readFile(path) == external)
			}
			if stage != "rollback" {
				if err := f.Set("magpie/kimi/k2"); err != nil {
					t.Fatal(err)
				}
				if err := f.Set(""); err != nil || readFile(path) != external {
					t.Fatalf("retry did not restore the new original: %v", err)
				}
			}
		})
	}
}

func TestOpenClawBlankIsNotMissing(t *testing.T) {
	for _, body := range []string{"", " \n", "\ufeff\r\n"} {
		home, path := openClawHomeWith(t, "{}")
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		f := openClaw(home).Field("model")
		if err := f.Set("magpie/kimi/k2"); err != nil {
			t.Fatal(err)
		}
		if err := f.Set(""); err != nil {
			t.Fatal(err)
		}
		if b, err := os.ReadFile(path); err != nil || !bytes.Equal(b, []byte(body)) {
			t.Fatalf("pre-existing blank file: %q, err=%v", b, err)
		}
	}
}

// Older stashes identify the ref they added, but an even older one records
// only the original native choice, not which magpie model was last picked.
func TestOpenClawLegacyPrimary(t *testing.T) {
	for _, added := range []bool{true, false} {
		home, path := openClawHomeWith(t, guardedOpenClawConfig)
		f := openClaw(home).Field("model")
		if err := f.Set("magpie/kimi/k2"); err != nil {
			t.Fatal(err)
		}
		key := here(home).key("openclaw:" + path + ":model")
		entry := `{"had":true,"model":"native/start","made":["models","models.providers"]`
		if added {
			entry += `,"added":"magpie/kimi/k2"`
		}
		stash(map[string]string{key: entry + "}"})
		wired := readFile(path)
		err := f.Set("")
		if added {
			if err != nil || readFile(path) != guardedOpenClawConfig {
				t.Fatalf("known legacy model could not be removed: %v", err)
			}
		} else if err == nil || readFile(path) != wired {
			t.Fatalf("legacy primary removed without evidence: %v", err)
		}
	}
}

func TestOpenClawJSONCRollback(t *testing.T) {
	const original = "\ufeff{\r\n  // keep my notes\r\n  \"other\": true,\r\n  \"agents\": {\"defaults\":{\"model\":\"native/start\",\"models\":{}}}\r\n}\r\n"
	home, path := openClawHomeWith(t, original)
	f := openClaw(home).Field("model")
	if err := f.Set("magpie/kimi/k2"); err != nil {
		t.Fatal(err)
	}
	wired := readFile(path)
	if !strings.HasPrefix(wired, "\ufeff") || !strings.Contains(wired, "// keep my notes\r\n") {
		t.Fatal("BOM or comment lost on pick")
	}
	ok, err := failRestoreOnce(t, stashPath(), "{", func() error { return f.Set("") })
	if !ok || err == nil || readFile(path) != wired {
		t.Fatalf("rollback did not preserve exact JSONC bytes: %v", err)
	}
	if err := f.Set(""); err != nil || readFile(path) != original {
		t.Fatalf("retry changed original JSONC: %v", err)
	}
}

func TestOpenClawChangedSymlink(t *testing.T) {
	for _, stage := range []string{"planning", "commit"} {
		t.Run(stage, func(t *testing.T) {
			home, path := openClawHomeWith(t, guardedOpenClawConfig)
			first, second := path+".first", path+".second"
			if err := os.Rename(path, first); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(first, path); err != nil {
				t.Skip("no symlinks here:", err)
			}
			writeFile(t, second, guardedOpenClawConfig)
			f := openClaw(home).Field("model")
			changed := false
			err := edit.Filtered(func(p string, b []byte) []byte {
				at := filepath.Base(stashPath())
				if stage == "commit" {
					at = filepath.Base(first)
				}
				if !changed && filepath.Base(p) == at {
					changed = true
					if err := os.Remove(path); err != nil {
						t.Fatal(err)
					}
					if err := os.Symlink(second, path); err != nil {
						t.Fatal(err)
					}
				}
				return b
			}, func() error { return f.Set("magpie/kimi/k2") })
			if !changed || err == nil || readFile(first) != guardedOpenClawConfig || readFile(second) != guardedOpenClawConfig || !edit.IsLink(path) {
				t.Fatalf("edit followed a retargeted link: changed=%v err=%v", changed, err)
			}
		})
	}
}

// Unlinking only the config name could leave magpie's provider and key in
// another name for the same file. Keep the recovery record until resolved.
func TestOpenClawNewHardLink(t *testing.T) {
	home, path := openClawHomeWith(t, "")
	f := openClaw(home).Field("model")
	if err := f.Set("magpie/kimi/k2"); err != nil {
		t.Fatal(err)
	}
	before := readFile(path)
	other := path + ".also"
	if err := os.Link(path, other); err != nil {
		t.Skip("no hard links:", err)
	}
	if err := f.Set(""); err == nil || readFile(path) != before || readFile(other) != before {
		t.Fatalf("unlinked a shared config: %v", err)
	}
	if err := os.Remove(other); err != nil {
		t.Fatal(err)
	}
	if err := f.Set(""); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("retry: %v", err)
	}
}

// If a post-write step fails, a concurrent change must not discard the
// original choice. A later native selection still takes precedence.
func TestOpenClawFailedFirstRollback(t *testing.T) {
	for _, want := range []string{"native/start", "native/later"} {
		t.Run(want, func(t *testing.T) {
			home, path := openClawHomeWith(t, guardedOpenClawConfig)
			at := here(home)
			at.chmod = func(string) error {
				edits := []edit.KV{{Path: "external", Value: true}}
				if want == "native/later" {
					edits = append(edits, edit.KV{Path: openClawModel, Value: want})
				}
				if err := edit.SetJSON(path, edits...); err != nil {
					t.Fatal(err)
				}
				return os.ErrPermission
			}
			if err := openClawAt(at).Field("model").Set("magpie/kimi/k2"); err == nil {
				t.Fatal("expected chmod failure")
			}
			if !strings.Contains(readFile(path), "external") {
				t.Fatal("external edit lost")
			}
			stashHolds(t, "native/start")
			f := openClaw(home).Field("model")
			if err := f.Set("magpie/kimi/k2"); err != nil {
				t.Fatal(err)
			}
			if err := f.Set(""); err != nil {
				t.Fatal(err)
			}
			if f.Get() != want || !strings.Contains(readFile(path), "external") {
				t.Fatalf("retry got %q; want %q with the external edit", f.Get(), want)
			}
		})
	}
}
