package agent

import (
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/coremesh-labs/coremesh/pkg/sdk"
	"github.com/coremesh-labs/coremesh/pkg/sdk/metamodel"
)

// TestProposal (0.4.0): Anliegen „Status auf wartend“ – der Planer findet den Vorgang,
// schlägt vor (ein falscher Wert wird zurückgegeben und nachgebessert), die Person ändert
// im Formular „wartet auf“ und führt aus: update des Vorgangs mit ihren Werten.
func TestProposal(t *testing.T) {
	e := setup(t, nil)
	// ohne Freigabe kein „Änderbar“; Freigabe braucht Object und Felder
	if _, err := e.call(ruleObject, "create", map[string]any{"data": map[string]any{"code": "VORGANG", "module": "process", "effect": effectChange}}); err == nil {
		t.Fatal("Freigabe Ändern ohne Object angenommen")
	}
	e.must(ruleObject, "create", map[string]any{"data": map[string]any{"code": "VORGANG", "module": "process", "object": "Process", "effect": effectChange,
		"change_fields": "status,waiting_for, follow_up, iban"}})

	e.h.planner = []string{
		`{"ergebnis_art":"VORSCHLAG","spalten":[],"schritte":[{"modul":"process","ziel":"Finde den Vorgang zur Umstellung auf E-Rechnung"}],"abschluss":"ERGEBNIS","aufbereitung":"","antwort":"","offen":"","vorschlaege":[]}`,
		`{"ergebnis_art":"VORSCHLAG","spalten":[],"schritte":[],"abschluss":"ERGEBNIS","aufbereitung":"","antwort":"Ich schlage vor, AF-2026-0004 auf wartend zu setzen.","offen":"","vorschlaege":[{"object":"Process","id":"2000|AF-2026-0004","felder":[{"feld":"status","wert":"WAITING"}],"begruendung":"Mail an Schneider am 04.12. versandt"}]}`,
		`{"ergebnis_art":"VORSCHLAG","spalten":[],"schritte":[],"abschluss":"ERGEBNIS","aufbereitung":"","antwort":"Ich schlage vor, AF-2026-0004 auf „wartet auf Rückmeldung“ zu setzen [AF-2026-0004](Process/2000|AF-2026-0004).","offen":"","vorschlaege":[{"object":"Process","id":"2000|AF-2026-0004","felder":[{"feld":"status","wert":"wartet auf Rückmeldung"},{"feld":"waiting_for","wert":"Bestätigung Schneider"},{"feld":"follow_up","wert":"18.12.2026"}],"begruendung":"Mail an Schneider am 04.12. versandt"}]}`,
	}
	e.h.local = []string{
		`{"aktion":"fertig","object":"","id":"","text":"","status":"GEFUNDEN","kurzfassung":"Vorgang AF-2026-0004, Status neu.","fundstellen":[{"object":"Process","id":"2000|AF-2026-0004","titel":"AF-2026-0004"}],"werte":[]}`,
	}
	e.must(chatObject, "start", map[string]any{"data": map[string]any{"say_text": "Finde den Vorgang zur Umstellung auf elektronische Rechnung und setze den Status auf wartend"}})

	// Planer kennt, was er ändern darf – ohne vertrauliche Felder, Katalog als Werte
	sys := fmt.Sprint(e.h.sent[0]["system"])
	mustContain(t, sys, "Änderbar", "- Process (Vorgänge, Modul process)", "status: Status, Auswahl – Werte: NEW = neu; WAIT_PARTNER = wartet auf Rückmeldung; WAIT_CRAFT",
		"waiting_for: Wartet auf, Text – Pflicht bei „wartet …“", "follow_up: Wiedervorlage, Datum (JJJJ-MM-TT)")
	if strings.Contains(sys, "iban") || strings.Count(sys, "NEW = neu") != 1 {
		t.Errorf("Änderbar: %s", sys)
	}
	// VORSCHLAG mit Schritten: zurück an den Planer; falscher Wert: nachbessern lassen
	if len(e.h.sent) != 3 {
		t.Fatalf("Planer-Aufrufe: %d", len(e.h.sent))
	}
	mustContain(t, fmt.Sprint(e.h.sent[2]["messages"]), "Der Vorschlag geht so nicht", `Wert "WAITING" gibt es nicht`)

	msgs := e.rows(`SELECT nr, role, text, proposal_state FROM agent__message WHERE chat = 1 AND role IN ('AGENT', 'VORSCHLAG') ORDER BY nr`)
	if len(msgs) != 2 || msgs[1][1] != roleProposal || msgs[1][3] != propOpen {
		t.Fatalf("Nachrichten: %v", msgs)
	}
	mustContain(t, fmt.Sprint(msgs[1][2]), "**Vorschlag** · Vorgänge AF-2026-0004", "- Status: neu → **wartet auf Rückmeldung**",
		"- Wartet auf: – → **Bestätigung Schneider**", "- Wiedervorlage: 04.12.2026 → **18.12.2026**", "Begründung:")
	id := fmt.Sprintf("1|%v", msgs[1][0])

	// Knopf nur am offenen Vorschlag
	list := e.must(messageObject, "list", map[string]any{"query": map[string]any{"chat": 1}})
	for _, it := range list["items"].([]any) {
		m := it.(map[string]any)
		hidden := fmt.Sprint(m["_hidden_actions"]) == "[decide]"
		if hidden == (m["role"] == roleProposal) {
			t.Errorf("Knopf an %v %v: %v", m["nr"], m["role"], m["_hidden_actions"])
		}
	}

	// Formular: Werte vorbelegt, Knöpfe Ausführen/Verwerfen
	var st metamodel.FormState
	resp, err := e.p.Handle(e.ctx, sdk.Request{Object: messageObject, Action: "formState", Payload: metamodel.FormStateRequest{Mode: "action", Action: decideAction, ID: id}})
	if err != nil {
		t.Fatal(err)
	}
	_ = sdk.Decode(resp.Payload, &st)
	if len(st.Extra) != 3 || st.Extra[0].Key != "v_status" || st.Extra[0].Type != metamodel.TypeSelect || *st.Fields["v_follow_up"].Value != "2026-12-18" || len(st.Buttons) != 2 {
		t.Fatalf("Maske: %+v", st)
	}
	mustContain(t, st.Message, "bisher: Status neu · Wartet auf – · Wiedervorlage 04.12.2026")

	if strings.Contains(st.Message, "Achtung") {
		t.Errorf("unverändert, aber Hinweis: %s", st.Message)
	}
	// inzwischen geändert: Hinweis in der Maske
	e.h.status = "WAIT_CRAFT"
	resp, _ = e.p.Handle(e.ctx, sdk.Request{Object: messageObject, Action: "formState", Payload: metamodel.FormStateRequest{Mode: "action", Action: decideAction, ID: id}})
	_ = sdk.Decode(resp.Payload, &st)
	mustContain(t, st.Message, "Achtung, seit dem Vorschlag geändert: Status ist jetzt „wartet auf Handwerker“ (beim Vorschlag: „neu“)")
	e.h.status = ""

	// Ausführen mit leerem „wartet auf“: Fehler des Fachmoduls, Vorschlag bleibt offen
	_, err = e.call(messageObject, decideAction, map[string]any{"id": id, "button": btnExecute, "data": map[string]any{"v_waiting_for": ""}})
	if !errors.Is(err, sdk.ErrInvalidArgument) || !strings.Contains(err.Error(), "wartet auf") {
		t.Fatalf("Fehler des Fachmoduls: %v", err)
	}
	// mit geänderter Angabe: update im Namen der Person
	out := e.must(messageObject, decideAction, map[string]any{"id": id, "button": btnExecute, "data": map[string]any{"v_waiting_for": "Rückmeldung Andreas Gruber", "v_status": "WAIT_PARTNER", "v_follow_up": "2026-12-18"}})
	mustContain(t, fmt.Sprint(out["message"]), "Ausgeführt", "Status: wartet auf Rückmeldung", "Wartet auf: Rückmeldung Andreas Gruber")
	ups := e.h.find("Process", "update")
	d := ups[len(ups)-1]["data"].(map[string]any)
	if ups[len(ups)-1]["id"] != "2000|AF-2026-0004" || d["status"] != "WAIT_PARTNER" || d["waiting_for"] != "Rückmeldung Andreas Gruber" || d["follow_up"] != "2026-12-18" {
		t.Fatalf("update: %v", ups[len(ups)-1])
	}
	m := e.rows(`SELECT proposal_state, text FROM agent__message WHERE chat = 1 AND role = 'VORSCHLAG'`)[0]
	if m[0] != propDone {
		t.Fatalf("Zustand: %v", m)
	}
	mustContain(t, fmt.Sprint(m[1]), "✔ **Ausgeführt**", "vor dem Ausführen geändert: Wartet auf", "**Rückmeldung Andreas Gruber**")
	if s := e.rows(`SELECT title FROM agent__step WHERE kind = 'AUSGEFUEHRT'`); len(s) != 1 || !strings.Contains(fmt.Sprint(s[0][0]), "tester") {
		t.Errorf("Protokoll: %v", s)
	}
	// der Planer erfährt den Ausgang mit der nächsten Nachricht
	e.h.planner = []string{`{"ergebnis_art":"ANTWORT","spalten":[],"schritte":[],"abschluss":"ERGEBNIS","aufbereitung":"","antwort":"Gern.","offen":"","vorschlaege":[],"frage_an_person":{"frage":"","antworten":[]}}`}
	e.must(chatObject, "say", map[string]any{"id": "1", "data": map[string]any{"say_text": "Danke"}})
	mustContain(t, fmt.Sprint(e.h.sent[len(e.h.sent)-1]["messages"]), "Vorschlag zu Process/2000|AF-2026-0004", "von der Person ausgeführt am", "Wartet auf (waiting_for): – → Rückmeldung Andreas Gruber")
	// ein zweites Mal geht nicht
	if _, err := e.call(messageObject, decideAction, map[string]any{"id": id, "button": btnDiscard}); !errors.Is(err, sdk.ErrFailedPrecondition) {
		t.Errorf("zweimal entschieden: %v", err)
	}
}

// numberRefs: „(Process/x)“ wird zu „[1]“, äußere Klammern um Links bleiben.
func TestNumberRefsParens(t *testing.T) {
	r := &run{objects: map[string]bool{"Process": true, "DmsDocument": true}}
	got := r.numberRefs("erledigt ([Stadtwerke](Process/2000|AF-2026-0005), [Bestätigung](DmsDocument/abc)). Offen (Process/2000|AF-2026-0004).")
	if got != "erledigt (Stadtwerke [1], Bestätigung [2]). Offen [3]." {
		t.Errorf("numberRefs: %s", got)
	}
}
