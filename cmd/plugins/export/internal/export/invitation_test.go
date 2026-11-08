package export

import (
	"bytes"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"filippo.io/age"
	"github.com/coremesh-labs/coremesh-erp/pkg/cm1"
	"github.com/coremesh-labs/coremesh/pkg/sdk/crud"
)

// TestInvitation (0.16.0, Meldung, QR-Sperre und „Neu einladen …“ seit 0.17.0): Einladung – Link per Mail (Text und QR-Code), Code per Brief;
// ohne Mailadresse zwei Briefe; Aktenfassung ohne Code im DMS; Einladungsdatei mit dem Code
// verschlüsselt, eingelöst über die Nachricht EINLADUNG; Ablauf und Widerruf löschen sie.
func TestInvitation(t *testing.T) {
	e := faust(t)
	dir := filepath.Join(t.TempDir(), "ablage")
	e.m.cfg.KeyFile = filepath.Join(t.TempDir(), "keys", "master.key")
	e.at("2026-11-08")
	e.create(targetObject, map[string]any{"company_code": "1000", "code": "APP", "name": "Ablage der App", "kind": targetStore, "path": dir,
		"public_url": "https://faust.local:8443/files/ablage", "pwa_url": "https://faust.local:8443/app/"})
	e.must(roleObject, "update", map[string]any{"id": "1000|MIETER", "data": map[string]any{"invite_doc_type": "LETTER", "invite_file_account": "7.1.2", "invite_days": 14}})
	e.h.partners["4713"], e.h.emails["4713"] = "Gretchen", "gretchen@example.org"
	e.h.partners["4714"] = "Valentin"
	add := func(name, partner string) string {
		r := e.create(participantObject, map[string]any{"company_code": "1000", "name": name, "target": "APP", "partner_id": partner})
		e.create(partRoleObject, map[string]any{"company_code": "1000", "participant_id": r["participant_id"], "role_no": 1, "role": "MIETER"})
		return "1000|" + r["participant_id"].(string)
	}
	gretchen := add("Margarete Gretchen", "4713")
	valentin := add("Valentin", "4714")
	ohne := add("Ohne Partner", "")

	if _, err := e.call(participantObject, "invite", map[string]any{"id": ohne, "data": map[string]any{}}); err == nil || !strings.Contains(err.Error(), "Geschäftspartner fehlt") {
		t.Fatalf("ohne Partner: %v", err)
	}

	// Gretchen: Link per Mail, Code per Brief
	r := e.must(participantObject, "invite", map[string]any{"id": gretchen, "data": map[string]any{"invite_device": "Handy"}})
	if !strings.Contains(r["message"].(string), "Link per Mail PA-2026-0001") || r["download"] == nil {
		t.Fatalf("Einladung: %v", r)
	}
	inv, _ := e.m.one(e.ctx, "SELECT invitation_id, status, channel, device_no, valid_until, mail_out, letter_job, letter_doc, file_path FROM export__invitation WHERE participant_id = ?", "TN-2026-0001")
	if inv == nil || inv[0] != "EL-2026-0001" || inv[1] != invOpen || inv[2] != chMailLetter || toInt(inv[3]) != 1 || inv[4] != "2026-11-22" ||
		inv[5] != "PA-2026-0001" || inv[6] != "1000-2026-000001" || inv[7] != "7.1.2:Einladung" {
		t.Fatalf("Einladung: %v", inv)
	}
	mail := e.h.mails[0]
	qr := mail["qr"].([]any)[0].(map[string]any)
	link := qr["text"].(string)
	body := mail["body"].(string)
	if !strings.HasPrefix(link, "https://faust.local:8443/app/#inv:") || !strings.Contains(body, "[App einrichten]("+link+")") || !strings.Contains(body, "22.11.2026") ||
		mail["partner_id"] != "4713" || mail["recipients"] != "gretchen@example.org" || mail["send"] != true {
		t.Fatalf("Mail: %v", mail)
	}
	letters := e.h.renders[0]["data"].(map[string]any)["letters"].([]any)
	code := letters[0].(map[string]any)["code"].(string)
	if len(letters) != 1 || len(code) != 14 || letters[0].(map[string]any)["link_by"] != "mail" || letters[0].(map[string]any)["link_to"] != "gretchen@example.org" {
		t.Fatalf("Brief: %v", letters)
	}
	if strings.Contains(body, code) || strings.Contains(link, normCode(code)) {
		t.Fatal("Code in der Mail")
	}
	// Aktenfassung ohne Code
	file := e.h.renders[1]["data"].(map[string]any)["letters"].([]any)[0].(map[string]any)
	if file["masked"] != true || file["code"] != nil || e.h.stored[0]["file_account"] != "7.1.2" || e.h.stored[0]["doc_type"] != "LETTER" {
		t.Fatalf("Aktenfassung: %v / %v", file, e.h.stored[0])
	}
	files := e.h.renders[0]["data"].(map[string]any)["files"].([]any)
	if len(files) != 2 {
		t.Fatalf("QR-Bilder: %v", files)
	}

	// die App: Link lesen, Datei holen, mit dem Code entschlüsseln
	frag := strings.TrimPrefix(link, "https://faust.local:8443/app/#inv:")
	raw, err := cm1.UnB64(frag)
	if err != nil {
		t.Fatal(err)
	}
	var il struct {
		A, I, N string
	}
	if err := json.Unmarshal(raw, &il); err != nil || il.A != "https://faust.local:8443/files/ablage/" || il.N != "Margarete Gretchen" {
		t.Fatalf("Link: %s", raw)
	}
	sealed, err := os.ReadFile(filepath.Join(dir, "i", il.I))
	if err != nil {
		t.Fatal(err)
	}
	open := func(c string) (cm1.SetupLink, error) {
		id, err := age.NewScryptIdentity(normCode(c))
		if err != nil {
			return cm1.SetupLink{}, err
		}
		rd, err := age.Decrypt(bytes.NewReader(sealed), id)
		if err != nil {
			return cm1.SetupLink{}, err
		}
		b, _ := io.ReadAll(rd)
		var l cm1.SetupLink
		return l, json.Unmarshal(b, &l)
	}
	if _, err := open("AAAA-BBBB-CCCC"); err == nil {
		t.Fatal("falscher Code entschlüsselt")
	}
	sl, err := open(strings.ToLower(code))
	if err != nil {
		t.Fatal(err)
	}
	dev := newDevice(t, dir, map[string]any{"copy": []map[string]any{{"value": sl.URL("https://faust.local:8443/app/")}}})
	if dev.start().Teilnehmer["name"] != "Margarete Gretchen" {
		t.Fatal("Startdatei nach der Einladung")
	}
	// eingelöst (Nachricht EINLADUNG): Datei weg
	e.must(invitationObject, "redeem", map[string]any{"company_code": "1000", "participant_id": "TN-2026-0001", "device_no": 1, "data": map[string]any{}})
	if st, _ := e.m.one(e.ctx, "SELECT status, redeemed_at FROM export__invitation WHERE invitation_id = ?", "EL-2026-0001"); st[0] != invRedeemed || st[1] == nil {
		t.Fatalf("eingelöst: %v", st)
	}
	if _, err := os.Stat(filepath.Join(dir, "i", il.I)); !os.IsNotExist(err) {
		t.Fatal("Einladungsdatei nach dem Einlösen noch da")
	}
	// seit 0.17.0: Meldung „App eingerichtet“ per Mail
	if len(e.h.mails) != 2 || !strings.Contains(e.h.mails[1]["body"].(string), "Gerät: Handy") || e.h.mails[1]["subject"] != defaultDoneSubject ||
		e.str("SELECT notified FROM export__invitation WHERE invitation_id = ?", "EL-2026-0001") != "PA-2026-0002" {
		t.Fatalf("Meldung: %v", e.h.mails[1:])
	}

	// Valentin ohne Mailadresse: zwei Briefe, keine Mail
	r = e.must(participantObject, "invite", map[string]any{"id": valentin, "data": map[string]any{}})
	if len(e.h.mails) != 2 || !strings.Contains(r["message"].(string), "zwei Briefe") {
		t.Fatalf("Valentin: %v", r)
	}
	letters = e.h.renders[2]["data"].(map[string]any)["letters"].([]any)
	if len(letters) != 2 || letters[0].(map[string]any)["kind"] != "link" || letters[1].(map[string]any)["kind"] != "code" || letters[1].(map[string]any)["link_by"] != "letter" {
		t.Fatalf("zwei Briefe: %v", letters)
	}
	path := e.str("SELECT file_path FROM export__invitation WHERE invitation_id = ?", "EL-2026-0002")
	// seit 0.17.0: QR-Code am Bildschirm für Mieter aus, „Neu einladen …“ am Gerät
	e.must(roleObject, "update", map[string]any{"id": "1000|MIETER", "data": map[string]any{"qr_setup": false, "pin_required": true, "pin_min_length": 8}})
	if _, err := e.call(participantObject, "setup", map[string]any{"id": valentin, "data": map[string]any{"device_name": "Tablet"}}); err == nil || !strings.Contains(err.Error(), "QR-Code") {
		t.Fatalf("QR trotz Sperre: %v", err)
	}
	e.must(deviceObject, "invite", map[string]any{"id": "1000|TN-2026-0002|1"})
	if st := e.str("SELECT status FROM export__invitation WHERE invitation_id = ?", "EL-2026-0002"); st != invRevoked {
		t.Fatalf("alte Einladung des Geräts: %q", st)
	}
	path = e.str("SELECT file_path FROM export__invitation WHERE invitation_id = ?", "EL-2026-0003")
	// Valentin löst ein: Meldung per Brief (keine Mailadresse)
	nr := len(e.h.renders)
	e.must(invitationObject, "redeem", map[string]any{"company_code": "1000", "participant_id": "TN-2026-0002", "device_no": 1, "data": map[string]any{}})
	done := e.h.renders[nr]["data"].(map[string]any)["letters"].([]any)[0].(map[string]any)
	if done["kind"] != "done" || done["device"] != "Handy" || len(e.h.mails) != 2 {
		t.Fatalf("Meldung per Brief: %v", done)
	}
	// PIN-Regeln in der Startdatei
	if rules := pinRules(8, 0, 0); rules["laenge"] != 8 || rules["versuche"] != defaultPinAttempts {
		t.Fatalf("PIN-Regeln: %v", rules)
	}
	e.must(participantObject, "invite", map[string]any{"id": valentin, "data": map[string]any{"invite_device": "Laptop"}})
	path = e.str("SELECT file_path FROM export__invitation WHERE invitation_id = ?", "EL-2026-0004")
	// abgelaufen: Datei weg, Gerät bleibt
	e.at("2026-11-23")
	if n, err := e.m.expireInvitations(e.ctx); err != nil || n != 1 {
		t.Fatalf("Ablauf: %d %v", n, err)
	}
	if _, err := os.Stat(filepath.Join(dir, filepath.FromSlash(path))); !os.IsNotExist(err) {
		t.Fatal("Datei nach dem Ablauf noch da")
	}
	// Widerruf sperrt das Gerät
	e.must(participantObject, "invite", map[string]any{"id": valentin, "data": map[string]any{"invite_device": "Tablet"}})
	e.must(invitationObject, "revoke", map[string]any{"id": "1000|EL-2026-0005"})
	if d := e.str("SELECT status FROM export__device WHERE participant_id = ? AND name = ?", "TN-2026-0002", "Tablet"); d != devLocked {
		t.Fatalf("Gerät nach Widerruf: %q", d)
	}
	if _, err := e.call(invitationObject, "revoke", map[string]any{"id": "1000|EL-2026-0005"}); err == nil {
		t.Fatal("zweimal widerrufen")
	}
	// ohne Postausgang: zwei Briefe; Vorlage kaputt: Einladung widerrufen
	e.h.noMail = true
	if r = e.must(participantObject, "invite", map[string]any{"id": gretchen, "data": map[string]any{"invite_device": "Tablet"}}); !strings.Contains(r["message"].(string), "zwei Briefe") {
		t.Fatalf("ohne Postausgang: %v", r)
	}
	e.h.noRender = true
	if _, err := e.call(participantObject, "invite", map[string]any{"id": gretchen, "data": map[string]any{}}); err == nil {
		t.Fatal("ohne Brief eingeladen")
	}
	if st := e.str("SELECT status FROM export__invitation WHERE invitation_id = ?", "EL-2026-0007"); st != invRevoked {
		t.Fatalf("ohne Brief: %q", st)
	}
}

func (e *env) str(q string, args ...any) string {
	e.t.Helper()
	r, err := e.m.one(e.ctx, q, args...)
	if err != nil {
		e.t.Fatal(err)
	}
	if r == nil || r[0] == nil {
		return ""
	}
	return crud.Str(r[0])
}
