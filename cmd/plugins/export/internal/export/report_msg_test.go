package export

import (
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/coremesh-labs/coremesh-erp/pkg/cm1"
)

// TestMeldungAusDerApp (0.19.0): Modul „Melden“ (mitgeliefert für Mieter) schickt MELDUNG ohne
// Dataset-Bezug, mit Kennung als Bezug; eine große Datei geht ganz an das Fachmodul, im Eingang
// bleibt sie danach nur gekürzt.
func TestMeldungAusDerApp(t *testing.T) {
	e := faust(t)
	dir := filepath.Join(t.TempDir(), "ablage")
	e.m.cfg.KeyFile = filepath.Join(t.TempDir(), "keys", "master.key")
	e.at("2026-11-08")
	e.create(targetObject, map[string]any{"company_code": "1000", "code": "APP", "name": "Ablage der App", "kind": targetStore, "path": dir,
		"public_url": "https://faust.local:8443/files/ablage", "pwa_url": "https://faust.local:8443/app/"})
	r := e.create(participantObject, map[string]any{"company_code": "1000", "name": "Gretchen", "partner_id": "4712", "target": "APP"})
	e.create(partRoleObject, map[string]any{"company_code": "1000", "participant_id": r["participant_id"], "role_no": 1, "role": "MIETER"})
	gretchen := newDevice(t, dir, e.must(participantObject, "setup", map[string]any{"id": "1000|TN-2026-0001"}))
	e.m.storeTick(e.ctx)

	var raw struct {
		Server struct {
			Rueckkanal struct{ Key, Public string }
		}
		Geraet struct {
			Signatur struct{ Key, Secret string }
		}
		Modules []string
	}
	if _, err := gretchen.read("i/"+gretchen.link.Start, &raw); err != nil {
		t.Fatal(err)
	}
	has := false
	for _, m := range raw.Modules {
		has = has || m == "melden"
	}
	if !has {
		t.Fatalf("Mieterin ohne Modul Melden: %v", raw.Modules)
	}
	seed, _ := cm1.UnB64(raw.Geraet.Signatur.Secret)
	signer := &cm1.Signer{Name: raw.Geraet.Signatur.Key, Key: ed25519.NewKeyFromSeed(seed)}
	rcpt, err := cm1.Recipient(raw.Server.Rueckkanal.Public)
	if err != nil {
		t.Fatal(err)
	}
	foto := make([]byte, 300<<10)
	_, _ = rand.Read(foto)
	inhalt := base64.StdEncoding.EncodeToString(foto)
	id := "1762590000000-aaaaaaaaaaaaaaaa0001"
	msg := map[string]any{"id": id, "art": "MELDUNG", "erstellt": "2026-11-08T09:00:00Z", "modul": "melden",
		"bezug": map[string]any{"art": "MELDUNG", "id": "6f1c2b3a-0000-4000-8000-000000000001"},
		"daten": map[string]any{"schritt": "DATEI", "betreff": "Wasserfleck", "datei": map[string]any{"name": "decke.jpg", "typ": "image/jpeg", "inhalt": inhalt}}}
	j, _ := json.Marshal(msg)
	b, err := cm1.Seal(cm1.Header{Kind: cm1.KindMessage, Path: "r/" + id, Key: raw.Server.Rueckkanal.Key, ContentType: cm1.TypeMessage, Packing: cm1.PackGzip},
		j, rcpt, signer, e.m.now())
	if err != nil {
		t.Fatal(err)
	}
	_ = os.MkdirAll(filepath.Join(dir, "r"), 0o755)
	if err := os.WriteFile(filepath.Join(dir, "r", id), b, 0o644); err != nil {
		t.Fatal(err)
	}
	e.must(targetObject, "messages", map[string]any{"id": "1000|APP"})
	if len(e.h.reports) != 1 {
		t.Fatalf("an das Vorgangsmodul: %+v", e.h.reports)
	}
	p := e.h.reports[0]
	data, _ := p["data"].(map[string]any)
	datei, _ := data["datei"].(map[string]any)
	if p["object_id"] != "6f1c2b3a-0000-4000-8000-000000000001" || p["participant_id"] != "TN-2026-0001" || datei["inhalt"] != inhalt {
		t.Fatalf("Aufruf: object_id=%v participant=%v Inhalt %d Zeichen", p["object_id"], p["participant_id"], len(datei["inhalt"].(string)))
	}
	row, err := e.m.one(e.ctx, "SELECT status, content FROM export__message WHERE path = ?", "r/"+id)
	if err != nil || row == nil || row[0] != msgDone {
		t.Fatalf("Eingang: %v %v", row, err)
	}
	if c := row[1].(string); len(c) > 8<<10 || !strings.Contains(c, "gekürzt") || !strings.Contains(c, "decke.jpg") {
		t.Fatalf("Inhalt im Eingang nicht gekürzt (%d Zeichen)", len(c))
	}
}
