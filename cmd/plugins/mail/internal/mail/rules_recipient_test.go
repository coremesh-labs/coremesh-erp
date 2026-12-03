package mail

import (
	"strings"
	"testing"
	"time"

	"github.com/coremesh-labs/coremesh-erp/pkg/mailbox"
)

// rechnungAn: Rechnung mit PDF und eingebettetem Logo an eine Adresse mit Zusatz.
func rechnungAn(to, subject string) []byte {
	return []byte("From: Wagner <wagner@example.org>\r\nTo: " + to + "\r\nSubject: " + subject + "\r\nDate: Wed, 4 Nov 2026 09:00:00 +0100\r\n" +
		"Message-ID: <" + strings.ReplaceAll(subject, " ", "") + "@example.org>\r\nMIME-Version: 1.0\r\nContent-Type: multipart/mixed; boundary=\"aa\"\r\n\r\n" +
		"--aa\r\nContent-Type: text/plain; charset=utf-8\r\n\r\nAnbei die Rechnung.\r\n" +
		"--aa\r\nContent-Type: image/png; name=\"logo.png\"\r\nContent-Disposition: inline; filename=\"logo.png\"\r\nContent-ID: <logo>\r\n\r\npng\r\n" +
		"--aa\r\nContent-Type: application/pdf; name=\"Rechnung.pdf\"\r\nContent-Disposition: attachment; filename=\"Rechnung.pdf\"\r\n\r\n%PDF-1.4\r\n--aa--\r\n")
}

func TestRuleByRecipient(t *testing.T) {
	w := newWorld(t, 20)
	for _, h := range []map[string]any{
		{"company_code": "2000", "code": "WF_PDF", "name": "Workflow PDF", "kind": "WORKFLOW", "dms_inbox": "PDF"},
		{"company_code": "2000", "code": "MUSTER", "name": "Nach Dateiname", "kind": "STORE", "match": "*.pdf"},
	} {
		w.must(handlingObject, "create", map[string]any{"data": h})
	}
	rule := map[string]any{"company_code": "2000", "criterion": "RECIPIENT", "value": "Faust+Rechnung@faust.example", "result": "RELEVANT", "handling": "wf_pdf"}
	r := w.must(ruleObject, "create", map[string]any{"data": rule})
	if r["name"] != "Empfänger faust+rechnung@faust.example → relevant" || r["handling"] != "WF_PDF" {
		t.Fatalf("Regel: %v", r)
	}
	for _, s := range [][2]string{{"Faust <faust+rechnung@faust.example>", "Mit Zusatz"}, {"faust@faust.example", "Ohne Zusatz"}} {
		w.srv.Add("INBOX", rechnungAn(s[0], s[1]), time.Date(2026, 11, 4, 9, 0, 0, 0, time.UTC))
	}
	w.must(mailboxObject, "fill", map[string]any{"id": "2000|FAUST"})
	parts := func(subject string) string {
		return w.str("SELECT group_concat(x, ',') FROM (SELECT name || ':' || take || ':' || COALESCE(handling, '') AS x FROM mail__part p JOIN mail__message m ON m.msg_id = p.msg_id WHERE m.subject = '" + subject + "' ORDER BY part_no)")
	}
	if s := parts("Mit Zusatz"); s != "logo.png:0:,Rechnung.pdf:1:WF_PDF" {
		t.Fatalf("Verfahren der Regel vor dem Muster: %s", s)
	}
	if s := parts("Ohne Zusatz"); s != "logo.png:0:,Rechnung.pdf:1:MUSTER" {
		t.Fatalf("Regel greift nur mit Zusatz: %s", s)
	}
	if s := w.str("SELECT status || '|' || reason FROM mail__message WHERE subject = 'Mit Zusatz'"); s != "RELEVANT|Regel Empfänger faust+rechnung@faust.example → relevant" {
		t.Fatalf("Mail: %s", s)
	}

	// auf die Liste anwenden: neue Regel für die Adresse ohne Zusatz
	r = w.must(ruleObject, "create", map[string]any{"data": map[string]any{"company_code": "2000", "criterion": "RECIPIENT", "value": "faust@faust.example",
		"result": "RELEVANT", "handling": "WF_PDF"}})
	w.must(ruleObject, "apply", map[string]any{"id": "2000|" + r["code"].(string)})
	if s := parts("Ohne Zusatz"); s != "logo.png:0:,Rechnung.pdf:1:WF_PDF" {
		t.Fatalf("auf die Liste angewandt: %s", s)
	}

	// Prüfungen: unbekanntes Verfahren, keine Adresse; aussortieren ohne Verfahren
	for _, bad := range []map[string]any{
		{"company_code": "2000", "criterion": "RECIPIENT", "value": "a@example.org", "result": "RELEVANT", "handling": "FEHLT"},
		{"company_code": "2000", "criterion": "RECIPIENT", "value": "+rechnung", "result": "RELEVANT"},
	} {
		if _, err := w.call(ruleObject, "create", map[string]any{"data": bad}); err == nil {
			t.Fatalf("angenommen: %v", bad)
		}
	}
	r = w.must(ruleObject, "create", map[string]any{"data": map[string]any{"company_code": "2000", "criterion": "RECIPIENT", "value": "alt@example.org",
		"result": "IRRELEVANT", "handling": "WF_PDF"}})
	if r["handling"] != nil {
		t.Fatalf("irrelevant mit Verfahren: %v", r["handling"])
	}
}

// TestMatchRecipientCc: auch in Kopie, ohne Rücksicht auf Groß- und Kleinschreibung.
func TestMatchRecipientCc(t *testing.T) {
	rules := []mailRule{{Criterion: critRecipient, Value: "faust+rechnung@faust.example"}}
	m := &mailbox.Mail{From: mailbox.Address{Email: "faust+rechnung@faust.example"}, To: []mailbox.Address{{Email: "x@example.org"}}}
	if matchRule(rules, "FAUST", mailbox.RoleInbox, m) != nil {
		t.Fatal("Absender ist kein Empfänger")
	}
	m.Cc = []mailbox.Address{{Email: "Faust+Rechnung@Faust.example"}}
	if matchRule(rules, "FAUST", mailbox.RoleInbox, m) == nil {
		t.Fatal("Kopie nicht erkannt")
	}
}
