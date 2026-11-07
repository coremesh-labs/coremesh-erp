package export

import (
	"encoding/base64"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestTrack: Kennung, Bild und Seite schreiben (nur erlaubte Pfade); Ereignisse lesen und löschen.
func TestTrack(t *testing.T) {
	e := faust(t)
	dir := filepath.Join(t.TempDir(), "ablage")
	e.create(targetObject, map[string]any{"company_code": "1000", "code": "APP", "name": "Ablage der App", "kind": targetStore, "path": dir,
		"public_url": "https://faust.local:8443/files/ablage"})
	b64 := base64.StdEncoding.EncodeToString([]byte(`{"img":""}`))
	r := e.must(targetObject, "trackPut", map[string]any{"company_code": "1000", "code": "APP", "path": "k/abcdefghijklmnop1234", "content": b64})
	if r["public_url"] != "https://faust.local:8443/files/ablage/" {
		t.Fatalf("Adresse: %v", r)
	}
	if _, err := os.Stat(filepath.Join(dir, "k", "abcdefghijklmnop1234")); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{"i/start", "../x", "k/kurz", "app/index.html", "app/receipt.html", "s/" + strings.Repeat("a", 64) + ".png"} {
		if _, err := e.call(targetObject, "trackPut", map[string]any{"company_code": "1000", "code": "APP", "path": p, "content": b64}); err == nil {
			t.Errorf("Pfad %s angenommen", p)
		}
	}
	if err := os.MkdirAll(filepath.Join(dir, "e"), 0o755); err != nil {
		t.Fatal(err)
	}
	_ = os.WriteFile(filepath.Join(dir, "e", "1762500000000-abcdefghijklmnop1234-open"), []byte(`{"kind":"open"}`), 0o644)
	ev := e.must(targetObject, "trackEvents", map[string]any{"company_code": "1000", "code": "APP"})
	items, _ := ev["items"].([]any)
	if len(items) != 1 || items[0].(map[string]any)["path"] != "e/1762500000000-abcdefghijklmnop1234-open" {
		t.Fatalf("Ereignisse: %v", ev)
	}
	if ev := e.must(targetObject, "trackEvents", map[string]any{"company_code": "1000", "code": "APP"}); len(ev["items"].([]any)) != 0 {
		t.Fatal("nicht gelöscht")
	}
}
