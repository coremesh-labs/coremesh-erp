package legal

import (
	"context"
	"fmt"
	"strings"
	"unicode/utf8"

	"github.com/coremesh-labs/coremesh/pkg/sdk"
	"github.com/coremesh-labs/coremesh/pkg/sdk/crud"
	"github.com/coremesh-labs/coremesh/pkg/sdk/metamodel"
)

// Rechtsquellen (seit 0.4.0): Gesetze, Urteile, Kommentare … mit Fundstelle, Kernaussage in
// eigenen Worten, Wortlaut und Stand. Eine Quelle steht einmal im Buchungskreis und wird
// verknüpft (LegalSourceLink) – mit einem Beschluss, einem Beschlussvorschlag oder einem
// Vorgang, jeweils mit dem Grund, warum sie dort wichtig ist.
//
// Was eine Quellenart verlangt, steht im Katalog: gerichtliche Entscheidung (Gericht, Datum,
// Aktenzeichen) und höchste Länge des Wortlauts (Kommentare und Aufsätze sind
// urheberrechtlich geschützt – nur kurze Zitate).

const (
	sourceObject     = "LegalSource"
	sourceLinkObject = "LegalSourceLink"
	secSources       = "Rechtsquellen"
)

var (
	lookupSource     = &metamodel.Lookup{Object: sourceObject, ValueField: "source_no", LabelFields: []string{"citation", "title"}, Filters: ccFilter}
	collectionFilter = map[string]string{"company_code": "company_code", "collection_id": "collection_id"}
	lookupResolution = &metamodel.Lookup{Object: resolutionObject, ValueField: "resolution_no", LabelFields: []string{"entry_no", "title"}, Filters: collectionFilter}
	lookupProposal   = &metamodel.Lookup{Object: proposalObject, ValueField: "proposal_no", LabelFields: []string{"title"}, Filters: collectionFilter}
)

// sourceSection: Abschnitt „Rechtsquellen“ an Beschluss und Beschlussvorschlag.
func sourceSection(key string) metamodel.SectionDefinition {
	return metamodel.SectionDefinition{Key: "quellen", Title: "Rechtsquellen", Relation: &metamodel.Relation{Object: sourceLinkObject,
		ForeignKey: key, Match: match(key, key), Columns: []string{"source", "reason", "as_of"}}}
}

func (m *Module) source() *crud.Entity {
	const gCourt, gState = "Entscheidung", "Stand"
	return &crud.Entity{
		Object: sourceObject, Title: "Rechtsquellen", Icon: "icon-book", Table: "legal__source", Section: secSources,
		Keys: []string{"company_code", "source_no"}, Order: "company_code, citation, source_no", StatusField: "is_active", TitleField: "citation",
		Filters: []string{"company_code", "kind"}, Search: []string{"citation", "title", "summary", "text", "keywords", "court", "file_ref"},
		Fields: []crud.Field{
			{Key: "company_code", Label: "Buchungskreis", Short: "BuKr", Type: tText, Required: true, Immutable: true, Lookup: lookupCC},
			{Key: "source_no", Label: "Nummer", Short: "Nr.", Type: tNum, ReadOnly: true},
			{Key: "kind", Label: "Quellenart", Short: "Art", Type: tText, Required: true, Listable: true, Trigger: true, Lookup: catalogLookup("LegalSourceKind")},
			{Key: "citation", Label: "Fundstelle", Type: tText, Required: true, Listable: true, Wide: true,
				Help: "So, wie man sie zitiert, z. B. „§ 23 Abs. 3 WEG“ oder „BGH, Urteil vom TT.MM.JJJJ – V ZR …“. Jede Fundstelle gibt es nur einmal."},
			{Key: "title", Label: "Thema", Type: tText, Required: true, Listable: true, Wide: true, Help: "Worum es geht, z. B. „Umlaufbeschluss“."},
			{Key: "summary", Label: "Kernaussage", Type: tMD, Wide: true, Help: "In eigenen Worten: Was folgt daraus für die Verwaltung?"},
			{Key: "text", Label: "Wortlaut", Type: tArea, Wide: true,
				Help: "Gesetzestext oder Leitsatz im Original. Kommentare und Aufsätze sind geschützt: dort nur kurze Zitate (höchste Länge steht an der Quellenart)."},
			{Key: "court", Label: "Gericht", Type: tText, Group: gCourt},
			{Key: "decision_date", Label: "Datum der Entscheidung", Short: "Entscheidung", Type: tDate, Group: gCourt},
			{Key: "file_ref", Label: "Aktenzeichen", Type: tText, Group: gCourt},
			{Key: "keywords", Label: "Stichworte", Type: tText, Wide: true, Help: "Mit Komma getrennt; die Suche findet sie."},
			{Key: "url", Label: "Link", Type: tText, Wide: true, Help: "Adresse der Quelle im Internet (https://…)."},
			{Key: "as_of", Label: "Stand des Textes", Short: "Stand", Type: tDate, Listable: true, Group: gState,
				Help: "Seit wann diese Fassung gilt; bei Urteilen leer."},
			{Key: "checked_on", Label: "Zuletzt geprüft am", Short: "Geprüft", Type: tDate, Listable: true, Group: gState,
				Help: "Wann jemand zuletzt am Original nachgesehen hat, ob die Quelle noch so gilt."},
			{Key: "links", Label: "Verwendet", Type: tNum, Listable: true, ReadOnly: true, Virtual: true, Group: gState},
			{Key: "note", Label: "Bemerkung", Type: tArea, Group: gState},
			{Key: "is_active", Label: "Aktiv", Type: tBool, Listable: true, ReadOnly: true, Group: gState},
			{Key: "changed_at", Label: "Geändert am", Type: tText, ReadOnly: true, Group: gState},
			{Key: "changed_by", Label: "Geändert von", Type: tText, ReadOnly: true, Group: gState, Lookup: crud.LookupUser},
		},
		Sections: []metamodel.SectionDefinition{
			{Key: "quelle", Title: "Rechtsquelle", Fields: []string{"kind", "citation", "title", "summary", "text", "court", "decision_date", "file_ref", "keywords", "url"}},
			{Key: "stand", Title: "Stand", Fields: []string{"as_of", "checked_on", "note", "is_active", "changed_at", "changed_by"}},
			{Key: "verwendung", Title: "Verwendet bei", Relation: &metamodel.Relation{Object: sourceLinkObject, ForeignKey: "source_no",
				Match: map[string]string{"company_code": "company_code", "source_no": "source_no"}, Columns: []string{"target", "reason"}}},
			{Key: "dokumente", Title: "Dokumente", Collapsed: true, Documents: true},
		},
		Access:      access(),
		CheckRecord: checkWrite(sourceObject),
		Prepare: func(ctx context.Context, rec crud.Record) error {
			row, err := m.one(ctx, "SELECT COALESCE(MAX(source_no), 0) + 1 FROM legal__source WHERE company_code = ?", rec["company_code"])
			if err != nil {
				return err
			}
			rec["source_no"] = toInt(row[0])
			return nil
		},
		Validate:  m.checkSource,
		FormState: m.sourceFormState,
		Decorate: func(ctx context.Context, rec crud.Record) error {
			row, err := m.one(ctx, "SELECT COUNT(*) FROM legal__source_link WHERE company_code = ? AND source_no = ?", rec["company_code"], rec["source_no"])
			if err != nil || row == nil {
				return err
			}
			rec["links"] = toInt(row[0])
			return nil
		},
	}
}

// sourceKind: Verhalten einer Quellenart (gerichtliche Entscheidung, höchste Länge des Wortlauts; 0 = beliebig).
func (m *Module) sourceKind(ctx context.Context, cc, code string) (decision bool, maxText int64, err error) {
	row, err := m.one(ctx, "SELECT is_decision, max_text FROM legal__source_kind WHERE company_code = ? AND code = ?", cc, code)
	if err != nil || row == nil {
		return false, 0, err
	}
	return crud.AsBool(row[0]), toInt(row[1]), nil
}

func (m *Module) checkSource(ctx context.Context, rec, _ crud.Record) error {
	cc := crud.Str(rec["company_code"])
	rec["kind"] = trimUpper(rec["kind"])
	if err := m.requireCatalog(ctx, "source_kind", "Quellenart", cc, rec["kind"]); err != nil {
		return err
	}
	rec["citation"] = strings.Join(strings.Fields(crud.Str(rec["citation"])), " ")
	if rec["citation"] == "" {
		return crud.Invalid("Fundstelle fehlt")
	}
	row, err := m.one(ctx, "SELECT source_no FROM legal__source WHERE company_code = ? AND LOWER(citation) = LOWER(?) AND source_no <> ?", cc, rec["citation"], rec["source_no"])
	if err != nil {
		return err
	}
	if row != nil {
		return crud.Invalid("%s gibt es schon (Rechtsquelle %d)", crud.Str(rec["citation"]), toInt(row[0]))
	}
	decision, maxText, err := m.sourceKind(ctx, cc, crud.Str(rec["kind"]))
	if err != nil {
		return err
	}
	if n := utf8.RuneCountInString(strings.TrimSpace(crud.Str(rec["text"]))); maxText > 0 && int64(n) > maxText {
		return crud.Invalid("Der Wortlaut hat %d Zeichen; bei dieser Quellenart sind höchstens %d erlaubt (geschützter Text: nur kurz zitieren, Inhalt als Kernaussage in eigenen Worten)", n, maxText)
	}
	if !decision {
		rec["court"], rec["decision_date"], rec["file_ref"] = nil, nil, nil
	}
	if u := strings.TrimSpace(crud.Str(rec["url"])); u != "" && !strings.HasPrefix(u, "https://") && !strings.HasPrefix(u, "http://") {
		return crud.Invalid("Link %q: muss mit https:// beginnen", u)
	}
	rec["changed_at"], rec["changed_by"] = m.stamp(), nilIfEmpty(userOf(ctx))
	return nil
}

// sourceFormState: Gericht, Datum und Aktenzeichen nur bei gerichtlichen Entscheidungen.
func (m *Module) sourceFormState(ctx context.Context, req metamodel.FormStateRequest) (metamodel.FormState, error) {
	st := metamodel.FormState{Fields: map[string]metamodel.FieldState{}}
	cc := req.Values["company_code"]
	if cc == "" && req.ID != "" { // beim Bearbeiten ist der Buchungskreis fest
		key, err := m.set.Entity(sourceObject).ParseID(req.ID)
		if err != nil {
			return st, err
		}
		cc = crud.Str(key["company_code"])
	}
	decision, _, err := m.sourceKind(ctx, cc, trimUpper(req.Values["kind"]))
	if err != nil {
		return st, err
	}
	for _, k := range []string{"court", "decision_date", "file_ref"} {
		st.Fields[k] = metamodel.FieldState{Visible: &decision}
	}
	return st, nil
}

// sourceLink: Verknüpfung einer Rechtsquelle mit genau einem Ziel.
func (m *Module) sourceLink() *crud.Entity {
	const gTarget = "Verknüpfen mit (eines davon)"
	return &crud.Entity{
		Object: sourceLinkObject, Title: "Verwendung der Rechtsquellen", Icon: "icon-link", Table: "legal__source_link", Section: secSources, Menu: metamodel.MenuPosition,
		Keys: []string{"company_code", "source_no", "link_no"}, Order: "company_code, source_no, link_no", TitleField: "target",
		Filters: []string{"company_code", "source_no", "collection_id", "resolution_no", "proposal_no", "process_id"}, Search: []string{"reason"},
		Fields: []crud.Field{
			{Key: "company_code", Label: "Buchungskreis", Short: "BuKr", Type: tText, Required: true, Immutable: true, Lookup: lookupCC},
			{Key: "source_no", Label: "Rechtsquelle", Type: tText, Required: true, Immutable: true, Lookup: lookupSource},
			{Key: "source", Label: "Fundstelle", Type: tText, Listable: true, ReadOnly: true, Virtual: true},
			{Key: "link_no", Label: "Nummer", Short: "Nr.", Type: tNum, ReadOnly: true},
			{Key: "target", Label: "Verwendet bei", Type: tText, Listable: true, ReadOnly: true, Virtual: true},
			{Key: "reason", Label: "Warum wichtig", Type: tArea, Listable: true, Wide: true, Help: "In einem Satz: Was sagt die Quelle zu diesem Fall?"},
			{Key: "as_of", Label: "Stand des Textes", Short: "Stand", Type: tText, Listable: true, ReadOnly: true, Virtual: true},
			{Key: "process_id", Label: "Vorgang", Type: tText, Immutable: true, Group: gTarget, Lookup: lookupProcess},
			{Key: "collection_id", Label: "Beschlusssammlung", Short: "Sammlung", Type: tText, Immutable: true, Group: gTarget, Lookup: lookupCollection,
				Help: "Nur für einen Beschluss oder Beschlussvorschlag."},
			{Key: "resolution_no", Label: "Beschluss", Type: tText, Immutable: true, Group: gTarget, Lookup: lookupResolution},
			{Key: "proposal_no", Label: "Beschlussvorschlag", Short: "Vorschlag", Type: tText, Immutable: true, Group: gTarget, Lookup: lookupProposal},
		},
		Actions: []crud.Action{
			{ActionConfig: metamodel.ActionConfig{Name: "remove", Label: "Verknüpfung lösen", Icon: "icon-trash", Record: true,
				Confirm: "Die Verknüpfung lösen? Die Rechtsquelle selbst bleibt erhalten."}, Handle: m.removeLinkAction},
		},
		Access:      access(),
		CheckRecord: checkWrite(sourceLinkObject),
		Prepare: func(ctx context.Context, rec crud.Record) error {
			rec["source_no"] = toInt(rec["source_no"])
			row, err := m.one(ctx, "SELECT COALESCE(MAX(link_no), 0) + 1 FROM legal__source_link WHERE company_code = ? AND source_no = ?", rec["company_code"], rec["source_no"])
			if err != nil {
				return err
			}
			rec["link_no"] = toInt(row[0])
			return nil
		},
		Validate: m.checkLink,
		Decorate: m.decorateLink,
	}
}

func (m *Module) checkLink(ctx context.Context, rec, old crud.Record) error {
	if old != nil { // nur der Grund ist änderbar
		return nil
	}
	cc := crud.Str(rec["company_code"])
	src, err := m.one(ctx, "SELECT citation, is_active FROM legal__source WHERE company_code = ? AND source_no = ?", cc, rec["source_no"])
	if err != nil {
		return err
	}
	if src == nil {
		return crud.Invalid("Rechtsquelle %v gibt es im Buchungskreis %s nicht", rec["source_no"], cc)
	}
	if !crud.AsBool(src[1]) {
		return crud.Invalid("%s ist nicht mehr aktiv", crud.Str(src[0]))
	}
	process, col := trimUpper(rec["process_id"]), trimUpper(rec["collection_id"])
	res, prop := toInt(rec["resolution_no"]), toInt(rec["proposal_no"])
	n := 0
	for _, set := range []bool{process != "", res != 0, prop != 0} {
		if set {
			n++
		}
	}
	if n != 1 {
		return crud.Invalid("Genau ein Ziel angeben: Vorgang, Beschluss oder Beschlussvorschlag")
	}
	rec["process_id"], rec["collection_id"], rec["resolution_no"], rec["proposal_no"] = nil, nil, nil, nil
	cond, args := "process_id = ?", []any{process}
	if process != "" {
		rec["process_id"] = process
	} else {
		if col == "" {
			return crud.Invalid("Beschlusssammlung fehlt")
		}
		table, key, no, label := "legal__resolution", "resolution_no", res, "Beschluss"
		if prop != 0 {
			table, key, no, label = "legal__proposal", "proposal_no", prop, "Beschlussvorschlag"
		}
		row, err := m.one(ctx, "SELECT 1 FROM "+table+" WHERE company_code = ? AND collection_id = ? AND "+key+" = ?", cc, col, no)
		if err != nil {
			return err
		}
		if row == nil {
			return crud.Invalid("%s %d gibt es in der Beschlusssammlung %s nicht", label, no, col)
		}
		rec["collection_id"], rec[key] = col, no
		cond, args = "collection_id = ? AND "+key+" = ?", []any{col, no}
	}
	dup, err := m.one(ctx, "SELECT 1 FROM legal__source_link WHERE company_code = ? AND source_no = ? AND "+cond, append([]any{cc, rec["source_no"]}, args...)...)
	if err != nil {
		return err
	}
	if dup != nil {
		return crud.Invalid("%s ist dort schon verknüpft", crud.Str(src[0]))
	}
	return nil
}

// decorateLink: Fundstelle mit Thema, Ziel in Worten und Stand der Quelle.
func (m *Module) decorateLink(ctx context.Context, rec crud.Record) error {
	cc, col := rec["company_code"], rec["collection_id"]
	if row, err := m.one(ctx, "SELECT as_of, citation, title FROM legal__source WHERE company_code = ? AND source_no = ?", cc, rec["source_no"]); err != nil {
		return err
	} else if row != nil {
		rec["as_of"] = germanDate(dateOf(row[0]))
		rec["source"] = crud.Str(row[1]) + " – " + crud.Str(row[2])
	}
	switch {
	case toInt(rec["resolution_no"]) != 0:
		row, err := m.one(ctx, "SELECT entry_no, title FROM legal__resolution WHERE company_code = ? AND collection_id = ? AND resolution_no = ?", cc, col, rec["resolution_no"])
		if err != nil || row == nil {
			return err
		}
		no := "Entwurf"
		if toInt(row[0]) != 0 {
			no = fmt.Sprintf("Nr. %d", toInt(row[0]))
		}
		rec["target"] = fmt.Sprintf("%s, Beschluss %s: %s", crud.Str(col), no, crud.Str(row[1]))
	case toInt(rec["proposal_no"]) != 0:
		row, err := m.one(ctx, "SELECT title FROM legal__proposal WHERE company_code = ? AND collection_id = ? AND proposal_no = ?", cc, col, rec["proposal_no"])
		if err != nil || row == nil {
			return err
		}
		rec["target"] = fmt.Sprintf("%s, Beschlussvorschlag: %s", crud.Str(col), crud.Str(row[0]))
	default:
		rec["target"] = "Vorgang " + crud.Str(rec["process_id"])
		if subject := m.processSubject(ctx, crud.Str(cc), crud.Str(rec["process_id"])); subject != "" {
			rec["target"] = crud.Str(rec["target"]) + ": " + subject
		}
	}
	return nil
}

// processSubject: Betreff des Vorgangs aus dem Modul Vorgänge; leer, wenn es fehlt oder der
// Benutzer den Vorgang nicht sehen darf (dann bleibt es bei der Nummer).
func (m *Module) processSubject(ctx context.Context, cc, id string) string {
	if m.services == nil || id == "" {
		return ""
	}
	resp, err := m.services.Call(ctx, "Process", "get", map[string]any{"id": cc + "|" + id})
	if err != nil {
		return ""
	}
	var out struct {
		Subject string `json:"subject"`
	}
	if sdk.Decode(resp.Payload, &out) != nil {
		return ""
	}
	return strings.TrimSpace(out.Subject)
}

func (m *Module) removeLinkAction(ctx context.Context, req sdk.Request) (sdk.Response, error) {
	var in recordInput
	if err := sdk.Decode(req.Payload, &in); err != nil {
		return sdk.Response{}, err
	}
	e := m.set.Entity(sourceLinkObject)
	key, err := e.ParseID(in.ID)
	if err != nil {
		return sdk.Response{}, err
	}
	rec, err := e.Load(ctx, key)
	if err != nil {
		return sdk.Response{}, err
	}
	if err := requireWrite(ctx, sourceLinkObject, "remove", crud.Str(rec["company_code"])); err != nil {
		return sdk.Response{}, err
	}
	if _, err := m.db.Exec(ctx, "DELETE FROM legal__source_link WHERE company_code = ? AND source_no = ? AND link_no = ?",
		rec["company_code"], rec["source_no"], rec["link_no"]); err != nil {
		return sdk.Response{}, err
	}
	return sdk.Response{Payload: map[string]any{"message": "Verknüpfung gelöst"}}, nil
}

// copyLinks: Rechtsquellen des Beschlussvorschlags am übernommenen Beschluss (in der Transaktion der Übernahme).
func (m *Module) copyLinks(ctx context.Context, cc, col string, proposal, resolution any) error {
	res, err := m.db.Query(ctx, "SELECT source_no, reason FROM legal__source_link WHERE company_code = ? AND collection_id = ? AND proposal_no = ?", cc, col, proposal)
	if err != nil {
		return err
	}
	for _, r := range res.Rows {
		row, err := m.one(ctx, "SELECT COALESCE(MAX(link_no), 0) + 1 FROM legal__source_link WHERE company_code = ? AND source_no = ?", cc, r[0])
		if err != nil {
			return err
		}
		if _, err := m.db.Exec(ctx, "INSERT INTO legal__source_link (company_code, source_no, link_no, collection_id, resolution_no, reason) VALUES (?, ?, ?, ?, ?, ?)",
			cc, r[0], toInt(row[0]), col, resolution, r[1]); err != nil {
			return err
		}
	}
	return nil
}

// chatSources sammelt die Rechtsquellen der mitgegebenen Beschlüsse und Vorschläge für den KI-Dienst.
type chatSources struct {
	m     *Module
	cc    string
	col   string
	order []int64
	seen  map[int64]bool
}

// refs: Zeilen „Rechtsquelle: …“ am Beschluss bzw. Vorschlag (key = resolution_no | proposal_no).
func (c *chatSources) refs(ctx context.Context, key string, no any) ([]string, error) {
	res, err := c.m.db.Query(ctx, `SELECT s.source_no, s.citation, COALESCE(l.reason, '') FROM legal__source_link l
		JOIN legal__source s ON s.company_code = l.company_code AND s.source_no = l.source_no
		WHERE l.company_code = ? AND l.collection_id = ? AND l.`+key+` = ? AND s.is_active = ? ORDER BY s.citation`, c.cc, c.col, no, true)
	if err != nil {
		return nil, err
	}
	var out []string
	for _, r := range res.Rows {
		line := "Rechtsquelle: " + crud.Str(r[1])
		if t := oneLine(r[2]); t != "" {
			line += " – " + t
		}
		out = append(out, line)
		if n := toInt(r[0]); !c.seen[n] {
			c.seen[n], c.order = true, append(c.order, n)
		}
	}
	return out, nil
}

// lines: jede verwendete Quelle einmal mit Kernaussage, Wortlaut und Stand.
func (c *chatSources) lines(ctx context.Context) ([]string, error) {
	var out []string
	for _, no := range c.order {
		row, err := c.m.one(ctx, "SELECT citation, title, COALESCE(summary, ''), COALESCE(text, ''), as_of, checked_on FROM legal__source WHERE company_code = ? AND source_no = ?", c.cc, no)
		if err != nil {
			return nil, err
		}
		if row == nil {
			continue
		}
		out = append(out, "--- RECHTSQUELLE "+crud.Str(row[0]), "Thema: "+crud.Str(row[1]))
		for i, label := range []string{"Kernaussage", "Wortlaut"} {
			if t := oneLine(row[2+i]); t != "" {
				out = append(out, label+": "+t)
			}
		}
		for i, label := range []string{"Stand des Textes", "Zuletzt geprüft am"} {
			if d := dateOf(row[4+i]); d != "" {
				out = append(out, label+": "+germanDate(d))
			}
		}
	}
	return out, nil
}

func oneLine(v any) string { return strings.Join(strings.Fields(crud.Str(v)), " ") }
