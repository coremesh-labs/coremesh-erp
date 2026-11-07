package mail

import (
	"encoding/base64"
	"strings"
	"testing"

	"github.com/coremesh-labs/coremesh-erp/pkg/mailbox"
	"github.com/coremesh-labs/coremesh-erp/pkg/mailbox/mailtest"
)

// Nachverfolgung: Lesebestätigung in jeder Mail, Signaturbild mit Kennung, Bestätigungslink;
// Ereignisse aus der Ablage landen an der gesendeten Mail und im Vorgang.
func TestTracking(t *testing.T) {
	w := newWorld(t, 10)
	smtpSrv := mailtest.NewSMTP("faust@faust.example", strings.ReplaceAll(pass, " ", ""))
	smtpSrv.Box = w.srv
	port, err := smtpSrv.Start()
	if err != nil {
		t.Fatal(err)
	}
	defer smtpSrv.Close()
	mb := w.must(mailboxObject, "get", map[string]any{"id": "2000|FAUST"})
	mb["smtp_host"], mb["smtp_port"], mb["signature"], mb["reply_to"] = "127.0.0.1", port, "Hausverwaltung Faust", "buero@faust.example"
	delete(mb, "password")
	w.must(mailboxObject, "update", map[string]any{"id": "2000|FAUST", "data": mb})

	send := func(subject, process string) (string, mailbox.Mail) {
		t.Helper()
		d := w.must(outgoingObject, "create", map[string]any{"data": map[string]any{"company_code": "2000", "mailbox": "FAUST",
			"recipients": "Marthe <marthe@example.org>", "subject": subject, "body": "Guten Tag,\n\ndie Abrechnung liegt bei.", "process_id": process}})
		w.must(outgoingObject, "send", map[string]any{"id": "2000|" + d["out_id"].(string)})
		sent := smtpSrv.Sent()
		raw := string(sent[len(sent)-1].Raw)
		pm, err := mailbox.Parse([]byte(raw), mailbox.Options{})
		if err != nil {
			t.Fatal(err)
		}
		return raw, *pm
	}

	// ohne Ablage: nur die Lesebestätigung (an „Antworten an“)
	raw, pm := send("Ohne Nachverfolgung", "")
	if !strings.Contains(raw, "Disposition-Notification-To: buero@faust.example") || strings.Contains(pm.Text, "Empfang bestätigen") {
		t.Fatalf("ohne Ablage: %s", raw)
	}

	// Ablage und Signaturbild
	png := "\x89PNG\r\n\x1a\n" + strings.Repeat("x", 40)
	if _, err := w.call(mailboxObject, "sigImage", map[string]any{"id": "2000|FAUST", "data": map[string]any{"sig_file": base64.StdEncoding.EncodeToString([]byte("kein Bild"))}}); err == nil {
		t.Fatal("kein Bild angenommen")
	}
	w.must(mailboxObject, "sigImage", map[string]any{"id": "2000|FAUST", "data": map[string]any{"sig_file": base64.StdEncoding.EncodeToString([]byte(png))}})
	mb = w.must(mailboxObject, "get", map[string]any{"id": "2000|FAUST"})
	if mb["has_sig_image"] != true || mb["sig_image"] != nil {
		t.Fatalf("Postfach: %v / %v", mb["has_sig_image"], mb["sig_image"] != nil)
	}
	mb["track_target"] = "cffaust"
	delete(mb, "password")
	delete(mb, "has_sig_image")
	w.must(mailboxObject, "update", map[string]any{"id": "2000|FAUST", "data": mb})

	w.h.processes = append(w.h.processes, map[string]any{"process_id": "TK-2026-0009", "subject": "Abrechnung"})
	raw, pm = send("Abrechnung 2025", "TK-2026-0009")
	id := w.str("SELECT track_id FROM mail__outgoing WHERE subject = 'Abrechnung 2025'")
	if len(id) < 16 {
		t.Fatalf("Kennung: %q", id)
	}
	if !strings.Contains(pm.Text, "[Empfang bestätigen](https://faust.example/app/receipt.html?id="+id+")") ||
		strings.Index(pm.Text, "Empfang bestätigen") > strings.Index(pm.Text, "\n--\n") {
		t.Fatalf("Bestätigungslink vor der Signatur: %q", pm.Text)
	}
	if flat := strings.ReplaceAll(strings.ReplaceAll(raw, "=\r\n", ""), "=3D", "="); !strings.Contains(flat, `src="https://faust.example/t/`+id+`.png"`) {
		t.Fatalf("Signaturbild: %s", raw)
	}
	var img string
	for k := range w.h.trackStore {
		if strings.HasPrefix(k, "s/") && strings.HasSuffix(k, ".png") {
			img = k
		}
	}
	if img == "" || w.h.trackStore["app/receipt.html"] == "" || !strings.Contains(decodeB64(w.h.trackStore["k/"+id]), `"img":"`+img+`"`) {
		t.Fatalf("Ablage: %v", w.h.trackStore)
	}

	// Ereignisse abholen
	before := len(w.h.entries)
	w.h.trackEvents = []string{"e/1762500000000-" + id + "-open", "e/1762500060000-" + id + "-open", "e/1762500120000-" + id + "-confirm",
		"e/1762500120000-unbekannteKennung123-confirm", "e/kaputt"}
	r := w.must(outgoingObject, "trackPoll", map[string]any{})
	if r["message"] != "2 Mail(s) geöffnet, 1 Empfang bestätigt" {
		t.Fatalf("abholen: %v", r["message"])
	}
	if s := w.str("SELECT opened_at || '|' || open_count || '|' || confirmed_at FROM mail__outgoing WHERE track_id = '" + id + "'"); s != "2025-11-07T07:20:00Z|2|2025-11-07T07:22:00Z" {
		t.Fatalf("Stand: %s", s)
	}
	if len(w.h.entries) != before+1 || !strings.Contains(w.h.entries[before]["text"].(string), "Empfang bestätigt") {
		t.Fatalf("Verlauf: %v", w.h.entries[before:])
	}
	o := w.must(outgoingObject, "get", map[string]any{"id": "2000|" + w.str("SELECT out_id FROM mail__outgoing WHERE track_id = '"+id+"'")})
	if !strings.HasPrefix(o["empfang"].(string), "bestätigt ") {
		t.Fatalf("Spalte Empfang: %v", o["empfang"])
	}

	// Ablage nicht erreichbar: Mail geht trotzdem raus
	mb["track_target"], mb["no_mdn"] = "FEHLT", true
	w.must(mailboxObject, "update", map[string]any{"id": "2000|FAUST", "data": mb})
	raw, _ = send("Trotzdem", "")
	if strings.Contains(raw, "Disposition-Notification-To") || !strings.Contains(w.str("SELECT error FROM mail__outgoing WHERE subject = 'Trotzdem'"), "ohne Nachverfolgung") {
		t.Fatalf("Ablage fehlt: %s", w.str("SELECT error FROM mail__outgoing WHERE subject = 'Trotzdem'"))
	}
}

func decodeB64(s string) string {
	b, _ := base64.StdEncoding.DecodeString(s)
	return string(b)
}
