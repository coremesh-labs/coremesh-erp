package agent

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/coremesh-labs/coremesh/pkg/sdk"
	"github.com/coremesh-labs/coremesh/pkg/sdk/metamodel"
)

const noAsk = `"frage_an_person":{"frage":"","antworten":[]}`

// TestAskPerson (0.5.0): Rückfrage mit Antworten zum Anklicken; die Antwort geht mit Frage
// und Auswahl in die nächste Runde.
func TestAskPerson(t *testing.T) {
	e := setup(t, nil)
	e.h.planner = []string{
		`{"ergebnis_art":"ANTWORT","spalten":[],"schritte":[],"abschluss":"ERGEBNIS","aufbereitung":"","antwort":"Es gibt zwei Vorgänge.","offen":"","vorschlaege":[],"frage_an_person":{"frage":"Welcher ist gemeint?","antworten":["AF-2026-0004 – Schneider","AF-2026-0005 –  Stadtwerke","AF-2026-0004 – Schneider",""]}}`,
		`{"ergebnis_art":"ANTWORT","spalten":[],"schritte":[],"abschluss":"ERGEBNIS","aufbereitung":"","antwort":"Gut.","offen":"","vorschlaege":[],` + noAsk + `}`,
	}
	e.must(chatObject, "start", map[string]any{"data": map[string]any{"say_text": "Wie steht der Vorgang zur E-Rechnung?"}})
	m := e.rows(`SELECT text, choices, role, detail FROM agent__message WHERE chat = 1 ORDER BY nr DESC LIMIT 1`)[0]
	if m[2] != roleAgent || fmt.Sprint(m[1]) != `["AF-2026-0004 – Schneider","AF-2026-0005 – Stadtwerke"]` {
		t.Fatalf("Rückfrage: %v", m)
	}
	mustContain(t, fmt.Sprint(m[0]), "Es gibt zwei Vorgänge.", "**Welcher ist gemeint?**")
	if strings.Contains(fmt.Sprint(m[3]), "nicht belegt") {
		t.Errorf("Rückfrage als unbelegt gemeldet: %v", m[3])
	}
	if k := e.rows(`SELECT result_kind FROM agent__run WHERE id = 1`)[0][0]; k != kindAsk {
		t.Errorf("Ergebnisart: %v", k)
	}
	if e.h.sent[0]["cache_ttl"] != ttlHour {
		t.Errorf("Speicherdauer: %v", e.h.sent[0]["cache_ttl"])
	}
	e.must(chatObject, "say", map[string]any{"id": "1", "data": map[string]any{"say_text": "AF-2026-0004 – Schneider"}})
	sent, _ := json.Marshal(e.h.sent[1]["messages"])
	mustContain(t, string(sent), "Welcher ist gemeint?", "Zur Auswahl: AF-2026-0004 – Schneider | AF-2026-0005 – Stadtwerke")
}

// TestAskAboutRecord (0.5.0): „Agent fragen …“ am Vorgang – Maske, Verweis an der ersten
// Nachricht, Stand des Datensatzes am Anfang jeder Runde, gesperrte Objects abgelehnt.
func TestAskAboutRecord(t *testing.T) {
	e := setup(t, nil)
	resp, err := e.p.Handle(e.ctx, sdk.Request{Object: chatObject, Action: "formState", Payload: metamodel.FormStateRequest{Mode: "action", Action: startAction, ID: "Process/2000|AF-2026-0004"}})
	if err != nil {
		t.Fatal(err)
	}
	var st metamodel.FormState
	_ = sdk.Decode(resp.Payload, &st)
	mustContain(t, st.Message, "Ihre Frage gilt: Vorgänge AF-2026-0004 · Umstellung auf E-Rechnung")

	e.must(profileObject, "update", map[string]any{"id": "FRAGE", "data": map[string]any{"code": "FRAGE", "name": "Frage", "level": levelFull}})
	ans := `{"ergebnis_art":"ANTWORT","spalten":[],"schritte":[],"abschluss":"ERGEBNIS","aufbereitung":"","antwort":"Er ist neu [AF-2026-0004](Process/2000|AF-2026-0004).","offen":"","vorschlaege":[],` + noAsk + `}`
	e.h.planner = []string{ans, ans}
	e.must(chatObject, "start", map[string]any{"id": "Process/2000|AF-2026-0004", "data": map[string]any{"say_text": "Wie steht es?"}})
	msgs := e.rows(`SELECT role, refs, text FROM agent__message WHERE chat = 1 ORDER BY nr`)
	mustContain(t, fmt.Sprint(msgs[0][1]), `"id":"2000|AF-2026-0004"`)
	mustContain(t, fmt.Sprint(msgs[len(msgs)-1][1]), `"n":1`)
	if strings.Contains(fmt.Sprint(msgs[len(msgs)-1]), "nicht nachgewiesen") {
		t.Errorf("Datensatz gilt nicht als nachgewiesen: %v", msgs[len(msgs)-1])
	}
	sent := fmt.Sprint(e.h.sent[0]["messages"])
	mustContain(t, sent, "Das Gespräch gilt diesem Datensatz: Process/2000|AF-2026-0004", "status: NEW", "Wie steht es?")
	if strings.Contains(sent, "DE99") {
		t.Error("vertrauliches Feld ging hinaus")
	}
	// nächste Runde: heutiger Stand
	e.h.status = "WAIT_CRAFT"
	e.must(chatObject, "say", map[string]any{"id": "1", "data": map[string]any{"say_text": "Und jetzt?"}})
	mustContain(t, fmt.Sprint(e.h.sent[1]["messages"]), "status: WAIT_CRAFT")

	// Anhalten nur beim Arbeiten
	if c := e.must(chatObject, "get", map[string]any{"id": "1"}); fmt.Sprint(c["_hidden_actions"]) != "[stop]" || c["about_label"] == "" {
		t.Errorf("bereit: %v", c)
	}
	e.db.Exec(`UPDATE agent__chat SET status = ? WHERE id = 1`, chatBusy)
	if c := e.must(chatObject, "get", map[string]any{"id": "1"}); fmt.Sprint(c["_hidden_actions"]) != "[say remove]" {
		t.Errorf("arbeitet: %v", c["_hidden_actions"])
	}

	for _, id := range []string{"User/1", "Process/gibtsnicht", "unsinn"} {
		if _, err := e.call(chatObject, "start", map[string]any{"id": id, "data": map[string]any{"say_text": "x"}}); err == nil {
			t.Errorf("%s angenommen", id)
		}
	}
	if _, err := e.call(chatObject, "start", map[string]any{"id": "User/1", "data": map[string]any{"say_text": "x"}}); !errors.Is(err, sdk.ErrInvalidArgument) || !strings.Contains(err.Error(), "gesperrt") {
		t.Errorf("gesperrt: %v", err)
	}
}

// TestCacheHourPrice: Speichern für eine Stunde hat einen eigenen Preis, ohne Angabe doppelter Eingang.
func TestCacheHourPrice(t *testing.T) {
	e := setup(t, nil)
	r := &run{}
	if eur := e.m.charge(e.ctx, r, "", "claude-opus-5-5", 0, 0, 0, 2_000_000, 1_000_000) / e.m.cfg.USDEUR; eur < 12.99 || eur > 13.01 { // 5 + 8
		t.Errorf("Kosten: %v", eur)
	}
	e.db.Exec(`UPDATE agent__price SET cache_write_1h_usd = NULL`)
	if eur := e.m.charge(e.ctx, r, "", "claude-opus-5-5", 0, 0, 0, 1_000_000, 1_000_000) / e.m.cfg.USDEUR; eur < 7.99 || eur > 8.01 {
		t.Errorf("ohne Angabe: %v", eur)
	}
}

func TestShortRef(t *testing.T) {
	for _, x := range [][3]string{{"2000|AF-2026-0004", "E-Rechnung", "AF-2026-0004"}, {"baa538fcdc319f5c2d3fd637d383e38e", "Bestätigung", "Bestätigung"},
		{"100005|2000-01-01", "Faust · Heinrich", "Faust · Heinrich"}, {"2000|GDWE-MUSTER|8", "Wahl des Beirats", "Wahl des Beirats"}, {"2000|8", "", "8"}} {
		if got := shortRef(source{Object: "X", ID: x[0], Title: x[1]}); got != x[2] {
			t.Errorf("%s: %s", x[0], got)
		}
	}
	// Verweise im Teil „Offen“ werden wie im Text nummeriert
	r := &run{objects: map[string]bool{"Process": true}}
	if got := (&result{Kind: kindAnswer, Text: "a", Missing: "siehe [RN](Process/2000|RN-1)"}).markdown(r); !strings.Contains(got, "siehe RN [1]") {
		t.Error(got)
	}
}
