package mail

import (
	"strings"
	"testing"

	"github.com/coremesh-labs/coremesh-erp/pkg/mailbox/mailtest"
)

func TestFileRuleByRecipient(t *testing.T) {
	w := newWorld(t, 10)
	smtpSrv := mailtest.NewSMTP("faust@faust.example", strings.ReplaceAll(pass, " ", ""))
	smtpSrv.Box = w.srv
	port, err := smtpSrv.Start()
	if err != nil {
		t.Fatal(err)
	}
	defer smtpSrv.Close()
	mb := w.must(mailboxObject, "get", map[string]any{"id": "2000|FAUST"})
	mb["smtp_host"], mb["smtp_port"], mb["out_file_account"] = "127.0.0.1", port, "9.9.9"
	delete(mb, "password")
	w.must(mailboxObject, "update", map[string]any{"id": "2000|FAUST", "data": mb})
	w.h.needAccount = true
	w.h.partners = append(w.h.partners,
		map[string]any{"id": "BP-GRETCHEN", "name1": "Gretchen", "roles": "CREDITOR,TENANT"},
		map[string]any{"id": "BP-WAGNER", "name1": "Wagner", "roles": "CREDITOR"})
	w.h.processes = append(w.h.processes, map[string]any{"process_id": "TK-2026-0012", "subject": "Brunnen"})
	w.must(fileRuleObject, "create", map[string]any{"data": map[string]any{"company_code": "2000", "code": "kreditor", "name": "Lieferanten",
		"role_code": "creditor", "file_account": "4.2.0", "sort_order": 20}})
	w.must(fileRuleObject, "create", map[string]any{"data": map[string]any{"company_code": "2000", "code": "MIETER", "name": "Mieter",
		"role_code": "TENANT", "file_account": "7.1.2", "sort_order": 10}})

	send := func(subject, partner, process string) string {
		t.Helper()
		data := map[string]any{"company_code": "2000", "mailbox": "FAUST", "recipients": "x <x@example.org>", "subject": subject, "body": "Guten Tag",
			"partner_id": partner}
		if process != "" {
			data["process_id"] = process
		}
		d := w.must(outgoingObject, "create", map[string]any{"data": data})
		w.must(outgoingObject, "send", map[string]any{"id": "2000|" + d["out_id"].(string)})
		return w.h.stored[len(w.h.stored)-1]["file_account"].(string)
	}
	if a := send("An Gretchen", "BP-GRETCHEN", ""); a != "7.1.2" {
		t.Fatalf("Mieter: %q", a)
	}
	if a := send("An Wagner", "BP-WAGNER", ""); a != "4.2.0" {
		t.Fatalf("Kreditor: %q", a)
	}
	if a := send("An Marthe", "BP-MARTHE", ""); a != "9.9.9" {
		t.Fatalf("ohne Rolle → Postfach: %q", a)
	}
	// mit Vorgang: Regel greift nicht (DMS findet hier keine → Postfach)
	if a := send("Brunnen", "BP-GRETCHEN", "TK-2026-0012"); a != "9.9.9" {
		t.Fatalf("mit Vorgang: %q", a)
	}
}
