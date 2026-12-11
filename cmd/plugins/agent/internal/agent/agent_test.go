package agent

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
)

func (e *env) run(id any) map[string]any {
	e.t.Helper()
	return e.must(runObject, "get", map[string]any{"id": fmt.Sprint(id)})
}

func (e *env) rows(q string, args ...any) [][]any {
	e.t.Helper()
	rs, err := e.db.Query(q, args...)
	if err != nil {
		e.t.Fatal(err)
	}
	defer rs.Close()
	cols, _ := rs.Columns()
	var out [][]any
	for rs.Next() {
		v := make([]any, len(cols))
		p := make([]any, len(cols))
		for i := range v {
			p[i] = &v[i]
		}
		_ = rs.Scan(p...)
		out = append(out, v)
	}
	return out
}

func mustContain(t *testing.T, s string, subs ...string) {
	t.Helper()
	for _, x := range subs {
		if !strings.Contains(s, x) {
			t.Errorf("%q fehlt in:\n%s", x, s)
		}
	}
}

// Nur im Haus: suchen → lesen → lokal antworten; kein Aufruf des Planers.
func TestLocalFlow(t *testing.T) {
	e := setup(t, nil)
	e.h.local = []string{`{"antwort":"Die Akonto-Periode läuft ab 1. Oktober 2025 monatlich [1].","offen":""}`}
	out := e.must(runObject, "ask", map[string]any{"data": map[string]any{"ask_question": "Was schreibt SISKA zur Akonto-Periode?", "ask_profile": "LOKAL"}})
	o, _ := out["open"].(map[string]any)
	if o["object"] != runObject {
		t.Fatalf("ask: %v", out)
	}
	r := e.run(o["id"])
	if r["status"] != stDone {
		t.Fatalf("Lauf: %v", r)
	}
	mustContain(t, fmt.Sprint(r["answer"]), "Oktober 2025", "[1]")
	if len(e.h.find("Ai.chat", "")) != 0 || len(e.h.sent) != 0 {
		t.Error("Planer aufgerufen")
	}
	src := e.rows(`SELECT object, entry_id, checked FROM agent__source WHERE run = ? ORDER BY line_no`, o["id"])
	if len(src) != 2 || src[0][0] != "DmsDocument" || src[0][1] != "D7" {
		t.Errorf("Fundstellen: %v", src)
	}
	// Link der Fundstelle (neuer Tab)
	s := e.must(sourceObject, "get", map[string]any{"id": fmt.Sprint(o["id"]) + "|1"})
	if l, _ := s["_links"].(map[string]any); l["title"] != "/open/DmsDocument/D7" {
		t.Errorf("Link: %v", s)
	}
}

// Planer (gehostet) + Ausführer (lokal): Etappe mit Rückfrage, dann schreibt der Planer die
// Antwort. Hinaus gehen nur Kurzfassung, Werte, Fundstellen – kein Text der Unterlagen.
func TestPlannerFlow(t *testing.T) {
	e := setup(t, nil)
	e.h.planner = []string{
		`{"ergebnis_art":"ANTWORT","spalten":[],"schritte":[{"modul":"dms","ziel":"Finde das Schreiben von SISKA zur Akonto-Periode"}],"abschluss":"RUECKFRAGE","aufbereitung":"Datum und Inhalt","antwort":"","offen":""}`,
		`{"ergebnis_art":"ANTWORT","spalten":[],"schritte":[],"abschluss":"ERGEBNIS","aufbereitung":"","antwort":"SISKA stellt ab Oktober 2025 auf monatliche Akonto-Zahlung um [Schreiben](DmsDocument/D7).","offen":""}`,
	}
	e.h.local = []string{
		`{"aktion":"suchen","object":"","id":"","text":"SISKA Akonto","status":"","kurzfassung":"","fundstellen":[],"werte":[]}`,
		`{"aktion":"anzeigen","object":"DmsDocument","id":"D7","text":"","status":"","kurzfassung":"","fundstellen":[],"werte":[]}`,
		`{"aktion":"fertig","object":"","id":"","text":"","status":"GEFUNDEN","kurzfassung":"Schreiben vom 02.09.2025: Akonto-Periode ab Oktober.","fundstellen":[{"object":"DmsDocument","id":"D7","titel":"Schreiben SISKA"}],"werte":[{"name":"Datum","wert":"2025-09-02"}]}`,
	}
	out := e.must(runObject, "ask", map[string]any{"data": map[string]any{"ask_question": "Was hat SISKA zur Akonto-Periode geschrieben?"}})
	id := out["open"].(map[string]any)["id"]
	r := e.run(id)
	if r["status"] != stDone {
		t.Fatalf("Lauf: %v", r)
	}
	mustContain(t, fmt.Sprint(r["answer"]), "monatliche Akonto-Zahlung", "Schreiben [1]")
	if c, _ := r["cost_eur"].(float64); c <= 0 {
		t.Errorf("Kosten: %v", r["cost_eur"])
	}
	if len(e.h.sent) != 2 {
		t.Fatalf("Planer-Aufrufe: %d", len(e.h.sent))
	}
	first := e.h.sent[0]
	if first["model"] != "claude-opus-5-5" || first["effort"] != "high" || first["cache"] != true {
		t.Errorf("Aufruf Planer: %v %v %v", first["model"], first["effort"], first["cache"])
	}
	sys := fmt.Sprint(first["system"])
	mustContain(t, sys, "dms: Dokumente", "DmsDocument")
	if strings.Contains(sys, "DmsFolder") || strings.Contains(sys, "iam") {
		t.Errorf("Einstellungen oder gesperrte Module im Überblick: %s", sys)
	}
	second, _ := json.Marshal(e.h.sent[1]["messages"])
	mustContain(t, string(second), "Akonto-Periode ab Oktober", "DmsDocument/D7", "Datum: 2025-09-02")
	for _, secret := range []string{"monatlich. IBAN", "DE00"} {
		if strings.Contains(string(second), secret) {
			t.Errorf("%q ging hinaus: %s", secret, second)
		}
	}
	// Protokoll: was hinausging, steht am Schritt
	sent := e.rows(`SELECT sent_out FROM agent__step WHERE run = ? AND sent_out IS NOT NULL`, id)
	if len(sent) != 1 {
		t.Errorf("Rückfrage im Protokoll: %v", sent)
	}
	// vertrauliche Felder auch lokal entfernt
	for _, s := range e.rows(`SELECT output FROM agent__step WHERE run = ? AND kind = 'ANZEIGEN'`, id) {
		if strings.Contains(fmt.Sprint(s[0]), "DE00") {
			t.Errorf("IBAN im Werkzeugergebnis: %v", s[0])
		}
	}
	src := e.rows(`SELECT object, entry_id, checked FROM agent__source WHERE run = ?`, id)
	if len(src) != 1 || src[0][2] != int64(1) {
		t.Errorf("Fundstellen: %v", src)
	}
}

// Ergebnis lokal zusammengestellt (abschluss ERGEBNIS); Schritt in gesperrtem Modul findet nichts.
func TestComposeLocalAndBlocked(t *testing.T) {
	e := setup(t, nil)
	e.h.planner = []string{`{"ergebnis_art":"TABELLE","spalten":["Datum","Inhalt"],"schritte":[{"modul":"iam","ziel":"Liste die Benutzer"}],"abschluss":"ERGEBNIS","aufbereitung":"","antwort":"","offen":""}`}
	e.h.local = []string{
		`{"aktion":"liste","object":"User","id":"","text":"","status":"","kurzfassung":"","fundstellen":[],"werte":[]}`,
		`{"aktion":"fertig","object":"","id":"","text":"","status":"NICHT_GEFUNDEN","kurzfassung":"nicht erlaubt","fundstellen":[],"werte":[]}`,
		`{"antwort":"Keine Daten.","zeilen":[["2025-09-02","erfunden","DmsDocument/D9"]],"offen":"Benutzer nicht zugänglich"}`,
	}
	id := e.must(runObject, "ask", map[string]any{"data": map[string]any{"ask_question": "Welche Benutzer gibt es?"}})["id"]
	r := e.run(id)
	if r["status"] != stDone || r["result_kind"] != kindTable {
		t.Fatalf("Lauf: %v", r)
	}
	if len(e.h.find("User", "list")) != 0 {
		t.Error("gesperrtes Object aufgerufen")
	}
	mustContain(t, fmt.Sprint(r["answer"]), "| Datum | Inhalt | Fundstelle |", "**Offen:**")
	mustContain(t, fmt.Sprint(r["message"]), "ohne Fundstelle")
	src := e.rows(`SELECT entry_id, checked FROM agent__source WHERE run = ?`, id)
	if len(src) != 1 || src[0][0] != "D9" || src[0][1] != int64(0) {
		t.Errorf("erfundene Fundstelle nicht als ungeprüft markiert: %v", src)
	}
}

// Budget: ist es erreicht, startet kein Lauf mit gehostetem Planer; „Nur im Haus“ geht weiter.
func TestBudget(t *testing.T) {
	e := setup(t, nil)
	if _, err := e.db.Exec(`INSERT INTO agent__run (id, profile, question, status, cost_eur, started_at) VALUES (1, 'FRAGE', 'x', 'FERTIG', 25, ?)`, now()); err != nil {
		t.Fatal(err)
	}
	if _, err := e.call(runObject, "ask", map[string]any{"data": map[string]any{"ask_question": "x"}}); err == nil || !strings.Contains(err.Error(), "Budget") {
		t.Errorf("Budget: %v", err)
	}
	e.h.local = []string{`{"antwort":"ok [1]","offen":""}`}
	if _, err := e.call(runObject, "ask", map[string]any{"data": map[string]any{"ask_question": "x", "ask_profile": "LOKAL"}}); err != nil {
		t.Errorf("lokal trotz Budget: %v", err)
	}
}

// Planer gestört: Fehler mit Meldung, Lauf beendet.
func TestPlannerDown(t *testing.T) {
	e := setup(t, nil)
	id := e.must(runObject, "ask", map[string]any{"data": map[string]any{"ask_question": "x"}})["id"]
	r := e.run(id)
	if r["status"] != stError || !strings.Contains(fmt.Sprint(r["message"]), "Planer ohne Antwort") {
		t.Errorf("Lauf: %v", r)
	}
}

// 0.1.1: derselbe Werkzeugaufruf läuft nur einmal; eine abgeschnittene Antwort wird einmal
// knapper verlangt; Verweise mit „|“ in der Nummer werden erkannt.
func TestExecutorGuards(t *testing.T) {
	e := setup(t, nil)
	e.h.planner = []string{
		`{"ergebnis_art":"ANTWORT","spalten":[],"schritte":[{"modul":"dms","ziel":"Finde das Schreiben"}],"abschluss":"RUECKFRAGE","aufbereitung":"","antwort":"","offen":""}`,
		`{"ergebnis_art":"ANTWORT","spalten":[],"schritte":[],"abschluss":"ERGEBNIS","aufbereitung":"","antwort":"Siehe DmsDocument/2000|D7 und Process/2000|AF-2026-0004.","offen":""}`,
	}
	show := `{"aktion":"anzeigen","object":"DmsDocument","id":"D7","text":"","status":"","kurzfassung":"","fundstellen":[],"werte":[]}`
	e.h.local = []string{
		show, show, // zweimal dasselbe
		`{"aktion":"fertig", "fundstellen": [`, // abgeschnitten
		`{"aktion":"fertig","object":"","id":"","text":"","status":"GEFUNDEN","kurzfassung":"gefunden","fundstellen":[{"object":"DmsDocument","id":"D7","titel":"x"}],"werte":[]}`,
	}
	id := e.must(runObject, "ask", map[string]any{"data": map[string]any{"ask_question": "x"}})["id"]
	r := e.run(id)
	if r["status"] != stDone {
		t.Fatalf("Lauf: %v", r)
	}
	if n := len(e.h.find("DmsDocument", "get")); n != 1 {
		t.Errorf("anzeigen %d-mal ausgeführt", n)
	}
	if k := e.rows(`SELECT count(*) FROM agent__step WHERE run = ? AND kind = 'WIEDERHOLEN'`, id); k[0][0] != int64(1) {
		t.Errorf("Wiederholung: %v", k)
	}
	src := e.rows(`SELECT entry_id FROM agent__source WHERE run = ? ORDER BY line_no`, id)
	if len(src) != 3 || src[2][0] != "2000|AF-2026-0004" {
		t.Errorf("Verweise: %v", src)
	}
	mustContain(t, fmt.Sprint(r["answer"]), "[2]", "[3]")
}

func TestFullID(t *testing.T) {
	w := &world{seen: map[string]string{"Process/2000|AF-2026-0001": "a", "Process/2000|AF-2026-0004": "b", "DmsDocument/1|X": "",
		"Contract/2000|V1": "", "Contract/3000|V1": ""}}
	for id, want := range map[string]string{"AF-2026-0001": "2000|AF-2026-0001", "AF-2026-0009": "", "2000|AF-2026-0001": "", "": ""} {
		if got := w.fullID("Process", id); got != want {
			t.Errorf("%q: %q statt %q", id, got, want)
		}
	}
	if got := w.fullID("Contract", "V1"); got != "" {
		t.Errorf("mehrdeutig: %q", got)
	}
}

// TestResolve: Fundstellen, wie das lokale Modell sie nennt, auf gesehene Datensätze zurückführen.
func TestResolve(t *testing.T) {
	w := &world{seen: map[string]string{}, ftss: map[string][2]string{}}
	w.see("Process", "2000|AF-2026-0004", "Umstellung E-Rechnung")
	w.see("FtssEntry", "1684", "Umstellung E-Rechnung")
	w.ftss["1684"] = [2]string{"Process", "2000|AF-2026-0004"}
	w.see("DmsDocument", "80b1", "Schreiben")
	w.ftss["725"] = [2]string{"DmsDocument", "80b1"}
	for _, c := range []struct{ obj, id, wo, wi string }{
		{"Process", "2000|AF-2026-0004", "Process", "2000|AF-2026-0004"},
		{"Process", "1684", "Process", "2000|AF-2026-0004"},                           // Nummer des Suchtreffers
		{"Process", "AF-2026-0004", "Process", "2000|AF-2026-0004"},                   // Kurznummer
		{"DmsDocument", "object=DmsDocument id=80b1 ftss=725", "DmsDocument", "80b1"}, // abgeschriebene Zeile
		{"", "object=DmsDocument id=xx ftss=725", "DmsDocument", "80b1"},
	} {
		o, i, _, ok := w.resolve(c.obj, c.id)
		if !ok || o != c.wo || i != c.wi {
			t.Errorf("%s/%s → %s/%s %v", c.obj, c.id, o, i, ok)
		}
	}
	if _, _, _, ok := w.resolve("Process", "9999"); ok {
		t.Error("unbekannte Nummer als nachgewiesen")
	}
}

// TestShortRefInAnswer: Verweis mit Kurznummer (und Unterposition) im Text gilt als
// nachgewiesen und wird zur Nummer der Fundstelle.
func TestShortRefInAnswer(t *testing.T) {
	w := &world{seen: map[string]string{}, ftss: map[string][2]string{}}
	w.see("Process", "2000|AF-2026-0004", "Umstellung E-Rechnung")
	r := &run{objects: map[string]bool{"Process": true}}
	res := &result{Text: "Gilt ab 01.01.2027 (Process/AF-2026-0004/3)."}
	(&Module{}).checkResult(r, w, res)
	if len(r.notes) != 0 || len(r.sources) != 1 || !r.sources[0].Checked || r.sources[0].ID != "2000|AF-2026-0004" {
		t.Fatalf("notes %v sources %v", r.notes, r.sources)
	}
	if got := res.markdown(r); got != "Gilt ab 01.01.2027 [1]." {
		t.Fatalf("%q", got)
	}
}
