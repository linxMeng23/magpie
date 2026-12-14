package edit

import (
	"bytes"
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

func TestReplaceIfUnchanged(t *testing.T) {
	p := filepath.Join(t.TempDir(), "cfg")
	buf := []byte("old")
	missing, err := ReadRevision(p)
	if err != nil || missing.Bytes() != nil {
		t.Fatalf("missing: %v", err)
	}
	// nil is not the same as a present zero-length file.
	empty, err := missing.ReplaceIfUnchanged([]byte{})
	if err != nil || empty.Bytes() == nil {
		t.Fatalf("create: %v, %v", empty, err)
	}
	if st, err := os.Stat(p); err != nil || runtime.GOOS != "windows" && st.Mode().Perm() != 0o600 {
		t.Fatalf("not a private file: %v, %v", st, err)
	}
	if _, err := missing.ReplaceIfUnchanged(buf); err == nil {
		t.Fatal("overwrote a file created by another editor")
	}
	current, err := empty.ReplaceIfUnchanged(buf)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := empty.ReplaceIfUnchanged(nil); err == nil || read(t, p) != string(buf) {
		t.Fatal("removed the edited file")
	}
	if _, err := current.ReplaceIfUnchanged(nil); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(p); !os.IsNotExist(err) {
		t.Fatalf("remove: %v", err)
	}
	if _, err := empty.ReplaceIfUnchanged(buf); err == nil {
		t.Fatal("replaced a file removed by another editor")
	}
}

func TestReplaceIfUnchangedUsesWrittenBytes(t *testing.T) {
	p := filepath.Join(t.TempDir(), "cfg")
	before := []byte("\ufefforiginal")
	if err := os.WriteFile(p, before, 0o600); err != nil {
		t.Fatal(err)
	}
	original, err := ReadRevision(p)
	if err != nil {
		t.Fatal(err)
	}
	var got Revision
	err = Filtered(func(path string, b []byte) []byte {
		if filepath.Base(path) == "cfg" {
			return []byte("filtered")
		}
		return b
	}, func() error {
		var err error
		got, err = original.ReplaceIfUnchanged([]byte("planned"))
		if err != nil {
			return err
		}
		if !bytes.Equal(got.Bytes(), []byte("\ufefffiltered")) || read(t, p) != string(got.Bytes()) {
			t.Fatalf("filtered write: %q", got.Bytes())
		}
		return got.Restore(original)
	})
	if err != nil || read(t, p) != string(before) {
		t.Fatalf("guarded undo: %v", err)
	}
}

func TestReplaceIfUnchangedFollowsLink(t *testing.T) {
	dir := t.TempDir()
	target, p := filepath.Join(dir, "private", "real"), filepath.Join(dir, "link")
	linkTo(t, target, p)
	missing, err := ReadRevision(p)
	if err != nil {
		t.Fatal(err)
	}
	written, err := missing.ReplaceIfUnchanged([]byte("one"))
	if err != nil {
		t.Fatal(err)
	}
	isLink(t, p)
	if runtime.GOOS != "windows" {
		st, err := os.Stat(filepath.Dir(target))
		if err != nil || st.Mode().Perm()&0o077 != 0 {
			t.Fatalf("exposed new folder: %v %v", st, err)
		}
	}
	if read(t, target) != "one" {
		t.Fatal("target did not receive the write")
	}
	if _, err := written.ReplaceIfUnchanged(nil); err != nil {
		t.Fatal(err)
	}
	isLink(t, p)
	if _, err := os.Stat(target); !os.IsNotExist(err) {
		t.Fatalf("undo: %v", err)
	}
}

func TestRevisionThroughLinkedDirectory(t *testing.T) {
	dir := t.TempDir()
	one, two := filepath.Join(dir, "one"), filepath.Join(dir, "two")
	for _, d := range []string{one, two} {
		if err := os.Mkdir(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	link := filepath.Join(dir, "link")
	linkTo(t, one, link)
	path := filepath.Join(link, "missing")
	rev, err := ReadRevision(path)
	if err != nil {
		t.Fatal(err)
	}
	written, err := rev.ReplaceIfUnchanged([]byte("data"))
	if err != nil {
		t.Fatal(err)
	}
	if err := written.Restore(rev); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(link); err != nil {
		t.Fatal(err)
	}
	linkTo(t, two, link)
	if _, err := rev.ReplaceIfUnchanged([]byte("data")); err == nil {
		t.Fatal("followed retargeted parent")
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("wrote through changed link: %v", err)
	}
}
