package mail

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/coremesh-labs/coremesh-erp/pkg/mailbox/mailtest"
)

// TestReplyFiled (0.10.0): Antwort auf eine gesendete Mail mit Vorgang legt der Abruf
// selbst zum Vorgang ab; mit no_reply_file bleibt sie stehen.
func TestReplyFiled(t *testing.T) {
	w := newWorld(t, 10)
	smtpSrv := mailtest.NewSMTP("faust@faust.example", strings.ReplaceAll(pass, " ", ""))
	smtpSrv.Box = w.srv
	port, err := smtpSrv.Start()
	if err != nil {
		t.Fatal(err)
	}
	defer smtpSrv.Close()
	mb := w.must(mailboxObject, "get", map[string]any{"id": "2000|FAUST"})
	mb["smtp_host"], mb["smtp_port"] = "127.0.0.1", port
	delete(mb, "password")
	w.must(mailboxObject, "update", map[string]any{"id": "2000|FAUST", "data": mb})
	w.h.processes = append(w.h.processes, map[string]any{"process_id": "SM-2026-0007", "subject": "Dach Studierzimmer"})
	d := w.must(outgoingObject, "compose", map[string]any{"company_code": "2000", "recipients": "Valentin <valentin@example.org>",
		"subject": "SM-2026-0007 Dach Studierzimmer", "body": "Bitte um Angebot.", "process_id": "SM-2026-0007", "send": true})
	ident := w.str("SELECT message_ident FROM mail__outgoing WHERE out_id = ?", d["out_id"])
	reply := func(n, irt string) {
		raw := "From: Valentin <valentin@example.org>\r\nTo: faust@faust.example\r\nSubject: AW: Dach " + n + "\r\nDate: Sun, 8 Nov 2026 10:00:00 +0100\r\n" +
			"Message-ID: <antwort-" + n + "@example.org>\r\nIn-Reply-To: <" + irt + ">\r\nMIME-Version: 1.0\r\nContent-Type: text/plain; charset=utf-8\r\n\r\nAngebot folgt.\r\n"
		w.srv.Add("INBOX", []byte(raw), time.Date(2026, 11, 8, 9, 0, 0, 0, time.UTC))
	}
	reply("1", ident)
	r := w.must(mailboxObject, "fill", map[string]any{"id": "2000|FAUST"})
	if !strings.Contains(r["message"].(string), "1 Antwort(en) zum Vorgang abgelegt") {
		t.Fatalf("Abruf: %v", r["message"])
	}
	if s := w.str("SELECT COALESCE(refs, '') FROM mail__seen WHERE subject = 'AW: Dach 1'"); !strings.Contains(s, "Process SM-2026-0007") {
		t.Fatalf("Gedächtnis: %q", s)
	}
	if n := w.count("SELECT COUNT(*) FROM mail__message WHERE subject = 'AW: Dach 1'"); n != 0 {
		t.Fatal("Antwort noch in der Liste")
	}
	if last := w.h.entries[len(w.h.entries)-1]; !strings.Contains(fmt.Sprint(last["reaction"]), "Antwort per Mail von Valentin") {
		t.Fatalf("Reaktion am Vorgang: %v", last)
	}
	notes := w.must(noticeObject, "list", map[string]any{"query": map[string]any{"company_code": "2000"}})
	if items, _ := notes["items"].([]any); len(items) != 1 || items[0].(map[string]any)["ack_process"] != "SM-2026-0007" {
		t.Fatalf("Zur Kenntnis: %v", notes)
	}
	// Antwort auf die Antwort (schon zum Vorgang abgelegt) – ebenfalls
	reply("2", "antwort-1@example.org")
	w.must(mailboxObject, "fill", map[string]any{"id": "2000|FAUST"})
	if s := w.str("SELECT COALESCE(refs, '') FROM mail__seen WHERE subject = 'AW: Dach 2'"); !strings.Contains(s, "Process SM-2026-0007") {
		t.Fatalf("Kette: %q", s)
	}
	// zur Kenntnis genommen: erst die zweite nimmt die Marke am Vorgang weg
	sid := w.str("SELECT seen_id FROM mail__seen WHERE subject = 'AW: Dach 1'")
	w.must(noticeObject, "ack", map[string]any{"id": "2000|" + sid})
	if len(w.h.seenProcs) != 0 {
		t.Fatalf("Vorgang zu früh: %v", w.h.seenProcs)
	}
	sid = w.str("SELECT seen_id FROM mail__seen WHERE subject = 'AW: Dach 2'")
	r = w.must(noticeObject, "ack", map[string]any{"id": "2000|" + sid})
	if len(w.h.seenProcs) != 1 || !strings.Contains(r["message"].(string), "auch am Vorgang SM-2026-0007") {
		t.Fatalf("Vorgang: %v / %v", w.h.seenProcs, r["message"])
	}
	// abgeschaltet
	w.must(mailboxObject, "update", map[string]any{"id": "2000|FAUST", "data": map[string]any{"no_reply_file": true}})
	reply("3", ident)
	w.must(mailboxObject, "fill", map[string]any{"id": "2000|FAUST"})
	if n := w.count("SELECT COUNT(*) FROM mail__message WHERE subject = 'AW: Dach 3'"); n != 1 {
		t.Fatal("abgeschaltet und doch abgelegt")
	}
}
