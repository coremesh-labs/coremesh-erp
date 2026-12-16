package mail

import (
	"strings"
	"testing"
	"time"
)

// signierteRechnung: PDF mit „/“ im Dateinamen und S/MIME-Signatur, wie Rechnungsdienste senden.
func signierteRechnung(from, subject string) []byte {
	return []byte("From: " + from + "\r\nTo: faust@faust.example\r\nSubject: " + subject + "\r\nDate: Wed, 4 Nov 2026 09:00:00 +0100\r\n" +
		"Message-ID: <" + strings.ReplaceAll(subject, " ", "") + "@example.org>\r\nMIME-Version: 1.0\r\nContent-Type: multipart/mixed; boundary=\"aa\"\r\n\r\n" +
		"--aa\r\nContent-Type: text/plain; charset=utf-8\r\n\r\nAnbei die Rechnung.\r\n" +
		"--aa\r\nContent-Type: application/pdf; name=\"RE_2026/17.pdf\"\r\nContent-Disposition: attachment; filename=\"RE_2026/17.pdf\"\r\n\r\n%PDF-1.4\r\n" +
		"--aa\r\nContent-Type: application/pkcs7-signature; name=\"smime.p7s\"\r\nContent-Disposition: attachment; filename=\"smime.p7s\"\r\n\r\nsig\r\n--aa--\r\n")
}

func (w *world) partList(subject string) string {
	w.t.Helper()
	return w.str("SELECT group_concat(x, ',') FROM (SELECT name || ':' || take || ':' || COALESCE(handling, '') AS x FROM mail__part p JOIN mail__message m ON m.msg_id = p.msg_id WHERE m.subject = ? ORDER BY part_no)", subject)
}

// Seit 0.23.0: Verfahren nach Rolle des Absenders, technische Anhänge nie übernehmen.
func TestHandlingByRoleAndSignature(t *testing.T) {
	w := newWorld(t, 20)
	w.h.partners = append(w.h.partners, map[string]any{"id": "BP-WAGNER", "roles": "TENANT, CREDITOR"})
	w.must(handlingObject, "create", map[string]any{"data": map[string]any{"company_code": "2000", "code": "WF_PDF", "name": "Workflow PDF", "kind": "WORKFLOW",
		"dms_inbox": "PDF", "match": "*.pdf", "roles": "creditor"}})
	if _, err := w.call(handlingObject, "create", map[string]any{"data": map[string]any{"company_code": "2000", "code": "ALT", "name": "Alt", "kind": "SKIP", "roles": "OLD"}}); err == nil {
		t.Fatal("beendete Rolle angenommen")
	}
	at := time.Date(2026, 11, 4, 9, 0, 0, 0, time.UTC)
	w.srv.Add("INBOX", signierteRechnung("Wagner <wagner@example.org>", "Vom Lieferanten"), at)
	w.srv.Add("INBOX", signierteRechnung("Siebel <siebel@example.org>", "Unbekannt"), at)
	w.must(mailboxObject, "fill", map[string]any{"id": "2000|FAUST"})
	if s := w.partList("Vom Lieferanten"); s != "RE_2026/17.pdf:1:WF_PDF,smime.p7s:0:" {
		t.Fatalf("Lieferant: %s", s)
	}
	if s := w.partList("Unbekannt"); s != "RE_2026/17.pdf:1:,smime.p7s:0:" {
		t.Fatalf("ohne Rolle: %s", s)
	}
	// Partner inzwischen angelegt: Vorschlag beim nächsten Abruf
	w.h.contacts = append(w.h.contacts, map[string]any{"bp_id": "BP-SIEBEL", "comm_type_code": "EMAIL_WORK", "value": "siebel@example.org"})
	w.h.partners = append(w.h.partners, map[string]any{"id": "BP-SIEBEL", "roles": "CREDITOR"})
	w.must(mailboxObject, "fill", map[string]any{"id": "2000|FAUST"})
	if s := w.partList("Unbekannt"); s != "RE_2026/17.pdf:1:WF_PDF,smime.p7s:0:" {
		t.Fatalf("Partner nachgetragen: %s", s)
	}
	// von Hand für alle Anhänge: die Signatur bleibt draußen, auch wenn sie angekreuzt war
	if _, err := w.h.db.Exec("UPDATE mail__part SET take = 1, handling = 'WF_PDF' WHERE name = 'smime.p7s'"); err != nil {
		t.Fatal(err)
	}
	r := w.must(messageObject, "handlingAll", map[string]any{"id": w.msgID("Unbekannt"), "data": map[string]any{"sel_handling": "wf_pdf"}})
	if s := w.partList("Unbekannt"); s != "RE_2026/17.pdf:1:WF_PDF,smime.p7s:0:" || !strings.Contains(r["message"].(string), "nicht übernommen: smime.p7s") {
		t.Fatalf("Verfahren für alle: %s / %v", s, r["message"])
	}
}

// Seit 0.23.0: fehlende Ablage schon beim Vormerken, Ersatzablage an der Aktion bzw. am Postfach.
func TestFilingFallback(t *testing.T) {
	w := newWorld(t, 20)
	w.must(handlingObject, "create", map[string]any{"data": map[string]any{"company_code": "2000", "code": "DMS", "name": "Ins DMS", "kind": "STORE"}})
	w.srv.Add("INBOX", signierteRechnung("Siebel <siebel@example.org>", "Rechnung A"), time.Date(2026, 11, 4, 9, 0, 0, 0, time.UTC))
	w.srv.Add("INBOX", signierteRechnung("Siebel <siebel@example.org>", "Rechnung B"), time.Date(2026, 11, 4, 9, 0, 0, 0, time.UTC))
	w.must(mailboxObject, "fill", map[string]any{"id": "2000|FAUST"})
	id := w.msgID("Rechnung A")
	if st := w.formState(messageObject, "dmsOnly", id, nil); !strings.Contains(st.Message, "Ablage der Mail: 7.1.2 Schriftverkehr") || st.Fields["sel_file_account"].Required != nil {
		t.Fatalf("Ablage gefunden: %s", st.Message)
	}
	w.h.needAccount = true
	st := w.formState(messageObject, "dmsOnly", id, nil)
	if f := st.Fields["sel_file_account"]; f.Required == nil || !*f.Required || !strings.Contains(st.Message, "Keine Ablage gefunden für die Mail") {
		t.Fatalf("Maske ohne Ablage: %s %+v", st.Message, f)
	}
	if _, err := w.call(messageObject, "dmsOnly", map[string]any{"id": id, "data": map[string]any{"sel_handling": "DMS"}}); err == nil || !strings.Contains(err.Error(), "die Mail, RE_2026/17.pdf – bitte") {
		t.Fatalf("Vormerken ohne Ablage: %v", err)
	}
	if n := w.count("SELECT COUNT(*) FROM mail__message WHERE plan_action IS NOT NULL"); n != 0 || w.partList("Rechnung A") != "RE_2026/17.pdf:1:,smime.p7s:0:" {
		t.Fatal("abgelehnte Vormerkung hat etwas geändert")
	}
	if _, err := w.call(messageObject, "dmsOnly", map[string]any{"id": id, "data": map[string]any{"sel_file_account": "9.9.9"}}); err == nil {
		t.Fatal("unbekannte Ersatzablage angenommen")
	}
	// an der Aktion gewählt: gilt für Mail und direkt abgelegten Anhang
	w.mustPlan("dmsOnly", map[string]any{"id": id, "data": map[string]any{"sel_file_account": "0.9.3", "sel_handling": "DMS"}})
	if len(w.h.stored) != 2 || w.h.stored[0]["file_account"] != "0.9.3" || w.h.stored[1]["file_account"] != "0.9.3" || len(w.h.uploaded) != 0 {
		t.Fatalf("abgelegt: %v", w.h.stored)
	}
	// Vorgabe am Postfach; leer gilt die Ablage gesendeter Mails
	w.must(mailboxObject, "update", map[string]any{"id": "2000|FAUST", "data": map[string]any{"out_file_account": "0.9.4"}})
	w.mustPlan("dmsOnly", map[string]any{"id": w.msgID("Rechnung B"), "data": map[string]any{"sel_handling": "DMS"}})
	if len(w.h.stored) != 4 || w.h.stored[3]["file_account"] != "0.9.4" {
		t.Fatalf("Ablage am Postfach: %v", w.h.stored)
	}
}
