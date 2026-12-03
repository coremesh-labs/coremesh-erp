package techobj

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/coremesh-labs/coremesh/pkg/sdk"
	"github.com/coremesh-labs/coremesh/pkg/sdk/crud"
	"github.com/coremesh-labs/coremesh/pkg/sdk/metamodel"
)

// --- Messpunkt -------------------------------------------------------------------------

// point: der benötigte Zählerplatz – bleibt am Ort, auch wenn das Gerät
// getauscht wird oder gerade keins eingebaut ist.
func (m *Module) point() *crud.Entity {
	return &crud.Entity{
		Object: "MeterPoint", Title: "Messpunkte", Icon: "icon-gauge", Table: "techobj__point", Section: "Bestand",
		Keys: []string{"company_code", "point_id"}, Order: "company_code, medium, point_id", TitleField: "designation",
		Filters: []string{"company_code", "medium", "status", "location", "number"},
		Search:  []string{"point_id", "designation", "market_location", "provider_number"},
		FilterExpr: map[string]func(v any) (string, []any){
			// Messpunkte in dieser Lage (je Zeitscheibe).
			"location": func(v any) (string, []any) {
				return "point_id IN (SELECT point_id FROM techobj__point_location WHERE location_id = ?)", []any{strings.TrimSpace(crud.Str(v))}
			},
			// Messpunkte, in die ein Gerät mit dieser Nummer eingebaut ist oder war.
			"number": func(v any) (string, []any) {
				return `point_id IN (SELECT i.point_id FROM techobj__installation i JOIN techobj__equipment_number n
					ON n.company_code = i.company_code AND n.equipment_id = i.equipment_id WHERE n.number LIKE ?)`,
					[]any{"%" + strings.TrimSpace(crud.Str(v)) + "%"}
			},
		},
		Events: true, CompanyCodeField: "company_code", EventFields: []string{"medium", "status"},
		Fields: append([]crud.Field{
			{Key: "company_code", Label: "Buchungskreis", Short: "BuKr", Type: tText, Required: true, Listable: true, Immutable: true, Lookup: lookupCC},
			{Key: "point_id", Label: "Messpunkt", Help: "ID; leer = nächste freie, z. B. MP0001", Short: "Messpunkt", Type: tText, Listable: true, Immutable: true},
			{Key: "designation", Label: "Bezeichnung", Help: "Z. B. Strom Whg. 3", Short: "Bezeichnung", Type: tText, Required: true, Listable: true},
			{Key: "medium", Label: "Sparte", Type: tText, Required: true, Listable: true, Lookup: catalogLookup("TechMedium")},
			{Key: "location_text", Label: "Lage", Type: tText, Virtual: true, ReadOnly: true, Listable: true},
			{Key: "installed", Label: "Eingebautes Gerät", Short: "Gerät", Type: tText, Virtual: true, ReadOnly: true, Listable: true},
			{Key: "measures", Label: "Misst für", Type: tText, Virtual: true, ReadOnly: true, Listable: true},
			{Key: "contract", Label: "Vertrag", Help: "Am Stichtag zugeordneter Vertrag, z. B. Liefervertrag; ändern über „Vertrag zuordnen …“", Type: tText, Virtual: true, ReadOnly: true, Listable: true},
			// Beim Anlegen gleich „misst für“ verknüpfen (z. B. Wohnung, Mietobjekt) – seit 0.5.0.
			{Key: "measures_type", Label: "Misst für (Art des Objekts)", Short: "Art", Type: tText, Virtual: true, Trigger: true,
				Lookup: catalogLookup("TechLinkObject"), Group: "Misst für"},
			{Key: "measures_id", Label: "Misst für (Objekt)", Short: "Objekt", Type: tSel, Virtual: true, Group: "Misst für"},
			{Key: "location", Label: "Lage", Type: tText, FilterOnly: true, Lookup: locationLookup},
			{Key: "number", Label: "Nummer eines eingebauten Geräts", Type: tText, FilterOnly: true},
			{Key: "market_location", Label: "Zählpunktbezeichnung / MaLo-ID", Short: "Zählpunkt", Type: tText, Group: "Kennungen"},
			{Key: "provider_number", Label: "Nummer beim Versorger / Messdienst", Short: "Nr. Versorger", Type: tText, Group: "Kennungen"},
			{Key: "object_class", Label: "Objektklasse der Geräte", Help: "Leer = jede Zählerklasse", Short: "Klasse", Type: tText, Lookup: catalogLookup("TechObjectClass"), Group: "Vorgaben"},
			{Key: "registers", Label: "Benötigte Zählwerke", Help: "Durch Komma, z. B. HT, NT", Short: "Zählwerke", Type: tText, Group: "Vorgaben"},
			{Key: "host_id", Label: "Gehört zu Anlage", Help: "Z. B. Betriebsstunden der Heizung", Short: "Anlage", Type: tText, Lookup: equipmentLookup, Group: "Vorgaben"},
			{Key: "note", Label: "Bemerkung", Type: tArea},
			{Key: "status", Label: "Status", Type: tText, Listable: true, Lookup: catalogLookup("TechObjectStatus"), Group: "Gültigkeit"},
			{Key: "valid_from", Label: "Gültig ab", Type: tDate, Group: "Gültigkeit"},
			{Key: "valid_to", Label: "Gültig bis", Type: tDate, Group: "Gültigkeit"},
			{Key: "changed_at", Label: "Geändert am", Type: tText, ReadOnly: true},
			{Key: "changed_by", Label: "Geändert von", Type: tText, ReadOnly: true, Lookup: crud.LookupUser},
			{Key: "rp_date", Label: "Tauschdatum", Type: tDate, ActionOnly: true},
			{Key: "rp_number", Label: "Neue Zählernummer", Help: "Legt das neue Gerät wie das alte an (Typ, Eigentum, Zählwerke) oder nimmt ein vorhandenes mit dieser Nummer", Type: tText, ActionOnly: true},
			{Key: "rp_equipment", Label: "Neues Gerät (technisches Objekt)", Help: "Statt der Nummer, wenn es schon angelegt ist", Type: tText, ActionOnly: true, Lookup: equipmentLookup},
			{Key: "rp_old", Label: "Endstand altes Gerät", Help: "Eine Zahl oder je Zählwerk, z. B. HT=123,4; NT=56", Type: tText, ActionOnly: true},
			{Key: "rp_unknown", Label: "Endstand unbekannt", Help: "Der Verbrauch seit der letzten Ablesung des alten Geräts fehlt dann; der Endstand lässt sich als Ablesung „Ausbau“ am Tauschtag nachtragen", Type: tBool, ActionOnly: true},
			{Key: "rp_new", Label: "Anfangsstand neues Gerät", Help: "Leer = 0", Type: tText, ActionOnly: true},
			{Key: "rp_type", Label: "Ableseart", Help: "Leer = Vorschläge der Ablesearten für Ausbau und Einbau", Type: tText, ActionOnly: true, Lookup: catalogLookup("TechReadingType")},
		}, append(noticeFields, contractFields...)...),
		Sections: []metamodel.SectionDefinition{
			{Key: "lage", Title: "Lage", Relation: &metamodel.Relation{Object: "MeterPointLocation", ForeignKey: "point_id",
				Match: match("point_id", "point_id"), Columns: []string{"location_id", "position", "valid_from", "valid_to"}}},
			{Key: "umrechnung", Title: "Umrechnung in die Abrechnungseinheit (Gas: Brennwert × Zustandszahl)", Collapsed: true, Relation: &metamodel.Relation{Object: "MeterConversion", ForeignKey: "point_id",
				Match: match("point_id", "point_id"), Columns: []string{"valid_from", "valid_to", "calorific_value", "z_number", "factor", "unit", "source"}}},
			{Key: "einbau", Title: "Eingebaute Geräte", Relation: &metamodel.Relation{Object: "MeterInstallation", ForeignKey: "point_id",
				Match: match("point_id", "point_id"), Columns: []string{"equipment_id", "valid_from", "valid_to", "note"}}},
			{Key: "verknuepfungen", Title: "Verknüpfungen (Mietobjekt, Lieferant, Netzbetreiber …)", Relation: &metamodel.Relation{Object: "TechLink", ForeignKey: "source_id",
				Match: match("source_id", "point_id"), Filter: map[string]string{"source_kind": "MeterPoint"},
				Columns: []string{"role_code", "object_type", "object_id", "valid_from", "valid_to"}}},
			{Key: "anlagen", Title: "Gehört zu Anlagen", Relation: &metamodel.Relation{Object: "TechPlantPoint", ForeignKey: "point_id",
				Match: match("point_id", "point_id"), Columns: []string{"plant_id", "valid_from", "valid_to", "note"}}},
			{Key: "unter", Title: "Untergeordnete Messpunkte", Collapsed: true, Relation: &metamodel.Relation{Object: "MeterPointRelation", ForeignKey: "parent_id",
				Match: match("parent_id", "point_id"), Columns: []string{"child_id", "relation_type", "valid_from", "valid_to"}}},
			{Key: "ueber", Title: "Hängt an", Collapsed: true, Relation: &metamodel.Relation{Object: "MeterPointRelation", ForeignKey: "child_id",
				Match: match("child_id", "point_id"), Columns: []string{"parent_id", "relation_type", "valid_from", "valid_to"}}},
			{Key: "ablesungen", Title: "Ablesungen", Collapsed: true, Relation: &metamodel.Relation{Object: "MeterReading", ForeignKey: "point_id",
				Match: match("point_id", "point_id"), Columns: []string{"read_on", "equipment_id", "register_code", "value", "consumption", "billing", "billing_unit", "reading_type"}}},
			{Key: "dokumente", Title: "Dokumente", Collapsed: true, Documents: true},
			{Key: "texte", Title: "Texte", Collapsed: true, Texts: true},
		},
		Actions: []crud.Action{
			{ActionConfig: metamodel.ActionConfig{Name: "where", Label: "Wo ist der Zähler?", Record: true}, Handle: m.whereAction},
			{ActionConfig: metamodel.ActionConfig{Name: "replace", Label: "Zählertausch …", Record: true,
				Fields: []string{"rp_date", "rp_number", "rp_equipment", "rp_old", "rp_unknown", "rp_new", "rp_type"}}, Handle: m.replaceAction},
			m.contractAction(), m.noticeAction(), m.consumptionAction(),
		},
		Access:      access(),
		CheckRecord: checkWrite("MeterPoint"),
		Validate:    m.checkPoint,
		Decorate:    m.decoratePoint,
		FormState:   m.pointFormState,
		AfterCreate: m.linkNewPoint,
	}
}

func (m *Module) checkPoint(ctx context.Context, rec, old crud.Record) error {
	cc := crud.Str(rec["company_code"])
	if old == nil {
		if _, err := m.setupCatalogs(ctx, cc); err != nil {
			return err
		}
		if err := m.newID(ctx, rec, "point_id", "techobj__point", cc, "@POINT", "Messpunkt"); err != nil {
			return err
		}
	}
	rec["medium"], rec["object_class"] = trimUpper(rec["medium"]), nilIfEmpty(trimUpper(rec["object_class"]))
	if err := m.requireCatalog(ctx, "medium", "Sparte", cc, rec["medium"]); err != nil {
		return err
	}
	if err := m.requireCatalog(ctx, "object_class", "Objektklasse", cc, rec["object_class"]); err != nil {
		return err
	}
	rec["registers"] = nilIfEmpty(strings.Join(splitCodes(crud.Str(rec["registers"])), ","))
	for _, k := range []string{"market_location", "provider_number", "host_id"} {
		rec[k] = nilIfEmpty(strings.TrimSpace(crud.Str(rec[k])))
	}
	if h := crud.Str(rec["host_id"]); h != "" {
		if ok, err := m.one(ctx, "SELECT 1 FROM techobj__equipment WHERE company_code = ? AND equipment_id = ?", cc, h); err != nil {
			return err
		} else if ok == "" {
			return crud.Invalid("Anlage %s gibt es im Buchungskreis %s nicht", h, cc)
		}
	}
	return m.checkValidity(ctx, rec, true, true)
}

func (m *Module) decoratePoint(ctx context.Context, rec crud.Record) error {
	cc, id := crud.Str(rec["company_code"]), crud.Str(rec["point_id"])
	day := crud.KeyDate(ctx)
	loc, pos, err := m.pointLocationAt(ctx, cc, id, day)
	if err != nil {
		return err
	}
	if loc != "" {
		path, err := m.locationPath(ctx, cc, loc)
		if err != nil {
			return err
		}
		if pos != "" {
			path += " (" + pos + ")"
		}
		rec["location_text"] = path
	}
	eq, nums, err := m.installedAt(ctx, cc, id, day)
	if err != nil {
		return err
	}
	if nums != "" {
		eq += " – " + nums
	}
	rec["installed"] = eq
	who, err := m.userText(ctx, cc, id, day)
	if err != nil {
		return err
	}
	rec["measures"] = who
	rec["contract"], err = m.contractText(ctx, cc, id, day)
	return err
}

func (m *Module) pointLocationAt(ctx context.Context, cc, point, day string) (string, string, error) {
	res, err := m.db.Query(ctx, `SELECT location_id, COALESCE(position, '') FROM techobj__point_location
		WHERE company_code = ? AND point_id = ? AND valid_from <= ? AND valid_to >= ?`, cc, point, day, day)
	if err != nil || len(res.Rows) == 0 {
		return "", "", err
	}
	return crud.Str(res.Rows[0][0]), crud.Str(res.Rows[0][1]), nil
}

// installedAt: eingebautes Gerät am Tag („ZA0001 Stromzähler“) und seine Nummern.
func (m *Module) installedAt(ctx context.Context, cc, point, day string) (string, string, error) {
	res, err := m.db.Query(ctx, `SELECT e.equipment_id, e.designation FROM techobj__installation i
		JOIN techobj__equipment e ON e.company_code = i.company_code AND e.equipment_id = i.equipment_id
		WHERE i.company_code = ? AND i.point_id = ? AND i.valid_from <= ? AND i.valid_to >= ?`, cc, point, day, day)
	if err != nil || len(res.Rows) == 0 {
		return "", "", err
	}
	id := crud.Str(res.Rows[0][0])
	nums, err := m.numbersText(ctx, cc, id)
	return id + " " + crud.Str(res.Rows[0][1]), nums, err
}

func (m *Module) installedID(ctx context.Context, cc, point, day string) (string, error) {
	return m.one(ctx, `SELECT equipment_id FROM techobj__installation WHERE company_code = ? AND point_id = ? AND valid_from <= ? AND valid_to >= ?`,
		cc, point, day, day)
}

// whereAction: MeterPoint.where {id} – Lage mit Wegbeschreibung, Zugang,
// Ansprechpartner, eingebautem Gerät und Nummern.
func (m *Module) whereAction(ctx context.Context, req sdk.Request) (sdk.Response, error) {
	var in struct {
		ID string `json:"id"`
	}
	if err := sdk.Decode(req.Payload, &in); err != nil {
		return sdk.Response{}, err
	}
	cc, id, ok := strings.Cut(in.ID, "|")
	if !ok {
		return sdk.Response{}, crud.Invalid("Messpunkt: id <BuKr>|<Messpunkt>")
	}
	if ok, err := sdk.CheckAccess(ctx, "TechObject", "read", cc); err != nil {
		return sdk.Response{}, err
	} else if !ok {
		return sdk.Response{}, fmt.Errorf("%w: keine Berechtigung im Buchungskreis %s", sdk.ErrPermissionDenied, cc)
	}
	name, err := m.one(ctx, "SELECT designation FROM techobj__point WHERE company_code = ? AND point_id = ?", cc, id)
	if err != nil {
		return sdk.Response{}, err
	}
	if name == "" {
		return sdk.Response{}, fmt.Errorf("%w: Messpunkt %s", sdk.ErrNotFound, id)
	}
	day := crud.KeyDate(ctx)
	loc, pos, err := m.pointLocationAt(ctx, cc, id, day)
	if err != nil {
		return sdk.Response{}, err
	}
	var rows [][]any
	add := func(k, v string) {
		if strings.TrimSpace(v) != "" {
			rows = append(rows, []any{k, v})
		}
	}
	if loc == "" {
		add("Lage", "keine Lage hinterlegt – im Abschnitt „Lage“ eintragen")
	} else {
		info, err := m.locationInfo(ctx, cc, loc)
		if err != nil {
			return sdk.Response{}, err
		}
		add("Lage", info.Path)
		add("Position", pos)
		add("Weg", info.Directions)
		add("Zugang", info.Access)
		add("Ansprechpartner", info.Contact)
	}
	eq, nums, err := m.installedAt(ctx, cc, id, day)
	if err != nil {
		return sdk.Response{}, err
	}
	if eq == "" {
		eq = "kein Gerät eingebaut"
	}
	add("Gerät", eq)
	add("Nummern", nums)
	roles, err := m.db.Query(ctx, "SELECT code, name FROM techobj__link_role WHERE company_code = ? AND show_in_where = ? AND is_active = ? ORDER BY sort_order, code",
		cc, true, true)
	if err != nil {
		return sdk.Response{}, err
	}
	for _, r := range roles.Rows {
		t, err := m.linkText(ctx, cc, "MeterPoint", id, crud.Str(r[0]), day)
		if err != nil {
			return sdk.Response{}, err
		}
		add(crud.Str(r[1]), t)
	}
	return sdk.Response{Payload: map[string]any{"message": id + " " + name,
		"table": map[string]any{"columns": []string{"", ""}, "rows": rows}}}, nil
}

// --- Lage des Messpunkts, Versorgungsbaum, Einbau -----------------------------------------

func (m *Module) pointLocation() *crud.Entity {
	return &crud.Entity{
		Object: "MeterPointLocation", Title: "Lage der Messpunkte", Icon: "icon-map-pin", Table: "techobj__point_location", Section: "Bestand",
		Keys: []string{"company_code", "point_id", "valid_from"}, TimeSlice: true,
		Order: "company_code, point_id, valid_from", Filters: []string{"company_code", "point_id", "location_id"},
		Events: true, CompanyCodeField: "company_code", EventFields: []string{"point_id", "location_id", "valid_from", "valid_to"},
		Fields: crud.WithTimeSlice(
			crud.Field{Key: "company_code", Label: "Buchungskreis", Short: "BuKr", Type: tText, Required: true, Listable: true, Immutable: true, Lookup: lookupCC},
			crud.Field{Key: "point_id", Label: "Messpunkt", Type: tText, Required: true, Listable: true, Immutable: true, Lookup: pointLookup},
			crud.Field{Key: "location_id", Label: "Lage", Type: tText, Required: true, Listable: true, Lookup: locationLookup},
			crud.Field{Key: "position", Label: "Position", Help: "Z. B. Platz 3 von links", Short: "Position", Type: tText, Listable: true},
		),
		Access:      access(),
		CheckRecord: checkWrite("MeterPoint"),
		Validate: func(ctx context.Context, rec, _ crud.Record) error {
			cc, point := crud.Str(rec["company_code"]), strings.TrimSpace(crud.Str(rec["point_id"]))
			loc := strings.TrimSpace(crud.Str(rec["location_id"]))
			rec["point_id"], rec["location_id"] = point, loc
			if ok, err := m.one(ctx, "SELECT 1 FROM techobj__location WHERE company_code = ? AND location_id = ?", cc, loc); err != nil {
				return err
			} else if ok == "" {
				return crud.Invalid("Lage %s gibt es im Buchungskreis %s nicht", loc, cc)
			}
			r, err := m.overlap(ctx, "techobj__point_location", "location_id", "company_code = ? AND point_id = ? AND valid_from <> ?",
				date(rec["valid_from"]), date(rec["valid_to"]), cc, point, date(rec["valid_from"]))
			if err != nil {
				return err
			}
			if r != nil {
				return crud.Invalid("%s liegt %s–%s bereits in %s – dort erst beenden", point, germanDate(date(r[1])), germanDate(date(r[2])), crud.Str(r[0]))
			}
			return nil
		},
	}
}

func (m *Module) pointRelation() *crud.Entity {
	return &crud.Entity{
		Object: "MeterPointRelation", Title: "Versorgungsbaum", Icon: "icon-git-branch", Table: "techobj__point_relation", Section: "Bestand",
		Keys: []string{"company_code", "parent_id", "child_id", "valid_from"}, TimeSlice: true,
		Order: "company_code, parent_id, child_id, valid_from", Filters: []string{"company_code", "parent_id", "child_id", "relation_type"},
		Events: true, CompanyCodeField: "company_code", EventFields: []string{"parent_id", "child_id", "relation_type", "valid_from", "valid_to"},
		Fields: crud.WithTimeSlice(
			crud.Field{Key: "company_code", Label: "Buchungskreis", Short: "BuKr", Type: tText, Required: true, Listable: true, Immutable: true, Lookup: lookupCC},
			crud.Field{Key: "parent_id", Label: "Übergeordneter Messpunkt", Help: "Z. B. Hauptzähler", Short: "Übergeordnet", Type: tText, Required: true, Listable: true, Immutable: true, Lookup: pointLookup},
			crud.Field{Key: "child_id", Label: "Untergeordneter Messpunkt", Short: "Untergeordnet", Type: tText, Required: true, Listable: true, Immutable: true, Lookup: pointLookup},
			crud.Field{Key: "relation_type", Label: "Beziehungsart", Short: "Art", Type: tText, Required: true, Listable: true, Lookup: catalogLookup("TechRelationType")},
			crud.Field{Key: "note", Label: "Bemerkung", Type: tText},
		),
		Access:      access(),
		CheckRecord: checkWrite("MeterPoint"),
		Validate:    m.checkRelation,
	}
}

func (m *Module) checkRelation(ctx context.Context, rec, _ crud.Record) error {
	cc := crud.Str(rec["company_code"])
	parent, child := strings.TrimSpace(crud.Str(rec["parent_id"])), strings.TrimSpace(crud.Str(rec["child_id"]))
	rec["parent_id"], rec["child_id"], rec["relation_type"] = parent, child, trimUpper(rec["relation_type"])
	from, to := date(rec["valid_from"]), date(rec["valid_to"])
	if strings.EqualFold(parent, child) {
		return crud.Invalid("Ein Messpunkt kann nicht an sich selbst hängen")
	}
	for _, p := range []string{parent, child} {
		if ok, err := m.one(ctx, "SELECT 1 FROM techobj__point WHERE company_code = ? AND point_id = ?", cc, p); err != nil {
			return err
		} else if ok == "" {
			return crud.Invalid("Messpunkt %s gibt es im Buchungskreis %s nicht", p, cc)
		}
	}
	if err := m.requireCatalog(ctx, "relation_type", "Beziehungsart", cc, rec["relation_type"]); err != nil {
		return err
	}
	// Höchstens ein übergeordneter Messpunkt je Zeitpunkt.
	r, err := m.overlap(ctx, "techobj__point_relation", "parent_id", "company_code = ? AND child_id = ? AND NOT (parent_id = ? AND valid_from = ?)",
		from, to, cc, child, parent, from)
	if err != nil {
		return err
	}
	if r != nil {
		return crud.Invalid("%s hängt %s–%s bereits an %s – dort erst beenden", child, germanDate(date(r[1])), germanDate(date(r[2])), crud.Str(r[0]))
	}
	// Kein Kreis: parent darf im Zeitraum nicht (mittelbar) unter child hängen.
	seen := map[string]bool{parent: true}
	for cur := parent; ; {
		up, err := m.one(ctx, `SELECT parent_id FROM techobj__point_relation WHERE company_code = ? AND child_id = ? AND valid_from <= ? AND valid_to >= ?`,
			cc, cur, to, from)
		if err != nil {
			return err
		}
		if up == "" {
			return nil
		}
		if strings.EqualFold(up, child) {
			return crud.Invalid("%s hängt im Zeitraum selbst unter %s – kein Kreis", parent, child)
		}
		if seen[up] {
			return nil
		}
		seen[up], cur = true, up
	}
}

func (m *Module) installation() *crud.Entity {
	return &crud.Entity{
		Object: "MeterInstallation", Title: "Einbau", Icon: "icon-tool", Table: "techobj__installation", Section: "Bestand",
		Keys: []string{"company_code", "point_id", "equipment_id", "valid_from"}, TimeSlice: true,
		Order: "company_code, point_id, valid_from", Filters: []string{"company_code", "point_id", "equipment_id"},
		Events: true, CompanyCodeField: "company_code", EventFields: []string{"point_id", "equipment_id", "valid_from", "valid_to"},
		Fields: crud.WithTimeSlice(
			crud.Field{Key: "company_code", Label: "Buchungskreis", Short: "BuKr", Type: tText, Required: true, Listable: true, Immutable: true, Lookup: lookupCC},
			crud.Field{Key: "point_id", Label: "Messpunkt", Type: tText, Required: true, Listable: true, Immutable: true, Lookup: pointLookup},
			crud.Field{Key: "equipment_id", Label: "Gerät (technisches Objekt)", Short: "Gerät", Type: tText, Required: true, Listable: true, Immutable: true, Lookup: equipmentLookup},
			crud.Field{Key: "note", Label: "Bemerkung", Type: tText, Listable: true},
		),
		Access:      access(),
		CheckRecord: checkWrite("MeterPoint"),
		Validate:    m.checkInstallation,
	}
}

func (m *Module) checkInstallation(ctx context.Context, rec, _ crud.Record) error {
	cc := crud.Str(rec["company_code"])
	point, eq := strings.TrimSpace(crud.Str(rec["point_id"])), strings.TrimSpace(crud.Str(rec["equipment_id"]))
	rec["point_id"], rec["equipment_id"] = point, eq
	from, to := date(rec["valid_from"]), date(rec["valid_to"])
	want, err := m.db.Query(ctx, "SELECT COALESCE(object_class, '') FROM techobj__point WHERE company_code = ? AND point_id = ?", cc, point)
	if err != nil {
		return err
	}
	if len(want.Rows) == 0 {
		return crud.Invalid("Messpunkt %s gibt es im Buchungskreis %s nicht", point, cc)
	}
	res, err := m.db.Query(ctx, `SELECT e.object_class, COALESCE(c.is_meter, false) FROM techobj__equipment e
		LEFT JOIN techobj__object_class c ON c.company_code = e.company_code AND c.code = e.object_class
		WHERE e.company_code = ? AND e.equipment_id = ?`, cc, eq)
	if err != nil {
		return err
	}
	if len(res.Rows) == 0 {
		return crud.Invalid("Gerät %s gibt es im Buchungskreis %s nicht", eq, cc)
	}
	class := crud.Str(res.Rows[0][0])
	if !crud.AsBool(res.Rows[0][1]) {
		return crud.Invalid("%s gehört zur Objektklasse %s – kein Zähler (Objektklassen: „Zähler“ ankreuzen)", eq, class)
	}
	if w := crud.Str(want.Rows[0][0]); w != "" && w != class {
		return crud.Invalid("Messpunkt %s verlangt Geräte der Objektklasse %s, %s ist %s", point, w, eq, class)
	}
	r, err := m.overlap(ctx, "techobj__installation", "equipment_id", "company_code = ? AND point_id = ? AND NOT (equipment_id = ? AND valid_from = ?)",
		from, to, cc, point, eq, from)
	if err != nil {
		return err
	}
	if r != nil {
		return crud.Invalid("In %s ist %s–%s bereits %s eingebaut – dort erst ausbauen (oder „Zählertausch …“)", point,
			germanDate(date(r[1])), germanDate(date(r[2])), crud.Str(r[0]))
	}
	r, err = m.overlap(ctx, "techobj__installation", "point_id", "company_code = ? AND equipment_id = ? AND NOT (point_id = ? AND valid_from = ?)",
		from, to, cc, eq, point, from)
	if err != nil {
		return err
	}
	if r != nil {
		return crud.Invalid("%s ist %s–%s bereits in %s eingebaut", eq, germanDate(date(r[1])), germanDate(date(r[2])), crud.Str(r[0]))
	}
	return nil
}

// --- Zählertausch ----------------------------------------------------------------------

// replaceAction: MeterPoint.replace {id, data: {rp_date, rp_number | rp_equipment,
// rp_old | rp_unknown, rp_new, rp_type}}.
func (m *Module) replaceAction(ctx context.Context, req sdk.Request) (sdk.Response, error) {
	var in struct {
		ID   string `json:"id"`
		Data struct {
			Date      string `json:"rp_date"`
			Number    string `json:"rp_number"`
			Equipment string `json:"rp_equipment"`
			Old       string `json:"rp_old"`
			Unknown   any    `json:"rp_unknown"`
			New       string `json:"rp_new"`
			Type      string `json:"rp_type"`
		} `json:"data"`
	}
	if err := sdk.Decode(req.Payload, &in); err != nil {
		return sdk.Response{}, err
	}
	cc, point, ok := strings.Cut(in.ID, "|")
	if !ok {
		return sdk.Response{}, crud.Invalid("Messpunkt: id <BuKr>|<Messpunkt>")
	}
	if err := requireWrite(ctx, "MeterPoint", "update", cc); err != nil {
		return sdk.Response{}, err
	}
	day, err := crud.ParseDate(in.Data.Date)
	if err != nil || in.Data.Date == "" {
		return sdk.Response{}, crud.Invalid("Tauschdatum ist Pflicht")
	}
	var msg string
	err = m.db.InTx(ctx, nil, func(ctx context.Context) error {
		_, msg, err = m.replaceMeter(ctx, meterSwap{cc: cc, point: point, day: day, number: in.Data.Number, equipment: in.Data.Equipment,
			oldValues: in.Data.Old, oldUnknown: crud.AsBool(in.Data.Unknown), newValues: in.Data.New, readingType: in.Data.Type})
		return err
	})
	if err != nil {
		return sdk.Response{}, err
	}
	return sdk.Response{Payload: map[string]any{"message": "Zählertausch " + point + ": " + msg}}, nil
}

// meterSwap: ein Zählertausch. Das neue Gerät steht als equipment fest oder ergibt sich aus
// seiner Nummer; Stände wie bei recordValues.
type meterSwap struct {
	cc, point, day       string
	number, equipment    string
	oldValues, newValues string
	oldUnknown           bool
	readingType          string         // leer = Vorschläge der Ablesearten
	reading              map[string]any // weitere Angaben an beiden Ablesungen (Ableser, Quelle)
}

// replaceMeter tauscht in einem Schritt (in der Transaktion des Aufrufers): Endstand des alten
// Geräts (Ausbau), Einbau bis zum Vortag beenden, neues Gerät ab dem Tauschtag einbauen,
// Anfangsstand (Einbau). Messpunkt, Lage und Verknüpfungen bleiben. Ergebnis: neues Gerät, Text.
func (m *Module) replaceMeter(ctx context.Context, s meterSwap) (string, string, error) {
	s.number, s.equipment = strings.TrimSpace(s.number), strings.TrimSpace(s.equipment)
	if s.equipment == "" && s.number == "" {
		return "", "", crud.Invalid("Neue Zählernummer oder neues Gerät ist Pflicht")
	}
	if s.equipment != "" && s.number != "" {
		return "", "", crud.Invalid("Entweder neue Zählernummer oder neues Gerät angeben")
	}
	if s.oldUnknown && strings.TrimSpace(s.oldValues) != "" {
		return "", "", crud.Invalid("Endstand angegeben und „Endstand unbekannt“ angekreuzt")
	}
	oldEq, err := m.installedID(ctx, s.cc, s.point, s.day)
	if err != nil {
		return "", "", err
	}
	if oldEq != "" && oldEq == s.equipment {
		return "", "", crud.Invalid("%s ist bereits eingebaut", oldEq)
	}
	removeType, installType := trimUpper(s.readingType), trimUpper(s.readingType)
	for role, v := range map[string]*string{"REMOVE": &removeType, "INSTALL": &installType} {
		if *v != "" {
			continue
		}
		if *v, err = m.one(ctx, "SELECT code FROM techobj__reading_type WHERE company_code = ? AND replace_role = ? AND is_active = ? ORDER BY sort_order",
			s.cc, role, true); err != nil {
			return "", "", err
		}
		if *v == "" {
			return "", "", crud.Invalid("Keine Ableseart mit Vorschlag beim Zählertausch %s – Einstellungen → Ablesearten (oder Ableseart angeben)", role)
		}
	}
	if oldEq != "" {
		later, err := m.db.Query(ctx, `SELECT MAX(r.read_on) FROM techobj__reading r WHERE r.company_code = ? AND r.equipment_id = ? AND r.read_on > ?
			AND NOT EXISTS (SELECT 1 FROM techobj__reading_status s WHERE s.company_code = r.company_code AND s.code = r.status AND s.is_rejected)`, s.cc, oldEq, s.day)
		if err != nil {
			return "", "", err
		}
		if len(later.Rows) > 0 && date(later.Rows[0][0]) != "" {
			return "", "", crud.Invalid("%s hat noch eine Ablesung vom %s – der Tausch kann nicht davor liegen (oder die Ablesung verwerfen)", oldEq, germanDate(date(later.Rows[0][0])))
		}
	}
	newEq := s.equipment
	var msg []string
	if newEq == "" {
		var created bool
		if newEq, created, err = m.successor(ctx, s.cc, oldEq, s.number, s.day); err != nil {
			return "", "", err
		}
		if created {
			msg = append(msg, fmt.Sprintf("%s mit Nummer %s angelegt", newEq, s.number))
		}
	}
	if oldEq != "" {
		res, err := m.db.Query(ctx, `SELECT valid_from FROM techobj__installation WHERE company_code = ? AND point_id = ? AND equipment_id = ?
			AND valid_from <= ? AND valid_to >= ?`, s.cc, s.point, oldEq, s.day, s.day)
		if err != nil || len(res.Rows) == 0 {
			return "", "", err
		}
		prev, note := dayBefore(s.day), ""
		if date(res.Rows[0][0]) > prev {
			return "", "", crud.Invalid("%s wurde erst am %s eingebaut", oldEq, germanDate(date(res.Rows[0][0])))
		}
		if s.oldUnknown {
			note = "Endstand unbekannt"
		} else if err := m.recordValues(ctx, s.cc, oldEq, s.point, s.day, removeType, s.oldValues, false, s.reading); err != nil {
			return "", "", fmt.Errorf("Endstand %s: %w", oldEq, err)
		}
		if _, err := m.db.Exec(ctx, `UPDATE techobj__installation SET valid_to = ?, note = COALESCE(?, note) WHERE company_code = ? AND point_id = ? AND equipment_id = ?
			AND valid_from <= ? AND valid_to >= ?`, prev, nilIfEmpty(note), s.cc, s.point, oldEq, s.day, s.day); err != nil {
			return "", "", err
		}
		msg = append(msg, strings.TrimSuffix(fmt.Sprintf("%s ausgebaut zum %s, %s", oldEq, germanDate(prev), note), ", "))
	}
	if _, err := m.create(ctx, "MeterInstallation", map[string]any{"data": map[string]any{
		"company_code": s.cc, "point_id": s.point, "equipment_id": newEq, "valid_from": s.day, "valid_to": crud.DateMax}}); err != nil {
		return "", "", err
	}
	if err := m.recordValues(ctx, s.cc, newEq, s.point, s.day, installType, s.newValues, true, s.reading); err != nil {
		return "", "", fmt.Errorf("Anfangsstand %s: %w", newEq, err)
	}
	msg = append(msg, fmt.Sprintf("%s eingebaut ab %s", newEq, germanDate(s.day)))
	return newEq, strings.Join(msg, ", "), nil
}

// successor: das neue Gerät zu seiner Nummer – ein vorhandenes derselben Objektklasse oder ein
// neues wie das alte (Typ, Eigentum, Zählwerke). Nummernart wie beim alten, sonst die erste im Katalog.
func (m *Module) successor(ctx context.Context, cc, oldEq, number, day string) (string, bool, error) {
	if oldEq == "" {
		return "", false, crud.Invalid("Kein Gerät eingebaut, nach dem sich ein neues anlegen lässt – das neue Gerät erst unter „Technische Objekte“ anlegen")
	}
	old, err := m.db.Query(ctx, "SELECT object_class, type_id, designation, ownership FROM techobj__equipment WHERE company_code = ? AND equipment_id = ?", cc, oldEq)
	if err != nil {
		return "", false, err
	}
	if len(old.Rows) == 0 {
		return "", false, fmt.Errorf("%w: Gerät %s", sdk.ErrNotFound, oldEq)
	}
	o := old.Rows[0]
	if same, err := m.hasNumber(ctx, cc, oldEq, number); err != nil {
		return "", false, err
	} else if same {
		return "", false, crud.Invalid("%s ist die Nummer des bisherigen Geräts %s", number, oldEq)
	}
	res, err := m.db.Query(ctx, `SELECT n.equipment_id, n.number FROM techobj__equipment_number n
		JOIN techobj__equipment e ON e.company_code = n.company_code AND e.equipment_id = n.equipment_id
		WHERE n.company_code = ? AND e.object_class = ? ORDER BY n.equipment_id`, cc, o[0])
	if err != nil {
		return "", false, err
	}
	for _, r := range res.Rows {
		if sameNumber(crud.Str(r[1]), number) {
			return crud.Str(r[0]), false, nil
		}
	}
	typ, err := m.one(ctx, `SELECT n.number_type FROM techobj__equipment_number n LEFT JOIN techobj__number_type t ON t.company_code = n.company_code AND t.code = n.number_type
		WHERE n.company_code = ? AND n.equipment_id = ? ORDER BY t.sort_order, n.number_type`, cc, oldEq)
	if err != nil {
		return "", false, err
	}
	if typ == "" {
		if typ, err = m.one(ctx, "SELECT code FROM techobj__number_type WHERE company_code = ? AND is_active = ? ORDER BY sort_order, code", cc, true); err != nil {
			return "", false, err
		}
	}
	resp, err := m.create(ctx, "TechObject", map[string]any{"data": map[string]any{"company_code": cc, "object_class": crud.Str(o[0]), "type_id": crud.Str(o[1]),
		"designation": crud.Str(o[2]), "ownership": crud.Str(o[3]), "valid_from": day, "valid_to": crud.DateMax}})
	if err != nil {
		return "", false, err
	}
	var rec map[string]any
	if err := sdk.Decode(resp.Payload, &rec); err != nil {
		return "", false, err
	}
	id := crud.Str(rec["equipment_id"])
	// Zählwerke wie beim alten Gerät, nicht nur nach der Vorlage des Typs
	if _, err := m.db.Exec(ctx, "DELETE FROM techobj__register WHERE company_code = ? AND equipment_id = ?", cc, id); err != nil {
		return "", false, err
	}
	if _, err := m.db.Exec(ctx, `INSERT INTO techobj__register (company_code, equipment_id, register_code, designation, unit, decimals, overflow, factor)
		SELECT company_code, ?, register_code, designation, unit, decimals, overflow, factor FROM techobj__register WHERE company_code = ? AND equipment_id = ?`, id, cc, oldEq); err != nil {
		return "", false, err
	}
	_, err = m.create(ctx, "TechObjectNumber", map[string]any{"data": map[string]any{"company_code": cc, "equipment_id": id, "number_type": typ, "number": number}})
	return id, true, err
}

// sameNumber: gleiche Nummer, auch wenn jemand Leerzeichen, Striche oder Kleinbuchstaben tippt.
func sameNumber(a, b string) bool {
	norm := func(s string) string {
		return strings.Map(func(r rune) rune {
			if strings.ContainsRune(" -./", r) {
				return -1
			}
			return r
		}, strings.ToUpper(s))
	}
	return norm(a) != "" && norm(a) == norm(b)
}

func (m *Module) hasNumber(ctx context.Context, cc, eq, number string) (bool, error) {
	res, err := m.db.Query(ctx, "SELECT number FROM techobj__equipment_number WHERE company_code = ? AND equipment_id = ?", cc, eq)
	if err != nil {
		return false, err
	}
	for _, r := range res.Rows {
		if sameNumber(crud.Str(r[0]), number) {
			return true, nil
		}
	}
	return false, nil
}

// recordValues: Stände aus „123,4“ (einziges Zählwerk) oder „HT=1; NT=2“ als
// Ablesungen speichern; leer = 0 nur beim Einbau (zero), sonst Pflicht.
func (m *Module) recordValues(ctx context.Context, cc, eq, point, day, typ, text string, zero bool, extra map[string]any) error {
	res, err := m.db.Query(ctx, "SELECT register_code FROM techobj__register WHERE company_code = ? AND equipment_id = ? ORDER BY register_code", cc, eq)
	if err != nil {
		return err
	}
	var regs []string
	for _, r := range res.Rows {
		regs = append(regs, crud.Str(r[0]))
	}
	if len(regs) == 0 {
		return crud.Invalid("%s hat keine Zählwerke – erst unter „Zählwerke“ anlegen", eq)
	}
	values := map[string]string{}
	text = strings.TrimSpace(text)
	switch {
	case text == "" && zero:
		for _, r := range regs {
			values[r] = "0"
		}
	case text == "":
		return crud.Invalid("Stand fehlt (Zählwerke %s)", strings.Join(regs, ", "))
	case !strings.Contains(text, "="):
		if len(regs) != 1 {
			return crud.Invalid("mehrere Zählwerke (%s) – Stände als %s=…; angeben", strings.Join(regs, ", "), regs[0])
		}
		values[regs[0]] = text
	default:
		for _, part := range strings.FieldsFunc(text, func(r rune) bool { return r == ';' || r == '\n' }) {
			k, v, ok := strings.Cut(part, "=")
			if !ok {
				return crud.Invalid("%q: Zählwerk=Stand", strings.TrimSpace(part))
			}
			values[trimUpper(k)] = strings.TrimSpace(v)
		}
	}
	for reg, v := range values {
		data := map[string]any{"company_code": cc, "equipment_id": eq, "register_code": reg, "read_on": day, "reading_type": typ,
			"value": toFloat(v), "point_id": point}
		maps.Copy(data, extra)
		if _, err := m.create(ctx, "MeterReading", map[string]any{"data": data}); err != nil {
			return err
		}
	}
	return nil
}

// pointFormState: „Misst für“ nur beim Anlegen; Auswahl der Objekte je Art aus dem anderen Modul.
func (m *Module) pointFormState(ctx context.Context, req metamodel.FormStateRequest) (metamodel.FormState, error) {
	if req.Mode == "action" && req.Action == "assignContract" {
		return m.contractFormState(ctx, req)
	}
	st := metamodel.FormState{Fields: map[string]metamodel.FieldState{}}
	if req.Mode != "create" {
		hidden := metamodel.FieldState{Visible: new(false)}
		st.Fields["measures_type"], st.Fields["measures_id"] = hidden, hidden
		return st, nil
	}
	cc, typ := strings.TrimSpace(req.Values["company_code"]), strings.ToUpper(strings.TrimSpace(req.Values["measures_type"]))
	if cc == "" || typ == "" {
		return st, nil
	}
	opts, err := m.targetOptions(ctx, cc, typ, "")
	if err != nil {
		return st, err
	}
	st.Fields["measures_id"] = metamodel.FieldState{Options: opts}
	return st, nil
}

// userRole: Rolle für „misst für“ zur Objektart – erste aktive Rolle mit Kennzeichen
// Nutzer, die diese Art erlaubt (Katalog Rollen der Verknüpfung, nicht hartkodiert).
func (m *Module) userRole(ctx context.Context, cc, typ string) (string, error) {
	res, err := m.db.Query(ctx, "SELECT code, COALESCE(object_types, '') FROM techobj__link_role WHERE company_code = ? AND is_user = ? AND is_active = ? ORDER BY sort_order, code", cc, true, true)
	if err != nil {
		return "", err
	}
	for _, r := range res.Rows {
		if a := splitCodes(crud.Str(r[1])); len(a) == 0 || slices.Contains(a, typ) {
			return crud.Str(r[0]), nil
		}
	}
	return "", crud.Invalid("keine aktive Rolle mit Kennzeichen Nutzer für %s – Einstellungen → Rollen der Verknüpfung", typ)
}

// linkNewPoint: legt beim Anlegen die Verknüpfung „misst für“ an (ab Gültig ab des Messpunkts).
func (m *Module) linkNewPoint(ctx context.Context, rec crud.Record) error {
	typ, id := trimUpper(rec["measures_type"]), strings.TrimSpace(crud.Str(rec["measures_id"]))
	if typ == "" && id == "" {
		return nil
	}
	if typ == "" || id == "" {
		return crud.Invalid("Misst für: Art und Objekt angeben (oder beides leer lassen)")
	}
	cc := crud.Str(rec["company_code"])
	role, err := m.userRole(ctx, cc, typ)
	if err != nil {
		return err
	}
	l := crud.Record{"company_code": cc, "source_kind": "MeterPoint", "source_id": rec["point_id"], "role_code": role,
		"object_type": typ, "object_id": id, "valid_from": rec["valid_from"], "valid_to": crud.DateMax}
	if err := m.checkLink(ctx, l, nil); err != nil {
		return err
	}
	_, err = m.db.Exec(ctx, `INSERT INTO techobj__link (company_code, source_kind, source_id, role_code, object_type, object_id, valid_from, valid_to)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?)`, l["company_code"], l["source_kind"], l["source_id"], l["role_code"], l["object_type"], l["object_id"], l["valid_from"], l["valid_to"])
	return err
}

// Umrechnung (Zeitscheibe, seit 0.6.2): Gas wird in m³ erfasst und in kWh
// abgerechnet – Brennwert und Zustandszahl stehen auf der Versorgerrechnung.
func (m *Module) conversion() *crud.Entity {
	return &crud.Entity{
		Object: "MeterConversion", Title: "Umrechnung der Messpunkte", Icon: "icon-repeat", Table: "techobj__conversion", Section: "Bestand",
		Keys: []string{"company_code", "point_id", "valid_from"}, TimeSlice: true,
		Order: "company_code, point_id, valid_from", Filters: []string{"company_code", "point_id", "unit"},
		Events: true, CompanyCodeField: "company_code", EventFields: []string{"point_id", "valid_from", "valid_to", "factor"},
		Fields: crud.WithTimeSlice(
			crud.Field{Key: "company_code", Label: "Buchungskreis", Short: "BuKr", Type: tText, Required: true, Listable: true, Immutable: true, Lookup: lookupCC},
			crud.Field{Key: "point_id", Label: "Messpunkt", Type: tText, Required: true, Listable: true, Immutable: true, Lookup: pointLookup},
			crud.Field{Key: "calorific_value", Label: "Brennwert", Help: "KWh je m³, lt. Rechnung", Short: "Brennwert", Type: tNum, Listable: true},
			crud.Field{Key: "z_number", Label: "Zustandszahl", Help: "Lt. Rechnung; leer = 1", Short: "Z-Zahl", Type: tNum, Listable: true},
			crud.Field{Key: "factor", Label: "Umrechnungsfaktor", Help: "Leer = Brennwert × Zustandszahl", Short: "Faktor", Type: tNum, Listable: true},
			crud.Field{Key: "unit", Label: "Abrechnungseinheit", Help: "Leer = aus der Sparte", Short: "Einheit", Type: tText, Listable: true, Lookup: catalogLookup("TechUnit")},
			crud.Field{Key: "source", Label: "Herkunft", Help: "Z. B. Rechnung 2025 Stadtwerke", Short: "Herkunft", Type: tText, Listable: true},
			crud.Field{Key: "note", Label: "Bemerkung", Type: tArea},
			crud.Field{Key: "changed_at", Label: "Geändert am", Type: tText, ReadOnly: true},
			crud.Field{Key: "changed_by", Label: "Geändert von", Type: tText, ReadOnly: true, Lookup: crud.LookupUser},
		),
		Access:      access(),
		CheckRecord: checkWrite("MeterPoint"),
		Validate: func(ctx context.Context, rec, _ crud.Record) error {
			cc, point := crud.Str(rec["company_code"]), strings.TrimSpace(crud.Str(rec["point_id"]))
			rec["point_id"], rec["unit"] = point, nilIfEmpty(trimUpper(rec["unit"]))
			if ok, err := m.one(ctx, "SELECT 1 FROM techobj__point WHERE company_code = ? AND point_id = ?", cc, point); err != nil {
				return err
			} else if ok == "" {
				return crud.Invalid("Messpunkt %s gibt es im Buchungskreis %s nicht", point, cc)
			}
			empty := func(k string) bool { return rec[k] == nil || crud.Str(rec[k]) == "" }
			if empty("factor") && empty("calorific_value") {
				return crud.Invalid("Brennwert oder Umrechnungsfaktor angeben")
			}
			for _, k := range []string{"factor", "calorific_value", "z_number"} {
				if !empty(k) && toFloat(rec[k]) <= 0 {
					return crud.Invalid("%s muss größer als 0 sein", map[string]string{"factor": "Faktor", "calorific_value": "Brennwert", "z_number": "Zustandszahl"}[k])
				}
			}
			r, err := m.overlap(ctx, "techobj__conversion", "point_id", "company_code = ? AND point_id = ? AND valid_from <> ?",
				date(rec["valid_from"]), date(rec["valid_to"]), cc, point, date(rec["valid_from"]))
			if err != nil {
				return err
			}
			if r != nil {
				return crud.Invalid("Für %s gilt %s–%s bereits eine Umrechnung – dort erst beenden", point, germanDate(date(r[1])), germanDate(date(r[2])))
			}
			m.stamp(ctx, rec)
			return m.requireCatalog(ctx, "unit", "Einheit", cc, rec["unit"])
		},
	}
}
