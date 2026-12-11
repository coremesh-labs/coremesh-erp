package agent

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/coremesh-labs/coremesh/pkg/sdk"
)

// TestChat (0.2.0): Gespräch über zwei Runden – Schritte als Zeilen im Verlauf, Antwort mit
// Verweisen, Nachfrage mit dem bisherigen Verlauf an den Planer, UiEvents an offene Seiten.
func TestChat(t *testing.T) {
	e := setup(t, nil)
	e.h.planner = []string{
		`{"ergebnis_art":"ANTWORT","spalten":[],"schritte":[{"modul":"dms","ziel":"Finde das Schreiben von SISKA zur Akonto-Periode"}],"abschluss":"RUECKFRAGE","aufbereitung":"Datum","antwort":"","offen":""}`,
		`{"ergebnis_art":"ANTWORT","spalten":[],"schritte":[],"abschluss":"ERGEBNIS","aufbereitung":"","antwort":"SISKA stellt ab Oktober 2025 auf monatliche Akonto-Zahlung um [Schreiben](DmsDocument/D7).","offen":""}`,
		// zweite Runde: Antwort aus dem Gespräch, ohne Schritte
		`{"ergebnis_art":"ANTWORT","spalten":[],"schritte":[],"abschluss":"ERGEBNIS","aufbereitung":"","antwort":"Ab dem 1. Oktober 2025 (DmsDocument/D7).","offen":""}`,
	}
	e.h.local = []string{
		`{"aktion":"suchen","object":"","id":"","text":"SISKA Akonto","status":"","kurzfassung":"","fundstellen":[],"werte":[]}`,
		`{"aktion":"fertig","object":"","id":"","text":"","status":"GEFUNDEN","kurzfassung":"Schreiben vom 02.09.2025: Akonto ab Oktober.","fundstellen":[{"object":"DmsDocument","id":"D7","titel":"Schreiben SISKA"}],"werte":[]}`,
	}
	out := e.must(chatObject, "start", map[string]any{"data": map[string]any{"say_text": "Was hat SISKA zur Akonto-Periode geschrieben?"}})
	o, _ := out["open"].(map[string]any)
	if o["object"] != chatObject || o["id"] != "1" {
		t.Fatalf("start: %v", out)
	}
	c := e.must(chatObject, "get", map[string]any{"id": "1"})
	if c["status"] != chatReady || c["title"] != "Was hat SISKA zur Akonto-Periode geschrieben?" || c["messages"] != float64(2) {
		t.Fatalf("Gespräch: %v", c)
	}
	if cost, _ := c["cost_eur"].(float64); cost <= 0 {
		t.Errorf("Kosten: %v", c["cost_eur"])
	}
	msgs := e.rows(`SELECT nr, role, text, refs, run FROM agent__message WHERE chat = 1 ORDER BY nr`)
	if msgs[0][1] != roleUser || msgs[len(msgs)-1][1] != roleAgent {
		t.Fatalf("Verlauf: %v", msgs)
	}
	var lines []string
	for _, m := range msgs[1 : len(msgs)-1] {
		if m[1] != roleStep || m[4] == nil {
			t.Errorf("Schritt: %v", m)
		}
		lines = append(lines, fmt.Sprint(m[2]))
	}
	mustContain(t, strings.Join(lines, "\n"), "plant: dms: Finde das Schreiben von SISKA", "sucht „SISKA Akonto“", "Schritt erledigt", "gibt Zwischenergebnisse an den Planer")
	last := msgs[len(msgs)-1]
	mustContain(t, fmt.Sprint(last[2]), "monatliche Akonto-Zahlung", "Schreiben [1]")
	var refs []msgRef
	_ = json.Unmarshal([]byte(fmt.Sprint(last[3])), &refs)
	if len(refs) != 1 || refs[0].Object != "DmsDocument" || refs[0].ID != "D7" || refs[0].Label != "D7" {
		t.Errorf("Verweise: %v", last[3])
	}

	// UiEvents: je Nachricht message, Zustand arbeitet → bereit, nur an die Person
	var kinds []string
	for _, p := range e.h.find("SystemEvent", "Push") {
		if p["object"] != "UiEvent" || p["entity_id"] != "AgentChat/1" {
			t.Fatalf("Event: %v", p)
		}
		d := p["data"].(map[string]any)
		if us, _ := d["users"].([]any); len(us) != 1 || us[0] != "tester" {
			t.Fatalf("Empfänger: %v", d)
		}
		kinds = append(kinds, fmt.Sprint(p["action"]))
	}
	if kinds[0] != "status" || kinds[len(kinds)-1] != "status" || strings.Count(strings.Join(kinds, ","), "message") != len(msgs) {
		t.Errorf("Events: %v", kinds)
	}

	// Nachladen nach Nr. n (Abschnitt Verlauf): nur spätere Nachrichten
	l := e.must(messageObject, "list", map[string]any{"query": map[string]any{"chat": "1", "after": len(msgs) - 1}})
	if items, _ := l["items"].([]any); len(items) != 1 || items[0].(map[string]any)["role"] != roleAgent {
		t.Fatalf("after: %v", l)
	}

	// Nachfrage: Verlauf geht mit, Fundstelle aus der ersten Antwort gilt als nachgewiesen
	e.must(chatObject, "say", map[string]any{"id": "1", "data": map[string]any{"say_text": "Und ab wann genau?"}})
	sent, _ := json.Marshal(e.h.sent[len(e.h.sent)-1]["messages"])
	mustContain(t, string(sent), "Bisheriges Gespräch", "Person: Was hat SISKA", "Agent: SISKA stellt", "DmsDocument/D7", "Und ab wann genau?")
	ans := e.rows(`SELECT text, detail, refs FROM agent__message WHERE chat = 1 ORDER BY nr DESC LIMIT 1`)[0]
	mustContain(t, fmt.Sprint(ans[0]), "1. Oktober 2025")
	if strings.Contains(fmt.Sprint(ans[1]), "nicht nachgewiesen") || !strings.Contains(fmt.Sprint(ans[2]), "D7") {
		t.Errorf("Nachweis aus dem Gespräch: %v", ans)
	}
	if n := e.rows(`SELECT COUNT(*) FROM agent__step WHERE kind = 'GESPRAECH' AND sent_out LIKE '%Person: Was hat SISKA%'`)[0][0]; n != int64(1) {
		t.Errorf("Verlauf im Protokoll als hinausgegangen: %v", n)
	}

	// während der Agent arbeitet: keine zweite Nachricht
	e.db.Exec(`UPDATE agent__chat SET status = ? WHERE id = 1`, chatBusy)
	if _, err := e.call(chatObject, "say", map[string]any{"id": "1", "data": map[string]any{"say_text": "Hallo?"}}); !errors.Is(err, sdk.ErrFailedPrecondition) {
		t.Errorf("belegt: %v", err)
	}
	// Anhalten ohne laufende Runde (z. B. nach einem Neustart) stellt den Zustand richtig
	e.db.Exec(`UPDATE agent__chat SET status = ?, current_run = 99 WHERE id = 1`, chatBusy)
	e.must(chatObject, "stop", map[string]any{"id": "1"})
	if c := e.must(chatObject, "get", map[string]any{"id": "1"}); c["status"] != chatReady {
		t.Errorf("nach Anhalten: %v", c["status"])
	}
	// fremdes Gespräch: nicht gefunden
	e.db.Exec(`UPDATE agent__chat SET user_id = 'jemand' WHERE id = 1`)
	e.h.deny["AgentProfile.update"] = true
	if _, err := e.call(chatObject, "say", map[string]any{"id": "1", "data": map[string]any{"say_text": "x"}}); !errors.Is(err, sdk.ErrNotFound) {
		t.Errorf("fremdes Gespräch: %v", err)
	}
}

func TestStepLine(t *testing.T) {
	for _, c := range []struct {
		s    step
		want string
	}{
		{step{Kind: "ANZEIGEN", Domain: "process", Title: "anzeigen Process AF-2026-0004"}, "liest (process): Process AF-2026-0004"},
		{step{Kind: "SUCHEN", Title: "E-Rechnung"}, "sucht „E-Rechnung“"},
		{step{Kind: "WIEDERHOLEN"}, ""},
	} {
		if got, _ := stepLine(c.s); got != c.want {
			t.Errorf("%v: %q", c.s.Kind, got)
		}
	}
}
