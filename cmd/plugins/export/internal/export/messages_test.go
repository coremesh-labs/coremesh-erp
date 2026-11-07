package export

import (
	"crypto/ed25519"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/coremesh-labs/coremesh-erp/pkg/cm1"
)

// TestRueckkanal: Gretchen schreibt in der App eine Anmerkung zum Vorgang – das Gerät
// signiert mit dem Schlüssel aus seiner Startdatei, verschlüsselt für den Server und legt
// sie unter r/ ab; der Server prüft und gibt sie an Process.appNote. Abgewiesen werden:
// fremder Vorgang, unbekannte Art, gesperrtes Gerät, falsche Signatur.
func TestRueckkanal(t *testing.T) {
	e := faust(t)
	dir := filepath.Join(t.TempDir(), "ablage")
	e.m.cfg.KeyFile = filepath.Join(t.TempDir(), "keys", "master.key")
	e.at("2026-11-07")
	e.create(targetObject, map[string]any{"company_code": "1000", "code": "APP", "name": "Ablage der App", "kind": targetStore, "path": dir,
		"public_url": "https://faust.local:8443/files/ablage", "pwa_url": "https://faust.local:8443/app/"})
	e.h.processes["1000|SM-2026-0001"] = map[string]any{"process_id": "SM-2026-0001", "subject": "Wasserschaden Küche", "partner_id": "4712",
		"participants": []any{map[string]any{"rolle": "TENANT", "partner_id": "4712"}}}
	e.h.events = append(e.h.events, map[string]any{"seq": 1, "process_id": "SM-2026-0001", "event": "CREATED"})
	r := e.create(participantObject, map[string]any{"company_code": "1000", "name": "Gretchen", "partner_id": "4712", "target": "APP"})
	e.create(partRoleObject, map[string]any{"company_code": "1000", "participant_id": r["participant_id"], "role_no": 1, "role": "MIETER"})
	if _, err := e.m.db.Exec(e.ctx, "UPDATE export__module SET back_channel = ? WHERE module_id = ?", "VORGANG_ANMERKUNG", "vorgang"); err != nil {
		t.Fatal(err)
	}
	gretchen := newDevice(t, dir, e.must(participantObject, "setup", map[string]any{"id": "1000|TN-2026-0001"}))
	e.create(viewObject, map[string]any{"company_code": "1000", "view_id": "VG", "name": "Vorgänge für Mieter", "view_type": "VORGANG", "target": "APP"})
	e.must(viewObject, "compose", map[string]any{"id": "1000|VG", "data": map[string]any{}})
	e.m.storeTick(e.ctx)

	// Startdatei: Gerät mit Signaturschlüssel, Rückkanal mit Adresse
	var raw struct {
		Server struct {
			Rueckkanal struct{ Key, Public, Adresse string }
		}
		Geraet struct {
			Nr       int
			Signatur struct{ Key, Secret string }
		}
		Datasets []map[string]any
	}
	if _, err := gretchen.read("i/"+gretchen.link.Start, &raw); err != nil {
		t.Fatal(err)
	}
	if raw.Geraet.Nr != 1 || raw.Geraet.Signatur.Key == "" || raw.Server.Rueckkanal.Adresse != "https://faust.local:8443/files/ablage/r/" || len(raw.Datasets) != 1 {
		t.Fatalf("Startdatei: %+v", raw)
	}
	seed, _ := cm1.UnB64(raw.Geraet.Signatur.Secret)
	signer := &cm1.Signer{Name: raw.Geraet.Signatur.Key, Key: ed25519.NewKeyFromSeed(seed)}
	rcpt, err := cm1.Recipient(raw.Server.Rueckkanal.Public)
	if err != nil {
		t.Fatal(err)
	}
	ds := raw.Datasets[0]["id"].(string)
	send := func(id string, s *cm1.Signer, msg map[string]any) {
		t.Helper()
		msg["id"] = id
		j, _ := json.Marshal(msg)
		b, err := cm1.Seal(cm1.Header{Kind: cm1.KindMessage, Path: "r/" + id, Key: raw.Server.Rueckkanal.Key, ContentType: cm1.TypeMessage, Packing: cm1.PackGzip},
			j, rcpt, s, e.m.now())
		if err != nil {
			t.Fatal(err)
		}
		os.MkdirAll(filepath.Join(dir, "r"), 0o755)
		if err := os.WriteFile(filepath.Join(dir, "r", id), b, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	note := func(obj string) map[string]any {
		return map[string]any{"art": "VORGANG_ANMERKUNG", "erstellt": "2026-11-07T10:00:00Z", "modul": "vorgang",
			"bezug": map[string]any{"art": "VORGANG", "id": obj, "dataset": ds}, "daten": map[string]any{"text": "Es tropft wieder."}}
	}
	send("aaaaaaaaaaaaaaaa0001", signer, note("SM-2026-0001"))
	send("aaaaaaaaaaaaaaaa0002", signer, note("SM-2026-0002")) // sieht sie nicht
	unk := note("SM-2026-0001")
	unk["art"] = "FOTO"
	send("aaaaaaaaaaaaaaaa0003", signer, unk)
	_, other, _ := ed25519.GenerateKey(nil)
	send("aaaaaaaaaaaaaaaa0004", &cm1.Signer{Name: raw.Geraet.Signatur.Key, Key: other}, note("SM-2026-0001")) // falsche Signatur
	out := e.must(targetObject, "messages", map[string]any{"id": "1000|APP"})
	if out["message"] != "Ablage APP: 1 Nachrichten verarbeitet, 3 abgewiesen, 0 mit Fehler (werden wiederholt)" {
		t.Fatalf("abholen: %v", out["message"])
	}
	if len(e.h.appNotes) != 1 || e.h.appNotes[0]["object_id"] != "SM-2026-0001" || e.h.appNotes[0]["author"] != "Gretchen" ||
		e.h.appNotes[0]["ref"] != "aaaaaaaaaaaaaaaa0001" || e.h.appNotes[0]["data"].(map[string]any)["text"] != "Es tropft wieder." {
		t.Fatalf("an den Vorgang: %+v", e.h.appNotes)
	}
	if ents, _ := os.ReadDir(filepath.Join(dir, "r")); len(ents) != 0 {
		t.Fatalf("Ablage nicht geleert: %d", len(ents))
	}
	if n, _ := e.m.one(e.ctx, "SELECT COUNT(*) FROM export__message WHERE status = ?", msgRejected); toInt(n[0]) != 3 {
		t.Fatalf("abgewiesen: %v", n)
	}
	// noch einmal dieselbe Datei: nicht doppelt
	send("aaaaaaaaaaaaaaaa0001", signer, note("SM-2026-0001"))
	e.must(targetObject, "messages", map[string]any{"id": "1000|APP"})
	if len(e.h.appNotes) != 1 {
		t.Fatal("doppelt verarbeitet")
	}
	// Gerät gesperrt: abgewiesen
	e.must(deviceObject, "lock", map[string]any{"id": "1000|TN-2026-0001|1"})
	send("aaaaaaaaaaaaaaaa0005", signer, note("SM-2026-0001"))
	e.m.mu.Lock()
	res, err := e.m.fetchMessages(e.ctx, "1000", "APP")
	e.m.mu.Unlock()
	if err != nil || res.rejected != 1 || len(e.h.appNotes) != 1 {
		t.Fatalf("gesperrtes Gerät: %+v %v", res, err)
	}
}
