package mail

import (
	"context"
	"strings"
	"testing"

	"github.com/coremesh-labs/coremesh/pkg/sdk/metamodel"

	"github.com/coremesh-labs/coremesh-erp/pkg/mailbox"
)

// TestAttachFromDMS (0.19.0): „Anhang aus dem DMS …“ bietet die Dokumente am Vorgang,
// Vertrag und Empfänger an; angehängt stehen sie an der Mail und in der Vorschau, gehen beim
// Senden als Dateien mit (Name ohne Doppelpunkt) und stehen im Verlauf des Vorgangs;
// „Anhänge entfernen …“ nimmt sie wieder heraus, „Als neuen Entwurf kopieren“ behält sie.
func TestAttachFromDMS(t *testing.T) {
	w := newWorld(t, 10)
	w.h.dmsDocs = []map[string]any{
		{"id": "DOC-PLAN", "company_code": "2000", "name": "63.3:VV:Studierzimmer_20261119_PL.pdf", "title": "Datenblatt Übergabestelle", "data": "PLAN",
			"refs": []string{"Process|2000|KL-2026-0008"}},
		{"id": "DOC-VERTRAG", "company_code": "2000", "name": "50.1:VV:Studierzimmer_VE-0001_VT.pdf", "title": "Fernwärmevertrag", "data": "VERTRAG",
			"refs": []string{"Contract|2000|VE-0001"}},
		{"id": "DOC-FREMD", "company_code": "1000", "name": "Fremd.pdf", "data": "X"},
	}
	var sent []byte
	w.m.smtp = func(_ context.Context, _ mailbox.Sender, _ string, _ []string, raw []byte) error {
		sent = raw
		return nil
	}
	mb := w.must(mailboxObject, "get", map[string]any{"id": "2000|FAUST"})
	mb["smtp_host"], mb["smtp_port"] = "127.0.0.1", 25
	delete(mb, "password")
	w.must(mailboxObject, "update", map[string]any{"id": "2000|FAUST", "data": mb})
	w.h.processes = append(w.h.processes, map[string]any{"process_id": "KL-2026-0008", "subject": "Hexenküche Heizung"})

	d := w.must(outgoingObject, "create", map[string]any{"data": map[string]any{"company_code": "2000", "mailbox": "FAUST",
		"recipients": "Wagner <wagner@example.org>", "subject": "Angebot Heizung", "body": "Guten Tag", "process_id": "KL-2026-0008", "contract_id": "VE-0001"}})
	id := "2000|" + d["out_id"].(string)

	st, err := w.m.outgoingFormState(w.ctx, metamodel.FormStateRequest{Mode: "action", Action: actAttach, ID: id})
	if err != nil || len(st.Fields["attach_docs"].Options) != 2 {
		t.Fatalf("Angebot: %v %+v", err, st.Fields["attach_docs"])
	}
	if _, err := w.call(outgoingObject, actAttach, map[string]any{"id": id, "data": map[string]any{"attach_doc": "DOC-FREMD"}}); err == nil ||
		!strings.Contains(err.Error(), "Buchungskreis 1000") {
		t.Fatalf("fremder Buchungskreis: %v", err)
	}
	r := w.must(outgoingObject, actAttach, map[string]any{"id": id, "data": map[string]any{"attach_docs": []any{"DOC-PLAN", "DOC-VERTRAG"}}})
	if !strings.Contains(r["message"].(string), "Datenblatt Übergabestelle") {
		t.Fatalf("angehängt: %v", r["message"])
	}
	o := w.must(outgoingObject, "get", map[string]any{"id": id})
	if !strings.Contains(o["anhaenge"].(string), "Fernwärmevertrag") {
		t.Fatalf("Anhänge am Entwurf: %v", o["anhaenge"])
	}
	st, _ = w.m.outgoingFormState(w.ctx, metamodel.FormStateRequest{Mode: "action", Action: actAttach, ID: id})
	if st.Fields["attach_docs"].Visible == nil || *st.Fields["attach_docs"].Visible {
		t.Fatalf("schon angehängte werden nicht mehr angeboten: %+v", st.Fields["attach_docs"])
	}
	w.must(outgoingObject, actDetach, map[string]any{"id": id, "data": map[string]any{"detach_docs": "DOC-VERTRAG"}})
	if got := w.str("SELECT attachments FROM mail__outgoing WHERE subject = 'Angebot Heizung'"); got != "DOC-PLAN" {
		t.Fatalf("nach Entfernen: %q", got)
	}
	c := w.must(outgoingObject, "copy", map[string]any{"id": id})
	if w.count("SELECT COUNT(*) FROM mail__outgoing WHERE attachments = 'DOC-PLAN'") != 2 {
		t.Fatalf("Kopie ohne Anhang: %v", c)
	}

	r = w.must(outgoingObject, "send", map[string]any{"id": id})
	if !strings.Contains(r["message"].(string), "mit 1 Anhang") {
		t.Fatalf("gesendet: %v", r["message"])
	}
	raw := string(sent)
	if !strings.Contains(raw, `filename="63.3_VV_Studierzimmer_20261119_PL.pdf"`) && !strings.Contains(raw, "63.3_VV_Studierzimmer_20261119_PL.pdf") {
		t.Fatalf("Anhang fehlt in der Mail:\n%s", raw)
	}
	last := w.h.entries[len(w.h.entries)-1]
	if !strings.Contains(last["text"].(string), "Anhänge: 63.3_VV_Studierzimmer_20261119_PL.pdf") {
		t.Fatalf("Verlauf: %v", last["text"])
	}
	if _, err := w.call(outgoingObject, actAttach, map[string]any{"id": id, "data": map[string]any{"attach_doc": "DOC-VERTRAG"}}); err == nil {
		t.Fatal("an gesendete Mail angehängt")
	}

	// fehlt das Dokument im DMS, wird nicht gesendet
	w.h.dmsDocs = w.h.dmsDocs[1:]
	if _, err := w.call(outgoingObject, "send", map[string]any{"id": "2000|" + c["message"].(string)[8:20]}); err == nil || !strings.Contains(err.Error(), "Anhang") {
		t.Fatalf("ohne Dokument gesendet: %v", err)
	}
}
