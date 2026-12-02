package mail

import (
	"context"
	"encoding/base64"
	"strings"
	"testing"

	"github.com/coremesh-labs/coremesh/pkg/sdk"
	"github.com/coremesh-labs/coremesh/pkg/sdk/metamodel"

	"github.com/coremesh-labs/coremesh-erp/pkg/mailbox"
	"github.com/coremesh-labs/coremesh-erp/pkg/mailbox/mailtest"
)

// Regeln beim Abruf: Newsletter irrelevant, Betreff → irrelevant; „Immer so“ für Valentin.
func TestRulesAtFillAndAlways(t *testing.T) {
	w := newWorld(t, 10)
	w.must(ruleObject, "create", map[string]any{"data": map[string]any{"company_code": "2000", "criterion": "NEWSLETTER", "result": "DELETE", "sort_order": 10}})
	w.must(ruleObject, "create", map[string]any{"data": map[string]any{"company_code": "2000", "criterion": "SUBJECT", "value": "Sache zwei", "result": "IRRELEVANT"}})
	if n := w.str("SELECT name FROM mail__rule WHERE code = 'R0002'"); n != "Betreff enthält Sache zwei → irrelevant" {
		t.Fatalf("Name der Regel: %q", n)
	}
	r := w.must(mailboxObject, "fill", map[string]any{"id": "2000|FAUST"})
	if !strings.Contains(r["message"].(string), "2 per Regel aussortiert") {
		t.Fatalf("Ergebnis: %v", r["message"])
	}
	if s := w.str("SELECT decision || '|' || delete_status || '|' || reason FROM mail__seen WHERE subject = 'Weinprobe'"); s != "IRRELEVANT|MARKED|Regel Newsletter → irrelevant und löschen" {
		t.Fatalf("Newsletter (vorgemerkt, auch ohne Erlaubnis am Postfach): %s", s)
	}
	if n := w.count("SELECT COUNT(*) FROM mail__message WHERE subject IN ('Weinprobe', 'Alte Sache zwei')"); n != 0 {
		t.Fatal("aussortierte Mails in der Liste")
	}
	if n := w.count("SELECT hits FROM mail__rule WHERE code = 'R0001'"); n != 1 {
		t.Fatalf("Treffer: %d", n)
	}
	// „Immer so“: Domain von Valentin → irrelevant; die Mail und weitere der Liste
	st := w.formState(messageObject, "always", w.msgID("Alte Sache eins"), nil)
	if v := st.Fields["rule_criterion"].Value; v == nil || *v != "SENDER" || !strings.Contains(st.Message, "valentin@example.org") {
		t.Fatalf("Maske: %+v", st)
	}
	r = w.must(messageObject, "always", map[string]any{"id": w.msgID("Alte Sache eins"), "data": map[string]any{"rule_criterion": "DOMAIN", "rule_result": "IRRELEVANT"}})
	if !strings.Contains(r["message"].(string), "Domain des Absenders example.org → irrelevant") {
		t.Fatalf("immer so: %v", r["message"])
	}
	// example.org: auch Marthe und Wagner (weitergeleitet ist innen) – die äußeren Mails mit dieser Domain
	if n := w.count("SELECT COUNT(*) FROM mail__message WHERE sender_email LIKE '%@example.org' AND parent_id IS NULL"); n != 0 {
		t.Fatalf("Mails der Domain noch in der Liste: %d", n)
	}
	// Regel mit Absender: nur eine Adresse
	if _, err := w.call(ruleObject, "create", map[string]any{"data": map[string]any{"company_code": "2000", "criterion": "SENDER", "value": "a@b.c, d@e.f", "result": "RELEVANT"}}); err == nil {
		t.Fatal("zwei Adressen angenommen")
	}
}

func (e *env) formState(object, action, id string, values map[string]string) metamodel.FormState {
	e.t.Helper()
	if values == nil {
		values = map[string]string{}
	}
	resp, err := e.p.Handle(e.ctx, sdk.Request{Object: object, Action: "formState", Payload: metamodel.FormStateRequest{Mode: "action", Action: action, ID: id, Values: values}})
	if err != nil {
		e.t.Fatal(err)
	}
	var st metamodel.FormState
	if err := sdk.Decode(resp.Payload, &st); err != nil {
		e.t.Fatal(err)
	}
	return st
}

// Versand: Entwurf mit Partner, Textbaustein, senden über SMTP, DMS und Vorgang; die Kopie
// in Gesendet erkennt der Abruf; Antworten legt einen Entwurf an.
func TestSendReplyAndRecognize(t *testing.T) {
	w := newWorld(t, 10)
	w.h.processes = append(w.h.processes, map[string]any{"process_id": "TK-2026-0007", "subject": "Zähler Wohnung 3"})
	smtpSrv := mailtest.NewSMTP("faust@faust.example", strings.ReplaceAll(pass, " ", ""))
	smtpSrv.Box = w.srv
	port, err := smtpSrv.Start()
	if err != nil {
		t.Fatal(err)
	}
	defer smtpSrv.Close()
	// Postfach: Versand einstellen (TLS aus nur für localhost)
	mb := w.must(mailboxObject, "get", map[string]any{"id": "2000|FAUST"})
	mb["smtp_host"], mb["smtp_port"], mb["sender_name"], mb["signature"] = "127.0.0.1", port, "Hausverwaltung Faust", "**Hausverwaltung Faust**  \nAm Markt 1, Leipzig"
	delete(mb, "password")
	w.must(mailboxObject, "update", map[string]any{"id": "2000|FAUST", "data": mb})

	// Textbausteine
	w.must(snippetObject, "examples", map[string]any{})
	txt := w.must(snippetObject, metamodel.SnippetAction, map[string]any{"code": "ANSCHRIFT", "key": "BP-MARTHE"})
	if txt["text"] != "Marthe Schwerdtlein\nAm Brunnen 3\n04109 Leipzig\nE-Mail Marthe@Example.org" {
		t.Fatalf("Anschrift: %q", txt["text"])
	}
	if txt := w.must(snippetObject, metamodel.SnippetAction, map[string]any{"code": "VORGANG", "key": "2000|TK-2026-0007"}); txt["text"] != "Vorgang TK-2026-0007: Zähler Wohnung 3" {
		t.Fatalf("Vorgang: %q", txt["text"])
	}
	if _, err := w.call(snippetObject, metamodel.SnippetAction, map[string]any{"code": "ANSCHRIFT"}); err == nil {
		t.Fatal("Anschrift ohne Partner")
	}

	// Entwurf: Partner → Mailadresse nach „An“
	resp, err := w.p.Handle(w.ctx, sdk.Request{Object: outgoingObject, Action: "formState", Payload: metamodel.FormStateRequest{Mode: "create",
		Values: map[string]string{"company_code": "2000", "partner_id": "BP-MARTHE"}}})
	if err != nil {
		t.Fatal(err)
	}
	var st metamodel.FormState
	_ = sdk.Decode(resp.Payload, &st)
	if v := st.Fields["recipients"].Value; v == nil || *v != "Marthe Schwerdtlein <Marthe@Example.org>" {
		t.Fatalf("An: %+v", st.Fields["recipients"])
	}
	if v := st.Fields["mailbox"].Value; v == nil || *v != "FAUST" {
		t.Fatalf("Postfach: %+v", st.Fields["mailbox"])
	}
	d := w.must(outgoingObject, "create", map[string]any{"data": map[string]any{"company_code": "2000", "mailbox": "FAUST", "partner_id": "BP-MARTHE",
		"recipients": "Marthe Schwerdtlein <Marthe@Example.org>", "bcc": "mephisto@example.org", "subject": "Ablesung Wohnung 3",
		"body": "{{ANREDE}}\n\nbitte lesen Sie den Zähler am **10. November** ab.", "process_id": "TK-2026-0007"}})
	// Anrede als Verweis: im Entwurf {{ANREDE}}, gefüllt in Vorschau und beim Senden
	if txt := w.must(snippetObject, metamodel.SnippetAction, map[string]any{"code": "ANREDE"}); txt["text"] != "{{ANREDE}}" {
		t.Fatalf("Verweis: %q", txt["text"])
	}
	pv := w.must(outgoingObject, metamodel.PreviewAction, map[string]any{"field": "body", "values": map[string]string{"company_code": "2000", "mailbox": "FAUST",
		"partner_id": "BP-MARTHE", "recipients": "Marthe <Marthe@Example.org>", "subject": "Ablesung", "body": "{{ANREDE}}\n\n++wichtig++"}})
	for _, want := range []string{"Sehr geehrte Frau Schwerdtlein,", "Hausverwaltung Faust", "Ablesung", "<u>wichtig</u>", "Am Markt 1"} {
		if !strings.Contains(pv["html"].(string), want) {
			t.Errorf("Vorschau ohne %q: %s", want, pv["html"])
		}
	}
	if pv := w.must(outgoingObject, metamodel.PreviewAction, map[string]any{"values": map[string]string{"body": "{{ANREDE}}"}}); !strings.Contains(pv["html"].(string), "Empfänger (Geschäftspartner) wählen") {
		t.Errorf("Hinweis fehlt: %s", pv["html"])
	}
	id := "2000|" + d["out_id"].(string)
	// Ansicht in Detail und Liste (0.15.0): Entwurf, nach dem Senden die gesendete Fassung
	view := func() string {
		c := w.must(outgoingObject, metamodel.ContentAction, map[string]any{"id": id})
		b, err := base64.StdEncoding.DecodeString(c["content"].(string))
		if err != nil || c["content_type"] != "text/html" || c["page"] != true {
			t.Fatalf("Ansicht: %v %v", c, err)
		}
		return string(b)
	}
	checkView := func() {
		t.Helper()
		for _, want := range []string{"Sehr geehrte Frau Schwerdtlein,", "<strong>10. November</strong>", "Hausverwaltung Faust", "Ablesung Wohnung 3", "mephisto@example.org"} {
			if v := view(); !strings.Contains(v, want) {
				t.Errorf("Ansicht ohne %q: %s", want, v)
			}
		}
	}
	checkView()
	if d["out_id"] != "PA-2026-0001" || d["status"] != "DRAFT" {
		t.Fatalf("Entwurf: %v", d)
	}
	r := w.must(outgoingObject, "send", map[string]any{"id": id})
	if !strings.Contains(r["message"].(string), "Gesendet an marthe@example.org, mephisto@example.org") || !strings.Contains(r["message"].(string), "Verlauf im Vorgang TK-2026-0007") {
		t.Fatalf("senden: %v", r["message"])
	}
	sent := smtpSrv.Sent()
	if len(sent) != 1 {
		t.Fatalf("gesendet: %d", len(sent))
	}
	checkView()
	if v := view(); !strings.Contains(v, "Gesendet</td>") || strings.Contains(v, "nachgebaut") {
		t.Errorf("gesendete Fassung: %s", v)
	}
	pm, err := mailbox.Parse(sent[0].Raw, mailbox.Options{})
	if err != nil {
		t.Fatal(err)
	}
	if pm.From.Name != "Hausverwaltung Faust" || !strings.Contains(pm.Text, "Sehr geehrte Frau Schwerdtlein,\n") || !strings.Contains(pm.Text, "**10. November**") || !strings.Contains(pm.Text, "--\n**Hausverwaltung Faust**") {
		t.Fatalf("Mail: %+v %q", pm.From, pm.Text)
	}
	if !strings.Contains(string(sent[0].Raw), "<strong>10. November</strong>") {
		t.Fatal("HTML-Fassung fehlt")
	}
	if w.str("SELECT status FROM mail__outgoing WHERE out_id = 'PA-2026-0001'") != "SENT" || len(w.h.stored) != 1 || len(w.h.entries) != 1 {
		t.Fatalf("Stand: %d DMS, %d Verlauf", len(w.h.stored), len(w.h.entries))
	}
	if refs := w.h.stored[0]["refs"].([]any); len(refs) != 1 || refs[0].(map[string]any)["key"] != "2000|TK-2026-0007" || w.h.stored[0]["content_type"] != "message/rfc822" {
		t.Fatalf("DMS: %v", w.h.stored[0])
	}
	if _, err := w.call(outgoingObject, "update", map[string]any{"id": id, "data": map[string]any{"subject": "geändert"}}); err == nil {
		t.Fatal("gesendete Mail geändert")
	}
	if _, err := w.call(outgoingObject, "send", map[string]any{"id": id}); err == nil {
		t.Fatal("zweimal gesendet")
	}
	// Verwerfen (seit 0.6.3): gesendet nicht, Entwurf ja
	if _, err := w.call(outgoingObject, "discard", map[string]any{"id": id}); err == nil {
		t.Fatal("gesendete Mail verworfen")
	}
	cp := w.must(outgoingObject, "copy", map[string]any{"id": id})
	cid := cp["open"].(map[string]any)["id"].(string)
	w.must(outgoingObject, "discard", map[string]any{"id": cid})
	if n := w.count("SELECT COUNT(*) FROM mail__outgoing"); n != 1 {
		t.Fatalf("nach Verwerfen: %d Mails im Postausgang", n)
	}
	// Abruf: die Kopie in Gesendet ist schon verarbeitet
	r = w.must(mailboxObject, "fill", map[string]any{"id": "2000|FAUST"})
	if !strings.Contains(r["message"].(string), "1 aus dem Postausgang") {
		t.Fatalf("Abruf: %v", r["message"])
	}
	if s := w.str("SELECT decision || '|' || refs FROM mail__seen WHERE subject = 'Ablesung Wohnung 3'"); s != "DONE|Process TK-2026-0007" {
		t.Fatalf("Gedächtnis: %s", s)
	}
	if n := w.count("SELECT COUNT(*) FROM mail__message WHERE subject = 'Ablesung Wohnung 3'"); n != 0 {
		t.Fatal("eigene Mail in der Liste")
	}
	// Antworten auf Marthes Mail
	r = w.must(messageObject, "reply", map[string]any{"id": w.msgID("Zählerstand Wohnung 3")})
	open, _ := r["open"].(map[string]any)
	if open["object"] != outgoingObject || open["id"] != "2000|PA-2026-0002" {
		t.Fatalf("Antwort: %v", r)
	}
	if s := w.str("SELECT subject || '|' || recipients || '|' || in_reply_to FROM mail__outgoing WHERE out_id = 'PA-2026-0002'"); s != "Re: Zählerstand Wohnung 3|Marthe Schwerdtlein <marthe@example.org>|z3@example.org" {
		t.Fatalf("Entwurf der Antwort: %s", s)
	}
	if b := w.str("SELECT body FROM mail__outgoing WHERE out_id = 'PA-2026-0002'"); !strings.Contains(b, "schrieb Marthe Schwerdtlein:") || !strings.Contains(b, "> anbei der Stand.") {
		t.Fatalf("Zitat: %q", b)
	}
	// Anmeldung abgelehnt → nicht gesendet
	w.m.smtp = func(context.Context, mailbox.Sender, string, []string, []byte) error { return mailbox.ErrAuth }
	if _, err := w.call(outgoingObject, "send", map[string]any{"id": "2000|PA-2026-0002"}); err == nil || !strings.Contains(err.Error(), "Anmeldung beim Versand") {
		t.Fatalf("Fehler: %v", err)
	}
	if w.str("SELECT status FROM mail__outgoing WHERE out_id = 'PA-2026-0002'") != "FAILED" {
		t.Fatal("Status nach Fehler")
	}
}

// Partner aus der Mail anlegen; Zuordnungsziel beim Zuordnen; Sammelzuordnung.
func TestPartnerTargetsBulk(t *testing.T) {
	w := newWorld(t, 10)
	w.must(mailboxObject, "fill", map[string]any{"id": "2000|FAUST"})
	st := w.formState(messageObject, "partnerNew", w.msgID("Alte Sache eins"), nil)
	if v := st.Fields["pn_name1"].Value; v == nil || *v != "Valentin" {
		t.Fatalf("Vorschlag: %+v", st.Fields)
	}
	r := w.must(messageObject, "partnerNew", map[string]any{"id": w.msgID("Alte Sache eins"), "data": map[string]any{"pn_type": "PERSON", "pn_name1": "Valentin",
		"pn_comm_type": "EMAIL_WORK"}})
	if !strings.Contains(r["message"].(string), "BP-100 angelegt") || !strings.Contains(r["message"].(string), "2 Mail(s) der Liste jetzt relevant") {
		t.Fatalf("Partner: %v", r["message"])
	}
	if len(w.h.contacts) != 1 || w.h.contacts[0]["value"] != "valentin@example.org" {
		t.Fatalf("Kommunikation: %v", w.h.contacts)
	}
	// Zuordnungsziele: nur vorhandene Module
	r = w.must(targetObject, "examples", map[string]any{})
	if !strings.Contains(r["message"].(string), "Anlage") || !strings.Contains(r["message"].(string), "übersprungen: Mietobjekt") {
		t.Fatalf("Ziele: %v", r["message"])
	}
	st = w.formState(messageObject, "dmsOnly", w.msgID("Alte Sache eins"), map[string]string{"sel_target": "ANLAGE"})
	if len(st.Extra) != 1 || st.Extra[0].Lookup.Object != "TechObject" || st.Extra[0].Lookup.ValueField != "equipment_id" {
		t.Fatalf("Extra: %+v", st.Extra)
	}
	// Sammelzuordnung „Nur ins DMS“ mit demselben Ziel für beide Mails von Valentin
	for _, s := range []string{"Alte Sache eins", "Alte Sache zwei"} {
		w.mustPlan("dmsOnly", map[string]any{"id": w.msgID(s), "data": map[string]any{"sel_target": "ANLAGE", "sel_target_key": "THERME-1"}})
	}
	if len(w.h.stored) != 2 {
		t.Fatalf("DMS: %d", len(w.h.stored))
	}
	for _, d := range w.h.stored {
		refs := d["refs"].([]any)
		if len(refs) != 1 || refs[0].(map[string]any)["key"] != "2000|THERME-1" || refs[0].(map[string]any)["object"] != "TechObject" || d["partner_id"] != "BP-100" {
			t.Fatalf("Bezug: %v", d)
		}
	}
	if _, err := w.plan("dmsOnly", map[string]any{"id": w.msgID("Zählerstand Wohnung 3"), "data": map[string]any{"sel_target": "ANLAGE"}}); err == nil {
		t.Fatal("Ziel ohne Datensatz")
	}
}
