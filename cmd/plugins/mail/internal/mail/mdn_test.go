package mail

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/coremesh-labs/coremesh-erp/pkg/mailbox/mailtest"
)

// TestMDNProtocol (0.7.0): gesendete Mail ohne Ablage im DMS → „Im DMS ablegen …“ (aufgehoben,
// mit gewählter Ablage); Lesebestätigung per Mail wird zugeordnet; Protokoll an der Mail, in der
// Notiz des Dokuments und im Verlauf; Ablage gesendeter Mails am Postfach als Ausweg.
func TestMDNProtocol(t *testing.T) {
	w := newWorld(t, 10)
	smtpSrv := mailtest.NewSMTP("faust@faust.example", strings.ReplaceAll(pass, " ", ""))
	smtpSrv.Box = w.srv
	port, err := smtpSrv.Start()
	if err != nil {
		t.Fatal(err)
	}
	defer smtpSrv.Close()
	mb := w.must(mailboxObject, "get", map[string]any{"id": "2000|FAUST"})
	mb["smtp_host"], mb["smtp_port"], mb["track_target"] = "127.0.0.1", port, "cffaust"
	delete(mb, "password")
	w.must(mailboxObject, "update", map[string]any{"id": "2000|FAUST", "data": mb})
	w.h.needAccount = true
	w.h.processes = append(w.h.processes, map[string]any{"process_id": "TK-2026-0011", "subject": "Pflege"})

	d := w.must(outgoingObject, "create", map[string]any{"data": map[string]any{"company_code": "2000", "mailbox": "FAUST",
		"recipients": "Marthe <marthe@example.org>", "subject": "Kontaktdaten Pflege", "body": "Guten Tag", "process_id": "TK-2026-0011"}})
	id := "2000|" + d["out_id"].(string)
	r := w.must(outgoingObject, "send", map[string]any{"id": id})
	if !strings.Contains(r["message"].(string), "DMS:") || !strings.Contains(r["message"].(string), "Im DMS ablegen") {
		t.Fatalf("ohne Ablage: %v", r["message"])
	}
	o := w.must(outgoingObject, "get", map[string]any{"id": id})
	if !strings.Contains(o["protokoll"].(string), "noch nicht im DMS") || w.str("SELECT COALESCE(raw_gz, '') FROM mail__outgoing WHERE subject = 'Kontaktdaten Pflege'") == "" {
		t.Fatalf("Protokoll bzw. aufgehoben: %v", o["protokoll"])
	}
	hidden := o["_hidden_actions"].([]any)
	for _, h := range hidden {
		if h == "fileDoc" {
			t.Fatal("„Im DMS ablegen …“ muss angeboten werden")
		}
	}
	// nachträglich ablegen: ohne Ablage scheitert es, mit Ablage geht es
	if _, err := w.call(outgoingObject, "fileDoc", map[string]any{"id": id, "data": map[string]any{}}); err == nil {
		t.Fatal("ohne Ablage abgelegt")
	}
	r = w.must(outgoingObject, "fileDoc", map[string]any{"id": id, "data": map[string]any{"file_account_pick": "7.1.2"}})
	last := w.h.stored[len(w.h.stored)-1]
	if !strings.HasPrefix(r["message"].(string), "Im DMS: ") || last["file_account"] != "7.1.2" || last["content_type"] != "message/rfc822" {
		t.Fatalf("abgelegt: %v / %v", r["message"], last["file_account"])
	}
	docID := w.str("SELECT document_id FROM mail__outgoing WHERE subject = 'Kontaktdaten Pflege'")
	if w.str("SELECT COALESCE(error, '') FROM mail__outgoing WHERE subject = 'Kontaktdaten Pflege'") != "" || !strings.Contains(w.h.notes[docID], "Versandprotokoll") {
		t.Fatalf("Fehler bleibt bzw. Notiz: %v", w.h.notes)
	}

	// Lesebestätigung per Mail (RFC 8098)
	ident := w.str("SELECT message_ident FROM mail__outgoing WHERE subject = 'Kontaktdaten Pflege'")
	mdn := "From: marthe@example.org\r\nTo: faust@faust.example\r\nSubject: Gelesen: Kontaktdaten Pflege\r\nDate: Sun, 8 Nov 2026 07:02:34 +0100\r\n" +
		"Message-ID: <mdn-1@example.org>\r\nMIME-Version: 1.0\r\nContent-Type: multipart/report; report-type=disposition-notification; boundary=\"b1\"\r\n\r\n" +
		"--b1\r\nContent-Type: text/plain; charset=utf-8\r\n\r\nIhre Nachricht wurde gelesen.\r\n" +
		"--b1\r\nContent-Type: message/disposition-notification\r\n\r\nReporting-UA: GMX\r\nFinal-Recipient: rfc822;marthe@example.org\r\n" +
		"Original-Message-ID: <" + ident + ">\r\nDisposition: manual-action/MDN-sent-manually; displayed\r\n\r\n--b1--\r\n"
	w.srv.Add("INBOX", []byte(mdn), time.Date(2026, 11, 8, 6, 2, 34, 0, time.UTC))
	w.must(mailboxObject, "fill", map[string]any{"id": "2000|FAUST"})
	w.h.needAccount = false // mit Vorgang findet das DMS die Ablage (Ordner je Vorgang)
	before := len(w.h.entries)
	r = w.must(outgoingObject, "trackPoll", map[string]any{})
	if !strings.Contains(r["message"].(string), "1 Lesebestätigung(en) per Mail zugeordnet") {
		t.Fatalf("zuordnen: %v", r["message"])
	}
	o = w.must(outgoingObject, "get", map[string]any{"id": id})
	if o["mdn_note"] != "gelesen" || o["mdn_by"] != "marthe@example.org" || !strings.Contains(o["protokoll"].(string), "Lesebestätigung per Mail: gelesen (marthe@example.org)") {
		t.Fatalf("Lesebestätigung: %v / %v", o["mdn_note"], o["protokoll"])
	}
	if len(w.h.entries) != before+1 || !strings.Contains(w.h.entries[before]["text"].(string), "Gelesen: Kontaktdaten Pflege") ||
		!strings.Contains(w.h.notes[docID], "Lesebestätigung per Mail: gelesen") {
		t.Fatalf("Verlauf bzw. Notiz: %v / %v", w.h.entries[before:], w.h.notes[docID])
	}
	// seit 0.9.1: die Lesebestätigung selbst liegt im DMS am Vorgang und ist aus der Liste
	if n := w.str("SELECT COUNT(*) FROM mail__message WHERE subject = 'Gelesen: Kontaktdaten Pflege'"); n != "0" {
		t.Fatalf("Lesebestätigung noch in der Liste: %s", n)
	}
	mdnDoc := w.h.stored[len(w.h.stored)-1]
	if mdnDoc["content_type"] != "message/rfc822" || !strings.Contains(fmt.Sprint(mdnDoc["refs"]), "TK-2026-0011") ||
		!strings.Contains(fmt.Sprint(mdnDoc["note"]), "Lesebestätigung zu ") {
		t.Fatalf("Lesebestätigung im DMS: %v", mdnDoc)
	}
	// kein zweites Mal
	if r = w.must(outgoingObject, "trackPoll", map[string]any{}); strings.Contains(r["message"].(string), "Lesebestätigung") {
		t.Fatalf("doppelt: %v", r["message"])
	}

	// Ablage gesendeter Mails am Postfach: Ausweg, wenn das DMS keine findet
	w.h.needAccount = true
	mb = w.must(mailboxObject, "get", map[string]any{"id": "2000|FAUST"})
	mb["out_file_account"] = "7.1.2"
	delete(mb, "password")
	w.must(mailboxObject, "update", map[string]any{"id": "2000|FAUST", "data": mb})
	d = w.must(outgoingObject, "create", map[string]any{"data": map[string]any{"company_code": "2000", "mailbox": "FAUST",
		"recipients": "Marthe <marthe@example.org>", "subject": "Zweite", "body": "Hallo"}})
	r = w.must(outgoingObject, "send", map[string]any{"id": "2000|" + d["out_id"].(string)})
	if strings.Contains(r["message"].(string), "DMS:") || w.h.stored[len(w.h.stored)-1]["file_account"] != "7.1.2" {
		t.Fatalf("Ablage am Postfach: %v", r["message"])
	}
	// Lesebestätigung ohne Vorgang: in die Ablage der gesendeten Mail
	ident = w.str("SELECT message_ident FROM mail__outgoing WHERE subject = 'Zweite'")
	w.srv.Add("INBOX", []byte(strings.NewReplacer("Kontaktdaten Pflege", "Zweite", "mdn-1@", "mdn-2@", "<"+w.str("SELECT message_ident FROM mail__outgoing WHERE subject = 'Kontaktdaten Pflege'")+">", "<"+ident+">").Replace(mdn)),
		time.Date(2026, 11, 8, 7, 0, 0, 0, time.UTC))
	w.must(mailboxObject, "fill", map[string]any{"id": "2000|FAUST"})
	w.must(outgoingObject, "trackPoll", map[string]any{})
	last = w.h.stored[len(w.h.stored)-1]
	if n := w.str("SELECT COUNT(*) FROM mail__message WHERE subject = 'Gelesen: Zweite'"); n != "0" || last["file_account"] != "7.1.2" || last["content_type"] != "message/rfc822" {
		t.Fatalf("ohne Vorgang: %s / %v", n, last)
	}
}
