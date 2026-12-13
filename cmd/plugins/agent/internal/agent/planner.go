package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/coremesh-labs/coremesh/pkg/sdk"
	"github.com/coremesh-labs/coremesh/pkg/sdk/crud"
)

// Der Planer: ein gehostetes Modell über Ai.chat (Modul ai). Er sieht nie Unterlagen,
// nur die Frage und – bei einer Rückfrage – je Schritt Kurzfassung, Fundstellen und Werte
// (Stufe AUSZUEGE) bzw. zusätzlich Textausschnitte (VOLL).

type plan struct {
	Kind    string     `json:"ergebnis_art"`
	Columns []string   `json:"spalten"`
	Steps   []planStep `json:"schritte"`
	Close   string     `json:"abschluss"` // RUECKFRAGE, ERGEBNIS
	Prepare string     `json:"aufbereitung"`
	Answer  string     `json:"antwort"`
	Missing string     `json:"offen"`
	// Proposals: Änderungen, die die Person bestätigt (ergebnis_art VORSCHLAG).
	Proposals []proposalIn `json:"vorschlaege"`
	// Ask: Rückfrage an die Person, mit Antworten zum Anklicken (seit 0.5.0).
	Ask askIn `json:"frage_an_person"`
}

type askIn struct {
	Question string   `json:"frage"`
	Choices  []string `json:"antworten"`
}

// choices: höchstens maxChoices verschiedene, kurze Antworten.
func (a askIn) choices() []string {
	var out []string
	for _, c := range a.Choices {
		c = clip(strings.Join(strings.Fields(c), " "), 160)
		if c != "" && !slices.Contains(out, c) && len(out) < maxChoices {
			out = append(out, c)
		}
	}
	return out
}

const maxChoices = 5

type planStep struct {
	Domain string `json:"modul"`
	Goal   string `json:"ziel"`
}

const (
	closeAsk    = "RUECKFRAGE"
	closeResult = "ERGEBNIS"
)

var planSchema = map[string]any{
	"type": "object",
	"properties": map[string]any{
		"ergebnis_art": map[string]any{"type": "string", "enum": []string{kindAnswer, kindSources, kindTable, kindPropose}},
		"spalten":      map[string]any{"type": "array", "items": map[string]any{"type": "string"}},
		"schritte": map[string]any{"type": "array", "items": map[string]any{"type": "object",
			"properties": map[string]any{"modul": map[string]any{"type": "string"}, "ziel": map[string]any{"type": "string"}},
			"required":   []string{"modul", "ziel"}, "additionalProperties": false}},
		"abschluss":    map[string]any{"type": "string", "enum": []string{closeAsk, closeResult}},
		"aufbereitung": map[string]any{"type": "string"},
		"antwort":      map[string]any{"type": "string"},
		"offen":        map[string]any{"type": "string"},
		"vorschlaege":  proposalSchema,
		"frage_an_person": map[string]any{"type": "object",
			"properties": map[string]any{"frage": map[string]any{"type": "string"}, "antworten": map[string]any{"type": "array", "items": map[string]any{"type": "string"}}},
			"required":   []string{"frage", "antworten"}, "additionalProperties": false},
	},
	"required":             []string{"ergebnis_art", "spalten", "schritte", "abschluss", "aufbereitung", "antwort", "offen", "vorschlaege", "frage_an_person"},
	"additionalProperties": false,
}

const plannerRules = `Du planst in CoreMesh – einer Software für eine Hausverwaltung – wie eine Frage aus den Unterlagen beantwortet wird. Du siehst die Unterlagen nicht selbst.

Ein kleines lokales Sprachmodell führt deine Schritte aus. Jeder Schritt arbeitet in genau einem Modul (Feld modul, Name aus der Liste unten) und hat ein Ziel in einem klaren Satz mit allen nötigen Angaben (Namen, Zeiträume, Nummern, Suchbegriffe). Werkzeuge des Ausführers: suchen (alle Unterlagen nach Wörtern und Bedeutung), liste und anzeigen (Einträge der Objects des Moduls, auch nach Feldern gefiltert, z. B. die Anhänge genau einer Mail), lesen (Text eines Suchtreffers), ansehen (Datei eines Dokuments oder Mail-Anhangs). Ergebnisse früherer Schritte bekommt der nächste Schritt mit. Halte Schritte klein: ein Schritt findet eine Sache.

Antworte immer mit JSON:
- ergebnis_art: ANTWORT (Text mit Fundstellen), FUNDSTELLEN (Liste von Unterlagen), TABELLE (dann spalten festlegen, sonst []) oder VORSCHLAG (Änderungen, siehe unten).
- schritte: die Schritte dieser Etappe (leer, wenn du die Antwort selbst schreibst).
- abschluss: RUECKFRAGE, wenn du die Ergebnisse sehen musst, um weiterzuplanen oder die Antwort selbst zu formulieren; ERGEBNIS, wenn die Schritte reichen – dann stellt das lokale Modell die Antwort aus den Daten zusammen (die Daten verlassen das Haus nicht).
- aufbereitung: bei RUECKFRAGE kurz, worauf es dir ankommt; sonst "".
- antwort: nur nach einer Rückfrage, wenn du die Antwort selbst schreibst (Markdown, kurz, jede Aussage mit Fundstelle in der Form [Titel](object/id)); sonst "".
- offen: was sich nicht klären ließ; sonst "".
- vorschlaege: nur bei VORSCHLAG, sonst [].
- frage_an_person: nur bei einer Rückfrage an die Person (siehe unten), sonst frage "" und antworten [].

Im Gespräch: Bezieht sich die neue Nachricht auf das bisherige Gespräch (z. B. „Und bis wann?“), nutze es. Steht die Antwort schon in den bisherigen Antworten und Fundstellen, schreibe sie gleich selbst (schritte leer, antwort gesetzt, Fundstellen aus dem Gespräch).

Rückfrage an die Person: Nur wenn du ohne ihre Antwort nicht richtig weiterkommst und die Unterlagen es nicht entscheiden – z. B. passen mehrere Vorgänge, Personen oder Zeiträume gleich gut. Suche zuerst; frage nie nach etwas, das du nachsehen kannst. Dann schritte [], abschluss ERGEBNIS, frage_an_person.frage = genau eine kurze Frage, antworten = 2 bis 5 kurze Antworten, die für sich allein verständlich sind (mit Nummer und Bezeichnung, z. B. „AF-2026-0004 – E-Rechnung Schneider“); antwort = was du schon weißt, mit Fundstellen, sonst "". Die Person kann auch frei antworten.

Gilt das Gespräch einem Datensatz, steht er mit seinen heutigen Werten am Anfang der Nachricht: Beziehe die Frage darauf, suche ihn nicht erneut, und belege Aussagen daraus mit seiner Fundstelle. Reichen die Werte, antworte sofort ohne Schritte.

Ändern: Der Agent ändert nie selbst. Er darf nur vorschlagen, was unten unter „Änderbar“ steht; die Person sieht den Vorschlag, kann die Werte ändern und führt ihn aus. Soll etwas geändert werden:
1. Mit Schritten den Datensatz finden und seine jetzigen Werte lesen lassen (abschluss RUECKFRAGE).
2. Dann ergebnis_art VORSCHLAG, schritte [], abschluss ERGEBNIS, antwort = ein bis zwei Sätze, was du vorschlägst und warum, mit Fundstelle; vorschlaege = je Datensatz: object, id (genau wie in der Fundstelle, z. B. 2000|AF-2026-0004), felder [{feld, wert}] mit Feldschlüssel und Wert wie unter „Änderbar“ (Auswahl: der Schlüssel; Datum JJJJ-MM-TT), begruendung (kurz, mit Bezug auf die Unterlagen).
Gibt es mehrere passende Werte (z. B. verschiedene Arten von „wartet“), wähle den passendsten und begründe ihn, statt zurückzufragen. Frühere Vorschläge stehen mit ihrem Ausgang im Gespräch; will die Person einen offenen Vorschlag anders, mache einen neuen, der alle Änderungen vollständig enthält. Schlage Angaben, die laut Hinweis zum Feld dazu Pflicht sind, mit vor (z. B. „wartet auf“, Wiedervorlage). Ist nichts freigegeben oder nichts zu ändern, sage es in antwort.

Neu anlegen: Was unten unter „Anlegbar“ steht, darfst du als neuen Eintrag vorschlagen – genauso wie Änderungen, nur mit id "" und allen Pflichtfeldern (*). Lass vorher nachsehen, ob es den Eintrag schon gibt und zu welchem Datensatz er gehört (dessen Nummer gehört in das Verweisfeld). Je neuem Eintrag ein Vorschlag, mehrere auf einmal sind möglich. Woher der Wert stammt (z. B. Foto aus der Mail von … am …), gehört in das Feld für Herkunft oder Bemerkung, wenn es eines gibt. Wert nicht sicher lesbar: in antwort sagen und nicht vorschlagen oder den Zweifel in der begruendung nennen.

Nummern nicht verwechseln: Die id eines Datensatzes ist die interne Nummer in CoreMesh. Fragt jemand nach der Nummer eines Geräts oder einer Rechnung, ist die gemeint, die darauf steht – sie ist ein eigenes Feld oder ein eigener Eintrag.

Ohne Fundstelle keine Aussage; erfinde nichts. Antworte auf Deutsch.`

func (m *Module) plannerSystem(r *run, w *world) string {
	var b strings.Builder
	b.WriteString(plannerRules)
	if r.hostedExec() && r.P.Level == levelFull {
		b.WriteString("\n\nBilder: Der Ausführer kann mit ansehen auch Fotos und gescannte PDF betrachten. Steht die Antwort voraussichtlich auf einem Bild (z. B. Mail ohne Text mit Foto), nimm das Ansehen ausdrücklich in das Ziel auf und sage, was abzulesen ist.")
	} else {
		b.WriteString("\n\nBilder: Fotos kann der Ausführer nicht betrachten, nur Dateien mit lesbarem Text. Liegt die Antwort auf einem Foto, sage das in offen.")
	}
	b.WriteString("\n\nModule (Name: Titel – Objects):\n")
	for _, d := range w.domains {
		fmt.Fprintf(&b, "- %s: %s", d.Name, d.Title)
		if d.Description != "" {
			b.WriteString(" (" + clip(d.Description, 160) + ")")
		}
		b.WriteString(" – ")
		for i, o := range d.Objects {
			if i > 0 {
				b.WriteString(", ")
			}
			b.WriteString(o.Object + " " + o.Title)
		}
		b.WriteString("\n")
	}
	b.WriteString(plannerChanges(w))
	if s := strings.TrimSpace(r.P.System); s != "" {
		b.WriteString("\nHinweise dieser Installation:\n" + s + "\n")
	}
	return b.String()
}

func (m *Module) plannerFlow(ctx context.Context, r *run) (*result, error) {
	w, err := m.loadWorld(ctx, r.P)
	if err != nil {
		return nil, err
	}
	r.know(w)
	system := m.plannerSystem(r, w)
	question := fmt.Sprintf("Frage (heute ist %s): %s\nVorgabe für das Ergebnis: %s", time.Now().Format("02.01.2006"), r.Question, r.P.Kind)
	if strings.TrimSpace(r.History) != "" {
		// Gespräch: der bisherige Verlauf (bei AUSZUEGE Antworten gekürzt) geht mit hinaus.
		question = "Bisheriges Gespräch:\n" + r.History + "\n\nNeue Nachricht der Person – " + question
		m.logStep(ctx, r, step{Actor: actorSystem, Kind: "GESPRAECH", Title: "bisheriger Verlauf an den Planer", SentOut: r.History})
	}
	for _, s := range r.prior {
		w.see(s.Object, s.ID, s.Title)
	}
	if t := m.aboutText(ctx, r, w, r.P.Level == levelFull); t != "" {
		question = "Das Gespräch gilt diesem Datensatz: " + t + "\n\n" + question
		m.logStep(ctx, r, step{Actor: actorSystem, Kind: "DATENSATZ", Title: r.About.Label, SentOut: t})
	}
	msgs := []map[string]any{{"role": "user", "content": question}}
	var all []*stepResult
	for r.stage = 1; ; r.stage++ {
		if err := m.overBudget(ctx, r); err != nil {
			return m.composeLocal(ctx, r, w, &plan{Kind: r.Kind}, all, err.Error())
		}
		t0 := time.Now()
		p, raw, err := m.askPlanner(ctx, r, system, msgs)
		if err != nil {
			m.logStep(ctx, r, step{Actor: actorPlanner, Kind: "FEHLER", Title: "Planer", Output: err.Error(), Dur: time.Since(t0)})
			if len(all) > 0 { // was schon da ist, lokal zusammenstellen
				r.notes = append(r.notes, "Planer: "+err.Error())
				return m.composeLocal(ctx, r, w, &plan{Kind: r.Kind}, all, "")
			}
			return nil, err
		}
		if p.Kind != "" {
			r.Kind = p.Kind
		}
		msgs = append(msgs, map[string]any{"role": "assistant", "content": raw})
		if q := strings.TrimSpace(p.Ask.Question); q != "" && len(p.Steps) == 0 && len(p.Proposals) == 0 { // Rückfrage an die Person
			r.Kind, r.choices = kindAsk, p.Ask.choices()
			res := &result{Kind: kindAsk, Text: strings.TrimSpace(strings.TrimSpace(p.Answer) + "\n\n" + "**" + mdEscape(q) + "**"), Missing: p.Missing}
			if r.Chat == 0 { // einzelne Frage ohne Gespräch: Antworten als Liste
				for _, c := range r.choices {
					res.Text += "\n- " + c
				}
			}
			m.checkResult(r, w, res)
			return res, nil
		}
		if (strings.TrimSpace(p.Answer) != "" || len(p.Proposals) > 0) && len(p.Steps) == 0 { // Planer schreibt die Antwort selbst
			res := &result{Kind: r.Kind, Text: p.Answer, Columns: p.Columns, Missing: p.Missing}
			if len(p.Proposals) > 0 {
				props, errs := m.checkProposals(ctx, r, w, p.Proposals)
				m.logStep(ctx, r, step{Actor: actorSystem, Kind: kindPropose, Title: fmt.Sprintf("%d Vorschläge geprüft, %d gehen nicht", len(props)+len(errs), len(errs)),
					Output: firstOf(strings.Join(errs, "\n"), "in Ordnung")})
				if len(errs) > 0 && r.stage < r.P.MaxStages {
					// einmal nachbessern lassen
					msgs = append(msgs, map[string]any{"role": "user", "content": "Der Vorschlag geht so nicht:\n- " + strings.Join(errs, "\n- ") +
						"\nKorrigiere ihn (oder erkläre in antwort, warum es nicht geht)."})
					continue
				}
				r.notes = append(r.notes, errs...)
				r.proposals = props
				res.Kind = kindPropose
				if strings.TrimSpace(res.Text) == "" {
					res.Text = "Mein Vorschlag – bitte prüfen und bestätigen."
				}
			}
			m.checkResult(r, w, res)
			return res, nil
		}
		if p.Kind == kindPropose && len(p.Steps) > 0 {
			p.Close = closeAsk // vorschlagen kann nur der Planer: Ergebnisse zurück an ihn
		}
		// Etappe abarbeiten
		var stage []*stepResult
		for _, s := range p.Steps {
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			sr := m.executeStep(ctx, r, w, strings.ToLower(strings.TrimSpace(s.Domain)), s.Goal, stepInputs(append(all, stage...)))
			stage = append(stage, sr)
		}
		all = append(all, stage...)
		if p.Close != closeAsk || r.stage >= r.P.MaxStages {
			if p.Close == closeAsk {
				r.notes = append(r.notes, fmt.Sprintf("höchstens %d Etappen – Ergebnis aus dem Bisherigen", r.P.MaxStages))
			}
			return m.composeLocal(ctx, r, w, p, all, "")
		}
		// Rückfrage: nur die erlaubte Aufbereitung geht hinaus
		out := m.outbound(r, stage)
		m.logStep(ctx, r, step{Actor: actorSystem, Kind: closeAsk, Title: clip(firstOf(p.Prepare, "Ergebnisse an den Planer"), 200), SentOut: out})
		msgs = append(msgs, map[string]any{"role": "user", "content": "Ergebnisse der Etappe " + fmt.Sprint(r.stage) + ":\n" + out})
	}
}

// plannerOut: Antwort des KI-Dienstes mit Token und Kosten.
type plannerOut struct {
	Text       string   `json:"text"`
	JSON       any      `json:"json"`
	Provider   string   `json:"provider"`
	Model      string   `json:"model"`
	In         int64    `json:"tokens_in"`
	Out        int64    `json:"tokens_out"`
	CacheRead  int64    `json:"cache_read"`
	CacheWrite int64    `json:"cache_write"`
	Write1h    int64    `json:"cache_write_1h"`
	Notes      []string `json:"notes"`
	eur        float64
}

// callPlanner: Ai.chat mit Dienst, Modell und Denktiefe der Einsatzstelle; Kosten gezählt.
func (m *Module) callPlanner(ctx context.Context, r *run, in map[string]any) (*plannerOut, error) {
	in["max_tokens"], in["cache"], in["cache_ttl"] = 8000, true, r.P.CacheTTL
	if r.P.Planner != "" {
		in["provider"] = r.P.Planner
	}
	if r.P.PlannerModel != "" {
		in["model"] = r.P.PlannerModel
	}
	if r.P.Effort != "" {
		in["effort"] = r.P.Effort
	}
	resp, err := m.services.Call(ctx, aiObject, "chat", in)
	if err != nil {
		return nil, err
	}
	var out plannerOut
	if err := sdk.Decode(resp.Payload, &out); err != nil {
		return nil, err
	}
	for _, n := range out.Notes {
		if !slices.Contains(r.notes, n) {
			r.notes = append(r.notes, n)
		}
	}
	out.eur = m.charge(ctx, r, out.Provider, out.Model, out.In, out.Out, out.CacheRead, out.CacheWrite, out.Write1h)
	return &out, nil
}

// askPlanner: ein Aufruf des Planers (Ai.chat), Token und Kosten gezählt.
func (m *Module) askPlanner(ctx context.Context, r *run, system string, msgs []map[string]any) (*plan, string, error) {
	t0 := time.Now()
	out, err := m.callPlanner(ctx, r, map[string]any{"system": system, "messages": msgs, "json_schema": planSchema})
	if err != nil {
		return nil, "", err
	}
	var p plan
	b, _ := json.Marshal(out.JSON)
	if out.JSON == nil || json.Unmarshal(b, &p) != nil {
		return nil, out.Text, errors.New("Planer: Antwort nicht im verlangten Format")
	}
	title := fmt.Sprintf("%d Schritte, %s", len(p.Steps), p.Close)
	if len(p.Steps) == 0 && p.Answer != "" {
		title = "Antwort selbst geschrieben"
	}
	if p.Ask.Question != "" && len(p.Steps) == 0 {
		title = "Rückfrage an die Person"
	}
	cost := fmt.Sprintf("%.4f €", out.eur)
	if out.CacheRead > 0 {
		cost += fmt.Sprintf(", %d Token aus dem Zwischenspeicher", out.CacheRead)
	}
	var in2 strings.Builder
	for _, s := range p.Steps {
		fmt.Fprintf(&in2, "%s: %s\n", s.Domain, s.Goal)
	}
	m.logStep(ctx, r, step{Actor: actorPlanner, Kind: "PLAN", Title: fmt.Sprintf("%s (%s, %s)", title, out.Model, cost),
		Input: in2.String(), Output: string(b), In: out.In + out.CacheRead + out.CacheWrite, Out: out.Out, Dur: time.Since(t0)})
	return &p, string(b), nil
}

// outbound: was bei einer Rückfrage hinausgeht – je Stufe gefiltert.
func (m *Module) outbound(r *run, stage []*stepResult) string {
	var b strings.Builder
	n := r.P.Excerpt
	if r.P.Level == levelFull {
		n = max(n, 1500) // was auf einem Bild zu lesen war, steht nur in der Kurzfassung
	}
	for i, s := range stage {
		fmt.Fprintf(&b, "Schritt %d (%s): %s – %s\n", i+1, s.Domain, s.Status, clip(s.Summary, n))
		for _, v := range s.Values {
			fmt.Fprintf(&b, "  Wert %s: %s\n", clip(v.Name, 60), clip(v.Value, max(120, n/4)))
		}
		for _, f := range s.Sources {
			fmt.Fprintf(&b, "  Fundstelle %s/%s: %s\n", f.Object, f.ID, clip(f.Title, 120))
		}
		if r.P.Level == levelFull {
			for _, e := range s.Evidence {
				fmt.Fprintf(&b, "  Auszug: %s\n", clip(e, 1500))
			}
		}
	}
	return b.String()
}

// --- Ergebnis ---------------------------------------------------------------------------

type result struct {
	Kind    string     `json:"art"`
	Text    string     `json:"text"`
	Columns []string   `json:"spalten,omitempty"`
	Rows    [][]string `json:"zeilen,omitempty"`
	Missing string     `json:"offen,omitempty"`
}

var composeSchema = map[string]any{
	"type": "object",
	"properties": map[string]any{
		"antwort": map[string]any{"type": "string"},
		"zeilen":  map[string]any{"type": "array", "items": map[string]any{"type": "array", "items": map[string]any{"type": "string"}}},
		"offen":   map[string]any{"type": "string"},
	},
	"required": []string{"antwort", "zeilen", "offen"},
}

// composeLocal: das lokale Modell stellt das Ergebnis aus den Schritten zusammen.
func (m *Module) composeLocal(ctx context.Context, r *run, w *world, p *plan, all []*stepResult, stop string) (*result, error) {
	res := &result{Kind: firstOf(p.Kind, r.Kind), Columns: p.Columns, Missing: p.Missing}
	if stop != "" {
		r.notes = append(r.notes, stop)
	}
	if len(all) == 0 {
		res.Text = "Keine Ergebnisse."
		return res, nil
	}
	var task strings.Builder
	fmt.Fprintf(&task, "Frage: %s\n\nErgebnisse der Schritte:\n%s\n", r.Question, stepInputs(all))
	for i, s := range all {
		for _, e := range s.Evidence {
			fmt.Fprintf(&task, "\nAuszug aus Schritt %d:\n%s\n", i+1, clip(e, 600))
		}
	}
	switch res.Kind {
	case kindTable:
		fmt.Fprintf(&task, "\nStelle eine Tabelle mit den Spalten %s zusammen (zeilen: je Zeile die Werte in dieser Reihenfolge, letzte Spalte die Fundstelle object/id). antwort: ein Satz dazu.", strings.Join(append(res.Columns, "Fundstelle"), " | "))
	case kindSources:
		task.WriteString("\nantwort: je Fundstelle eine Zeile „- Titel – warum“. zeilen: [].")
	default:
		task.WriteString("\nantwort: kurze Antwort auf die Frage (Markdown), jede Aussage mit Fundstelle in Klammern (object/id). zeilen: [].")
	}
	task.WriteString(" offen: was sich nicht klären ließ, sonst \"\". Erfinde nichts.")
	t0 := time.Now()
	js, raw, tokens, err := m.localJSON(ctx, r, "Du stellst in CoreMesh das Ergebnis einer Frage aus gefundenen Daten zusammen. Antworte mit JSON.", []map[string]any{{"role": "user", "content": task.String()}}, composeSchema, 1500)
	var sent string
	if r.hostedExec() {
		sent = task.String()
	}
	m.logStep(ctx, r, step{Actor: actorExecutor, Kind: closeResult, Title: "Ergebnis zusammenstellen (" + res.Kind + ")", Input: task.String(), Output: firstOf(raw, errText(err)), SentOut: sent, In: tokens, Dur: time.Since(t0)})
	if err != nil {
		// ohne Zusammenfassung: die Kurzfassungen der Schritte
		var b strings.Builder
		for _, s := range all {
			if s.Status != "FEHLER" && strings.TrimSpace(s.Summary) != "" {
				fmt.Fprintf(&b, "- %s\n", s.Summary)
			}
		}
		res.Text = firstOf(b.String(), "Keine Antwort zusammengestellt – die Fundstellen unten passen zur Frage.")
		r.notes = append(r.notes, "Ergebnis nicht zusammengestellt: "+err.Error())
		return res, nil
	}
	var c struct {
		Answer  string     `json:"antwort"`
		Rows    [][]string `json:"zeilen"`
		Missing string     `json:"offen"`
	}
	_ = json.Unmarshal(js, &c)
	res.Text, res.Rows = c.Answer, c.Rows
	res.Missing = strings.TrimSpace(strings.Join([]string{res.Missing, c.Missing}, " "))
	m.checkResult(r, w, res)
	return res, nil
}

// checkResult: Prüfregeln – ohne Fundstelle gekennzeichnet; Verweise im Text, die in keinem
// Werkzeugergebnis vorkamen, als ungeprüft gemeldet.
func (m *Module) checkResult(r *run, w *world, res *result) {
	defer func() {
		if len(r.sources) == 0 && res.Kind != kindAsk {
			r.notes = append(r.notes, "ohne Fundstelle – Antwort nicht belegt")
		}
	}()
	for _, ref := range refRe.FindAllStringSubmatch(res.Text+"\n"+res.Missing, -1) {
		if !r.objects[ref[1]] {
			continue
		}
		o, i, title, ok := w.resolve(ref[1], ref[2])
		if !ok {
			r.notes = append(r.notes, "Verweis "+ref[1]+"/"+ref[2]+" nicht nachgewiesen")
			continue
		}
		r.addSource(source{Object: o, ID: i, Title: title, Checked: true})
		if o != ref[1] || i != ref[2] {
			if r.alias == nil {
				r.alias = map[string]string{}
			}
			r.alias[ref[1]+"/"+ref[2]] = o + "/" + i // Kurznummer → Datensatz (numberRefs)
		}
	}
	if res.Kind == kindTable {
		for i, row := range res.Rows {
			if len(row) == 0 || strings.TrimSpace(row[len(row)-1]) == "" {
				r.notes = append(r.notes, fmt.Sprintf("Zeile %d ohne Fundstelle", i+1))
			}
		}
	}
}

// markdown: Ergebnis für die Anzeige; Verweise object/id werden zu Links.
func (res *result) markdown(r *run) string {
	var b strings.Builder
	b.WriteString(r.numberRefs(strings.TrimSpace(res.Text)))
	if res.Kind == kindTable && len(res.Rows) > 0 {
		cols := append(append([]string{}, res.Columns...), "Fundstelle")
		b.WriteString("\n\n| " + strings.Join(cols, " | ") + " |\n|" + strings.Repeat(" --- |", len(cols)) + "\n")
		for _, row := range res.Rows {
			cells := make([]string, len(cols))
			for i := range cells {
				if i < len(row) {
					cells[i] = strings.ReplaceAll(r.numberRefs(row[i]), "|", "/")
				}
			}
			b.WriteString("| " + strings.Join(cells, " | ") + " |\n")
		}
	}
	if strings.TrimSpace(res.Missing) != "" {
		b.WriteString("\n\n**Offen:** " + r.numberRefs(strings.TrimSpace(res.Missing)))
	}
	return b.String()
}

// Verweise im Text: [Titel](Object/id), (Object/id) oder Object/id.
var (
	mdRefRe = regexp.MustCompile(`\[([^\]]+)\]\(([A-Z][A-Za-z0-9]+)/([^\s)]+)\)`)
	refRe   = regexp.MustCompile(`\b([A-Z][A-Za-z0-9]+)/([A-Za-z0-9][A-Za-z0-9_.:@|-]*[A-Za-z0-9])(?:/[0-9]+)?`)
)

// numberRefs: Verweise werden zu [n] – n ist die Nummer in der Liste der Fundstellen
// (dort mit Link); die Anzeige erlaubt keine Links auf eigene Seiten im Text.
func (r *run) numberRefs(s string) string {
	num := func(obj, id string) string {
		if a, ok := r.alias[obj+"/"+id]; ok {
			obj, id, _ = strings.Cut(a, "/")
		}
		for i, x := range r.sources {
			if x.Object == obj && x.ID == id {
				return fmt.Sprintf("[%d]", i+1)
			}
		}
		r.addSource(source{Object: obj, ID: id})
		return fmt.Sprintf("[%d]", len(r.sources))
	}
	s = mdRefRe.ReplaceAllStringFunc(s, func(x string) string {
		g := mdRefRe.FindStringSubmatch(x)
		if !r.objects[g[2]] {
			return g[1]
		}
		return g[1] + " " + num(g[2], g[3])
	})
	s = refRe.ReplaceAllStringFunc(s, func(x string) string {
		g := refRe.FindStringSubmatch(x)
		if !r.objects[g[1]] {
			return x // kein Object (z. B. „Miete/Monat“)
		}
		return num(g[1], g[2])
	})
	// „(Process/x)“ wurde zu „([1])“: nur diese Klammern weg, andere bleiben stehen
	return bareRefRe.ReplaceAllString(s, "$1")
}

var bareRefRe = regexp.MustCompile(`\((\[[0-9]+\](?:, ?\[[0-9]+\])*)\)`)

func errText(err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
}

var _ = crud.Str
