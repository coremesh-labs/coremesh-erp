package techobj

import (
	"context"
	"math"
	"strconv"
	"strings"
	"time"

	"github.com/coremesh-labs/coremesh/pkg/sdk/crud"
	"github.com/coremesh-labs/coremesh/pkg/sdk/metamodel"
	"github.com/coremesh-labs/coremesh/pkg/sdk/module"
)

// --- Ablesungen ------------------------------------------------------------------------

// Eine Ablesung ist ein neutrales Faktum je Zählwerk und Tag: welcher Stand,
// welche Ableseart, wer, woher, an wen gemeldet. Der fachliche Schlüssel
// (Gerät, Zählwerk, Tag, Ableseart) macht erneutes Senden – etwa aus einer
// Offline-Erfassung am Tablet – unschädlich: es gibt keine Dubletten.

func (m *Module) reading() *crud.Entity {
	return &crud.Entity{
		Object: "MeterReading", Title: "Ablesungen", Icon: "icon-edit", Table: "techobj__reading", Section: "Bestand",
		Keys:    []string{"company_code", "equipment_id", "register_code", "read_on", "reading_type"},
		Order:   "company_code, equipment_id, register_code, read_on",
		Filters: []string{"company_code", "equipment_id", "register_code", "point_id", "reading_type", "status", "object", "object_id", "plant", "medium", "year", "ownership"},
		Search:  []string{"reader", "source", "reported_to", "note"},
		// Stände zu einem Objekt eines anderen Moduls (seit 0.5.1, z. B. Mietobjekt):
		// über die Verknüpfungen des Messpunkts, die am Ablesetag galten.
		FilterExpr: map[string]func(v any) (string, []any){
			"object_id": func(v any) (string, []any) {
				return readingLinkExists("l.object_id = ?"), []any{strings.TrimSpace(crud.Str(v))}
			},
			// Stände der Messpunkte einer Anlage und ihrer Teilanlagen (seit 0.6.0)
			"plant": func(v any) (string, []any) {
				return plantPointsExists("techobj__reading.company_code", "?", readingPoint, "techobj__reading.read_on"), []any{strings.TrimSpace(crud.Str(v))}
			},
			"year": func(v any) (string, []any) {
				return "read_on LIKE ?", []any{strings.TrimSpace(crud.Str(v)) + "-%"}
			},
			"ownership": func(v any) (string, []any) {
				return `equipment_id IN (SELECT equipment_id FROM techobj__equipment WHERE company_code = techobj__reading.company_code AND ownership = ?)`, []any{trimUpper(v)}
			},
			// Stände einer Sparte (Kategorie des Messpunkts)
			"medium": func(v any) (string, []any) {
				return `EXISTS (SELECT 1 FROM techobj__point p WHERE p.company_code = techobj__reading.company_code AND p.point_id = ` + readingPoint + ` AND p.medium = ?)`, []any{trimUpper(v)}
			},
			"object": func(v any) (string, []any) {
				return readingLinkExists(`l.object_type IN (SELECT o.code FROM techobj__link_object o WHERE o.company_code = l.company_code AND o.service_object = ?)`),
					[]any{strings.TrimSpace(crud.Str(v))}
			},
		},
		Events: true, CompanyCodeField: "company_code", EventFields: []string{"equipment_id", "register_code", "read_on", "reading_type", "point_id", "status"},
		Fields: []crud.Field{
			{Key: "company_code", Label: "Buchungskreis", Short: "BuKr", Type: tText, Required: true, Listable: true, Immutable: true, Lookup: lookupCC},
			{Key: "equipment_id", Label: "Gerät (technisches Objekt)", Short: "Gerät", Type: tText, Required: true, Listable: true, Immutable: true, Lookup: equipmentLookup},
			{Key: "register_code", Label: "Zählwerk", Type: tText, Required: true, Listable: true, Immutable: true},
			{Key: "read_on", Label: "Abgelesen am", Short: "Datum", Type: tDate, Required: true, Listable: true, Immutable: true},
			{Key: "reading_type", Label: "Ableseart", Short: "Art", Type: tText, Required: true, Listable: true, Immutable: true, Lookup: catalogLookup("TechReadingType")},
			{Key: "value", Label: "Stand", Type: tNum, Required: true, Listable: true},
			{Key: "consumption", Label: "Verbrauch seit voriger Ablesung", Help: "Mit Faktor des Zählwerks", Short: "Verbrauch", Type: tNum, Virtual: true, ReadOnly: true, Listable: true},
			{Key: "unit", Label: "Einheit", Type: tText, Virtual: true, ReadOnly: true, Listable: true, Lookup: catalogLookup("TechUnit")},
			// seit 0.6.2: zweite Zahl in der Abrechnungseinheit der Sparte (Gas: m³ → kWh)
			{Key: "billing", Label: "Verbrauch in Abrechnungseinheit", Help: "Lt. Rechnung, sonst Verbrauch × Umrechnung des Messpunkts", Short: "Abgerechnet", Type: tNum, Virtual: true, ReadOnly: true, Listable: true},
			{Key: "billing_unit", Label: "Abrechnungseinheit", Short: "Einh.", Type: tText, Virtual: true, ReadOnly: true, Listable: true, Lookup: catalogLookup("TechUnit")},
			{Key: "billed_value", Label: "Abgerechneter Verbrauch lt. Rechnung", Help: "Z. B. kWh; leer = umrechnen", Short: "lt. Rechnung", Type: tNum},
			{Key: "read_time", Label: "Uhrzeit", Help: "Optional, HH:MM", Short: "Uhrzeit", Type: tText},
			{Key: "point_id", Label: "Messpunkt", Help: "Leer = aus dem Einbau am Tag", Short: "Messpunkt", Type: tText, Listable: true, Lookup: pointLookup},
			{Key: "reader", Label: "Abgelesen von", Help: "Person, Versorger, Messdienst", Short: "Ableser", Type: tText, Listable: true},
			{Key: "source", Label: "Herkunft", Help: "Z. B. Foto, Abrechnung 2024, Tabelle Ablesewerte.ods", Short: "Herkunft", Type: tText},
			{Key: "reported_to", Label: "Gemeldet an", Help: "Versorger, Kunden-/Vertragskontonummer", Short: "Gemeldet an", Type: tText},
			{Key: "reported_on", Label: "Gemeldet am", Type: tDate, Listable: true},
			{Key: "report_document", Label: "Mitteilung im DMS", Short: "Mitteilung", Type: tText, ReadOnly: true},
			{Key: "report_mail", Label: "Mitteilung im Postausgang", Help: "„Gemeldet am“ steht erst nach dem Senden", Short: "Mail", Type: tText, ReadOnly: true},
			{Key: "status", Label: "Status", Type: tText, Listable: true, Lookup: catalogLookup("TechReadingStatus")},
			{Key: "note", Label: "Bemerkung", Type: tArea},
			{Key: "changed_at", Label: "Geändert am", Type: tText, ReadOnly: true},
			{Key: "changed_by", Label: "Geändert von", Type: tText, ReadOnly: true, Lookup: crud.LookupUser},
			{Key: "object", Label: "Object des anderen Moduls", Help: "Z. B. RentObject", Type: tText, FilterOnly: true},
			{Key: "object_id", Label: "Objekt des anderen Moduls", Help: "ID, z. B. Mietobjekt", Type: tText, FilterOnly: true},
			{Key: "plant", Label: "Anlage (mit Teilanlagen)", Type: tText, FilterOnly: true, Lookup: plantLookup},
			{Key: "medium", Label: "Sparte", Type: tText, FilterOnly: true, Lookup: catalogLookup("TechMedium")},
			{Key: "year", Label: "Jahr", Help: "Z. B. 2025", Short: "Jahr", Type: tText, FilterOnly: true},
			{Key: "ownership", Label: "Eigentum / Betrieb", Short: "Eigentum", Type: tText, FilterOnly: true, Lookup: catalogLookup("TechOwnership")},
		},
		Sections: []metamodel.SectionDefinition{
			{Key: "dokumente", Title: "Foto / Beleg", Documents: true},
		},
		Access: access(),
		// seit 0.9.0: Modul „Ablesen“ der App (Nachrichtenart ABLESUNG im Export)
		Routes:      map[string]module.HandlerFunc{"appRound": m.appRoundAction, "appReading": m.appReadingAction, "appFollowUp": m.appFollowUpAction, "mailResult": m.mailResultAction},
		CheckRecord: checkWrite("MeterReading"),
		Validate:    m.checkReading,
		Decorate:    m.decorateReading,
	}
}

func (m *Module) checkReading(ctx context.Context, rec, old crud.Record) error {
	cc, eq := crud.Str(rec["company_code"]), strings.TrimSpace(crud.Str(rec["equipment_id"]))
	reg := trimUpper(rec["register_code"])
	rec["equipment_id"], rec["register_code"], rec["reading_type"] = eq, reg, trimUpper(rec["reading_type"])
	day, err := crud.ParseDate(rec["read_on"])
	if err != nil {
		return err
	}
	rec["read_on"] = day
	if day > time.Now().Format("2006-01-02") {
		return crud.Invalid("Ablesedatum %s liegt in der Zukunft", germanDate(day))
	}
	res, err := m.db.Query(ctx, "SELECT overflow FROM techobj__register WHERE company_code = ? AND equipment_id = ? AND register_code = ?", cc, eq, reg)
	if err != nil {
		return err
	}
	if len(res.Rows) == 0 {
		return crud.Invalid("Zählwerk %s gibt es bei %s nicht (Abschnitt „Zählwerke“ am Gerät)", reg, eq)
	}
	overflow := toFloat(res.Rows[0][0])
	if err := m.requireCatalog(ctx, "reading_type", "Ableseart", cc, rec["reading_type"]); err != nil {
		return err
	}
	value := toFloat(rec["value"])
	if value < 0 {
		return crud.Invalid("Stand darf nicht negativ sein")
	}
	if overflow > 0 && value >= overflow {
		return crud.Invalid("Stand %s erreicht den Überlauf %s des Zählwerks", fmtNum(value), fmtNum(overflow))
	}
	if t := strings.TrimSpace(crud.Str(rec["read_time"])); t != "" {
		if _, err := time.Parse("15:04", t); err != nil {
			return crud.Invalid("Uhrzeit %q: HH:MM", t)
		}
		rec["read_time"] = t
	} else {
		rec["read_time"] = nil
	}
	point := strings.TrimSpace(crud.Str(rec["point_id"]))
	if point == "" {
		if point, err = m.one(ctx, `SELECT point_id FROM techobj__installation WHERE company_code = ? AND equipment_id = ? AND valid_from <= ? AND valid_to >= ?`,
			cc, eq, day, day); err != nil {
			return err
		}
	}
	rec["point_id"] = nilIfEmpty(point)
	rec["status"] = trimUpper(rec["status"])
	if crud.Str(rec["status"]) == "" {
		def, err := m.one(ctx, "SELECT code FROM techobj__reading_status WHERE company_code = ? AND is_default = ? AND is_active = ?", cc, true, true)
		if err != nil {
			return err
		}
		rec["status"] = nilIfEmpty(def)
	}
	if err := m.requireCatalog(ctx, "reading_status", "Status der Ablesung", cc, rec["status"]); err != nil {
		return err
	}
	rejected, err := m.one(ctx, "SELECT is_rejected FROM techobj__reading_status WHERE company_code = ? AND code = ?", cc, rec["status"])
	if err != nil {
		return err
	}
	if d := strings.TrimSpace(crud.Str(rec["reported_on"])); d != "" {
		if rec["reported_on"], err = crud.ParseDate(d); err != nil {
			return err
		}
	} else {
		rec["reported_on"] = nil
	}
	for _, k := range []string{"reader", "source", "reported_to"} {
		rec[k] = nilIfEmpty(strings.TrimSpace(crud.Str(rec[k])))
	}
	if !crud.AsBool(rejected) {
		if err := m.checkMonotonic(ctx, cc, eq, reg, day, crud.Str(rec["reading_type"]), value, overflow); err != nil {
			return err
		}
	}
	m.stamp(ctx, rec)
	return nil
}

// checkMonotonic: Ein Zählerstand fällt nicht – außer über den Überlauf. Am
// selben Tag (z. B. Versorgerwechsel und turnusmäßig) gelten beide Richtungen.
func (m *Module) checkMonotonic(ctx context.Context, cc, eq, reg, day, typ string, value, overflow float64) error {
	prev, err := m.db.Query(ctx, `SELECT read_on, value FROM techobj__reading WHERE company_code = ? AND equipment_id = ? AND register_code = ?
		AND NOT EXISTS (SELECT 1 FROM techobj__reading_status s WHERE s.company_code = techobj__reading.company_code AND s.code = techobj__reading.status AND s.is_rejected) AND (read_on < ? OR (read_on = ? AND reading_type <> ?)) ORDER BY read_on DESC LIMIT 1`, cc, eq, reg, day, day, typ)
	if err != nil {
		return err
	}
	if len(prev.Rows) > 0 {
		if pv := toFloat(prev.Rows[0][1]); value < pv {
			if overflow > 0 {
				crud.Warn(ctx, "Stand %s ist kleiner als %s vom %s – Überlauf bei %s angenommen", fmtNum(value), fmtNum(pv), germanDate(date(prev.Rows[0][0])), fmtNum(overflow))
			} else {
				return crud.Invalid("Stand %s ist kleiner als %s vom %s – Zählerstände fallen nicht (Tausch? Dann „Zählertausch …“ am Messpunkt; Fehlablesung? Status mit „verworfen“)",
					fmtNum(value), fmtNum(pv), germanDate(date(prev.Rows[0][0])))
			}
		}
	}
	next, err := m.db.Query(ctx, `SELECT read_on, value FROM techobj__reading WHERE company_code = ? AND equipment_id = ? AND register_code = ?
		AND NOT EXISTS (SELECT 1 FROM techobj__reading_status s WHERE s.company_code = techobj__reading.company_code AND s.code = techobj__reading.status AND s.is_rejected) AND read_on > ? ORDER BY read_on LIMIT 1`, cc, eq, reg, day)
	if err != nil {
		return err
	}
	if len(next.Rows) > 0 && overflow == 0 {
		if nv := toFloat(next.Rows[0][1]); value > nv {
			return crud.Invalid("Stand %s ist größer als %s vom %s", fmtNum(value), fmtNum(nv), germanDate(date(next.Rows[0][0])))
		}
	}
	return nil
}

func (m *Module) decorateReading(ctx context.Context, rec crud.Record) error {
	cc, eq, reg := crud.Str(rec["company_code"]), crud.Str(rec["equipment_id"]), crud.Str(rec["register_code"])
	g, err := m.db.Query(ctx, `SELECT COALESCE(g.overflow, 0), COALESCE(g.factor, 1), COALESCE(g.decimals, 0), COALESCE(g.unit, ''), COALESCE(NULLIF(u.symbol, ''), u.name, g.unit, '')
		FROM techobj__register g LEFT JOIN techobj__unit u ON u.company_code = g.company_code AND u.code = g.unit
		WHERE g.company_code = ? AND g.equipment_id = ? AND g.register_code = ?`, cc, eq, reg)
	if err != nil || len(g.Rows) == 0 {
		return err
	}
	overflow, factor, decimals := toFloat(g.Rows[0][0]), toFloat(g.Rows[0][1]), toInt(g.Rows[0][2])
	// Einheit aus dem Katalog (Schlüssel des Zählwerks); in Listen das Zeichen (m³, kWh).
	if u := crud.Str(g.Rows[0][3]); u != "" {
		rec["unit"] = u
		setLabel(rec, "unit", crud.Str(g.Rows[0][4]))
		rec["_text_cells"] = append(asList(rec["_text_cells"]), "unit")
	}
	res, err := m.db.Query(ctx, `SELECT r.value FROM techobj__reading r
		WHERE r.company_code = ? AND r.equipment_id = ? AND r.register_code = ? AND NOT EXISTS (SELECT 1 FROM techobj__reading_status s WHERE s.company_code = r.company_code AND s.code = r.status AND s.is_rejected) AND r.read_on < ?
		ORDER BY r.read_on DESC LIMIT 1`, cc, eq, reg, date(rec["read_on"]))
	if err != nil {
		return err
	}
	if len(res.Rows) == 0 {
		return m.decorateBilling(ctx, rec, nil) // erste Ablesung: nur „lt. Rechnung“
	}
	d := toFloat(rec["value"]) - toFloat(res.Rows[0][0])
	if d < 0 && overflow > 0 {
		d += overflow
	}
	if factor == 0 {
		factor = 1
	}
	p := math.Pow(10, float64(decimals))
	rec["consumption"] = math.Round(d*factor*p) / p
	c := toFloat(rec["consumption"])
	return m.decorateBilling(ctx, rec, &c)
}

// decorateBilling: Verbrauch in der Abrechnungseinheit der Sparte (z. B. Gas in
// kWh) – lt. Rechnung, sonst über die am Ablesetag gültige Umrechnung des
// Messpunkts (Brennwert × Zustandszahl bzw. Faktor). Ohne beides bleibt es leer.
func (m *Module) decorateBilling(ctx context.Context, rec crud.Record, consumption *float64) error {
	cc, day := crud.Str(rec["company_code"]), date(rec["read_on"])
	point := strings.TrimSpace(crud.Str(rec["point_id"]))
	if point == "" {
		var err error
		if point, err = m.one(ctx, `SELECT point_id FROM techobj__installation WHERE company_code = ? AND equipment_id = ? AND valid_from <= ? AND valid_to >= ?`,
			cc, crud.Str(rec["equipment_id"]), day, day); err != nil {
			return err
		}
	}
	res, err := m.db.Query(ctx, `SELECT COALESCE(c.factor, c.calorific_value * COALESCE(c.z_number, 1)), COALESCE(NULLIF(c.unit, ''), d.billing_unit, ''),
			COALESCE(NULLIF(u.symbol, ''), u.name, COALESCE(NULLIF(c.unit, ''), d.billing_unit, '')), COALESCE(u.decimals, 0)
		FROM techobj__point p JOIN techobj__medium d ON d.company_code = p.company_code AND d.code = p.medium
		LEFT JOIN techobj__conversion c ON c.company_code = p.company_code AND c.point_id = p.point_id AND c.valid_from <= ? AND c.valid_to >= ?
		LEFT JOIN techobj__unit u ON u.company_code = p.company_code AND u.code = COALESCE(NULLIF(c.unit, ''), d.billing_unit)
		WHERE p.company_code = ? AND p.point_id = ? AND COALESCE(NULLIF(c.unit, ''), d.billing_unit, '') <> ''`, day, day, cc, point)
	if err != nil || len(res.Rows) == 0 {
		return err
	}
	r := res.Rows[0]
	rec["billing_unit"] = crud.Str(r[1])
	setLabel(rec, "billing_unit", crud.Str(r[2]))
	rec["_text_cells"] = append(asList(rec["_text_cells"]), "billing_unit")
	switch {
	case rec["billed_value"] != nil && crud.Str(rec["billed_value"]) != "":
		rec["billing"] = toFloat(rec["billed_value"])
	case consumption != nil && r[0] != nil && toFloat(r[0]) != 0:
		p := math.Pow(10, float64(toInt(r[3])))
		rec["billing"] = math.Round(*consumption*toFloat(r[0])*p) / p
	}
	return nil
}

func fmtNum(f float64) string {
	return strings.Replace(strconv.FormatFloat(f, 'f', -1, 64), ".", ",", 1)
}

// dayBefore: 2026-03-01 → 2026-02-28.
func dayBefore(day string) string {
	t, err := time.Parse("2006-01-02", day)
	if err != nil {
		return day
	}
	return t.AddDate(0, 0, -1).Format("2006-01-02")
}

func asList(v any) []any {
	l, _ := v.([]any)
	return l
}

// readingPoint: Messpunkt der Ablesung – angegeben oder aus dem Einbau am Ablesetag.
const readingPoint = `COALESCE(techobj__reading.point_id, (SELECT i.point_id FROM techobj__installation i WHERE i.company_code = techobj__reading.company_code
	AND i.equipment_id = techobj__reading.equipment_id AND techobj__reading.read_on BETWEEN i.valid_from AND i.valid_to LIMIT 1))`

// readingLinkExists: die Ablesung gehört zu einem Messpunkt mit einer am Ablesetag
// gültigen Verknüpfung, die cond erfüllt – am Messpunkt selbst oder an einer
// Anlage, zu der er (auch über Teilanlagen) gehört.
func readingLinkExists(cond string) string {
	return `EXISTS (SELECT 1 FROM techobj__link l WHERE l.company_code = techobj__reading.company_code
		AND techobj__reading.read_on BETWEEN l.valid_from AND l.valid_to AND ` + cond + `
		AND ((l.source_kind = 'MeterPoint' AND l.source_id = ` + readingPoint + `)
			OR (l.source_kind = 'TechPlant' AND ` + plantPointsExists("l.company_code", "l.source_id", readingPoint, "techobj__reading.read_on") + `)))`
}
