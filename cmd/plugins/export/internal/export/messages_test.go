package export

import (
	"crypto/ed25519"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/coremesh-labs/coremesh-erp/pkg/cm1"
)

// TestRueckkanal: Gretchen schreibt in der App Anmerkungen zu ihren Vorgängen – das Gerät
// signiert mit dem Schlüssel aus seiner Startdatei, verschlüsselt für den Server und legt
// sie unter r/<zeit>-<id> ab. Der Server übernimmt sie in den Eingang (Queue), löscht sie in
// der Ablage und verarbeitet sie nach dem Zeitstempel, je Vorgang eine eigene Warteschlange.
func TestRueckkanal(t *testing.T) {
	e := faust(t)
	dir := filepath.Join(t.TempDir(), "ablage")
	e.m.cfg.KeyFile = filepath.Join(t.TempDir(), "keys", "master.key")
	e.at("2026-11-07")
	e.create(targetObject, map[string]any{"company_code": "1000", "code": "APP", "name": "Ablage der App", "kind": targetStore, "path": dir,
		"public_url": "https://faust.local:8443/files/ablage", "pwa_url": "https://faust.local:8443/app/"})
	for i, id := range []string{"SM-2026-0001", "SM-2026-0003"} {
		e.h.processes["1000|"+id] = map[string]any{"process_id": id, "subject": "Wasserschaden " + id, "partner_id": "4712",
			"participants": []any{map[string]any{"rolle": "TENANT", "partner_id": "4712"}}}
		e.h.events = append(e.h.events, map[string]any{"seq": i + 1, "process_id": id, "event": "CREATED"})
	}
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
	if raw.Geraet.Nr != 1 || raw.Geraet.Signatur.Key == "" || raw.Server.Rueckkanal.Adresse != "https://faust.local:8443/files/ablage/r/" || len(raw.Datasets) != 2 {
		t.Fatalf("Startdatei: %+v", raw)
	}
	seed, _ := cm1.UnB64(raw.Geraet.Signatur.Secret)
	signer := &cm1.Signer{Name: raw.Geraet.Signatur.Key, Key: ed25519.NewKeyFromSeed(seed)}
	rcpt, err := cm1.Recipient(raw.Server.Rueckkanal.Public)
	if err != nil {
		t.Fatal(err)
	}
	dsOf := map[string]string{}
	for _, d := range raw.Datasets {
		dsOf[strings.TrimPrefix(d["name"].(string), "Vorgang ")] = d["id"].(string)
	}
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
	note := func(obj, text string) map[string]any {
		ds := dsOf[obj]
		if ds == "" {
			ds = dsOf["SM-2026-0001"]
		}
		return map[string]any{"art": "VORGANG_ANMERKUNG", "erstellt": "2026-11-07T10:00:00Z", "modul": "vorgang",
			"bezug": map[string]any{"art": "VORGANG", "id": obj, "dataset": ds}, "daten": map[string]any{"text": text}}
	}
	run := func(want string) {
		t.Helper()
		if out := e.must(targetObject, "messages", map[string]any{"id": "1000|APP"}); out["message"] != want {
			t.Fatalf("abholen:\n got %v\nwant %s", out["message"], want)
		}
	}
	row := func(id string) (status, result, content string) {
		t.Helper()
		r, err := e.m.one(e.ctx, "SELECT status, COALESCE(result, ''), COALESCE(content, '') FROM export__message WHERE company_code = ? AND path = ?", "1000", "r/"+id)
		if err != nil || r == nil {
			t.Fatalf("Nachricht %s: %v %v", id, r, err)
		}
		return r[0].(string), r[1].(string), r[2].(string)
	}
	texts := func() []string {
		var out []string
		for _, n := range e.h.appNotes {
			out = append(out, n["data"].(map[string]any)["text"].(string))
		}
		return out
	}

	// 1. abholen: gültig, fremder Vorgang, unbekannte Art, falsche Signatur
	send("1762509600001-aaaaaaaaaaaaaaaa0001", signer, note("SM-2026-0001", "Es tropft wieder."))
	send("1762509600002-aaaaaaaaaaaaaaaa0002", signer, note("SM-2026-0002", "fremd")) // sieht sie nicht
	unk := note("SM-2026-0001", "Foto")
	unk["art"] = "FOTO"
	send("1762509600003-aaaaaaaaaaaaaaaa0003", signer, unk)
	_, other, _ := ed25519.GenerateKey(nil)
	send("1762509600004-aaaaaaaaaaaaaaaa0004", &cm1.Signer{Name: raw.Geraet.Signatur.Key, Key: other}, note("SM-2026-0001", "Gefälscht"))
	run("Ablage APP: 4 abgeholt, 1 ungültig (nicht berücksichtigt), 1 verarbeitet, 2 abgewiesen")
	if len(e.h.appNotes) != 1 || e.h.appNotes[0]["object_id"] != "SM-2026-0001" || e.h.appNotes[0]["author"] != "Gretchen" ||
		e.h.appNotes[0]["ref"] != "1762509600001-aaaaaaaaaaaaaaaa0001" || texts()[0] != "Es tropft wieder." || e.h.appNotes[0]["erstellt"] != "2026-11-07T10:00:00Z" {
		t.Fatalf("an den Vorgang: %+v", e.h.appNotes)
	}
	if ents, _ := os.ReadDir(filepath.Join(dir, "r")); len(ents) != 0 {
		t.Fatalf("Ablage nicht geleert: %d", len(ents))
	}
	// ungültig: zur Kontrolle sichtbar, mit Inhalt, nicht verarbeitet
	if st, res, c := row("1762509600004-aaaaaaaaaaaaaaaa0004"); st != msgInvalid || res != "Signatur ungültig" || !strings.Contains(c, "Gefälscht") {
		t.Fatalf("ungültige Signatur: %s %s %s", st, res, c)
	}
	if st, _, c := row("1762509600001-aaaaaaaaaaaaaaaa0001"); st != msgDone || !strings.Contains(c, `"text": "Es tropft wieder."`) {
		t.Fatalf("Inhalt im Eingang: %s %s", st, c)
	}
	// noch einmal dieselbe Datei: nicht doppelt, nur gelöscht
	send("1762509600001-aaaaaaaaaaaaaaaa0001", signer, note("SM-2026-0001", "Es tropft wieder."))
	run("Ablage APP: keine neuen Nachrichten")
	if ents, _ := os.ReadDir(filepath.Join(dir, "r")); len(ents) != 0 || len(e.h.appNotes) != 1 {
		t.Fatal("doppelt verarbeitet bzw. nicht gelöscht")
	}

	// 2. je Vorgang eine Warteschlange: SM-2026-0001 scheitert, SM-2026-0003 läuft weiter;
	// Reihenfolge nach Zeitstempel, nicht nach Namen
	e.h.appDown = map[string]bool{"SM-2026-0001": true}
	send("1762509700005-zzzzzzzzzzzzzzzz0005", signer, note("SM-2026-0001", "erste"))
	send("1762509700006-aaaaaaaaaaaaaaaa0006", signer, note("SM-2026-0001", "zweite"))
	send("1762509700007-bbbbbbbbbbbbbbbb0007", signer, note("SM-2026-0003", "andere"))
	run("Ablage APP: 3 abgeholt, 1 verarbeitet, 1 mit Fehler (werden wiederholt), 1 warten auf eine frühere Nachricht zum selben Objekt")
	if got := texts(); len(got) != 2 || got[1] != "andere" {
		t.Fatalf("andere Warteschlange: %v", got)
	}
	// vor dem nächsten Versuch nichts; nach 15 Minuten der zweite Versuch → angehalten (2 Versuche)
	e.must(targetObject, "update", map[string]any{"id": "1000|APP", "data": map[string]any{"msg_retries": 2}})
	run("Ablage APP: 1 warten auf eine frühere Nachricht zum selben Objekt")
	base := e.m.now()
	e.m.now = func() time.Time { return base.Add(16 * time.Minute) }
	run("Ablage APP: 1 angehalten, 1 warten auf eine frühere Nachricht zum selben Objekt")
	if st, res, _ := row("1762509700005-zzzzzzzzzzzzzzzz0005"); st != msgStopped || !strings.Contains(res, "nach 2 Versuchen angehalten") {
		t.Fatalf("angehalten: %s %s", st, res)
	}
	// erneut verarbeiten, nachdem der Fehler behoben ist: erst die erste, dann die zweite
	e.h.appDown = nil
	out := e.must(messageObject, "retry", map[string]any{"id": "1000|r/1762509700005-zzzzzzzzzzzzzzzz0005"})
	if !strings.HasPrefix(out["message"].(string), "Nachricht: verarbeitet – Anmerkung im Verlauf; Warteschlangen: 2 verarbeitet") {
		t.Fatalf("erneut: %v", out["message"])
	}
	if got := texts(); len(got) != 4 || got[2] != "erste" || got[3] != "zweite" {
		t.Fatalf("Reihenfolge: %v", got)
	}
	if _, err := e.call(messageObject, "retry", map[string]any{"id": "1000|r/1762509700005-zzzzzzzzzzzzzzzz0005"}); err == nil {
		t.Fatal("verarbeitete Nachricht erneut verarbeitet")
	}

	// 3. abbrechen: die Warteschlange läuft danach weiter
	e.h.appDown = map[string]bool{"SM-2026-0003": true}
	send("1762509800008-cccccccccccccccc0008", signer, note("SM-2026-0003", "hängt"))
	send("1762509800009-cccccccccccccccc0009", signer, note("SM-2026-0003", "danach"))
	run("Ablage APP: 2 abgeholt, 1 mit Fehler (werden wiederholt), 1 warten auf eine frühere Nachricht zum selben Objekt")
	e.h.appDown = nil
	e.must(messageObject, "cancel", map[string]any{"id": "1000|r/1762509800008-cccccccccccccccc0008", "data": map[string]any{"cancel_note": "doppelt geschickt"}})
	if st, res, _ := row("1762509800008-cccccccccccccccc0008"); st != msgCancelled || !strings.HasSuffix(res, ": doppelt geschickt") {
		t.Fatalf("abgebrochen: %s %s", st, res)
	}
	if got := texts(); len(got) != 5 || got[4] != "danach" {
		t.Fatalf("nach dem Abbrechen: %v", got)
	}

	// 4. gesperrtes Gerät: Schlüssel widerrufen – ungültig, zur Kontrolle sichtbar
	e.must(deviceObject, "lock", map[string]any{"id": "1000|TN-2026-0001|1"})
	send("1762509900010-dddddddddddddddd0010", signer, note("SM-2026-0001", "gesperrt"))
	e.m.mu.Lock()
	res, err := e.m.runInbox(e.ctx, "1000", "APP")
	e.m.mu.Unlock()
	if err != nil || res.fetched != 1 || res.invalid != 1 || len(e.h.appNotes) != 5 {
		t.Fatalf("gesperrtes Gerät: %+v %v", res, err)
	}
	if st, r, c := row("1762509900010-dddddddddddddddd0010"); st != msgInvalid || !strings.HasPrefix(r, "Schlüssel des Geräts widerrufen") || !strings.Contains(c, "gesperrt") {
		t.Fatalf("gesperrtes Gerät: %s %s", st, r)
	}

	// 5. aufräumen: verarbeitete nach den eingestellten Tagen, alles andere bleibt sichtbar
	e.must(targetObject, "update", map[string]any{"id": "1000|APP", "data": map[string]any{"msg_keep_days": 2}})
	e.m.now = func() time.Time { return base.Add(72 * time.Hour) }
	run("Ablage APP: 5 verarbeitete gelöscht")
	if n, _ := e.m.one(e.ctx, "SELECT COUNT(*), SUM(CASE WHEN status = ? THEN 1 ELSE 0 END) FROM export__message", msgDone); toInt(n[0]) != 5 || toInt(n[1]) != 0 {
		t.Fatalf("nach dem Aufräumen: %v", n)
	}
}

// TestInboxTick: Der Zeitgeber holt im Takt des Ziels ab.
func TestInboxTick(t *testing.T) {
	e := faust(t)
	e.at("2026-11-07")
	e.create(targetObject, map[string]any{"company_code": "1000", "code": "APP", "name": "Ablage der App", "kind": targetStore, "path": filepath.Join(t.TempDir(), "ablage"),
		"public_url": "https://faust.local:8443/files/ablage", "pwa_url": "https://faust.local:8443/app/", "msg_minutes": 3})
	e.m.inboxTick(e.ctx)
	first := e.m.inboxAt["1000|APP"]
	base := e.m.now()
	e.m.now = func() time.Time { return base.Add(2 * time.Minute) }
	e.m.inboxTick(e.ctx)
	if !e.m.inboxAt["1000|APP"].Equal(first) {
		t.Fatal("vor dem Takt abgeholt")
	}
	e.m.now = func() time.Time { return base.Add(3 * time.Minute) }
	e.m.inboxTick(e.ctx)
	if !e.m.inboxAt["1000|APP"].Equal(base.Add(3 * time.Minute)) {
		t.Fatal("nach dem Takt nicht abgeholt")
	}
}
