package agent

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/coremesh-labs/coremesh/pkg/sdk"
	"github.com/coremesh-labs/coremesh/pkg/sdk/metamodel"
)

// flow: ein kleiner Ablauf im DMS – Kategorie, Partner (wählen oder anlegen), Maske, Ablegen.
type flow struct {
	step    string
	answers []any
	sent    []map[string]any // continue-Aufrufe
	backs   []string
	failed  bool
}

func (f *flow) state(search string) map[string]any {
	btn := func(v, l string, p bool) any {
		return map[string]any{"value": v, "label": l, "primary": p, "no_validate": v == "CREATE" || v == "SKIPPED"}
	}
	st := map[string]any{"id": "D1", "title": "rechnung.pdf", "status": "INBOX", "status_label": "Eingang", "waiting": true, "step": f.step, "answers": f.answers,
		"facts": []any{map[string]any{"label": "Datei", "value": "rechnung.pdf"}}, "back": []any{map[string]any{"step": "050", "name": "Kategorie"}}}
	switch f.step {
	case "050":
		st["step_name"], st["message"], st["back"] = "Kategorie", "Kategorie wählen", []any{}
		st["buttons"] = []any{btn("SELECTED", "Weiter", true)}
		st["fields"] = []any{map[string]any{"key": "wf_choice", "label": "Kategorie", "type": "select", "required": true, "value": "",
			"options": []any{map[string]any{"value": "INVOICE", "label": "Rechnung"}, map[string]any{"value": "LETTER", "label": "Schreiben"}}}}
	case "060":
		st["step_name"], st["message"], st["can_search"] = "Geschäftspartner", "Partner wählen", true
		st["buttons"] = []any{btn("SELECTED", "Weiter", true), btn("CREATE", "Neu anlegen", false)}
		opts := []any{map[string]any{"value": "P1", "label": "P1 Stadtwerke"}}
		if search != "" {
			opts = []any{}
		}
		st["fields"] = []any{map[string]any{"key": "wf_choice", "label": "Partner", "type": "select", "required": true, "value": "P1", "options": opts}}
	case "070":
		st["step_name"], st["message"], st["decision"], st["decision_reason"] = "Partner anlegen", "Bitte prüfen", true, "legt einen neuen Eintrag an"
		st["buttons"] = []any{btn("CREATED", "Anlegen", true), btn("_ai_refresh", "KI neu fragen", false)}
		st["fields"] = []any{map[string]any{"key": "f__name", "label": "Name", "type": "text", "required": true, "value": "Brander"},
			map[string]any{"key": "f__city", "label": "Ort", "type": "text", "value": ""},
			map[string]any{"key": "f__bank__iban", "label": "IBAN", "type": "text", "value": "DE75512108001245126199"}}
	case "180":
		st["step_name"], st["message"], st["decision"], st["decision_reason"] = "Dokumentname bestätigen", "Name", true, "danach: Ablegen"
		st["buttons"] = []any{btn("ENTERED", "Ablegen", true)}
		st["fields"] = []any{map[string]any{"key": "wf_text", "label": "Dokumentname", "type": "text", "required": true, "value": "2026-03-01_Rechnung"}}
	default:
		st["waiting"], st["step"], st["status"], st["status_label"], st["name"], st["back"] = false, "", "FILED", "Abgelegt", "2026-03-01_Rechnung.pdf", []any{}
	}
	return st
}

func guideSetup(t *testing.T) (*env, *flow) {
	e := setup(t, nil)
	f := &flow{step: "050", answers: []any{}}
	e.h.extra = func(call string, p map[string]any) (any, bool, error) {
		switch call {
		case "Catalog.GetDefinition":
			if p["object"] == "DmsDocument" {
				return map[string]any{"available": true, "ui_module": "dms", "definition": map[string]any{"name": "DmsDocument", "title": "Dokumente", "title_field": "title"}}, true, nil
			}
		case "DmsDocument.content":
			return map[string]any{"content": base64.StdEncoding.EncodeToString([]byte("%PDF-1")), "content_type": "application/pdf", "file_name": "rechnung.pdf"}, true, nil
		case "DmsDocument.text":
			return map[string]any{"text": "Brander & Siebel GmbH, Rechnung vom 01.03.2026 über 97,07 EUR"}, true, nil
		case "DmsDocument.guide":
			return f.state(fmt.Sprint(p["search"])), true, nil
		case "DmsDocument.back":
			f.backs = append(f.backs, fmt.Sprint(p["step"]))
			f.step = fmt.Sprint(p["step"])
			return map[string]any{}, true, nil
		case "DmsDocument.continue":
			f.sent = append(f.sent, p)
			if p["step"] != f.step {
				return nil, true, fmt.Errorf("%w: anderer Schritt", sdk.ErrInvalidArgument)
			}
			if f.step == "070" && p["by_agent"] == true || f.step == "180" && p["by_agent"] == true {
				t.Errorf("Agent entscheidet selbst: %v", p)
			}
			f.answers = append(f.answers, map[string]any{"step": f.step, "name": "Schritt " + f.step, "value": "x", "label": "Wert " + f.step, "info": "vom Agenten – " + fmt.Sprint(p["note"])})
			f.step = map[string]string{"050": "060", "060": map[bool]string{true: "070", false: "180"}[p["button"] == "CREATE"], "070": "180", "180": "ENDE"}[f.step]
			return map[string]any{}, true, nil
		}
		return nil, false, nil
	}
	return e, f
}

func move(kv ...any) string {
	m := map[string]any{"aktion": moveAnswer, "knopf": "", "felder": []any{}, "object": "", "id": "", "filter": "", "text": "", "schritt": "", "antworten": []any{}, "begruendung": "", "unsicher": false}
	for i := 0; i < len(kv); i += 2 {
		m[kv[i].(string)] = kv[i+1]
	}
	b, _ := json.Marshal(m)
	return string(b)
}

func val(k, v string) []any { return []any{map[string]any{"feld": k, "wert": v}} }

// TestGuideFlow (0.8.0): Der Agent treibt den Ablauf bis zur Entscheidung, legt sie vor und
// macht nach dem Knopf der Person von selbst weiter – bis zum Ablegen.
func TestGuideFlow(t *testing.T) {
	e, f := guideSetup(t)
	// ohne Freigabe nicht
	if _, err := e.call(chatObject, "guide", map[string]any{"id": "DmsDocument/D1"}); err == nil || !strings.Contains(err.Error(), "Freigaben") {
		t.Fatalf("ohne Freigabe: %v", err)
	}
	if _, err := e.call(ruleObject, "create", map[string]any{"data": map[string]any{"code": "ABLAGE", "effect": effectGuide}}); err == nil {
		t.Fatal("Ablauf ohne Object angenommen")
	}
	e.must(ruleObject, "create", map[string]any{"data": map[string]any{"code": "ABLAGE", "module": "dms", "object": "DmsDocument", "effect": effectGuide}})

	e.h.planner = []string{
		move("knopf", "SELECTED", "felder", val("wf_choice", "QUATSCH")), // falsch: zurück an das Modell
		move("knopf", "SELECTED", "felder", val("wf_choice", "INVOICE"), "begruendung", "„Rechnung“ im Kopf", "unsicher", true),
		move("aktion", moveSearch, "text", "Brander"),
		move("aktion", moveLook, "object", "DmsDocument", "text", "Brander"),
		move("knopf", "CREATE", "begruendung", "Brander gibt es nicht"),
		move("knopf", "CREATED", "felder", val("f__bank__iban", "DE1")), // vertraulich: nicht möglich
		move("knopf", "CREATED", "felder", val("f__city", "Görlitz"), "begruendung", "steht im Briefkopf"),
	}
	out := e.must(chatObject, "guide", map[string]any{"id": "DmsDocument/D1"})
	if fmt.Sprint(out["id"]) != "1" || f.step != "070" || len(f.sent) != 2 {
		t.Fatalf("bis zur Entscheidung: %v, Schritt %s, %v", out, f.step, f.sent)
	}
	if n := fmt.Sprint(f.sent[0]["note"]); n != "unsicher: „Rechnung“ im Kopf" || f.sent[0]["by_agent"] != true {
		t.Errorf("Begründung: %v", f.sent[0])
	}
	first := fmt.Sprint(e.h.sent[0]["messages"])
	mustContain(t, first, "<dokument>", "97,07 EUR", "INVOICE = Rechnung", "Wartender Schritt: 050 Kategorie")
	if e.h.sent[0]["cache_messages"] != true || !strings.Contains(fmt.Sprint(e.h.sent[1]["messages"]), `Wert "QUATSCH" gibt es nicht`) {
		t.Errorf("Nachbessern: %v", e.h.sent[1]["messages"])
	}
	all := fmt.Sprint(e.h.sent[len(e.h.sent)-1]["messages"])
	mustContain(t, all, "Entscheidung der Person: legt einen neuen Eintrag an", "vertraulich, füllt die Person", "Schreiben SISKA")
	if strings.Contains(all, "DE7551210") {
		t.Error("IBAN ging hinaus")
	}
	if c := e.must(chatObject, "get", map[string]any{"id": "1"}); c["status"] != chatWaiting || c["guided"] != true || strings.Contains(fmt.Sprint(c["_hidden_sections"]), "dokument") {
		t.Fatalf("Gespräch: %v", c)
	}
	prop := func() (string, string, string) {
		r := e.rows(`SELECT nr, text, proposal_state FROM agent__message WHERE chat = 1 AND role = 'VORSCHLAG' ORDER BY nr DESC LIMIT 1`)[0]
		return fmt.Sprintf("1|%v", r[0]), fmt.Sprint(r[1]), fmt.Sprint(r[2])
	}
	id, text, _ := prop()
	mustContain(t, text, "Ihre Entscheidung: Partner anlegen", "**Anlegen**", "- Name: **Brander**", "- Ort: **Görlitz**", "⚠ unsicher: „Rechnung“ im Kopf")
	if strings.Contains(text, "DE7551210") {
		t.Errorf("IBAN in der Nachricht: %s", text)
	}
	// noch einmal „vorbereiten“: kein zweites Gespräch
	if o := e.must(chatObject, "guide", map[string]any{"id": "DmsDocument/D1"}); fmt.Sprint(o["id"]) != "1" || !strings.Contains(fmt.Sprint(o["message"]), "wartet schon") {
		t.Errorf("zweites Mal: %v", o)
	}
	// das Dokument ist im Gespräch zu sehen
	if c := e.must(chatObject, "content", map[string]any{"id": "1"}); c["file_name"] != "rechnung.pdf" {
		t.Errorf("Dokument: %v", c)
	}

	// Maske: Felder und Knöpfe des Workflows, Werte des Agenten, IBAN nur hier
	resp, err := e.p.Handle(e.ctx, sdk.Request{Object: messageObject, Action: "formState", Payload: metamodel.FormStateRequest{Mode: "action", Action: decideAction, ID: id}})
	if err != nil {
		t.Fatal(err)
	}
	var st metamodel.FormState
	_ = sdk.Decode(resp.Payload, &st)
	if len(st.Extra) != 3 || *st.Fields["f__city"].Value != "Görlitz" || *st.Fields["f__bank__iban"].Value == "" || len(st.Buttons) != 2 || !st.Buttons[0].Primary ||
		st.Links[0].URL != "/file/DmsDocument/D1" {
		t.Fatalf("Maske: %+v", st)
	}

	// Person ändert den Ort und legt an; der Agent macht weiter bis zum Ablegen
	e.h.planner = []string{move("knopf", "ENTERED", "begruendung", "alles geprüft")}
	out = e.must(messageObject, decideAction, map[string]any{"id": id, "button": "CREATED", "data": map[string]any{"f__name": "Brander & Siebel GmbH", "f__city": "Görlitz", "f__bank__iban": "DE75512108001245126199"}})
	last := f.sent[len(f.sent)-1]
	if last["step"] != "070" || last["confirmed"] != true || last["by_agent"] != nil || last["note"] != "Vorschlag des Agenten geändert" || last["data"].(map[string]any)["f__name"] != "Brander & Siebel GmbH" {
		t.Fatalf("Entscheidung: %v", last)
	}
	mustContain(t, fmt.Sprint(out["message"]), "Anlegen – erledigt")
	if r := e.rows(`SELECT proposal_state, text FROM agent__message WHERE chat = 1 AND role = 'VORSCHLAG' ORDER BY nr`); len(r) != 2 || r[0][0] != propDone || !strings.Contains(fmt.Sprint(r[0][1]), "Brander & Siebel") {
		t.Fatalf("Vorschläge: %v", r)
	}
	id, text, _ = prop()
	mustContain(t, text, "Dokumentname bestätigen", "**Ablegen**", "2026-03-01")

	// ablegen: ohne weiteren Aufruf des Modells fertig
	n := len(e.h.sent)
	e.must(messageObject, decideAction, map[string]any{"id": id, "button": "ENTERED", "data": map[string]any{"wf_text": "2026-03-01_Rechnung"}})
	if len(e.h.sent) != n || f.step != "ENDE" {
		t.Fatalf("nach dem Ablegen: %d Aufrufe, %s", len(e.h.sent)-n, f.step)
	}
	if r := e.rows(`SELECT text FROM agent__message WHERE chat = 1 AND role = 'AGENT' ORDER BY nr DESC LIMIT 1`); !strings.Contains(fmt.Sprint(r), "Fertig – abgelegt") {
		t.Errorf("Ende: %v", r)
	}
	if c := e.must(chatObject, "get", map[string]any{"id": "1"}); c["status"] != chatReady {
		t.Errorf("Zustand am Ende: %v", c["status"])
	}
	if _, err := e.call(messageObject, decideAction, map[string]any{"id": id, "button": "ENTERED"}); !errors.Is(err, sdk.ErrFailedPrecondition) {
		t.Errorf("zweimal entschieden: %v", err)
	}
}

// TestGuideCorrection: Die Person schreibt statt zu drücken – der Agent geht zurück, der alte
// Vorschlag ist überholt; Nachfragen ändern nichts; am Dokument selbst erledigt: überholt.
func TestGuideCorrection(t *testing.T) {
	e, f := guideSetup(t)
	e.must(ruleObject, "create", map[string]any{"data": map[string]any{"code": "ABLAGE", "object": "DmsDocument", "effect": effectGuide}})
	e.h.planner = []string{
		move("knopf", "SELECTED", "felder", val("wf_choice", "INVOICE")),
		move("knopf", "SELECTED", "felder", val("wf_choice", "P1")),
		move("knopf", "ENTERED"),
	}
	e.must(chatObject, "guide", map[string]any{"id": "DmsDocument/D1"})
	states := func() string {
		return fmt.Sprint(e.rows(`SELECT proposal_state FROM agent__message WHERE chat = 1 AND role = 'VORSCHLAG' ORDER BY nr`))
	}
	// Nachfrage: Vorschlag bleibt offen
	e.h.planner = []string{move("aktion", moveSay, "text", "Es ist eine Rechnung.")}
	e.must(chatObject, "say", map[string]any{"id": "1", "data": map[string]any{"say_text": "Was ist das?"}})
	if s := states(); s != "[[OFFEN]]" {
		t.Fatalf("nach der Nachfrage: %s", s)
	}
	if c := e.must(chatObject, "get", map[string]any{"id": "1"}); c["status"] != chatWaiting {
		t.Errorf("Zustand: %v", c["status"])
	}
	// Korrektur: zurück, neu beantworten
	e.h.planner = []string{
		move("aktion", moveBack, "schritt", "050"),
		move("knopf", "SELECTED", "felder", val("wf_choice", "LETTER")),
		move("knopf", "SELECTED", "felder", val("wf_choice", "P1")),
		move("knopf", "ENTERED"),
	}
	e.must(chatObject, "say", map[string]any{"id": "1", "data": map[string]any{"say_text": "Das ist ein Schreiben, keine Rechnung"}})
	if s := states(); s != "[[UEBERHOLT] [OFFEN]]" || len(f.backs) != 1 {
		t.Fatalf("nach der Korrektur: %s %v", s, f.backs)
	}
	// am Dokument selbst abgelegt: Entscheidung im Gespräch geht nicht mehr
	f.step = "ENDE"
	nr := e.rows(`SELECT nr FROM agent__message WHERE chat = 1 AND role = 'VORSCHLAG' ORDER BY nr DESC LIMIT 1`)[0][0]
	if _, err := e.call(messageObject, decideAction, map[string]any{"id": fmt.Sprintf("1|%v", nr), "button": "ENTERED", "data": map[string]any{"wf_text": "x"}}); err == nil || !strings.Contains(err.Error(), "überholt") {
		t.Errorf("überholt: %v", err)
	}
	if s := states(); s != "[[UEBERHOLT] [UEBERHOLT]]" {
		t.Errorf("Zustände: %s", s)
	}
}

// TestGuideLevel: ohne Stufe „Voll“ geht kein Dokument hinaus.
func TestGuideLevel(t *testing.T) {
	e, _ := guideSetup(t)
	e.must(ruleObject, "create", map[string]any{"data": map[string]any{"code": "ABLAGE", "object": "DmsDocument", "effect": effectGuide}})
	if _, err := e.db.Exec(`UPDATE agent__profile SET level = ? WHERE code = 'ABLAGE'`, levelExcerpts); err != nil {
		t.Fatal(err)
	}
	if _, err := e.call(chatObject, "guide", map[string]any{"id": "DmsDocument/D1"}); err == nil || !strings.Contains(err.Error(), "Voll") {
		t.Errorf("Stufe: %v", err)
	}
	if len(e.h.sent) != 0 {
		t.Error("ging trotzdem hinaus")
	}
}
