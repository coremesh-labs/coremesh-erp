package techobj

import (
	"context"
	"strings"

	"github.com/coremesh-labs/coremesh/pkg/sdk/crud"
	"github.com/coremesh-labs/coremesh/pkg/sdk/metamodel"
)

// --- Ableser (seit 0.9.4) --------------------------------------------------------------
//
// Wer in der App welche Zähler abliest: Teilnehmer der App → Haus (Lage mit allem darunter)
// oder alle Häuser, mit Gültigkeit. Ohne Eintrag sieht ein Teilnehmer keine Zähler – so kann
// z. B. ein Mieter die Zähler seines Hauses ablesen, ohne die anderen zu sehen. Das Modul
// „Ablesen“ selbst bekommt er über seine Rolle (Export, Module der App).

const readerObject = "MeterReader"

func (m *Module) reader() *crud.Entity {
	return &crud.Entity{
		Object: readerObject, Title: "Ableser (App)", Icon: "icon-users", Table: "techobj__reader", Section: "Bestand",
		Keys: []string{"company_code", "participant_id", "reader_no"}, Order: "company_code, participant_id, reader_no",
		Filters: []string{"company_code", "participant_id", "location_id"},
		Events:  true, CompanyCodeField: "company_code", EventFields: []string{"participant_id", "location_id", "all_locations", "valid_from", "valid_to"},
		Fields: []crud.Field{
			{Key: "company_code", Label: "Buchungskreis", Short: "BuKr", Type: tText, Required: true, Listable: true, Immutable: true, Lookup: lookupCC},
			{Key: "participant_id", Label: "Teilnehmer der App", Short: "Teilnehmer", Type: tText, Required: true, Listable: true, Immutable: true, Lookup: participantLookup,
				Help: "Er braucht eine Rolle, die das Modul „Ablesen“ bekommt, z. B. Zählerableser. Ohne Eintrag hier sieht er darin keine Zähler."},
			{Key: "reader_no", Label: "Nr.", Help: "Leer = nächste", Type: tNum, Listable: true, Immutable: true},
			{Key: "location_id", Label: "Haus bzw. Lage", Help: "Er liest die Zähler dieser Lage und aller Lagen darin ab.", Short: "Haus", Type: tText, Listable: true, Lookup: locationLookup},
			{Key: "all_locations", Label: "Alle Häuser", Help: "Statt einer Lage, z. B. für die Verwaltung", Type: tBool, Listable: true},
			{Key: "valid_from", Label: "Gültig ab", Short: "ab", Type: tDate, Listable: true},
			{Key: "valid_to", Label: "Gültig bis", Help: "Z. B. bei einer Vertretung; danach verschwinden die Zähler aus seiner App.", Short: "bis", Type: tDate, Listable: true},
			{Key: "note", Label: "Bemerkung", Type: tText},
			{Key: "changed_at", Label: "Geändert am", Type: tText, ReadOnly: true},
			{Key: "changed_by", Label: "Geändert von", Type: tText, ReadOnly: true, Lookup: crud.LookupUser},
		},
		Access:      access(),
		CheckRecord: checkWrite(readerObject),
		Validate:    m.checkReader,
	}
}

var participantLookup = &metamodel.Lookup{Object: "ExportParticipant", ValueField: "participant_id", LabelFields: []string{"name"}, Filters: ccFilter}

func (m *Module) checkReader(ctx context.Context, rec, old crud.Record) error {
	cc, pid, loc := crud.Str(rec["company_code"]), trimUpper(rec["participant_id"]), strings.TrimSpace(crud.Str(rec["location_id"]))
	rec["participant_id"], rec["location_id"], rec["all_locations"] = pid, nilIfEmpty(loc), crud.AsBool(rec["all_locations"])
	switch all := crud.AsBool(rec["all_locations"]); {
	case all && loc != "":
		return crud.Invalid("Entweder ein Haus oder alle Häuser")
	case !all && loc == "":
		return crud.Invalid("Haus bzw. Lage angeben – oder „Alle Häuser“")
	}
	if loc != "" {
		if ok, err := m.one(ctx, "SELECT 1 FROM techobj__location WHERE company_code = ? AND location_id = ?", cc, loc); err != nil {
			return err
		} else if ok == "" {
			return crud.Invalid("Lage %s gibt es im Buchungskreis %s nicht", loc, cc)
		}
	}
	if old == nil {
		if _, err := m.services.Call(ctx, "ExportParticipant", "get", map[string]any{"id": cc + "|" + pid}); err != nil {
			return crud.Invalid("Teilnehmer der App %s: %v", pid, err)
		}
		if toInt(rec["reader_no"]) < 1 {
			n, err := m.one(ctx, "SELECT COALESCE(MAX(reader_no), 0) FROM techobj__reader WHERE company_code = ? AND participant_id = ?", cc, pid)
			if err != nil {
				return err
			}
			rec["reader_no"] = toInt(n) + 1
		}
	}
	return m.checkValidity(ctx, rec, false, true)
}

// readerScope: welche Lagen ein Teilnehmer abliest.
type readerScope struct {
	all  bool
	locs map[string]bool // mit allen Lagen darunter
}

// covers: gehört ein Messpunkt in dieser Lage dazu? Ohne Lage nur, wer alle Häuser hat.
func (s readerScope) covers(loc string) bool { return s.all || loc != "" && s.locs[loc] }

// readerScopeOf: Zuordnungen, die am Tag from noch und am Tag to schon gelten.
func (m *Module) readerScopeOf(ctx context.Context, cc, pid, from, to string) (readerScope, error) {
	s := readerScope{locs: map[string]bool{}}
	res, err := m.db.Query(ctx, `SELECT all_locations, COALESCE(location_id, '') FROM techobj__reader
		WHERE company_code = ? AND participant_id = ? AND valid_from <= ? AND valid_to >= ?`, cc, pid, to, from)
	if err != nil {
		return s, err
	}
	for _, r := range res.Rows {
		if crud.AsBool(r[0]) {
			s.all = true
			continue
		}
		below, err := m.descendants(ctx, cc, crud.Str(r[1]))
		if err != nil {
			return s, err
		}
		for _, l := range below {
			s.locs[l] = true
		}
	}
	return s, nil
}

// checkReaderOf: darf der Teilnehmer dieses Gerät ablesen? Maßgeblich ist der Platz, an dem es
// (zuletzt) eingebaut ist. Die Zuordnung muss heute begonnen haben und am Ablesetag gelten –
// eine Ablesung von gestern darf er auch nachreichen, wenn er erst heute zugeordnet wurde.
func (m *Module) checkReaderOf(ctx context.Context, cc, pid, eq, day string) error {
	today := crud.Today()
	scope, err := m.readerScopeOf(ctx, cc, pid, min(day, today), today)
	if err != nil || scope.all {
		return err
	}
	point, err := m.one(ctx, "SELECT point_id FROM techobj__installation WHERE company_code = ? AND equipment_id = ? ORDER BY valid_from DESC LIMIT 1", cc, eq)
	if err != nil {
		return err
	}
	loc := ""
	if point != "" {
		if loc, err = m.one(ctx, "SELECT location_id FROM techobj__point_location WHERE company_code = ? AND point_id = ? ORDER BY valid_from DESC LIMIT 1", cc, point); err != nil {
			return err
		}
	}
	if !scope.covers(loc) {
		return crud.Invalid("%s gehört nicht zu den Häusern, die der Teilnehmer %s abliest (Technische Objekte → Ableser)", eq, pid)
	}
	return nil
}
