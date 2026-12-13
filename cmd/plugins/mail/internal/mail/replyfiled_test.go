package mail

import (
	"strings"
	"testing"
	"time"
)

// TestReplyFiledMail (0.22.0): Antwort auf eine abgelegte Mail – Original aus dem DMS,
// auch eine weitergeleitete; eigene Mails gehen noch einmal an den Empfänger.
func TestReplyFiledMail(t *testing.T) {
	w := newWorld(t, 10)
	head := "MIME-Version: 1.0\r\nContent-Type: text/plain; charset=utf-8\r\n\r\n"
	raw := "From: Wagner <wagner@example.org>\r\nTo: faust@faust.example\r\nSubject: Umlaufbeschluss\r\nDate: Mon, 7 Dec 2026 12:46:22 +0000\r\n" +
		"Message-ID: <um1@example.org>\r\nReferences: <um0@example.org>\r\n" + head + "Bitte abstimmen.\r\n"
	w.srv.Add("INBOX", []byte(raw), time.Date(2026, 12, 7, 12, 46, 0, 0, time.UTC))
	w.must(mailboxObject, "fill", map[string]any{"id": "2000|FAUST"})
	seen := w.str("SELECT seen_id FROM mail__seen WHERE subject = 'Umlaufbeschluss'")
	in := map[string]any{"company_code": "2000", "ref": "mail:" + seen + ":", "event_at": "2026-12-07T12:46:22Z", "process_id": "SM-2026-0007"}
	check := func(name string) {
		t.Helper()
		r := w.must(outgoingObject, "replyFiled", in)
		d := w.must(outgoingObject, "get", map[string]any{"id": r["id"]})
		if d["recipients"] != "Wagner <wagner@example.org>" || d["subject"] != "Re: Umlaufbeschluss" || d["process_id"] != "SM-2026-0007" ||
			d["in_reply_to"] != "um1@example.org" || d["partner_id"] != "BP-WAGNER" || !strings.Contains(d["body"].(string), "> Bitte abstimmen.") {
			t.Fatalf("%s: %v", name, d)
		}
		if s := w.str("SELECT refs_ident FROM mail__outgoing WHERE out_id = ?", r["out_id"]); s != "um0@example.org um1@example.org" {
			t.Fatalf("%s: Verweise %q", name, s)
		}
	}
	check("noch in der Liste")
	// abgelegt: nur noch im DMS, Anhang (PDF) davor
	for _, q := range []string{"DELETE FROM mail__part", "DELETE FROM mail__message", "UPDATE mail__seen SET documents = 'P1, M1', refs = 'Process SM-2026-0007'"} {
		if _, err := w.h.db.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	w.h.dmsDocs = append(w.h.dmsDocs, map[string]any{"id": "P1", "name": "plan.pdf", "data": "%PDF"}, map[string]any{"id": "M1", "name": "um.eml", "data": raw})
	check("aus dem DMS")
	// weitergeleitete Mail: das Datum des Eintrags wählt sie
	outer := "From: Faust <faust@faust.example>\r\nTo: Marthe <marthe@example.org>\r\nSubject: Fwd: Umlaufbeschluss\r\nDate: Tue, 8 Dec 2026 08:00:00 +0000\r\nMessage-ID: <fw@example.org>\r\n" +
		"MIME-Version: 1.0\r\nContent-Type: multipart/mixed; boundary=b\r\n\r\n--b\r\nContent-Type: text/plain\r\n\r\nZur Info\r\n--b\r\nContent-Type: message/rfc822\r\n\r\n" + raw + "\r\n--b--\r\n"
	w.h.dmsDocs[1]["data"] = outer
	in["ref"] = "mail:" + seen + ":0"
	check("weitergeleitet")
	// eigene Mail: an deren Empfänger
	r := w.must(outgoingObject, "replyFiled", map[string]any{"company_code": "2000", "ref": "mail:" + seen + ":", "event_at": "2026-12-08T08:00:00Z"})
	if d := w.must(outgoingObject, "get", map[string]any{"id": r["id"]}); d["recipients"] != "Marthe <marthe@example.org>" {
		t.Fatalf("eigene Mail: %v", d["recipients"])
	}
	if _, err := w.call(outgoingObject, "replyFiled", map[string]any{"company_code": "2000", "ref": "app:1"}); err == nil {
		t.Fatal("Eintrag ohne Mail")
	}
}
