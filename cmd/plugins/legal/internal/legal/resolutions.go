package legal

import (
	"context"
	"fmt"
	"strings"

	"github.com/coremesh-labs/coremesh/pkg/sdk"
	"github.com/coremesh-labs/coremesh/pkg/sdk/crud"
	"github.com/coremesh-labs/coremesh/pkg/sdk/metamodel"
)

// Beschlüsse.
//
// Lebenslauf: Entwurf (frei änderbar, löschbar) → „Eintragen“ vergibt die laufende Nummer
// der Sammlung und setzt den ersten Status der Art „eingetragen“. Ab dann ist der Beschluss
// unveränderlich. Zwei Wege bleiben, beide mit Protokoll (LegalResolutionChange):
//
// Wer eine bestehende Sammlung übernimmt, gibt mit „Mit Nummer eintragen …“ die Nummer vor.
//
//   - „Berichtigen …“: falsch gespeichert – neue Werte mit Pflicht-Grund; das Protokoll hält
//     fest, was vorher stand.
//   - „Vermerk …“: etwas ist geschehen – z. B. angefochten, aufgehoben; Status und Vermerk.

// Arten der Protokollzeilen
const (
	chgPost       = "POST"
	chgCorrection = "CORRECTION"
	chgRemark     = "REMARK"
)

var changeKinds = []metamodel.Option{{Value: chgPost, Label: "eingetragen"}, {Value: chgCorrection, Label: "berichtigt"}, {Value: chgRemark, Label: "Vermerk"}}

// resFields: fachliche Felder eines Beschlusses – Spalte, Beschriftung im Protokoll und
// Katalog (für die lesbare Bezeichnung). „Berichtigen …“ bietet genau diese an (fix_<Spalte>).
var resFields = []struct{ Col, Label, Catalog string }{
	{"meeting_no", "Versammlung", ""},
	{"resolution_date", "Datum", ""},
	{"kind", "Beschlussart", "resolution_kind"},
	{"top", "TOP", ""},
	{"ballot", "Abstimmung", ""},
	{"title", "Gegenstand", ""},
	{"text", "Wortlaut", ""},
	{"votes_yes", "Ja-Stimmen", ""},
	{"votes_no", "Nein-Stimmen", ""},
	{"votes_abstain", "Enthaltungen", ""},
	{"vote_basis", "Stimmprinzip", "vote_basis"},
	{"majority", "Erforderliche Mehrheit", "majority"},
	{"result", "Ergebnis", "result"},
}

func (m *Module) resolution() *crud.Entity {
	const gVote, gState, gFix = "Abstimmung", "Stand", "Berichtigung"
	fields := []crud.Field{
		{Key: "company_code", Label: "Buchungskreis", Short: "BuKr", Type: tText, Required: true, Immutable: true, Lookup: lookupCC},
		{Key: "collection_id", Label: "Beschlusssammlung", Short: "Sammlung", Type: tText, Required: true, Listable: true, Immutable: true, Lookup: lookupCollection},
		{Key: "resolution_no", Label: "Interne Nummer", Short: "Int. Nr.", Type: tNum, ReadOnly: true,
			Help: "Technische Nummer, auch für Entwürfe. Die laufende Nummer der Sammlung entsteht beim Eintragen."},
		{Key: "entry_no", Label: "Laufende Nummer", Short: "Lfd. Nr.", Type: tNum, Listable: true, ReadOnly: true,
			Help: "Nummer in der Beschlusssammlung, fortlaufend in der Reihenfolge der Eintragung."},
		{Key: "meeting_no", Label: "Versammlung", Type: tText, Listable: true, Lookup: lookupMeeting,
			Help: "Leer bei einem Umlaufbeschluss ohne Versammlung oder einer gerichtlichen Entscheidung."},
		{Key: "resolution_date", Label: "Datum", Type: tDate, Listable: true,
			Help: "Tag der Beschlussfassung bzw. der Verkündung; leer = Datum der Versammlung."},
		{Key: "kind", Label: "Beschlussart", Short: "Art", Type: tText, Required: true, Listable: true, Lookup: catalogLookup("LegalResolutionKind"),
			Help: "Z. B. in der Versammlung oder im Umlaufverfahren."},
		{Key: "top", Label: "TOP", Type: tText, Listable: true, Help: "Tagesordnungspunkt, z. B. 5 oder 5.2."},
		{Key: "ballot", Label: "Abstimmung", Type: tText,
			Help: "Bezeichnung der Abstimmung, wenn mehrere Beschlüsse Teile einer Abstimmung sind (z. B. „TOP 5 Dachsanierung“). Gleiche Bezeichnung in derselben Versammlung = eine Abstimmung."},
		{Key: "title", Label: "Gegenstand", Type: tText, Required: true, Listable: true, Wide: true},
		{Key: "text", Label: "Wortlaut", Type: tArea, Wide: true, Help: "Der Beschluss im Wortlaut, wie verkündet."},
		{Key: "votes_yes", Label: "Ja-Stimmen", Short: "Ja", Type: tText, Group: gVote},
		{Key: "votes_no", Label: "Nein-Stimmen", Short: "Nein", Type: tText, Group: gVote},
		{Key: "votes_abstain", Label: "Enthaltungen", Short: "Enth.", Type: tText, Group: gVote},
		{Key: "vote_basis", Label: "Stimmprinzip", Type: tText, Group: gVote, Lookup: catalogLookup("LegalVoteBasis"),
			Help: "Wonach gezählt wurde: Köpfe, Miteigentumsanteile, Einheiten."},
		{Key: "majority", Label: "Erforderliche Mehrheit", Short: "Mehrheit", Type: tText, Group: gVote, Lookup: catalogLookup("LegalMajority")},
		{Key: "result", Label: "Ergebnis", Type: tText, Listable: true, Group: gVote, Lookup: catalogLookup("LegalResult"),
			Help: "Auch abgelehnte Anträge gehören in die Sammlung."},
		{Key: "vote_text", Label: "Stimmverhältnis", Type: tText, Listable: true, ReadOnly: true, Virtual: true, Group: gVote},
		{Key: "status", Label: "Status", Type: tText, Listable: true, ReadOnly: true, Group: gState, Lookup: catalogLookup("LegalResolutionStatus"),
			Help: "Entwurf bis zum Eintragen; danach ändert ihn nur „Vermerk …“."},
		{Key: "note", Label: "Vermerke", Type: tArea, ReadOnly: true, Wide: true, Group: gState, Help: "Z. B. Anfechtung, Aufhebung durch Urteil – mit Datum, über „Vermerk …“."},
		{Key: "proposal_no", Label: "Aus Beschlussvorschlag", Short: "Vorschlag", Type: tNum, ReadOnly: true, Group: gState},
		{Key: "posted_at", Label: "Eingetragen am", Type: tText, ReadOnly: true, Group: gState},
		{Key: "posted_by", Label: "Eingetragen von", Type: tText, ReadOnly: true, Group: gState, Lookup: crud.LookupUser},
		{Key: "changed_at", Label: "Geändert am", Type: tText, ReadOnly: true, Group: gState},
		{Key: "changed_by", Label: "Geändert von", Type: tText, ReadOnly: true, Group: gState, Lookup: crud.LookupUser},
		// Eingaben von „Mit Nummer eintragen …“ (seit 0.3.0)
		{Key: "post_entry_no", Label: "Laufende Nummer", Type: tNum, ActionOnly: true,
			Help: "Nummer aus der bestehenden Beschlusssammlung. Sie darf in dieser Sammlung noch nicht vergeben sein; Lücken sind erlaubt und lassen sich später füllen."},
		{Key: "post_note", Label: "Vermerk", Type: tArea, ActionOnly: true, Wide: true,
			Help: "Z. B. woher der Eintrag stammt und wann die Verwaltung ihn eingetragen hat."},
		// Eingaben von „Vermerk …“
		{Key: "rem_status", Label: "Neuer Status", Type: tText, ActionOnly: true, Lookup: catalogLookup("LegalResolutionStatus"),
			Help: "Leer = Status bleibt. Ein Entwurf-Status ist hier nicht möglich."},
		{Key: "rem_note", Label: "Vermerk", Type: tArea, ActionOnly: true, Wide: true, Help: "Was geschehen ist, z. B. „Anfechtungsklage AG Leipzig, Az. …“."},
		// Eingaben von „Berichtigen …“
		{Key: "fix_reason", Label: "Grund der Berichtigung", Type: tArea, ActionOnly: true, Wide: true, Group: gFix,
			Help: "Pflicht. Steht mit dem bisherigen Stand im Protokoll des Beschlusses."},
	}
	fixNames := []string{"fix_reason"}
	for _, f := range resFields {
		for _, src := range fields {
			if src.Key != f.Col {
				continue
			}
			fix := crud.Field{Key: "fix_" + f.Col, Label: src.Label, Type: src.Type, ActionOnly: true, Lookup: src.Lookup, Wide: src.Wide, Group: gFix}
			if f.Col == "meeting_no" || f.Col == "resolution_date" {
				fix.Type = tText // leer lassen können; Datum als TT.MM.JJJJ oder JJJJ-MM-TT
			}
			fields = append(fields, fix)
			fixNames = append(fixNames, fix.Key)
		}
	}
	return &crud.Entity{
		Object: resolutionObject, Title: "Beschlüsse", Icon: "icon-check-square", Table: "legal__resolution", Section: secCollection,
		Keys:  []string{"company_code", "collection_id", "resolution_no"},
		Order: "company_code, collection_id, CASE WHEN entry_no IS NULL THEN 0 ELSE 1 END, entry_no DESC, resolution_no DESC", TitleField: "title",
		Filters:    []string{"company_code", "collection_id", "meeting_no", "status", "kind", "result", "status_kind"},
		FilterExpr: map[string]func(any) (string, []any){"status_kind": statusKindFilter},
		Search:     []string{"title", "text", "top", "ballot"},
		Fields: append(fields, crud.Field{Key: "status_kind", Label: "Art des Status", Type: tSel, Virtual: true, FilterOnly: true, Options: resolutionKinds,
			Help: "Mehrere durch Komma, z. B. VALID,CHALLENGED"}),
		Sections: []metamodel.SectionDefinition{
			{Key: "beschluss", Title: "Beschluss", Fields: []string{"collection_id", "entry_no", "meeting_no", "resolution_date", "kind", "top", "ballot", "title", "text"}},
			{Key: "abstimmung", Title: "Abstimmung", Fields: []string{"votes_yes", "votes_no", "votes_abstain", "vote_basis", "majority", "result", "vote_text"}},
			{Key: "stand", Title: "Stand", Fields: []string{"status", "note", "proposal_no", "posted_at", "posted_by", "changed_at", "changed_by", "resolution_no"}},
			{Key: "protokoll", Title: "Protokoll (Eintragung, Berichtigungen, Vermerke)", Collapsed: true, Relation: &metamodel.Relation{Object: changeObject,
				ForeignKey: "resolution_no", Match: match("resolution_no", "resolution_no"), Columns: []string{"changed_at_text", "kind", "changed_by", "reason", "before_text"}}},
			sourceSection("resolution_no"),
			{Key: "dokumente", Title: "Dokumente", Collapsed: true, Documents: true},
		},
		Actions: []crud.Action{
			{ActionConfig: metamodel.ActionConfig{Name: "post", Label: "Eintragen", Icon: "icon-lock", Record: true,
				Confirm: "Den Beschluss in die Beschlusssammlung eintragen? Er erhält die laufende Nummer und ist danach unveränderlich (nur noch Berichtigung und Vermerk)."},
				Handle: m.postAction},
			// seit 0.3.0: Übernahme einer bestehenden Sammlung mit ihren Nummern
			{ActionConfig: metamodel.ActionConfig{Name: "postAs", Label: "Mit Nummer eintragen …", Icon: "icon-lock", Record: true,
				Confirm: "Den Beschluss mit dieser Nummer eintragen? Er ist danach unveränderlich (nur noch Berichtigung und Vermerk).",
				Fields:  []string{"post_entry_no", "post_note"}}, Handle: m.postAsAction},
			{ActionConfig: metamodel.ActionConfig{Name: "correct", Label: "Berichtigen …", Icon: "icon-edit", Record: true, FormState: true, Fields: fixNames},
				Handle: m.correctAction},
			{ActionConfig: metamodel.ActionConfig{Name: "remark", Label: "Vermerk …", Icon: "icon-flag", Record: true, Fields: []string{"rem_status", "rem_note"}},
				Handle: m.remarkAction},
			{ActionConfig: metamodel.ActionConfig{Name: "remove", Label: "Entwurf löschen", Icon: "icon-trash", Record: true,
				Confirm: "Den Entwurf löschen? Eingetragene Beschlüsse lassen sich nicht löschen."}, Handle: m.removeResolutionAction},
		},
		Access:      access(),
		CheckRecord: checkWrite(resolutionObject),
		Prepare: func(ctx context.Context, rec crud.Record) error {
			no, err := m.nextNo(ctx, "legal__resolution", "resolution_no", crud.Str(rec["company_code"]), trimUpper(rec["collection_id"]))
			rec["resolution_no"] = no
			return err
		},
		Validate:  m.checkResolution,
		Decorate:  m.decorateResolution,
		FormState: m.resolutionFormState,
	}
}

// statusKindFilter: Filter status_kind – eine oder mehrere Arten des Status (Komma).
func statusKindFilter(v any) (string, []any) {
	var args []any
	for _, k := range strings.Split(strings.ToUpper(crud.Str(v)), ",") {
		if k = strings.TrimSpace(k); k != "" {
			args = append(args, k)
		}
	}
	if len(args) == 0 {
		return "1 = 1", nil
	}
	return "status IN (SELECT s.code FROM legal__resolution_status s WHERE s.company_code = legal__resolution.company_code AND s.kind IN (" +
		strings.TrimSuffix(strings.Repeat("?, ", len(args)), ", ") + "))", args
}

// isDraft: der Beschluss ist noch ein Entwurf.
func (m *Module) isDraft(ctx context.Context, rec crud.Record) bool {
	return m.statusKind(ctx, "resolution_status", crud.Str(rec["company_code"]), crud.Str(rec["status"])) == kindDraft
}

// checkValues prüft die fachlichen Felder (Kataloge, Versammlung, Datum) und normalisiert sie.
func (m *Module) checkValues(ctx context.Context, cc, collection string, rec crud.Record) error {
	for _, f := range resFields {
		if f.Catalog == "" {
			continue
		}
		code := trimUpper(rec[f.Col])
		rec[f.Col] = nilIfEmpty(code)
		if err := m.requireCatalog(ctx, f.Catalog, f.Label, cc, code); err != nil {
			return err
		}
	}
	for _, k := range []string{"top", "ballot", "votes_yes", "votes_no", "votes_abstain"} {
		rec[k] = nilIfEmpty(crud.Str(rec[k]))
	}
	rec["title"] = strings.TrimSpace(crud.Str(rec["title"]))
	if rec["title"] == "" {
		return crud.Invalid("Gegenstand des Beschlusses fehlt")
	}
	if crud.Str(rec["kind"]) == "" {
		return crud.Invalid("Beschlussart fehlt")
	}
	meetingDate := ""
	if mn := strings.TrimSpace(crud.Str(rec["meeting_no"])); mn != "" && mn != "0" {
		row, err := m.one(ctx, "SELECT meeting_date FROM legal__meeting WHERE company_code = ? AND collection_id = ? AND meeting_no = ?", cc, collection, toInt(mn))
		if err != nil {
			return err
		}
		if row == nil {
			return crud.Invalid("Versammlung %s gibt es in der Beschlusssammlung %s nicht", mn, collection)
		}
		rec["meeting_no"], meetingDate = toInt(mn), dateOf(row[0])
	} else {
		rec["meeting_no"] = nil
	}
	if d := strings.TrimSpace(crud.Str(rec["resolution_date"])); d != "" {
		day, err := crud.ParseDate(d)
		if err != nil {
			return err
		}
		rec["resolution_date"] = day
	} else if meetingDate != "" {
		rec["resolution_date"] = meetingDate
	} else {
		return crud.Invalid("Datum des Beschlusses fehlt (ohne Versammlung ist es Pflicht)")
	}
	return nil
}

func (m *Module) checkResolution(ctx context.Context, rec, old crud.Record) error {
	cc := crud.Str(rec["company_code"])
	if old == nil {
		rec["collection_id"] = trimUpper(rec["collection_id"])
		if err := m.requireCollection(ctx, cc, crud.Str(rec["collection_id"])); err != nil {
			return err
		}
		st, err := m.firstStatus(ctx, "resolution_status", cc, kindDraft)
		if err != nil {
			return err
		}
		rec["status"] = st
	} else if !m.isDraft(ctx, old) {
		return crud.Invalid("Der Beschluss ist eingetragen und unveränderlich. Falsch gespeichert? „Berichtigen …“ – etwas ist geschehen? „Vermerk …“")
	}
	if err := m.checkValues(ctx, cc, crud.Str(rec["collection_id"]), rec); err != nil {
		return err
	}
	rec["changed_at"], rec["changed_by"] = m.stamp(), nilIfEmpty(userOf(ctx))
	return nil
}

// voteText: „7 Ja · 1 Nein · 0 Enthaltungen (nach Köpfen)“.
func (m *Module) voteText(ctx context.Context, rec crud.Record) string {
	var parts []string
	for _, p := range [][2]string{{"votes_yes", "Ja"}, {"votes_no", "Nein"}, {"votes_abstain", "Enth."}} {
		if v := strings.TrimSpace(crud.Str(rec[p[0]])); v != "" {
			parts = append(parts, v+" "+p[1])
		}
	}
	out := strings.Join(parts, " · ")
	if b := m.catalogName(ctx, "vote_basis", crud.Str(rec["company_code"]), crud.Str(rec["vote_basis"])); b != "" && out != "" {
		out += " (" + b + ")"
	}
	return out
}

func (m *Module) decorateResolution(ctx context.Context, rec crud.Record) error {
	rec["vote_text"] = m.voteText(ctx, rec)
	if m.isDraft(ctx, rec) {
		rec["_hidden_actions"] = []any{"correct", "remark"}
	} else {
		rec["_locked"] = true
		rec["_hidden_actions"] = []any{"post", "postAs", "remove"}
	}
	return nil
}

// resolutionFormState: „Berichtigen …“ zeigt den heutigen Stand zum Überschreiben.
func (m *Module) resolutionFormState(ctx context.Context, req metamodel.FormStateRequest) (metamodel.FormState, error) {
	st := metamodel.FormState{Fields: map[string]metamodel.FieldState{}}
	if req.Mode != "action" || req.Action != "correct" || req.ID == "" {
		return st, nil
	}
	rec, err := m.loadResolution(ctx, req.ID)
	if err != nil {
		return st, err
	}
	for _, f := range resFields {
		v := crud.Str(rec[f.Col])
		if f.Col == "resolution_date" {
			v = germanDate(dateOf(rec[f.Col]))
		}
		st.Fields["fix_"+f.Col] = metamodel.FieldState{Value: &v}
	}
	st.Message = "Nur ändern, was falsch gespeichert wurde. Der bisherige Stand und der Grund stehen danach im Protokoll des Beschlusses."
	return st, nil
}

func (m *Module) loadResolution(ctx context.Context, id string) (crud.Record, error) {
	e := m.set.Entity(resolutionObject)
	key, err := e.ParseID(id)
	if err != nil {
		return nil, err
	}
	return e.Load(ctx, key)
}

// resKey: Schlüsselwerte eines Beschlusses für SQL.
func resKey(rec crud.Record) []any {
	return []any{rec["company_code"], rec["collection_id"], rec["resolution_no"]}
}

// display: lesbarer Wert eines Felds (Katalogbezeichnung, Datum, Versammlung).
func (m *Module) display(ctx context.Context, cc, collection string, f struct{ Col, Label, Catalog string }, v any) string {
	s := strings.TrimSpace(crud.Str(v))
	switch {
	case s == "" || (f.Col == "meeting_no" && s == "0"):
		return "–"
	case f.Catalog != "":
		if n := m.catalogName(ctx, f.Catalog, cc, s); n != "" {
			return n
		}
	case f.Col == "resolution_date":
		return germanDate(dateOf(v))
	case f.Col == "meeting_no":
		if row, err := m.one(ctx, "SELECT meeting_date, title FROM legal__meeting WHERE company_code = ? AND collection_id = ? AND meeting_no = ?", cc, collection, toInt(s)); err == nil && row != nil {
			return germanDate(dateOf(row[0])) + " " + crud.Str(row[1])
		}
	}
	return s
}

// logChange schreibt eine Protokollzeile.
func (m *Module) logChange(ctx context.Context, rec crud.Record, kind, reason, before, after string) error {
	row, err := m.one(ctx, "SELECT COALESCE(MAX(change_no), 0) + 1 FROM legal__resolution_change WHERE company_code = ? AND collection_id = ? AND resolution_no = ?", resKey(rec)...)
	if err != nil {
		return err
	}
	_, err = m.db.Exec(ctx, `INSERT INTO legal__resolution_change (company_code, collection_id, resolution_no, change_no, kind, changed_at, changed_by, reason, before_text, after_text)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`, append(resKey(rec), toInt(row[0]), kind, m.stamp(), nilIfEmpty(userOf(ctx)), nilIfEmpty(reason), nilIfEmpty(before), nilIfEmpty(after))...)
	return err
}

// summary: der Beschluss als Text (für das Protokoll und für die KI).
func (m *Module) summary(ctx context.Context, rec crud.Record) string {
	cc, col := crud.Str(rec["company_code"]), crud.Str(rec["collection_id"])
	var lines []string
	for _, f := range resFields {
		if d := m.display(ctx, cc, col, f, rec[f.Col]); d != "–" {
			lines = append(lines, f.Label+": "+d)
		}
	}
	return strings.Join(lines, "\n")
}

// postAction: LegalResolution.post – Entwurf in die Sammlung eintragen.
func (m *Module) postAction(ctx context.Context, req sdk.Request) (sdk.Response, error) {
	var in recordInput
	if err := sdk.Decode(req.Payload, &in); err != nil {
		return sdk.Response{}, err
	}
	return m.post(ctx, in.ID, "post", 0, "")
}

// postAsAction: LegalResolution.postAs – eintragen mit vorgegebener laufender Nummer
// (Übernahme einer bestehenden Beschlusssammlung, auch mit Lücken).
func (m *Module) postAsAction(ctx context.Context, req sdk.Request) (sdk.Response, error) {
	var in recordInput
	if err := sdk.Decode(req.Payload, &in); err != nil {
		return sdk.Response{}, err
	}
	no := toInt(in.Data["post_entry_no"])
	if no <= 0 {
		return sdk.Response{}, crud.Invalid("Laufende Nummer fehlt (ganze Zahl ab 1)")
	}
	return m.post(ctx, in.ID, "postAs", no, strings.TrimSpace(crud.Str(in.Data["post_note"])))
}

// post trägt einen Entwurf ein; entry 0 = nächste laufende Nummer der Sammlung.
func (m *Module) post(ctx context.Context, id, action string, entry int64, note string) (sdk.Response, error) {
	err := m.db.InTx(ctx, nil, func(ctx context.Context) error {
		rec, err := m.loadResolution(ctx, id)
		if err != nil {
			return err
		}
		cc := crud.Str(rec["company_code"])
		if err := requireWrite(ctx, resolutionObject, action, cc); err != nil {
			return err
		}
		if !m.isDraft(ctx, rec) {
			return crud.Invalid("Der Beschluss ist schon eingetragen (laufende Nummer %d)", toInt(rec["entry_no"]))
		}
		var missing []string
		for _, p := range [][2]string{{"text", "Wortlaut"}, {"result", "Ergebnis"}} {
			if strings.TrimSpace(crud.Str(rec[p[0]])) == "" {
				missing = append(missing, p[1])
			}
		}
		if len(missing) > 0 {
			return crud.Invalid("Vor dem Eintragen fehlt noch: %s", strings.Join(missing, ", "))
		}
		status, err := m.firstStatus(ctx, "resolution_status", cc, kindValid)
		if err != nil {
			return err
		}
		if entry == 0 {
			row, err := m.one(ctx, "SELECT COALESCE(MAX(entry_no), 0) + 1 FROM legal__resolution WHERE company_code = ? AND collection_id = ?", cc, rec["collection_id"])
			if err != nil {
				return err
			}
			entry = toInt(row[0])
		} else if row, err := m.one(ctx, "SELECT title FROM legal__resolution WHERE company_code = ? AND collection_id = ? AND entry_no = ?", cc, rec["collection_id"], entry); err != nil {
			return err
		} else if row != nil {
			return crud.Invalid("Laufende Nummer %d ist schon vergeben: %s", entry, crud.Str(row[0]))
		}
		if _, err := m.db.Exec(ctx, `UPDATE legal__resolution SET entry_no = ?, status = ?, note = ?, posted_at = ?, posted_by = ?, changed_at = ?, changed_by = ?
			WHERE company_code = ? AND collection_id = ? AND resolution_no = ?`,
			append([]any{entry, status, nilIfEmpty(note), m.stamp(), nilIfEmpty(userOf(ctx)), m.stamp(), nilIfEmpty(userOf(ctx))}, resKey(rec)...)...); err != nil {
			return err
		}
		return m.logChange(ctx, rec, chgPost, note, "", m.summary(ctx, rec))
	})
	if err != nil {
		return sdk.Response{}, err
	}
	return sdk.Response{Payload: map[string]any{"id": id, "entry_no": entry,
		"message": fmt.Sprintf("Beschluss eingetragen – laufende Nummer %d. Er ist jetzt unveränderlich.", entry)}}, nil
}

// correctAction: LegalResolution.correct – falsch Gespeichertes berichtigen (mit Grund).
func (m *Module) correctAction(ctx context.Context, req sdk.Request) (sdk.Response, error) {
	var in recordInput
	if err := sdk.Decode(req.Payload, &in); err != nil {
		return sdk.Response{}, err
	}
	n := 0
	err := m.db.InTx(ctx, nil, func(ctx context.Context) error {
		rec, err := m.loadResolution(ctx, in.ID)
		if err != nil {
			return err
		}
		cc, col := crud.Str(rec["company_code"]), crud.Str(rec["collection_id"])
		if err := requireWrite(ctx, resolutionObject, "correct", cc); err != nil {
			return err
		}
		if m.isDraft(ctx, rec) {
			return crud.Invalid("Ein Entwurf wird einfach bearbeitet – berichtigt werden nur eingetragene Beschlüsse")
		}
		reason := strings.TrimSpace(crud.Str(in.Data["fix_reason"]))
		if reason == "" {
			return crud.Invalid("Grund der Berichtigung fehlt")
		}
		next := crud.Record{}
		for _, f := range resFields {
			next[f.Col] = rec[f.Col]
			if v, ok := in.Data["fix_"+f.Col]; ok {
				next[f.Col] = v
			}
		}
		if err := m.checkValues(ctx, cc, col, next); err != nil {
			return err
		}
		var before, after, set []string
		var args []any
		for _, f := range resFields {
			was, now := m.display(ctx, cc, col, f, rec[f.Col]), m.display(ctx, cc, col, f, next[f.Col])
			if was == now {
				continue
			}
			before, after = append(before, f.Label+": "+was), append(after, f.Label+": "+now)
			set, args = append(set, f.Col+" = ?"), append(args, next[f.Col])
		}
		if n = len(set); n == 0 {
			return crud.Invalid("Nichts geändert – die Berichtigung hat denselben Stand wie der Beschluss")
		}
		set, args = append(set, "changed_at = ?", "changed_by = ?"), append(args, m.stamp(), nilIfEmpty(userOf(ctx)))
		if _, err := m.db.Exec(ctx, "UPDATE legal__resolution SET "+strings.Join(set, ", ")+" WHERE company_code = ? AND collection_id = ? AND resolution_no = ?",
			append(args, resKey(rec)...)...); err != nil {
			return err
		}
		return m.logChange(ctx, rec, chgCorrection, reason, strings.Join(before, "\n"), strings.Join(after, "\n"))
	})
	if err != nil {
		return sdk.Response{}, err
	}
	return sdk.Response{Payload: map[string]any{"id": in.ID, "message": fmt.Sprintf("Beschluss berichtigt (%d Angaben) – der bisherige Stand steht im Protokoll.", n)}}, nil
}

// remarkAction: LegalResolution.remark – Vermerk und ggf. neuer Status (z. B. angefochten).
func (m *Module) remarkAction(ctx context.Context, req sdk.Request) (sdk.Response, error) {
	var in recordInput
	if err := sdk.Decode(req.Payload, &in); err != nil {
		return sdk.Response{}, err
	}
	err := m.db.InTx(ctx, nil, func(ctx context.Context) error {
		rec, err := m.loadResolution(ctx, in.ID)
		if err != nil {
			return err
		}
		cc := crud.Str(rec["company_code"])
		if err := requireWrite(ctx, resolutionObject, "remark", cc); err != nil {
			return err
		}
		if m.isDraft(ctx, rec) {
			return crud.Invalid("Vermerke gibt es erst an eingetragenen Beschlüssen")
		}
		text := strings.TrimSpace(crud.Str(in.Data["rem_note"]))
		if text == "" {
			return crud.Invalid("Vermerk fehlt")
		}
		status, old := trimUpper(in.Data["rem_status"]), crud.Str(rec["status"])
		if status == "" {
			status = old
		}
		if err := m.requireCatalog(ctx, "resolution_status", "Status", cc, status); err != nil {
			return err
		}
		if m.statusKind(ctx, "resolution_status", cc, status) == kindDraft {
			return crud.Invalid("Ein eingetragener Beschluss wird nicht wieder zum Entwurf")
		}
		line := germanDate(m.now().Format("2006-01-02")) + ": " + text
		note := strings.TrimSpace(crud.Str(rec["note"]))
		if note != "" {
			note += "\n"
		}
		if _, err := m.db.Exec(ctx, `UPDATE legal__resolution SET status = ?, note = ?, changed_at = ?, changed_by = ? WHERE company_code = ? AND collection_id = ? AND resolution_no = ?`,
			append([]any{status, note + line, m.stamp(), nilIfEmpty(userOf(ctx))}, resKey(rec)...)...); err != nil {
			return err
		}
		before, after := "", ""
		if status != old {
			before = "Status: " + m.catalogName(ctx, "resolution_status", cc, old)
			after = "Status: " + m.catalogName(ctx, "resolution_status", cc, status)
		}
		return m.logChange(ctx, rec, chgRemark, text, before, after)
	})
	if err != nil {
		return sdk.Response{}, err
	}
	return sdk.Response{Payload: map[string]any{"id": in.ID, "message": "Vermerk eingetragen"}}, nil
}

// removeResolutionAction: LegalResolution.remove – einen Entwurf löschen.
func (m *Module) removeResolutionAction(ctx context.Context, req sdk.Request) (sdk.Response, error) {
	var in recordInput
	if err := sdk.Decode(req.Payload, &in); err != nil {
		return sdk.Response{}, err
	}
	err := m.db.InTx(ctx, nil, func(ctx context.Context) error {
		rec, err := m.loadResolution(ctx, in.ID)
		if err != nil {
			return err
		}
		if err := requireWrite(ctx, resolutionObject, "remove", crud.Str(rec["company_code"])); err != nil {
			return err
		}
		if !m.isDraft(ctx, rec) {
			return crud.Invalid("Eingetragene Beschlüsse lassen sich nicht löschen")
		}
		for _, q := range []string{
			"UPDATE legal__proposal SET resolution_no = NULL WHERE company_code = ? AND collection_id = ? AND resolution_no = ?",
			"DELETE FROM legal__source_link WHERE company_code = ? AND collection_id = ? AND resolution_no = ?",
			"DELETE FROM legal__resolution_change WHERE company_code = ? AND collection_id = ? AND resolution_no = ?",
			"DELETE FROM legal__resolution WHERE company_code = ? AND collection_id = ? AND resolution_no = ?",
		} {
			if _, err := m.db.Exec(ctx, q, resKey(rec)...); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return sdk.Response{}, err
	}
	return sdk.Response{Payload: map[string]any{"message": "Entwurf gelöscht"}}, nil
}

// change: Protokoll eines Beschlusses (nur lesen).
func (m *Module) change() *crud.Entity {
	return &crud.Entity{
		Object: changeObject, Title: "Protokoll der Beschlüsse", Icon: "icon-list", Table: "legal__resolution_change", Section: secCollection, ReadOnly: true,
		Keys: []string{"company_code", "collection_id", "resolution_no", "change_no"}, Order: "company_code, collection_id, resolution_no, change_no DESC",
		Filters: []string{"company_code", "collection_id", "resolution_no", "kind"},
		Fields: []crud.Field{
			{Key: "company_code", Label: "Buchungskreis", Short: "BuKr", Type: tText, ReadOnly: true, Lookup: lookupCC},
			{Key: "collection_id", Label: "Beschlusssammlung", Short: "Sammlung", Type: tText, Listable: true, ReadOnly: true, Lookup: lookupCollection},
			{Key: "resolution_no", Label: "Beschluss (interne Nummer)", Short: "Beschluss", Type: tNum, Listable: true, ReadOnly: true},
			{Key: "change_no", Label: "Zeile", Type: tNum, ReadOnly: true},
			{Key: "changed_at_text", Label: "Zeitpunkt", Type: tText, Listable: true, ReadOnly: true, Virtual: true},
			{Key: "kind", Label: "Art", Type: tSel, Listable: true, ReadOnly: true, Options: changeKinds},
			{Key: "changed_by", Label: "Von", Type: tText, Listable: true, ReadOnly: true, Lookup: crud.LookupUser},
			{Key: "reason", Label: "Grund / Vermerk", Type: tArea, Listable: true, ReadOnly: true, Wide: true},
			{Key: "before_text", Label: "Vorher", Type: tArea, Listable: true, ReadOnly: true, Wide: true},
			{Key: "after_text", Label: "Nachher", Type: tArea, ReadOnly: true, Wide: true},
			{Key: "changed_at", Label: "Zeitstempel", Type: tText, ReadOnly: true},
		},
		Access: access(),
		Decorate: func(_ context.Context, rec crud.Record) error {
			rec["changed_at_text"] = localStamp(crud.Str(rec["changed_at"]))
			return nil
		},
	}
}
