package legal

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/coremesh-labs/coremesh/pkg/sdk"
	"github.com/coremesh-labs/coremesh/pkg/sdk/metamodel"
)

func (e *env) collection() {
	e.t.Helper()
	e.create(collectionObject, map[string]any{"company_code": "1000", "collection_id": "weg-brn1", "designation": "WEG Brunnenstraße 1", "entity_id": "WE1"})
}

func (e *env) get(object, id string) map[string]any {
	e.t.Helper()
	return e.must(object, "get", map[string]any{"id": id})
}

// TestCollection: je WEG eine Sammlung; die Kataloge entstehen beim ersten Anlegen.
func TestCollection(t *testing.T) {
	e := setup(t)
	e.collection()
	c := e.get(collectionObject, "1000|WEG-BRN1")
	if c["designation"] != "WEG Brunnenstraße 1" || c["is_active"] != true {
		t.Fatalf("Sammlung: %v", c)
	}
	if n := len(items(e.must("LegalResolutionStatus", "list", map[string]any{"query": map[string]any{"company_code": "1000"}}))); n != 5 {
		t.Fatalf("Kataloge: %d Status", n)
	}
	_, err := e.call(collectionObject, "create", map[string]any{"data": map[string]any{"company_code": "1000", "collection_id": "ZWEI", "designation": "noch eine", "entity_id": "WE1"}})
	expect(t, err, sdk.ErrInvalidArgument, "zweite Sammlung derselben WEG")
	_, err = e.call(collectionObject, "create", map[string]any{"data": map[string]any{"company_code": "1000", "collection_id": "weg brn", "designation": "x"}})
	expect(t, err, sdk.ErrInvalidArgument, "Kürzel mit Leerzeichen")
}

// TestResolutionLifecycle: Entwurf ändern, eintragen (laufende Nummer, unveränderlich),
// berichtigen mit Grund und Protokoll, Vermerk mit Status, Entwurf löschen.
func TestResolutionLifecycle(t *testing.T) {
	e := setup(t)
	e.collection()
	mt := e.create(meetingObject, map[string]any{"company_code": "1000", "collection_id": "WEG-BRN1", "meeting_date": "2026-05-12",
		"meeting_type": "ORDENTLICH", "title": "Ordentliche Eigentümerversammlung 2026"})
	if mt["meeting_no"] != int64(1) {
		t.Fatalf("Versammlung: %v", mt)
	}
	r := e.create(resolutionObject, map[string]any{"company_code": "1000", "collection_id": "WEG-BRN1", "meeting_no": "1", "kind": "VORORT", "top": "5",
		"ballot": "TOP 5 Dach", "title": "Dachsanierung", "votes_yes": "7", "votes_no": "1", "votes_abstain": "0", "vote_basis": "KOPF"})
	id := "1000|WEG-BRN1|1"
	if r["status"] != "ENTWURF" || r["resolution_date"] != "2026-05-12" || r["entry_no"] != nil {
		t.Fatalf("Entwurf: %v", r)
	}
	if got := e.get(resolutionObject, id); got["vote_text"] != "7 Ja · 1 Nein · 0 Enth. (nach Köpfen)" || got["_locked"] != nil {
		t.Fatalf("Stimmverhältnis: %v / %v", got["vote_text"], got["_locked"])
	}
	// Eintragen verlangt Wortlaut und Ergebnis
	_, err := e.call(resolutionObject, "post", map[string]any{"id": id})
	expect(t, err, sdk.ErrInvalidArgument, "Eintragen ohne Wortlaut")
	e.must(resolutionObject, "update", map[string]any{"id": id, "data": map[string]any{"text": "Das Dach wird saniert.", "result": "ANGENOMMEN"}})
	if out := e.must(resolutionObject, "post", map[string]any{"id": id}); out["entry_no"] != int64(1) {
		t.Fatalf("Eintragen: %v", out)
	}
	got := e.get(resolutionObject, id)
	if got["status"] != "EINGETRAGEN" || got["entry_no"] != int64(1) || got["_locked"] != true || got["posted_by"] != "tester" {
		t.Fatalf("eingetragen: %v", got)
	}
	// unveränderlich
	_, err = e.call(resolutionObject, "update", map[string]any{"id": id, "data": map[string]any{"title": "anders"}})
	expect(t, err, sdk.ErrInvalidArgument, "Ändern nach dem Eintragen")
	_, err = e.call(resolutionObject, "remove", map[string]any{"id": id})
	expect(t, err, sdk.ErrInvalidArgument, "Löschen nach dem Eintragen")
	// Berichtigen: Grund Pflicht, nur Geändertes im Protokoll
	_, err = e.call(resolutionObject, "correct", map[string]any{"id": id, "data": map[string]any{"fix_votes_yes": "8"}})
	expect(t, err, sdk.ErrInvalidArgument, "Berichtigen ohne Grund")
	_, err = e.call(resolutionObject, "correct", map[string]any{"id": id, "data": map[string]any{"fix_votes_yes": "7", "fix_reason": "nichts"}})
	expect(t, err, sdk.ErrInvalidArgument, "Berichtigen ohne Änderung")
	e.must(resolutionObject, "correct", map[string]any{"id": id, "data": map[string]any{"fix_votes_yes": "8", "fix_votes_no": "0", "fix_reason": "Zählfehler im Protokoll"}})
	if got = e.get(resolutionObject, id); got["votes_yes"] != "8" || got["title"] != "Dachsanierung" || got["entry_no"] != int64(1) {
		t.Fatalf("berichtigt: %v", got)
	}
	log := items(e.must(changeObject, "list", map[string]any{"query": map[string]any{"company_code": "1000", "collection_id": "WEG-BRN1", "resolution_no": 1}}))
	if len(log) != 2 || log[0]["kind"] != chgCorrection || log[0]["reason"] != "Zählfehler im Protokoll" ||
		log[0]["before_text"] != "Ja-Stimmen: 7\nNein-Stimmen: 1" || log[0]["after_text"] != "Ja-Stimmen: 8\nNein-Stimmen: 0" || log[1]["kind"] != chgPost {
		t.Fatalf("Protokoll: %v", log)
	}
	// Maske der Berichtigung zeigt den heutigen Stand
	st, err := e.p.Handle(e.ctx, sdk.Request{Object: resolutionObject, Action: "formState", Payload: metamodel.FormStateRequest{Mode: "action", Action: "correct", ID: id}})
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := json.Marshal(st.Payload)
	if !strings.Contains(string(raw), `"fix_title":{"value":"Dachsanierung"}`) || !strings.Contains(string(raw), `"fix_resolution_date":{"value":"12.05.2026"}`) {
		t.Fatalf("Maske: %s", raw)
	}
	// Vermerk: Status angefochten; nicht zurück zum Entwurf
	_, err = e.call(resolutionObject, "remark", map[string]any{"id": id, "data": map[string]any{"rem_status": "ENTWURF", "rem_note": "zurück"}})
	expect(t, err, sdk.ErrInvalidArgument, "Vermerk mit Entwurf-Status")
	e.must(resolutionObject, "remark", map[string]any{"id": id, "data": map[string]any{"rem_status": "ANGEFOCHTEN", "rem_note": "Anfechtungsklage AG Leipzig"}})
	if got = e.get(resolutionObject, id); got["status"] != "ANGEFOCHTEN" || !strings.HasSuffix(got["note"].(string), ": Anfechtungsklage AG Leipzig") {
		t.Fatalf("Vermerk: %v", got)
	}
	// zweiter Beschluss: Entwurf löschen; laufende Nummern ohne Lücke
	e.create(resolutionObject, map[string]any{"company_code": "1000", "collection_id": "WEG-BRN1", "resolution_date": "2026-06-01", "kind": "UMLAUF", "title": "Probe"})
	e.must(resolutionObject, "remove", map[string]any{"id": "1000|WEG-BRN1|2"})
	e.create(resolutionObject, map[string]any{"company_code": "1000", "collection_id": "WEG-BRN1", "resolution_date": "2026-06-02", "kind": "UMLAUF",
		"title": "Hausordnung", "text": "Die Hausordnung wird geändert.", "result": "ABGELEHNT"})
	if out := e.must(resolutionObject, "post", map[string]any{"id": "1000|WEG-BRN1|2"}); out["entry_no"] != int64(2) {
		t.Fatalf("laufende Nummer: %v", out)
	}
	// ohne Versammlung ist das Datum Pflicht
	_, err = e.call(resolutionObject, "create", map[string]any{"data": map[string]any{"company_code": "1000", "collection_id": "WEG-BRN1", "kind": "UMLAUF", "title": "ohne Datum"}})
	expect(t, err, sdk.ErrInvalidArgument, "ohne Datum")
	// Filter nach Art des Status
	if n := len(items(e.must(resolutionObject, "list", map[string]any{"query": map[string]any{"status_kind": "CHALLENGED"}}))); n != 1 {
		t.Fatalf("Filter angefochten: %d", n)
	}
}

// TestProposal: Vorschlag aufbauen und als Beschluss (Entwurf) übernehmen.
func TestProposal(t *testing.T) {
	e := setup(t)
	e.collection()
	p := e.create(proposalObject, map[string]any{"company_code": "1000", "collection_id": "WEG-BRN1", "title": "Fahrradständer im Hof", "occasion": "Räder stehen im Flur."})
	if p["status"] != "IDEE" || p["proposal_no"] != int64(1) {
		t.Fatalf("Vorschlag: %v", p)
	}
	id := "1000|WEG-BRN1|1"
	_, err := e.call(proposalObject, "adopt", map[string]any{"id": id, "data": map[string]any{"adopt_kind": "VORORT", "adopt_date": "2026-05-12"}})
	expect(t, err, sdk.ErrInvalidArgument, "Übernehmen ohne Wortlaut")
	e.must(proposalObject, "update", map[string]any{"id": id, "data": map[string]any{"draft_text": "Im Hof werden zehn Fahrradständer aufgestellt.", "majority": "EINFACH", "status": "REIF"}})
	out := e.must(proposalObject, "adopt", map[string]any{"id": id, "data": map[string]any{"adopt_kind": "VORORT", "adopt_date": "2026-05-12"}})
	open, _ := out["open"].(map[string]any)
	if out["resolution_no"] != int64(1) || open["object"] != resolutionObject || open["id"] != "1000|WEG-BRN1|1" {
		t.Fatalf("Übernehmen: %v", out)
	}
	r := e.get(resolutionObject, "1000|WEG-BRN1|1")
	if r["title"] != "Fahrradständer im Hof" || r["text"] != "Im Hof werden zehn Fahrradständer aufgestellt." || r["majority"] != "EINFACH" ||
		r["status"] != "ENTWURF" || r["proposal_no"] != int64(1) {
		t.Fatalf("Beschluss aus Vorschlag: %v", r)
	}
	if p = e.get(proposalObject, id); p["status"] != "BESCHLOSSEN" || p["resolution_no"] != int64(1) {
		t.Fatalf("Vorschlag danach: %v", p)
	}
	_, err = e.call(proposalObject, "adopt", map[string]any{"id": id, "data": map[string]any{"adopt_kind": "VORORT", "adopt_date": "2026-05-12"}})
	expect(t, err, sdk.ErrInvalidArgument, "zweimal übernehmen")
	// Entwurf gelöscht: der Vorschlag ist wieder frei
	e.must(resolutionObject, "remove", map[string]any{"id": "1000|WEG-BRN1|1"})
	if p = e.get(proposalObject, id); p["resolution_no"] != nil {
		t.Fatalf("Verweis nach dem Löschen: %v", p["resolution_no"])
	}
}

// TestChat: Frage mit allen Beschlüssen der Sammlung an den gewählten KI-Dienst, Protokoll, Löschen.
func TestChat(t *testing.T) {
	e := setup(t)
	e.collection()
	e.create(resolutionObject, map[string]any{"company_code": "1000", "collection_id": "WEG-BRN1", "resolution_date": "2026-06-02", "kind": "UMLAUF",
		"title": "Hausordnung", "text": "Die Hausordnung wird geändert.", "result": "ANGENOMMEN"})
	e.must(resolutionObject, "post", map[string]any{"id": "1000|WEG-BRN1|1"})
	e.create(resolutionObject, map[string]any{"company_code": "1000", "collection_id": "WEG-BRN1", "resolution_date": "2026-07-01", "kind": "UMLAUF", "title": "Noch offen"})

	// ohne KI-Anfrage im KI-Modul: verständlicher Fehler
	_, err := e.call(collectionObject, "ask", map[string]any{"id": "1000|WEG-BRN1", "data": map[string]any{"ask_question": "Was gilt?"}})
	expect(t, err, sdk.ErrInvalidArgument, "ohne KI-Anfrage")
	// einrichten legt sie an
	if out := e.must(setupObject, "setupCompany", map[string]any{"company": "1000"}); !strings.Contains(out["message"].(string), aiRequestCode+" angelegt") {
		t.Fatalf("Einrichten: %v", out)
	}
	_, err = e.call(collectionObject, "ask", map[string]any{"id": "1000|WEG-BRN1", "data": map[string]any{"ask_question": " "}})
	expect(t, err, sdk.ErrInvalidArgument, "ohne Frage")
	out := e.must(collectionObject, "ask", map[string]any{"id": "1000|WEG-BRN1", "data": map[string]any{"ask_provider": "anthropic", "ask_question": "Was gilt zur Hausordnung?"}})
	if out["answer"] != "Antwort der KI" || out["chat_no"] != int64(1) {
		t.Fatalf("Antwort: %v", out)
	}
	run := e.h.aiRuns[len(e.h.aiRuns)-1]
	ctxText := strings.Join(run["context"].([]string), "\n")
	if run["request"] != aiRequestCode || run["provider"] != "ANTHROPIC" || run["text"] != "Was gilt zur Hausordnung?" ||
		!strings.Contains(ctxText, "--- Beschluss lfd. Nr. 1") || !strings.Contains(ctxText, "Wortlaut: Die Hausordnung wird geändert.") ||
		!strings.Contains(ctxText, "--- ENTWURF") || !strings.Contains(ctxText, "Beschlusssammlung: WEG Brunnenstraße 1") {
		t.Fatalf("Aufruf des KI-Moduls: %v\n%s", run, ctxText)
	}
	c := e.get(chatObject, "1000|WEG-BRN1|1")
	if c["question"] != "Was gilt zur Hausordnung?" || c["answer"] != "Antwort der KI" || c["status"] != chatDone || c["provider"] != "ANTHROPIC" ||
		c["asked_by"] != "tester" || c["resolutions"] != int64(2) {
		t.Fatalf("Protokoll: %v", c)
	}
	// Entwürfe nicht mitgeben (Einstellung)
	e.must(settingObject, "update", map[string]any{"id": "1000", "data": map[string]any{"ai_with_drafts": false}})
	e.must(collectionObject, "ask", map[string]any{"id": "1000|WEG-BRN1", "data": map[string]any{"ask_question": "Und ohne Entwürfe?"}})
	run = e.h.aiRuns[len(e.h.aiRuns)-1]
	if _, has := run["provider"]; has || strings.Contains(strings.Join(run["context"].([]string), "\n"), "ENTWURF") {
		t.Fatalf("ohne Entwürfe, ohne Dienst: %v", run)
	}
	// Fehler des Dienstes wird protokolliert
	e.h.aiFail = "Zeitüberschreitung"
	if out = e.must(collectionObject, "ask", map[string]any{"id": "1000|WEG-BRN1", "data": map[string]any{"ask_question": "Geht das?"}}); out["status"] != chatError {
		t.Fatalf("Fehler des Dienstes: %v", out)
	}
	// Löschen
	e.must(chatObject, "remove", map[string]any{"id": "1000|WEG-BRN1|1"})
	e.must(chatObject, "remove", map[string]any{"id": "1000|WEG-BRN1|3"})
	if n := len(items(e.must(chatObject, "list", map[string]any{"query": map[string]any{"company_code": "1000"}}))); n != 1 {
		t.Fatalf("nach dem Löschen: %d", n)
	}
}

// TestDashboard: Kachel je Sammlung und die Beschlussvorschläge.
func TestDashboard(t *testing.T) {
	e := setup(t)
	e.collection()
	e.create(resolutionObject, map[string]any{"company_code": "1000", "collection_id": "WEG-BRN1", "resolution_date": "2026-06-02", "kind": "UMLAUF", "title": "Entwurf"})
	e.create(proposalObject, map[string]any{"company_code": "1000", "collection_id": "WEG-BRN1", "title": "Idee"})
	resp, err := e.p.Handle(e.ctx, sdk.Request{Object: dashboardObject, Action: "status"})
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := json.Marshal(resp.Payload)
	var d metamodel.DashboardResponse
	if err := json.Unmarshal(raw, &d); err != nil {
		t.Fatal(err)
	}
	if len(d.Tiles) != 2 || d.Tiles[0].Title != "WEG Brunnenstraße 1" || d.Tiles[0].Figures[0].Count != 1 || d.Tiles[1].Figures[0].Count != 1 ||
		len(d.Summary) != 4 || d.Summary[3].Count != 1 {
		t.Fatalf("Dashboard: %+v", d)
	}
}

// TestPostWithNumber (0.3.0): Übernahme mit vorgegebener Nummer – Lücken erlaubt und später
// zu füllen, doppelte Nummer nicht; „Eintragen“ zählt danach hinter der höchsten weiter.
func TestPostWithNumber(t *testing.T) {
	e := setup(t)
	e.collection()
	add := func(title string) string {
		r := e.create(resolutionObject, map[string]any{"company_code": "1000", "collection_id": "WEG-BRN1", "resolution_date": "2026-06-01", "kind": "VORORT",
			"title": title, "text": "Wortlaut " + title, "result": "ANGENOMMEN"})
		return "1000|WEG-BRN1|" + fmt.Sprint(r["resolution_no"])
	}
	a, b, c := add("A"), add("B"), add("C")
	_, err := e.call(resolutionObject, "postAs", map[string]any{"id": a, "data": map[string]any{}})
	expect(t, err, sdk.ErrInvalidArgument, "ohne Nummer")
	e.must(resolutionObject, "postAs", map[string]any{"id": a, "data": map[string]any{"post_entry_no": "135", "post_note": "übernommen"}})
	if got := e.get(resolutionObject, a); got["entry_no"] != int64(135) || got["note"] != "übernommen" || got["_locked"] != true {
		t.Fatalf("mit Nummer: %v", got)
	}
	_, err = e.call(resolutionObject, "postAs", map[string]any{"id": b, "data": map[string]any{"post_entry_no": 135}})
	expect(t, err, sdk.ErrInvalidArgument, "Nummer doppelt")
	e.must(resolutionObject, "postAs", map[string]any{"id": b, "data": map[string]any{"post_entry_no": 134}})
	if out := e.must(resolutionObject, "post", map[string]any{"id": c}); out["entry_no"] != int64(136) {
		t.Fatalf("nächste Nummer: %v", out)
	}
}

// TestSources (0.4.0): Rechtsquellen anlegen, verknüpfen, an die KI geben; Regeln der Quellenart.
func TestSources(t *testing.T) {
	e := setup(t)
	e.collection()
	law := e.create(sourceObject, map[string]any{"company_code": "1000", "kind": "gesetz", "citation": " §  23 Abs. 3 WEG ", "title": "Umlaufbeschluss",
		"summary": "Ohne Versammlung müssen alle zustimmen.", "as_of": "2020-12-01", "court": "gehört hier nicht hin"})
	if law["source_no"] != int64(1) || law["citation"] != "§ 23 Abs. 3 WEG" || law["court"] != nil {
		t.Fatalf("Rechtsquelle: %v", law)
	}
	bad := func(what string, object string, data map[string]any) {
		t.Helper()
		data["company_code"] = "1000"
		_, err := e.call(object, "create", map[string]any{"data": data})
		expect(t, err, sdk.ErrInvalidArgument, what)
	}
	bad("Fundstelle doppelt", sourceObject, map[string]any{"kind": "GESETZ", "citation": "§ 23 ABS. 3 weg", "title": "x"})
	bad("langes Zitat aus einem Kommentar", sourceObject, map[string]any{"kind": "KOMMENTAR", "citation": "Muster, WEG, § 23 Rn. 1", "title": "x", "text": strings.Repeat("ä", 501)})
	bad("Link ohne https", sourceObject, map[string]any{"kind": "GESETZ", "citation": "§ 1 WEG", "title": "x", "url": "javascript:alert(1)"})
	e.create(sourceObject, map[string]any{"company_code": "1000", "kind": "URTEIL", "citation": "AG Musterstadt, 1 C 1/26", "title": "Probe", "court": "AG Musterstadt", "decision_date": "2026-01-02", "file_ref": "1 C 1/26"})
	for _, kind := range []string{"GESETZ", "URTEIL"} {
		resp, err := e.p.Handle(e.ctx, sdk.Request{Object: sourceObject, Action: "formState", Payload: metamodel.FormStateRequest{Mode: "create", Values: map[string]string{"company_code": "1000", "kind": kind}}})
		if err != nil {
			t.Fatal(err)
		}
		raw, _ := json.Marshal(resp.Payload)
		if !strings.Contains(string(raw), fmt.Sprintf(`"court":{"visible":%v}`, kind == "URTEIL")) {
			t.Fatalf("Maske %s: %s", kind, raw)
		}
	}
	// verknüpfen: genau ein Ziel, das es gibt, nur einmal
	e.create(proposalObject, map[string]any{"company_code": "1000", "collection_id": "WEG-BRN1", "title": "Idee", "draft_text": "Es wird beschlossen."})
	bad("ohne Ziel", sourceLinkObject, map[string]any{"source_no": "1"})
	bad("zwei Ziele", sourceLinkObject, map[string]any{"source_no": "1", "process_id": "V1", "collection_id": "WEG-BRN1", "proposal_no": "1"})
	bad("Beschluss fehlt", sourceLinkObject, map[string]any{"source_no": "1", "collection_id": "WEG-BRN1", "resolution_no": "9"})
	bad("Quelle fehlt", sourceLinkObject, map[string]any{"source_no": "9", "process_id": "V1"})
	e.create(sourceLinkObject, map[string]any{"company_code": "1000", "source_no": "1", "collection_id": "WEG-BRN1", "proposal_no": "1", "reason": "Umlauf geplant"})
	bad("doppelt", sourceLinkObject, map[string]any{"source_no": "1", "collection_id": "WEG-BRN1", "proposal_no": "1"})
	e.create(sourceLinkObject, map[string]any{"company_code": "1000", "source_no": "1", "process_id": "V1"})
	byProcess := items(e.must(sourceLinkObject, "list", map[string]any{"query": map[string]any{"company_code": "1000", "process_id": "V1"}}))
	if len(byProcess) != 1 || byProcess[0]["target"] != "Vorgang V1" || !strings.HasPrefix(fmt.Sprint(byProcess[0]["source"]), "§ 23") || byProcess[0]["as_of"] != "01.12.2020" {
		t.Fatalf("am Vorgang: %v", byProcess)
	}
	// Übernahme als Beschluss nimmt die Quelle mit
	e.must(proposalObject, "adopt", map[string]any{"id": "1000|WEG-BRN1|1", "data": map[string]any{"adopt_kind": "UMLAUF", "adopt_date": "2026-05-12"}})
	q := map[string]any{"query": map[string]any{"company_code": "1000", "collection_id": "WEG-BRN1", "resolution_no": "1"}}
	got := items(e.must(sourceLinkObject, "list", q))
	if len(got) != 1 || got[0]["target"] != "WEG-BRN1, Beschluss Entwurf: Idee" || got[0]["reason"] != "Umlauf geplant" {
		t.Fatalf("am Beschluss: %v", got)
	}
	if s := e.get(sourceObject, "1000|1"); s["links"] != int64(3) {
		t.Fatalf("Verwendungen: %v", s["links"])
	}
	// KI: Verweis am Beschluss und die Quelle einmal im Wortlaut; abschaltbar
	e.must(setupObject, "setupCompany", map[string]any{"company": "1000"})
	ask := func() string {
		e.must(collectionObject, "ask", map[string]any{"id": "1000|WEG-BRN1", "data": map[string]any{"ask_question": "Was gilt?"}})
		return strings.Join(e.h.aiRuns[len(e.h.aiRuns)-1]["context"].([]string), "\n")
	}
	if c := ask(); !strings.Contains(c, "Rechtsquelle: § 23 Abs. 3 WEG – Umlauf geplant") || strings.Count(c, "--- RECHTSQUELLE § 23 Abs. 3 WEG") != 1 ||
		!strings.Contains(c, "Kernaussage: Ohne Versammlung müssen alle zustimmen.") || !strings.Contains(c, "Stand des Textes: 01.12.2020") {
		t.Fatalf("KI mit Quellen:\n%s", c)
	}
	e.must(settingObject, "update", map[string]any{"id": "1000", "data": map[string]any{"ai_with_sources": false}})
	if c := ask(); strings.Contains(strings.ToUpper(c), "RECHTSQUELLE") {
		t.Fatalf("KI ohne Quellen:\n%s", c)
	}
	// Entwurf löschen nimmt seine Verknüpfung mit; einzelne Verknüpfung lösen
	e.must(resolutionObject, "remove", map[string]any{"id": "1000|WEG-BRN1|1"})
	if n := len(items(e.must(sourceLinkObject, "list", q))); n != 0 {
		t.Fatalf("nach dem Löschen: %d", n)
	}
	e.must(sourceLinkObject, "remove", map[string]any{"id": "1000|1|2"})
	if s := e.get(sourceObject, "1000|1"); s["links"] != int64(1) {
		t.Fatalf("nach dem Lösen: %v", s["links"])
	}
}
