package mail

import (
	"strings"
	"testing"
	"time"

	"github.com/coremesh-labs/coremesh/pkg/sdk/crud"
	"github.com/coremesh-labs/coremesh/pkg/sdk/metamodel"
)

// Irrelevant und löschen ohne Erlaubnis am Postfach: vorgemerkt, Löschen erst mit Erlaubnis.
func TestDeleteMarkWithoutPermission(t *testing.T) {
	w := newWorld(t, 10)
	w.must(mailboxObject, "fill", map[string]any{"id": "2000|FAUST"})
	r := w.must(messageObject, "irrelevantDelete", map[string]any{"id": w.msgID("Weinprobe")})
	if !strings.Contains(r["message"].(string), "vorgemerkt") || !strings.Contains(r["message"].(string), "Löschen im Postfach erlaubt") {
		t.Fatalf("Meldung: %v", r["message"])
	}
	r = w.must(messageObject, "trashAll", map[string]any{})
	if !strings.Contains(r["message"].(string), "FAUST: 1 vorgemerkt – Postfach FAUST: Löschen im Postfach ist nicht erlaubt") {
		t.Fatalf("ohne Erlaubnis: %v", r["message"])
	}
	w.must(mailboxObject, "update", map[string]any{"id": "2000|FAUST", "data": map[string]any{"delete_allowed": true}})
	r = w.must(messageObject, "trashAll", map[string]any{})
	if r["message"] != "FAUST: 1 in den Papierkorb" {
		t.Fatalf("mit Erlaubnis: %v", r["message"])
	}
	if n := len(w.srv.UIDs("[Gmail]/Papierkorb")); n != 1 {
		t.Fatalf("Papierkorb: %d", n)
	}
}

// Aktualisieren: in Gmail gelöschte Mail verlässt die Liste, das Fenster füllt nach.
func TestRefreshDropsGone(t *testing.T) {
	w := newWorld(t, 3)
	w.must(mailboxObject, "fill", map[string]any{"id": "2000|FAUST"})
	if n := w.count("SELECT COUNT(*) FROM mail__message WHERE subject = 'Alte Sache zwei'"); n != 0 {
		t.Fatal("Fenster zu groß")
	}
	w.srv.Remove("INBOX", w.uids["news"])
	r := w.must(messageObject, "refresh", map[string]any{})
	if !strings.Contains(r["message"].(string), "1 aus der Liste (im Postfach nicht mehr vorhanden)") {
		t.Fatalf("Aktualisieren: %v", r["message"])
	}
	if s := w.str("SELECT decision FROM mail__seen WHERE subject = 'Weinprobe'"); s != "GONE" {
		t.Fatalf("Gedächtnis: %s", s)
	}
	if n := w.count("SELECT COUNT(*) FROM mail__message WHERE subject = 'Alte Sache zwei'"); n != 1 {
		t.Fatal("Fenster nicht nachgefüllt")
	}
}

// Regeln vorschlagen: Absender mit irrelevanten und offenen Mails; übernehmen wirkt auf die Liste.
func TestSuggestRules(t *testing.T) {
	w := newWorld(t, 10)
	w.must(mailboxObject, "fill", map[string]any{"id": "2000|FAUST"})
	w.must(messageObject, "irrelevant", map[string]any{"id": w.msgID("Alte Sache eins")})
	r := w.must(ruleObject, "suggest", map[string]any{"data": map[string]any{"sg_company": "2000", "sg_min": 2}})
	if !strings.Contains(r["message"].(string), "Vorschläge") {
		t.Fatalf("Vorschläge: %v", r)
	}
	code := w.str("SELECT code FROM mail__rule WHERE value = 'valentin@example.org' AND proposal = 'OPEN'")
	if code == "" {
		t.Fatal("kein Vorschlag für Valentin")
	}
	// Vorschlag gilt noch nicht
	if n := w.count("SELECT COUNT(*) FROM mail__message WHERE subject = 'Alte Sache zwei'"); n != 1 {
		t.Fatal("Vorschlag schon angewandt")
	}
	r = w.must(ruleObject, "accept", map[string]any{"id": "2000|" + code})
	if !strings.Contains(r["message"].(string), "1 Mail(s) der Liste") {
		t.Fatalf("übernehmen: %v", r["message"])
	}
	// wiederholt: kein doppelter Vorschlag; verworfen kommt nicht wieder
	w.must(ruleObject, "suggest", map[string]any{"data": map[string]any{"sg_company": "2000", "sg_min": 2}})
	if n := w.count("SELECT COUNT(*) FROM mail__rule WHERE value = 'valentin@example.org'"); n != 1 {
		t.Fatalf("doppelt: %d", n)
	}
	if _, err := w.call(ruleObject, "accept", map[string]any{"id": "2000|" + code}); err == nil {
		t.Fatal("zweimal übernommen")
	}
}

// TestPartType: allgemein deklarierte Anhänge bekommen die Art nach Endung bzw. Inhalt (Viewer).
func TestPartType(t *testing.T) {
	png := []byte("\x89PNG\r\n\x1a\n0000")
	for _, c := range []struct{ ct, name, want string }{
		{"image/jpeg", "foto.jpg", "image/jpeg"},
		{"application/octet-stream", "Zählerstand.JPG", "image/jpeg"},
		{"", "scan", "image/png"},
		{"application/pdf; name=a.pdf", "a.pdf", "application/pdf; name=a.pdf"},
	} {
		if got := partType(c.ct, c.name, png); got != c.want {
			t.Errorf("partType(%q, %q) = %q, erwartet %q", c.ct, c.name, got, c.want)
		}
	}
}

// TestFromLabel: Spalte „Von / an“ auch ohne Namen bzw. bei gesendeten Mails.
func TestFromLabel(t *testing.T) {
	for _, c := range []struct {
		rec  crud.Record
		want string
	}{
		{crud.Record{"direction": dirIn, "sender_name": "Margarete Schwerdtlein", "sender_email": "gretchen@example.org"}, "Margarete Schwerdtlein <gretchen@example.org>"},
		{crud.Record{"direction": dirIn, "sender_email": "marthe@example.org"}, "marthe@example.org"},
		{crud.Record{"direction": dirIn, "sender_name": "Faust@example.org", "sender_email": "faust@example.org"}, "faust@example.org"},
		{crud.Record{"direction": dirOut, "sender_name": "x@example.org", "sender_email": "x@example.org", "recipients": "Wagner <wagner@example.org>"}, "an Wagner <wagner@example.org>"},
	} {
		if got := fromLabel(c.rec); got != c.want {
			t.Errorf("fromLabel(%v) = %q, erwartet %q", c.rec, got, c.want)
		}
	}
}

// TestTrashSent: eine gesendete Mail geht aus „Gesendet“ in den Papierkorb, nicht aus dem Posteingang.
func TestTrashSent(t *testing.T) {
	w := newWorld(t, 10)
	w.must(mailboxObject, "fill", map[string]any{"id": "2000|FAUST"})
	w.must(mailboxObject, "update", map[string]any{"id": "2000|FAUST", "data": map[string]any{"delete_allowed": true}})
	id := w.str("SELECT msg_id FROM mail__message WHERE subject = 'Re: Zählerstand Wohnung 3' AND direction = 'OUT'")
	w.must(messageObject, "irrelevantDelete", map[string]any{"id": "2000|" + id})
	w.must(messageObject, "trashAll", map[string]any{})
	if s := w.str("SELECT folder || ':' || delete_status FROM mail__seen WHERE subject = 'Re: Zählerstand Wohnung 3'"); s != "[Gmail]/Gesendet:DONE" {
		t.Fatalf("gesendet: %s", s)
	}
	if u := w.srv.UIDs("[Gmail]/Gesendet"); len(u) != 0 {
		t.Fatalf("noch in Gesendet: %v", u)
	}
}

// TestPartnerByDomain: Mitarbeiterin einer Partnerfirma, nicht bei allgemeinen Maildiensten;
// Partner, die nach dem Abruf angelegt werden, trägt der nächste Abruf nach.
func TestPartnerByDomain(t *testing.T) {
	w := newWorld(t, 10)
	w.h.contacts = append(w.h.contacts, map[string]any{"bp_id": "BP-AUERBACH", "comm_type_code": "EMAIL_WORK", "value": "info@auerbach.example"},
		map[string]any{"bp_id": "BP-LIESCHEN", "comm_type_code": "EMAIL_WORK", "value": "lieschen@gmx.de"})
	w.srv.Add("INBOX", mailText("Frosch <frosch@auerbach.example>", "faust@faust.example", "Tisch reserviert", "Mon, 2 Nov 2026 09:00:00 +0100", "Platz für vier"), time.Date(2026, 11, 2, 9, 0, 0, 0, time.UTC))
	w.srv.Add("INBOX", mailText("Hans <hans@gmx.de>", "faust@faust.example", "Grüße", "Mon, 2 Nov 2026 10:00:00 +0100", "Hallo"), time.Date(2026, 11, 2, 10, 0, 0, 0, time.UTC))
	w.must(mailboxObject, "fill", map[string]any{"id": "2000|FAUST"})
	if s := w.str("SELECT status || '|' || COALESCE(partner_id, '') FROM mail__message WHERE subject = 'Tisch reserviert'"); s != "RELEVANT|BP-AUERBACH" {
		t.Fatalf("Domain: %s", s)
	}
	if s := w.str("SELECT status || '|' || COALESCE(partner_id, '') FROM mail__message WHERE subject = 'Grüße'"); s != "OPEN|" {
		t.Fatalf("gmx: %s", s)
	}
	// Valentin wird erst jetzt Partner – der nächste Abruf trägt nach
	w.h.contacts = append(w.h.contacts, map[string]any{"bp_id": "BP-VALENTIN", "comm_type_code": "EMAIL_WORK", "value": "valentin@example.org"})
	r := w.must(mailboxObject, "fill", map[string]any{"id": "2000|FAUST"})
	if !strings.Contains(r["message"].(string), "mit Geschäftspartner nachgetragen") {
		t.Fatalf("nachtragen: %v", r["message"])
	}
	if s := w.str("SELECT COALESCE(partner_id, '') FROM mail__message WHERE subject = 'Alte Sache zwei'"); s != "BP-VALENTIN" {
		t.Fatalf("Valentin: %s", s)
	}
	// aus: nur genaue Adressen
	w.must(mailboxObject, "update", map[string]any{"id": "2000|FAUST", "data": map[string]any{"partner_exact_only": true}})
	b, _ := w.m.loadBox(w.ctx, "2000", "FAUST", false)
	if p, _ := w.m.partnerIdx(w.ctx).find(b, "wirt@auerbach.example"); p != "" {
		t.Fatalf("Domain trotz aus: %s", p)
	}
}

// TestOutgoingPartnerFromRecipient: bekannte Adresse bei „An“ → Partner vorausgewählt.
func TestOutgoingPartnerFromRecipient(t *testing.T) {
	w := newWorld(t, 10)
	st, err := w.m.outgoingFormState(w.ctx, metamodel.FormStateRequest{Mode: "create",
		Values: map[string]string{"company_code": "2000", "mailbox": "FAUST", "recipients": "Marthe <marthe@example.org>"}})
	if err != nil {
		t.Fatal(err)
	}
	if v := st.Fields["partner_id"].Value; v == nil || *v != "BP-MARTHE" {
		t.Fatalf("Partner: %v", st.Fields["partner_id"])
	}
	if _, ok := st.Fields["recipients"]; ok {
		t.Fatal("An verändert")
	}
}

// TestHandling: Verfahren für Anhänge – Vorschlag beim Abruf, „Zum Vertrag“ verlangt einen
// Vertrag und legt in die Ablage wie bei Vertrag; Workflow über den Eingang des Verfahrens.
func TestHandling(t *testing.T) {
	w := newWorld(t, 10)
	w.must(handlingObject, "create", map[string]any{"data": map[string]any{"company_code": "2000", "code": "VERTRAG", "name": "Zum Vertrag", "kind": hdStore,
		"doc_type": "OTHER", "account_doc_type": "CONTRACT", "need_contract": true, "match": "*.pdf", "sort_order": 10}})
	w.must(handlingObject, "create", map[string]any{"data": map[string]any{"company_code": "2000", "code": "WF_SCANNER", "name": "Workflow Scans", "kind": hdWorkflow,
		"dms_inbox": "SCANNER", "sort_order": 20}})
	if _, err := w.call(handlingObject, "create", map[string]any{"data": map[string]any{"company_code": "2000", "code": "WF_X", "name": "x", "kind": hdWorkflow}}); err == nil {
		t.Fatal("Workflow ohne Eingang angelegt")
	}
	w.must(mailboxObject, "fill", map[string]any{"id": "2000|FAUST"})
	if s := w.str("SELECT COALESCE(handling, '') FROM mail__part WHERE name = 'Wartung Therme.pdf'"); s != "VERTRAG" {
		t.Fatalf("Vorschlag: %q", s)
	}
	id := w.msgID("Zählerstand Wohnung 3")
	if _, err := w.plan("dmsOnly", map[string]any{"id": id, "data": map[string]any{}}); err == nil || !strings.Contains(err.Error(), "braucht einen Vertrag") {
		t.Fatalf("ohne Vertrag: %v", err)
	}
	w.mustPlan("dmsOnly", map[string]any{"id": id, "data": map[string]any{"sel_contract": "MV-0003"}})
	var pdf map[string]any
	for _, s := range w.h.stored {
		if s["file_name"] == "Wartung Therme.pdf" {
			pdf = s
		}
	}
	if pdf == nil || pdf["doc_type"] != "OTHER" || pdf["account_doc_type"] != "CONTRACT" {
		t.Fatalf("abgelegt: %v", pdf)
	}
	// Verfahren für alle Anhänge: Workflow über den Eingang des Verfahrens
	r := w.must(messageObject, "handlingAll", map[string]any{"id": w.msgID("Fwd: Heizung"), "data": map[string]any{"sel_handling": "WF_SCANNER"}})
	if !strings.Contains(r["message"].(string), "Workflow Scans") {
		t.Fatalf("für alle: %v", r["message"])
	}
}

// TestHandlingProcess: „Zum Vorgang“ verlangt einen Vorgang und legt in die feste Ablage.
func TestHandlingProcess(t *testing.T) {
	w := newWorld(t, 10)
	w.must(handlingObject, "create", map[string]any{"data": map[string]any{"company_code": "2000", "code": "VORGANG", "name": "Zum Vorgang", "kind": hdStore,
		"file_account": "0.9.0", "need_process": true, "match": "*.pdf"}})
	w.must(mailboxObject, "fill", map[string]any{"id": "2000|FAUST"})
	id := w.msgID("Zählerstand Wohnung 3")
	if _, err := w.plan("dmsOnly", map[string]any{"id": id, "data": map[string]any{}}); err == nil || !strings.Contains(err.Error(), "braucht einen Vorgang") {
		t.Fatalf("ohne Vorgang: %v", err)
	}
	w.mustPlan("assign", map[string]any{"id": id, "data": map[string]any{"sel_process": "SM-2026-0001"}})
	for _, s := range w.h.stored {
		if s["file_name"] == "Wartung Therme.pdf" {
			if s["file_account"] != "0.9.0" {
				t.Fatalf("Ablage: %v", s["file_account"])
			}
			return
		}
	}
	t.Fatal("PDF nicht abgelegt")
}

// TestAfterFile: nach der Ablage verschieben (Ordner wird angelegt) oder zum Löschen vormerken.
func TestAfterFile(t *testing.T) {
	w := newWorld(t, 10)
	if _, err := w.call(mailboxObject, "update", map[string]any{"id": "2000|FAUST", "data": map[string]any{"after_file": afterMove}}); err == nil {
		t.Fatal("Verschieben ohne Ordner angenommen")
	}
	w.must(mailboxObject, "update", map[string]any{"id": "2000|FAUST", "data": map[string]any{"after_file": afterMove, "file_folder": "Abgelegt", "delete_allowed": true}})
	w.must(mailboxObject, "fill", map[string]any{"id": "2000|FAUST"})
	w.mustPlan("assign", map[string]any{"id": w.msgID("Zählerstand Wohnung 3"), "data": map[string]any{"sel_process": "SM-2026-0001"}})
	if s := w.str("SELECT delete_status FROM mail__seen WHERE subject = 'Zählerstand Wohnung 3'"); s != delMove {
		t.Fatalf("vorgemerkt: %s", s)
	}
	w.must(mailboxObject, "fill", map[string]any{"id": "2000|FAUST"})
	if n := len(w.srv.UIDs("Abgelegt")); n != 1 {
		t.Fatalf("Ordner Abgelegt: %d", n)
	}
	if s := w.str("SELECT delete_status FROM mail__seen WHERE subject = 'Zählerstand Wohnung 3'"); s != delMoved {
		t.Fatalf("verschoben: %s", s)
	}
	// zum Löschen vormerken
	w.must(mailboxObject, "update", map[string]any{"id": "2000|FAUST", "data": map[string]any{"after_file": afterMark}})
	w.mustPlan("assign", map[string]any{"id": w.msgID("Weinprobe"), "data": map[string]any{"sel_process": "SM-2026-0001"}})
	if s := w.str("SELECT delete_status FROM mail__seen WHERE subject = 'Weinprobe'"); s != delMarked {
		t.Fatalf("Löschen vorgemerkt: %s", s)
	}
}
