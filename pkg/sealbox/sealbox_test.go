package sealbox

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestSealOpen(t *testing.T) {
	path := filepath.Join(t.TempDir(), "keys", "test.key")
	b := &Box{Path: path}
	s, err := b.Seal("geheim ä")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(s, "x1:") || strings.Contains(s, "geheim") {
		t.Fatalf("Seal = %q", s)
	}
	if fi, err := os.Stat(path); err != nil || fi.Mode().Perm() != 0o600 {
		t.Fatalf("Schlüsseldatei: %v %v", fi, err)
	}
	// neue Box liest denselben Schlüssel
	p, err := (&Box{Path: path}).Open(s)
	if err != nil || p != "geheim ä" {
		t.Fatalf("Open = %q, %v", p, err)
	}
}

func TestMissingKeyInUse(t *testing.T) {
	b := &Box{Path: filepath.Join(t.TempDir(), "x.key"), InUse: func() bool { return true }}
	if _, err := b.Seal("a"); err == nil || !strings.Contains(err.Error(), "fehlt") {
		t.Fatalf("erwartet Fehler „fehlt“, bekam %v", err)
	}
}

func TestWrongKey(t *testing.T) {
	dir := t.TempDir()
	s, _ := (&Box{Path: filepath.Join(dir, "a.key")}).Seal("a")
	if _, err := (&Box{Path: filepath.Join(dir, "b.key")}).Open(s); err == nil {
		t.Fatal("anderer Schlüssel darf nicht öffnen")
	}
}
