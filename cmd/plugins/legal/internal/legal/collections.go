package legal

import (
	"context"
	"regexp"
	"strings"

	"github.com/coremesh-labs/coremesh/pkg/sdk/crud"
	"github.com/coremesh-labs/coremesh/pkg/sdk/metamodel"
)

var collectionRe = regexp.MustCompile(`^[A-Z0-9][A-Z0-9_-]{0,19}$`)

// collection: Beschlusssammlung – je WEG eine.
func (m *Module) collection() *crud.Entity {
	return &crud.Entity{
		Object: collectionObject, Title: "Beschlusssammlungen", Icon: "icon-book", Table: "legal__collection", Section: secCollection,
		Keys: []string{"company_code", "collection_id"}, Order: "company_code, collection_id", StatusField: "is_active", TitleField: "designation",
		Filters: []string{"company_code", "entity_id", "partner_id"}, Search: []string{"collection_id", "designation"},
		Fields: []crud.Field{
			{Key: "company_code", Label: "Buchungskreis", Short: "BuKr", Type: tText, Required: true, Listable: true, Immutable: true, Lookup: lookupCC},
			{Key: "collection_id", Label: "Kürzel", Type: tText, Required: true, Listable: true, Immutable: true,
				Help: "Kurzer Schlüssel der Sammlung, z. B. WEG-BRN1 (Großbuchstaben, Ziffern, - und _)."},
			{Key: "designation", Label: "Bezeichnung", Type: tText, Required: true, Listable: true, Wide: true,
				Help: "Name der Eigentümergemeinschaft, z. B. WEG Brunnenstraße 1, Leipzig."},
			{Key: "entity_id", Label: "Wirtschaftseinheit / WEG", Short: "WE", Type: tText, Listable: true, Lookup: lookupEntity,
				Help: "Die WEG aus dem Modul Immobilien. Je Wirtschaftseinheit gibt es genau eine Beschlusssammlung."},
			{Key: "partner_id", Label: "WEG als Geschäftspartner", Short: "Partner", Type: tText, Listable: true, Lookup: lookupPartner,
				Help: "Für Gemeinschaften, die hier nur Geschäftspartner sind (z. B. als Eigentümer einer Wohnung in einer fremd verwalteten WEG)."},
			{Key: "open_drafts", Label: "Entwürfe", Type: tNum, Listable: true, ReadOnly: true, Virtual: true},
			{Key: "entries", Label: "Eingetragene Beschlüsse", Short: "Beschlüsse", Type: tNum, Listable: true, ReadOnly: true, Virtual: true},
			{Key: "note", Label: "Bemerkung", Type: tArea},
			{Key: "is_active", Label: "Aktiv", Type: tBool, Listable: true, ReadOnly: true},
			// Eingaben von „KI fragen …“
			{Key: "ask_provider", Label: "KI-Dienst", Type: tText, ActionOnly: true, Lookup: lookupProvider,
				Help: "Einer der eingerichteten KI-Dienste (KI → Einstellungen → KI-Dienste). Leer = der Dienst der KI-Anfrage aus den Einstellungen."},
			{Key: "ask_question", Label: "Frage", Type: tArea, ActionOnly: true, Wide: true,
				Help: "Frage in freiem Text. Alle Beschlüsse dieser Sammlung gehen mit der Frage an den KI-Dienst. Frage und Antwort stehen danach unter KI-Gespräche und lassen sich dort löschen."},
		},
		Sections: []metamodel.SectionDefinition{
			{Key: "sammlung", Title: "Beschlusssammlung", Fields: []string{"company_code", "collection_id", "designation", "entity_id", "partner_id", "note", "is_active"}},
			{Key: "beschluesse", Title: "Beschlüsse", Relation: &metamodel.Relation{Object: resolutionObject, ForeignKey: "collection_id", Match: match(),
				Columns: []string{"entry_no", "resolution_date", "top", "title", "result", "vote_text", "status"}}},
			{Key: "versammlungen", Title: "Versammlungen", Collapsed: true, Relation: &metamodel.Relation{Object: meetingObject, ForeignKey: "collection_id", Match: match(),
				Columns: []string{"meeting_date", "meeting_type", "title", "resolutions"}}},
			{Key: "vorschlaege", Title: "Beschlussvorschläge", Collapsed: true, Relation: &metamodel.Relation{Object: proposalObject, ForeignKey: "collection_id", Match: match(),
				Columns: []string{"proposal_no", "title", "status", "meeting_no", "resolution_no"}}},
			{Key: "gespraeche", Title: "KI-Gespräche", Collapsed: true, Relation: &metamodel.Relation{Object: chatObject, ForeignKey: "collection_id", Match: match(),
				Columns: []string{"asked_at_text", "provider", "question", "status"}}},
			{Key: "dokumente", Title: "Dokumente", Collapsed: true, Documents: true},
		},
		Actions: []crud.Action{
			{ActionConfig: metamodel.ActionConfig{Name: "ask", Label: "KI fragen …", Icon: "icon-message-square", Record: true,
				Fields: []string{"ask_provider", "ask_question"}}, Handle: m.askAction},
		},
		Access:      &crud.Access{Records: true, CompanyCode: "company_code"},
		CheckRecord: checkWrite(collectionObject),
		Validate:    m.checkCollection,
		Decorate: func(ctx context.Context, rec crud.Record) error {
			row, err := m.one(ctx, `SELECT COALESCE(SUM(CASE WHEN s.kind = ? THEN 1 ELSE 0 END), 0), COALESCE(SUM(CASE WHEN s.kind <> ? THEN 1 ELSE 0 END), 0)
				FROM legal__resolution r JOIN legal__resolution_status s ON s.company_code = r.company_code AND s.code = r.status
				WHERE r.company_code = ? AND r.collection_id = ?`, kindDraft, kindDraft, rec["company_code"], rec["collection_id"])
			if err != nil || row == nil {
				return err
			}
			rec["open_drafts"], rec["entries"] = toInt(row[0]), toInt(row[1])
			return nil
		},
	}
}

// checkCollection: Kürzel, Bezug zur WEG höchstens einmal je Buchungskreis; beim ersten
// Anlegen im Buchungskreis entstehen die Kataloge.
func (m *Module) checkCollection(ctx context.Context, rec, old crud.Record) error {
	cc := crud.Str(rec["company_code"])
	if old == nil {
		rec["collection_id"] = trimUpper(rec["collection_id"])
		if !collectionRe.MatchString(crud.Str(rec["collection_id"])) {
			return crud.Invalid("Kürzel %q: Großbuchstaben, Ziffern, - und _ (höchstens 20 Zeichen), z. B. WEG-BRN1", crud.Str(rec["collection_id"]))
		}
		if _, err := m.setupCatalogs(ctx, cc); err != nil {
			return err
		}
	}
	rec["designation"] = strings.TrimSpace(crud.Str(rec["designation"]))
	for field, label := range map[string]string{"entity_id": "Wirtschaftseinheit", "partner_id": "Geschäftspartner"} {
		v := strings.TrimSpace(crud.Str(rec[field]))
		rec[field] = nilIfEmpty(v)
		if v == "" {
			continue
		}
		row, err := m.one(ctx, "SELECT collection_id FROM legal__collection WHERE company_code = ? AND "+field+" = ? AND collection_id <> ?", cc, v, rec["collection_id"])
		if err != nil {
			return err
		}
		if row != nil {
			return crud.Invalid("%s %s hat schon die Beschlusssammlung %s – je WEG gibt es eine", label, v, crud.Str(row[0]))
		}
	}
	return nil
}

// meeting: Versammlung der Eigentümer.
func (m *Module) meeting() *crud.Entity {
	return &crud.Entity{
		Object: meetingObject, Title: "Versammlungen", Icon: "icon-users", Table: "legal__meeting", Section: secCollection,
		Keys: []string{"company_code", "collection_id", "meeting_no"}, Order: "company_code, collection_id, meeting_date DESC, meeting_no DESC", TitleField: "title",
		Filters: []string{"company_code", "collection_id", "meeting_type", "meeting_no"}, Search: []string{"title", "place"},
		Fields: []crud.Field{
			{Key: "company_code", Label: "Buchungskreis", Short: "BuKr", Type: tText, Required: true, Immutable: true, Lookup: lookupCC},
			{Key: "collection_id", Label: "Beschlusssammlung", Short: "Sammlung", Type: tText, Required: true, Listable: true, Immutable: true, Lookup: lookupCollection},
			{Key: "meeting_no", Label: "Nummer", Short: "Nr.", Type: tNum, ReadOnly: true},
			{Key: "meeting_date", Label: "Datum", Type: tDate, Required: true, Listable: true,
				Help: "Tag der Versammlung; beim Umlaufverfahren der Tag, an dem das Ergebnis feststand."},
			{Key: "meeting_type", Label: "Art der Versammlung", Short: "Art", Type: tText, Required: true, Listable: true, Lookup: catalogLookup("LegalMeetingType")},
			{Key: "title", Label: "Bezeichnung", Type: tText, Required: true, Listable: true, Wide: true,
				Help: "Z. B. Ordentliche Eigentümerversammlung 2026."},
			{Key: "place", Label: "Ort", Type: tText},
			{Key: "chair", Label: "Versammlungsleitung", Type: tText},
			{Key: "process_id", Label: "Vorgang", Type: tText, Lookup: lookupProcess, Help: "Der Vorgang zur Versammlung, falls es einen gibt."},
			{Key: "resolutions", Label: "Beschlüsse", Type: tNum, Listable: true, ReadOnly: true, Virtual: true},
			{Key: "note", Label: "Bemerkung", Type: tArea},
			{Key: "changed_at", Label: "Geändert am", Type: tText, ReadOnly: true},
			{Key: "changed_by", Label: "Geändert von", Type: tText, ReadOnly: true, Lookup: crud.LookupUser},
		},
		Sections: []metamodel.SectionDefinition{
			{Key: "versammlung", Title: "Versammlung", Fields: []string{"collection_id", "meeting_date", "meeting_type", "title", "place", "chair", "process_id", "note"}},
			{Key: "beschluesse", Title: "Beschlüsse", Relation: &metamodel.Relation{Object: resolutionObject, ForeignKey: "meeting_no",
				Match: match("meeting_no", "meeting_no"), Columns: []string{"entry_no", "top", "ballot", "title", "result", "vote_text", "status"}}},
			{Key: "dokumente", Title: "Dokumente", Collapsed: true, Documents: true},
		},
		Access:      access(),
		CheckRecord: checkWrite(meetingObject),
		Prepare: func(ctx context.Context, rec crud.Record) error {
			no, err := m.nextNo(ctx, "legal__meeting", "meeting_no", crud.Str(rec["company_code"]), trimUpper(rec["collection_id"]))
			rec["meeting_no"] = no
			return err
		},
		Validate: func(ctx context.Context, rec, old crud.Record) error {
			cc := crud.Str(rec["company_code"])
			if old == nil {
				rec["collection_id"] = trimUpper(rec["collection_id"])
				if err := m.requireCollection(ctx, cc, crud.Str(rec["collection_id"])); err != nil {
					return err
				}
			}
			if err := m.requireCatalog(ctx, "meeting_type", "Art der Versammlung", cc, rec["meeting_type"]); err != nil {
				return err
			}
			rec["changed_at"], rec["changed_by"] = m.stamp(), nilIfEmpty(userOf(ctx))
			return nil
		},
		Decorate: func(ctx context.Context, rec crud.Record) error {
			row, err := m.one(ctx, "SELECT COUNT(*) FROM legal__resolution WHERE company_code = ? AND collection_id = ? AND meeting_no = ?",
				rec["company_code"], rec["collection_id"], rec["meeting_no"])
			if err != nil || row == nil {
				return err
			}
			rec["resolutions"] = toInt(row[0])
			return nil
		},
	}
}

// lookupProvider / lookupAIRequest: Auswahl aus dem KI-Modul.
var (
	lookupProvider  = &metamodel.Lookup{Object: "AiProvider", ValueField: "code", LabelFields: []string{"name"}}
	lookupAIRequest = &metamodel.Lookup{Object: "AiRequest", ValueField: "code", LabelFields: []string{"name"}}
)

// setting: Einstellungen je Buchungskreis.
func (m *Module) setting() *crud.Entity {
	return &crud.Entity{
		Object: settingObject, Customizing: true, Title: "Einstellungen Recht", Icon: "icon-settings", Table: "legal__setting", Section: secSettings,
		Keys: []string{"company_code"}, Order: "company_code", Filters: []string{"company_code"},
		Fields: []crud.Field{
			{Key: "company_code", Label: "Buchungskreis", Short: "BuKr", Type: tText, Required: true, Listable: true, Immutable: true, Lookup: lookupCC},
			{Key: "ai_request", Label: "KI-Anfrage für Gespräche", Short: "KI-Anfrage", Type: tText, Listable: true, Lookup: lookupAIRequest,
				Help: "Text-Anfrage des KI-Moduls mit Systemanweisung und Aufgabe (KI → Anfragen). Vorschlag: " + aiRequestCode + ". Den KI-Dienst wählt der Benutzer im Gespräch."},
			{Key: "ai_with_drafts", Label: "Entwürfe mitgeben", Type: tBool, Listable: true,
				Help: "Beschlüsse im Entwurf gehen mit an den KI-Dienst (als Entwurf gekennzeichnet)."},
			{Key: "ai_with_proposals", Label: "Offene Beschlussvorschläge mitgeben", Short: "Vorschläge", Type: tBool, Listable: true},
			{Key: "ai_with_sources", Label: "Verknüpfte Rechtsquellen mitgeben", Short: "Rechtsquellen", Type: tBool, Listable: true,
				Help: "Rechtsquellen der mitgegebenen Beschlüsse und Vorschläge gehen mit Kernaussage, Wortlaut und Stand an den KI-Dienst."},
		},
		Access:      &crud.Access{Records: true, CompanyCode: "company_code"},
		CheckRecord: checkWrite(settingObject),
	}
}

// settingOf: Einstellungen des Buchungskreises (ohne Eintrag die Vorschlagswerte).
func (m *Module) settingOf(ctx context.Context, cc string) (request string, drafts, proposals, sources bool, err error) {
	row, err := m.one(ctx, "SELECT COALESCE(ai_request, ''), ai_with_drafts, ai_with_proposals, ai_with_sources FROM legal__setting WHERE company_code = ?", cc)
	if err != nil {
		return "", false, false, false, err
	}
	if row == nil {
		return aiRequestCode, true, false, true, nil
	}
	return crud.Str(row[0]), crud.AsBool(row[1]), crud.AsBool(row[2]), crud.AsBool(row[3]), nil
}
