package agent

import (
	"fmt"
	"strings"
	"testing"
)

// Ausführer „KI-Dienst“: nur mit Stufe Voll; Schritte und Zusammenstellung über Ai.chat,
// nichts über Llm.chat; Kosten gezählt, Werkzeugergebnisse als hinausgegangen protokolliert.
func TestHostedExecutor(t *testing.T) {
	e := setup(t, nil)
	prof := map[string]any{"code": "FRAGE_HAIKU", "name": "Fragen mit Haiku", "level": levelExcerpts, "planner_model": "claude-opus-5-5",
		"executor_kind": execHosted, "executor_model": "claude-haiku-5-5", "executor_effort": "low", "modules": "dms, ftss"}
	if _, err := e.call(profileObject, "create", map[string]any{"data": prof}); err == nil || !strings.Contains(err.Error(), "Voll") {
		t.Fatalf("Ausführer KI-Dienst ohne Stufe Voll angenommen: %v", err)
	}
	prof["level"] = levelFull
	e.must(profileObject, "create", map[string]any{"data": prof})

	e.h.planner = []string{
		`{"ergebnis_art":"ANTWORT","spalten":[],"schritte":[{"modul":"dms","ziel":"Finde das Schreiben von SISKA zur Akonto-Periode"}],"abschluss":"ERGEBNIS","aufbereitung":"","antwort":"","offen":""}`,
		`{"aktion":"suchen","object":"","id":"","text":"SISKA Akonto","status":"","kurzfassung":"","fundstellen":[],"werte":[]}`,
		`{"aktion":"fertig","object":"","id":"","text":"","status":"GEFUNDEN","kurzfassung":"Akonto-Periode ab Oktober 2025.","fundstellen":[{"object":"DmsDocument","id":"D7","titel":"Schreiben SISKA"}],"werte":[]}`,
		`{"antwort":"Ab Oktober 2025 monatlich (DmsDocument/D7).","zeilen":[],"offen":""}`,
	}
	out := e.must(runObject, "ask", map[string]any{"data": map[string]any{"ask_question": "Was schreibt SISKA zur Akonto-Periode?", "ask_profile": "FRAGE_HAIKU"}})
	id := out["open"].(map[string]any)["id"]
	r := e.run(id)
	if r["status"] != stDone {
		t.Fatalf("Lauf: %v", r)
	}
	mustContain(t, fmt.Sprint(r["answer"]), "Oktober 2025")
	if n := len(e.h.find("Llm.chat", "")); n != 0 {
		t.Errorf("Sprachmodell im Haus aufgerufen: %d", n)
	}
	if len(e.h.sent) != 4 {
		t.Fatalf("Aufrufe Ai.chat: %d", len(e.h.sent))
	}
	for _, x := range e.h.sent[1:] {
		if x["model"] != "claude-haiku-5-5" || x["effort"] != "low" || x["json_schema"] == nil {
			t.Errorf("Aufruf Ausführer: %v %v", x["model"], x["effort"])
		}
	}
	if tl, _ := r["tokens_local"].(float64); tl != 0 {
		t.Errorf("Token lokal: %v", r["tokens_local"])
	}
	if s := e.rows(`SELECT sent_out FROM agent__step WHERE run = ? AND kind = 'SUCHEN' AND sent_out IS NOT NULL`, id); len(s) != 1 {
		t.Errorf("Suchergebnis nicht als hinausgegangen protokolliert: %v", s)
	}
}
