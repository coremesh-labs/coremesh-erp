package dms

import (
	"encoding/base64"
	"fmt"
	"strings"
	"testing"

	"github.com/coremesh-labs/coremesh/pkg/sdk"
)

// TestGuide (0.48.0): geführter Ablauf – der Agent beantwortet Auswahlen mit Begründung,
// darf zurück, kommt aber an keinem Schritt vorbei, der etwas anlegt, verwirft oder ablegt.
func TestGuide(t *testing.T) {
	e := setup(t)
	e.company()
	e.run.text = "Rechnung vom 01.03.2026 Hausmeister"
	e.h.invoices = []map[string]any{{"id": "2000|ER-1", "invoice_id": "ER-1", "company_code": "2000", "supplier_id": "P2", "supplier_reference": "RE-77", "invoice_date": "2026-03-05"}}
	e.create(inboxObject, map[string]any{"company_code": "2000", "code": "pdf", "name": "PDF", "path": e.in, "workflow": "ERP"})
	up := e.must(inboxObject, "upload", map[string]any{"id": "2000|PDF", "data": map[string]any{
		"file": base64.StdEncoding.EncodeToString(pdf("g")), "file_name": "r.pdf"}})
	id := up["id"].(string)
	guide := func(search string) map[string]any {
		return e.must(docObject, "guide", map[string]any{"id": id, "search": search})
	}
	answer := func(step, button, key, value, note string) {
		t.Helper()
		e.must(docObject, "continue", map[string]any{"id": id, "step": step, "button": button, "by_agent": true, "note": note, "data": map[string]any{key: value}})
	}
	g := guide("")
	if g["waiting"] != true || g["step"] != "050" || g["decision"] != false || !strings.Contains(fmt.Sprint(g["fields"]), "INVOICE") || !strings.Contains(fmt.Sprint(g["facts"]), "r.pdf") {
		t.Fatalf("Stand: %v", g)
	}
	// falscher Schritt, unbekannter Wert
	_, err := e.call(docObject, "continue", map[string]any{"id": id, "step": "060", "by_agent": true, "data": map[string]any{"wf_choice": "INVOICE"}})
	expect(t, err, sdk.ErrInvalidArgument, "anderer Schritt")
	_, err = e.call(docObject, "continue", map[string]any{"id": id, "step": "050", "by_agent": true, "data": map[string]any{"wf_choice": "QUATSCH"}})
	expect(t, err, sdk.ErrInvalidArgument, "Wert nicht zur Auswahl")
	answer("050", oSelected, "wf_choice", "INVOICE", "steht „Rechnung“ darauf")
	answer("060", oSelected, "wf_choice", "P2", "Absender")
	g = guide("")
	if !strings.Contains(fmt.Sprint(g["answers"]), "vom Agenten – steht „Rechnung“ darauf") || !strings.Contains(fmt.Sprint(g["answers"]), "P2 Wagner") {
		t.Fatalf("Antworten: %v", g["answers"])
	}
	// zurück zum Partner und anders beantworten
	if b := fmt.Sprint(g["back"]); !strings.Contains(b, "060") || !strings.Contains(b, "050") {
		t.Fatalf("zurück: %v", b)
	}
	_, err = e.call(docObject, "back", map[string]any{"id": id, "step": "190", "by_agent": true})
	expect(t, err, sdk.ErrInvalidArgument, "zurück zu unbeantwortetem Schritt")
	e.must(docObject, "back", map[string]any{"id": id, "step": "060", "by_agent": true})
	if g = guide(""); g["step"] != "060" {
		t.Fatalf("nach zurück: %v", g["step"])
	}
	answer("060", oSelected, "wf_choice", "P2", "")
	answer("075", oSkipped, "", "", "")
	answer("100", oSelected, "wf_choice", "SupplierInvoice:2000|ER-1", "")
	answer("140", oSelected, "wf_choice", "INVOICE", "")
	// Ablage: alle untersten Ablagen auf einmal, suchbar
	g = guide("")
	if g["step"] != "160" || !strings.Contains(fmt.Sprint(g["fields"]), "4.2.0") || g["can_search"] != true {
		t.Fatalf("Ablage: %v", g)
	}
	if s := fmt.Sprint(guide("gibt es nicht")["fields"]); strings.Contains(s, "4.2.0") {
		t.Errorf("Suche schränkt nicht ein: %s", s)
	}
	answer("160", oSelected, "wf_choice", "4.2.0", "")
	// Ablegen gehört der Person: Vorschlag ja, Antwort des Agenten nein
	g = guide("")
	if g["step"] != "180" || g["decision"] != true || !strings.Contains(fmt.Sprint(g["decision_reason"]), "Ablegen") {
		t.Fatalf("letzter Schritt: %v %v %v", g["step"], g["decision"], g["decision_reason"])
	}
	_, err = e.call(docObject, "continue", map[string]any{"id": id, "step": "180", "by_agent": true, "data": map[string]any{"wf_text": "x"}})
	expect(t, err, sdk.ErrInvalidArgument, "Agent legt nicht ab")
	if s := e.one(`SELECT status FROM dms__document WHERE id = ?`, id); s != stInbox {
		t.Fatalf("Status: %v", s)
	}
	name := g["fields"].([]any)[0].(map[string]any)["value"].(string)
	e.must(docObject, "continue", map[string]any{"id": id, "step": "180", "button": oEntered, "confirmed": true, "data": map[string]any{"wf_text": name}})
	if g = guide(""); g["status"] != stFiled || g["waiting"] != false {
		t.Fatalf("abgelegt: %v", g)
	}
}

// TestGuideDecisions: welche Schritte der mitgelieferten Workflows der Person gehören –
// abgelesen an Art und folgenden Aktionen; dazu der Haken am Schritt.
func TestGuideDecisions(t *testing.T) {
	e := setup(t)
	e.company()
	want := map[string]bool{"026": true, "040": false, "050": false, "060": false, "070": true, "075": false, "080": false, "082": true, "090": true,
		"096": true, "098": true, "100": false, "110": false, "120": true, "140": false, "142": false, "145": false, "150": true, "160": false, "170": false, "180": true}
	for step, w := range want {
		s, err := e.m.loadStep(e.ctx, "ERP", step)
		if err != nil {
			t.Fatal(err)
		}
		if why := e.m.decisionReason(e.ctx, s); (why != "") != w {
			t.Errorf("Schritt %s %s: Entscheidung der Person %v (%s)", step, s.Name, why != "", why)
		}
	}
	e.must(stepObject, "update", map[string]any{"id": "ERP|160", "data": map[string]any{"agent_confirm": true}})
	s, _ := e.m.loadStep(e.ctx, "ERP", "160")
	if e.m.decisionReason(e.ctx, s) == "" {
		t.Error("Haken am Schritt wirkt nicht")
	}
}
