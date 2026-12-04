package inspection

import (
	"context"
	"fmt"
	"regexp"
	"strconv"
	"strings"

	"github.com/coremesh-labs/coremesh/pkg/sdk"
	"github.com/coremesh-labs/coremesh/pkg/sdk/crud"
	"github.com/coremesh-labs/coremesh/pkg/sdk/metamodel"
)

// Kataloge je Buchungskreis. Beim ersten Protokoll im Buchungskreis (oder mit
// inspection:setup-company) entstehen die Vorschlagswerte, soweit sie fehlen.

var (
	codeRe   = regexp.MustCompile(`^[A-Z0-9_]{1,12}$`)
	prefixRe = regexp.MustCompile(`^[A-Za-z]{1,4}$`)
)

// Art eines Prüfpunkts: Haken, Anzahl (Schlüssel) oder Text (neue Anschrift).
var kindOptions = []metamodel.Option{
	{Value: "CHECK", Label: "erledigt ja/nein"}, {Value: "COUNT", Label: "Anzahl"}, {Value: "TEXT", Label: "Text"},
}

// Herkunft eines Teilnehmers beim Übernehmen.
var sourceOptions = []metamodel.Option{
	{Value: "CONTRACT", Label: "Partner des Vertrags (Mieter)"}, {Value: "COMPANY", Label: "Partner des Buchungskreises (Vermieter, Verwaltung)"},
}

func (m *Module) catalogEntities() []*crud.Entity {
	out := make([]*crud.Entity, 0, len(catalogTables))
	for _, c := range catalogTables {
		e := m.catalogEntity(c)
		m.withLabels(e)
		out = append(out, e)
	}
	return out
}

func (m *Module) catalogEntity(c catalogTable) *crud.Entity {
	fields := []crud.Field{
		{Key: "company_code", Label: "Buchungskreis", Short: "BuKr", Type: tText, Required: true, Listable: true, Immutable: true, Lookup: lookupCC},
		{Key: "code", Label: "Schlüssel", Type: tText, Required: true, Listable: true, Immutable: true},
		{Key: "name", Label: "Bezeichnung", Type: tText, Required: true, Listable: true},
	}
	switch c.Table {
	case "protocol_type":
		fields = append(fields,
			crud.Field{Key: "id_prefix", Label: "Kürzel der Nummern", Help: "Z. B. UA → UA-2026-0001", Short: "Kürzel", Type: tText, Required: true, Listable: true},
			crud.Field{Key: "contract_types", Label: "Vertragsarten", Help: "Durch Komma, z. B. MV,GM; leer = ohne Vertrag", Short: "Verträge", Type: tText, Listable: true},
			crud.Field{Key: "with_rooms", Label: "Räume und Bauteile aus dem Raumbuch", Short: "Räume", Type: tBool, Listable: true},
			crud.Field{Key: "with_meters", Label: "Zählerstände aus den technischen Objekten", Short: "Zähler", Type: tBool, Listable: true},
			crud.Field{Key: "reading_type", Label: "Ableseart der Zählerstände beim Abschluss", Help: "Z. B. HANDOVER; leer = nicht buchen", Short: "Ableseart", Type: tText, Lookup: &metamodel.Lookup{Object: "TechReadingType", ValueField: "code", LabelFields: []string{"name"}, Filters: map[string]string{"company_code": "company_code"}}},
			crud.Field{Key: "template", Label: "Vorlage", Help: "Code|Sprache, Verwendung PROTOCOL_SHEET; leer = erste der Verwendung", Short: "Vorlage", Type: tText},
			crud.Field{Key: "doc_type", Label: "Dokumentart im DMS", Help: "Z. B. REPORT; leer = nicht ablegen", Short: "Dokumentart", Type: tText, Lookup: &metamodel.Lookup{Object: "DmsDocType", ValueField: "code", LabelFields: []string{"name"}}},
			crud.Field{Key: "photo_doc_type", Label: "Dokumentart für Fotos der App", Help: "Leer = die App bietet keine Fotos an", Short: "Fotos als", Type: tText, Lookup: &metamodel.Lookup{Object: "DmsDocType", ValueField: "code", LabelFields: []string{"name"}}},
			crud.Field{Key: "file_account", Label: "Ablage", Help: "Ablage im Aktenplan für Protokoll und Fotos. Leer = Ablage der Dokumentart", Type: tText,
				Lookup: &metamodel.Lookup{Object: "DmsFileAccountCompany", ValueField: "number", LabelFields: []string{"name"}, Filters: ccFilter}},
			crud.Field{Key: "defect_process_type", Label: "Vorgangsart für Mängel", Help: "Z. B. SCHADEN; leer = kein Vorgang", Short: "Mängel als", Type: tText},
			crud.Field{Key: "intro", Label: "Einleitung im Protokoll", Type: tArea},
			crud.Field{Key: "closing", Label: "Schluss vor den Unterschriften", Type: tArea})
	case "condition":
		fields = append(fields, crud.Field{Key: "is_defect", Label: "Mangel", Help: "Mängelliste, Vorgang", Short: "Mangel", Type: tBool, Listable: true},
			crud.Field{Key: "is_rest", Label: "Vorschlag für den Rest", Help: "In der App setzt ein Knopf je Raum alle noch offenen Bauteile auf diesen Zustand", Short: "Rest", Type: tBool, Listable: true})
	case "checklist_item":
		fields = append(fields,
			crud.Field{Key: "kind", Label: "Erfassung", Type: tSel, Listable: true, Options: kindOptions},
			crud.Field{Key: "protocol_types", Label: "Für Protokollarten", Help: "Durch Komma; leer = alle", Short: "Arten", Type: tText, Listable: true},
			crud.Field{Key: "hint", Label: "Hinweis im Formular", Short: "Hinweis", Type: tText})
	case "participant_role":
		fields = append(fields,
			crud.Field{Key: "source", Label: "Beim Übernehmen vorschlagen", Short: "Vorschlag", Type: tSel, Listable: true, Options: sourceOptions},
			crud.Field{Key: "signs", Label: "Unterschreibt", Type: tBool, Listable: true})
	case "defect_category":
		fields = append(fields, crud.Field{Key: "component_types", Label: "Für Bauteilarten", Help: "Bauteilarten des Raumbuchs durch Komma, z. B. WAND,DECKE – dort steht die Kategorie zuerst. Leer = überall",
			Short: "Bauteilarten", Type: tText, Listable: true})
	case "responsible":
		fields = append(fields,
			crud.Field{Key: "due_days", Label: "Frist in Tagen", Help: "Vorschlag ab dem Datum des Protokolls. Leer = keine Frist", Short: "Tage", Type: tNum, Listable: true},
			crud.Field{Key: "with_process", Label: "Im Vorgang verfolgen", Help: "Beim Abschluss bekommt jeder Mangel einen Schritt mit Frist im Vorgang. Nein = der Mangel steht nur im Protokoll",
				Short: "Vorgang", Type: tBool, Listable: true})
	case "defect_text":
		fields[1].Required, fields[1].Help = false, "Leer = fortlaufende Nummer (T001 …)"
		fields[2].Label, fields[2].Help = "Kurzbezeichnung", "Danach wählt man vor Ort aus, z. B. „Dübellöcher“"
		fields = append(fields,
			crud.Field{Key: "category", Label: "Mängelkategorie", Short: "Kategorie", Type: tText, Required: true, Listable: true, Lookup: catalogLookup("InspectionDefectCategory")},
			crud.Field{Key: "text", Label: "Text im Protokoll", Help: "Ganzer Satz. „…“ steht für eine Angabe, die vor Ort auszufüllen ist, z. B. „… Dübellöcher nicht verschlossen.“", Short: "Text",
				Type: tArea, Required: true, Listable: true, Wide: true},
			crud.Field{Key: "responsible", Label: "Verantwortung (Vorschlag)", Short: "Verantwortung", Type: tText, Listable: true, Lookup: catalogLookup("InspectionResponsible")},
			crud.Field{Key: "due_days", Label: "Frist in Tagen", Help: "Leer = laut Verantwortung", Short: "Tage", Type: tNum, Listable: true},
			crud.Field{Key: "protocol_types", Label: "Für Protokollarten", Help: "Durch Komma; leer = alle", Short: "Arten", Type: tText})
	}
	fields = append(fields,
		crud.Field{Key: "sort_order", Label: "Reihenfolge", Short: "Reihenf.", Type: tNum, Listable: true},
		crud.Field{Key: "is_active", Label: "Aktiv", Type: tBool, Listable: true, ReadOnly: true})
	e := &crud.Entity{
		Object: c.Object, Customizing: true, Title: c.Title, Icon: "icon-tag", Table: "inspection__" + c.Table, Section: "Einstellungen",
		Keys: []string{"company_code", "code"}, Order: "company_code, sort_order, code", StatusField: "is_active", TitleField: "name",
		Filters: []string{"company_code"}, Search: []string{"code", "name"},
		Fields:      fields,
		Access:      &crud.Access{Records: true, CompanyCode: "company_code"},
		CheckRecord: checkWrite(c.Object),
		Validate: func(ctx context.Context, rec, old crud.Record) error {
			return m.checkCatalog(ctx, c.Table, rec, old)
		},
	}
	if c.Table == "defect_text" {
		e.Filters = append(e.Filters, "category", "responsible")
		e.Search = append(e.Search, "text")
		e.Order = "company_code, category, sort_order, code"
		e.Prepare = m.numberDefectText
	}
	return e
}

// numberDefectText: Textbaustein ohne Schlüssel bekommt die nächste Nummer T001 …
func (m *Module) numberDefectText(ctx context.Context, rec crud.Record) error {
	if trimUpper(rec["code"]) != "" {
		return nil
	}
	res, err := m.db.Query(ctx, "SELECT code FROM inspection__defect_text WHERE company_code = ? AND code LIKE 'T%'", strings.TrimSpace(crud.Str(rec["company_code"])))
	if err != nil {
		return err
	}
	last := 0
	for _, r := range res.Rows {
		if n, err := strconv.Atoi(strings.TrimPrefix(crud.Str(r[0]), "T")); err == nil && n > last {
			last = n
		}
	}
	rec["code"] = fmt.Sprintf("T%03d", last+1)
	return nil
}

func (m *Module) checkCatalog(ctx context.Context, table string, rec, old crud.Record) error {
	rec["code"] = trimUpper(rec["code"])
	if !codeRe.MatchString(crud.Str(rec["code"])) {
		return crud.Invalid("Schlüssel %q: 1–12 Großbuchstaben, Ziffern oder _", crud.Str(rec["code"]))
	}
	switch table {
	case "protocol_type":
		p := strings.ToUpper(strings.TrimSpace(crud.Str(rec["id_prefix"])))
		if !prefixRe.MatchString(p) {
			return crud.Invalid("Kürzel %q: 1–4 Buchstaben", p)
		}
		rec["id_prefix"] = p
		for _, k := range []string{"reading_type", "doc_type", "photo_doc_type", "defect_process_type"} {
			rec[k] = nilIfEmpty(trimUpper(rec[k]))
		}
		rec["contract_types"] = nilIfEmpty(strings.Join(splitCodes(crud.Str(rec["contract_types"])), ","))
		rec["template"] = nilIfEmpty(strings.TrimSpace(crud.Str(rec["template"])))
	case "checklist_item":
		if k := trimUpper(rec["kind"]); k == "" {
			rec["kind"] = "CHECK"
		} else {
			rec["kind"] = k
		}
		if !validOption(kindOptions, crud.Str(rec["kind"])) {
			return crud.Invalid("Erfassung %q: CHECK, COUNT oder TEXT", crud.Str(rec["kind"]))
		}
		return m.checkTypes(ctx, rec)
	case "defect_category":
		rec["component_types"] = nilIfEmpty(strings.Join(splitCodes(crud.Str(rec["component_types"])), ","))
	case "responsible":
		return checkDays(rec)
	case "defect_text":
		cc := crud.Str(rec["company_code"])
		rec["category"], rec["responsible"] = trimUpper(rec["category"]), nilIfEmpty(trimUpper(rec["responsible"]))
		if ok, err := m.exists(ctx, "defect_category", cc, crud.Str(rec["category"])); err != nil {
			return err
		} else if !ok {
			return crud.Invalid("Mängelkategorie %q gibt es nicht", crud.Str(rec["category"]))
		}
		if r := crud.Str(rec["responsible"]); r != "" {
			if ok, err := m.exists(ctx, "responsible", cc, r); err != nil {
				return err
			} else if !ok {
				return crud.Invalid("Verantwortung %q gibt es nicht", r)
			}
		}
		rec["text"] = strings.TrimSpace(crud.Str(rec["text"]))
		if err := checkDays(rec); err != nil {
			return err
		}
		return m.checkTypes(ctx, rec)
	case "participant_role":
		rec["source"] = nilIfEmpty(trimUpper(rec["source"]))
		if s := crud.Str(rec["source"]); s != "" && !validOption(sourceOptions, s) {
			return crud.Invalid("Vorschlag %q: CONTRACT oder COMPANY", s)
		}
	}
	return nil
}

// checkTypes: Protokollarten durch Komma, jede muss es geben.
func (m *Module) checkTypes(ctx context.Context, rec crud.Record) error {
	types := splitCodes(crud.Str(rec["protocol_types"]))
	for _, t := range types {
		if ok, err := m.exists(ctx, "protocol_type", crud.Str(rec["company_code"]), t); err != nil {
			return err
		} else if !ok {
			return crud.Invalid("Protokollart %s gibt es nicht", t)
		}
	}
	rec["protocol_types"] = nilIfEmpty(strings.Join(types, ","))
	return nil
}

func checkDays(rec crud.Record) error {
	if v := crud.Str(rec["due_days"]); v != "" && (toFloat(v) < 0 || toFloat(v) != float64(toInt(v))) {
		return crud.Invalid("Frist in Tagen: ganze Zahl ab 0")
	}
	return nil
}

func validOption(opts []metamodel.Option, v string) bool {
	for _, o := range opts {
		if o.Value == v {
			return true
		}
	}
	return false
}

func (m *Module) exists(ctx context.Context, table, cc, code string) (bool, error) {
	v, err := m.one(ctx, "SELECT 1 FROM inspection__"+table+" WHERE company_code = ? AND code = ?", cc, code)
	return v != "", err
}

// catalogDefaults: Vorschlagswerte je Katalog (im Buchungskreis änderbar).
var catalogDefaults = map[string][]map[string]any{
	"protocol_type": {
		{"code": "MOVE_IN", "name": "Wohnungsübergabe Einzug", "id_prefix": "UE", "contract_types": "MV,GM", "reading_type": "HANDOVER",
			"doc_type": "REPORT", "defect_process_type": "SCHADEN", "with_rooms": true, "with_meters": true,
			"intro": "Die Mieträume wurden heute gemeinsam besichtigt und in dem nachstehend beschriebenen Zustand übergeben.",
			"closing": "Der Mieter hat die aufgeführten Schlüssel erhalten. Die Zählerstände wurden gemeinsam abgelesen. " +
				"Mit ihrer Unterschrift bestätigen die Beteiligten den festgestellten Zustand. Aufgeführte Mängel beseitigt der jeweils genannte Verantwortliche bis zur genannten Frist."},
		{"code": "MOVE_OUT", "name": "Wohnungsübergabe Auszug", "id_prefix": "UA", "contract_types": "MV,GM", "reading_type": "HANDOVER",
			"doc_type": "REPORT", "defect_process_type": "SCHADEN", "with_rooms": true, "with_meters": true,
			"intro": "Die Mieträume wurden heute gemeinsam besichtigt und in dem nachstehend beschriebenen Zustand zurückgegeben.",
			"closing": "Der Vermieter hat die aufgeführten Schlüssel zurückerhalten. Die Zählerstände wurden gemeinsam abgelesen. " +
				"Mit ihrer Unterschrift bestätigen die Beteiligten den festgestellten Zustand. Weitere Ansprüche bleiben vorbehalten."},
		{"code": "INSPECTION", "name": "Begehung", "id_prefix": "BG", "doc_type": "REPORT", "defect_process_type": "SCHADEN", "with_rooms": true,
			"intro": "Bei der Begehung wurde folgender Zustand festgestellt."},
	},
	"condition": {
		{"code": "OK", "name": "in Ordnung", "is_rest": true},
		{"code": "USED", "name": "Gebrauchsspuren"},
		{"code": "DIRTY", "name": "verschmutzt", "is_defect": true},
		{"code": "DEFECT", "name": "beschädigt / defekt", "is_defect": true},
		{"code": "MISSING", "name": "fehlt", "is_defect": true},
		{"code": "NA", "name": "nicht vorhanden"},
	},
	"checklist_item": {
		{"code": "KEY_HOUSE", "name": "Haustürschlüssel", "kind": "COUNT", "protocol_types": "MOVE_IN,MOVE_OUT"},
		{"code": "KEY_FLAT", "name": "Wohnungsschlüssel", "kind": "COUNT", "protocol_types": "MOVE_IN,MOVE_OUT"},
		{"code": "KEY_MAIL", "name": "Briefkastenschlüssel", "kind": "COUNT", "protocol_types": "MOVE_IN,MOVE_OUT"},
		{"code": "KEY_CELLAR", "name": "Kellerschlüssel", "kind": "COUNT", "protocol_types": "MOVE_IN,MOVE_OUT"},
		{"code": "SMOKE", "name": "Rauchwarnmelder vorhanden und geprüft", "kind": "CHECK"},
		{"code": "CLEAN", "name": "Wohnung besenrein", "kind": "CHECK", "protocol_types": "MOVE_OUT"},
		{"code": "CELLAR", "name": "Keller / Abstellraum geräumt", "kind": "CHECK", "protocol_types": "MOVE_OUT"},
		{"code": "NAMEPLATE", "name": "Namensschilder an Klingel und Briefkasten", "kind": "CHECK", "protocol_types": "MOVE_IN,MOVE_OUT"},
		{"code": "PAPERS", "name": "Hausordnung und Bedienungsanleitungen übergeben", "kind": "CHECK", "protocol_types": "MOVE_IN"},
		{"code": "ADDRESS", "name": "Neue Anschrift des Mieters", "kind": "TEXT", "protocol_types": "MOVE_OUT"},
	},
	"participant_role": {
		{"code": "TENANT", "name": "Mieter", "source": "CONTRACT", "signs": true},
		{"code": "LANDLORD", "name": "Vermieter / Verwaltung", "source": "COMPANY", "signs": true},
		{"code": "SUCCESSOR", "name": "Nachmieter", "signs": true},
		{"code": "WITNESS", "name": "Zeuge", "signs": true},
		{"code": "CARETAKER", "name": "Hausmeister"},
	},
	"defect_category": {
		{"code": "WAND", "name": "Wände und Decken", "component_types": "WAND,DECKE"},
		{"code": "BODEN", "name": "Fußböden", "component_types": "BODEN"},
		{"code": "FLIESEN", "name": "Fliesen und Fugen", "component_types": "FLIESEN"},
		{"code": "TUER", "name": "Türen und Schlösser", "component_types": "TUER"},
		{"code": "FENSTER", "name": "Fenster, Rollläden, Balkon", "component_types": "FENSTER,BALKON"},
		{"code": "SANITAER", "name": "Bad und Sanitär", "component_types": "SANITAER"},
		{"code": "HEIZUNG", "name": "Heizung", "component_types": "HEIZ"},
		{"code": "ELEKTRO", "name": "Elektro und Rauchwarnmelder", "component_types": "ELEKTRO,RWM"},
		{"code": "KUECHE", "name": "Küche", "component_types": "KUECHE"},
		{"code": "REINIGUNG", "name": "Reinigung und Räumung"},
		{"code": "FEUCHTE", "name": "Feuchtigkeit und Schimmel"},
		{"code": "SONST", "name": "Sonstiges"},
	},
	"responsible": {
		{"code": "TENANT", "name": "Mieter", "due_days": 14, "with_process": true},
		{"code": "LANDLORD", "name": "Vermieter", "due_days": 30, "with_process": true},
		{"code": "WEG", "name": "WEG / Hausverwaltung", "due_days": 30, "with_process": true},
		{"code": "SUCCESSOR", "name": "Nachmieter übernimmt"},
		{"code": "OPEN", "name": "wird noch geklärt", "due_days": 14, "with_process": true},
		{"code": "NONE", "name": "nur festgehalten"},
	},
	"defect_text": {
		{"code": "WAND_LOCH", "name": "Dübellöcher", "category": "WAND", "text": "… Dübellöcher nicht verschlossen.", "responsible": "TENANT"},
		{"code": "WAND_FARBE", "name": "Farbiger Anstrich", "category": "WAND", "text": "Anstrich in kräftiger Farbe (…).", "responsible": "TENANT"},
		{"code": "WAND_FLECK", "name": "Flecken, Verfärbung", "category": "WAND", "text": "Flecken bzw. Verfärbungen: …", "responsible": "OPEN"},
		{"code": "WAND_TAPETE", "name": "Tapete beschädigt", "category": "WAND", "text": "Tapete eingerissen bzw. gelöst, ca. … m².", "responsible": "OPEN"},
		{"code": "WAND_RISS", "name": "Riss im Putz", "category": "WAND", "text": "Riss im Putz, Länge ca. … cm.", "responsible": "LANDLORD"},
		{"code": "BODEN_KRATZ", "name": "Kratzer, Druckstellen", "category": "BODEN", "text": "Kratzer bzw. Druckstellen im Belag: …", "responsible": "OPEN"},
		{"code": "BODEN_WASSER", "name": "Wasserschaden am Belag", "category": "BODEN", "text": "Belag durch Wasser aufgequollen, ca. … m².", "responsible": "OPEN"},
		{"code": "BODEN_LEISTE", "name": "Sockelleiste", "category": "BODEN", "text": "Sockelleiste lose bzw. fehlt, ca. … m.", "responsible": "LANDLORD"},
		{"code": "BODEN_FLECK", "name": "Flecken", "category": "BODEN", "text": "Flecken im Belag: …", "responsible": "TENANT"},
		{"code": "FLIES_BOHR", "name": "Bohrlöcher in Fliesen", "category": "FLIESEN", "text": "… Bohrlöcher in den Fliesen.", "responsible": "OPEN"},
		{"code": "FLIES_BRUCH", "name": "Fliese gesprungen", "category": "FLIESEN", "text": "… Fliesen gesprungen bzw. lose.", "responsible": "OPEN"},
		{"code": "FLIES_FUGE", "name": "Fugen", "category": "FLIESEN", "text": "Fugen schadhaft bzw. verschimmelt, ca. … m.", "responsible": "OPEN"},
		{"code": "TUER_SCHLOSS", "name": "Schloss defekt", "category": "TUER", "text": "Schloss klemmt bzw. schließt nicht.", "responsible": "LANDLORD"},
		{"code": "TUER_BLATT", "name": "Türblatt beschädigt", "category": "TUER", "text": "Türblatt bzw. Zarge beschädigt: …", "responsible": "OPEN"},
		{"code": "TUER_KLINKE", "name": "Klinke, Beschlag", "category": "TUER", "text": "Klinke bzw. Beschlag lose oder fehlt.", "responsible": "LANDLORD"},
		{"code": "TUER_KEY", "name": "Schlüssel fehlt", "category": "TUER", "text": "… Schlüssel fehlen.", "responsible": "TENANT"},
		{"code": "FENS_SCHLIES", "name": "Fenster schließt nicht", "category": "FENSTER", "text": "Fenster schließt nicht richtig bzw. ist undicht.", "responsible": "LANDLORD"},
		{"code": "FENS_GLAS", "name": "Glas beschädigt", "category": "FENSTER", "text": "Scheibe gesprungen bzw. zerkratzt.", "responsible": "OPEN"},
		{"code": "FENS_ROLLO", "name": "Rollladen, Jalousie", "category": "FENSTER", "text": "Rollladen bzw. Jalousie defekt: …", "responsible": "LANDLORD"},
		{"code": "SAN_TROPFT", "name": "Armatur tropft", "category": "SANITAER", "text": "Armatur tropft bzw. ist schwergängig.", "responsible": "LANDLORD"},
		{"code": "SAN_ABFLUSS", "name": "Abfluss verstopft", "category": "SANITAER", "text": "Abfluss läuft schlecht ab.", "responsible": "OPEN"},
		{"code": "SAN_SILIKON", "name": "Silikonfuge", "category": "SANITAER", "text": "Silikonfuge schadhaft bzw. verschimmelt.", "responsible": "LANDLORD"},
		{"code": "SAN_KALK", "name": "Kalk, Urinstein", "category": "SANITAER", "text": "Starke Ablagerungen (Kalk, Urinstein) an: …", "responsible": "TENANT"},
		{"code": "SAN_KERAMIK", "name": "Becken, Wanne, WC beschädigt", "category": "SANITAER", "text": "Sprung bzw. Abplatzung an: …", "responsible": "OPEN"},
		{"code": "HEIZ_VENTIL", "name": "Thermostat", "category": "HEIZUNG", "text": "Thermostatventil defekt bzw. fehlt.", "responsible": "LANDLORD"},
		{"code": "HEIZ_KALT", "name": "Heizkörper wird nicht warm", "category": "HEIZUNG", "text": "Heizkörper wird nicht richtig warm.", "responsible": "LANDLORD"},
		{"code": "HEIZ_LACK", "name": "Lack, Rost", "category": "HEIZUNG", "text": "Lack abgeplatzt bzw. Rost am Heizkörper.", "responsible": "LANDLORD"},
		{"code": "EL_DOSE", "name": "Steckdose, Schalter", "category": "ELEKTRO", "text": "Steckdose bzw. Schalter lose oder defekt.", "responsible": "LANDLORD"},
		{"code": "EL_KABEL", "name": "Offene Leitungen", "category": "ELEKTRO", "text": "Offene Leitungsenden ohne Klemme.", "responsible": "LANDLORD", "due_days": 3},
		{"code": "EL_RWM", "name": "Rauchwarnmelder", "category": "ELEKTRO", "text": "Rauchwarnmelder fehlt bzw. ist defekt.", "responsible": "LANDLORD", "due_days": 7},
		{"code": "KUE_GERAET", "name": "Gerät defekt", "category": "KUECHE", "text": "Gerät ohne Funktion: …", "responsible": "OPEN"},
		{"code": "KUE_FRONT", "name": "Front, Arbeitsplatte", "category": "KUECHE", "text": "Front bzw. Arbeitsplatte beschädigt: …", "responsible": "OPEN"},
		{"code": "REIN_NASS", "name": "Nicht gereinigt", "category": "REINIGUNG", "text": "Nicht besenrein übergeben: …", "responsible": "TENANT", "due_days": 3},
		{"code": "REIN_SACHEN", "name": "Gegenstände zurückgelassen", "category": "REINIGUNG", "text": "Zurückgelassene Gegenstände: …", "responsible": "TENANT", "due_days": 7},
		{"code": "FEU_SCHIMMEL", "name": "Schimmel", "category": "FEUCHTE", "text": "Schimmel, ca. … m². Ursache ist zu klären.", "responsible": "OPEN"},
		{"code": "FEU_FLECK", "name": "Wasserfleck", "category": "FEUCHTE", "text": "Wasserfleck, ca. … cm. Ursache ist zu klären.", "responsible": "OPEN"},
		{"code": "SONST_FREI", "name": "Einbau zurückbauen", "category": "SONST", "text": "Einbau des Mieters ist zurückzubauen: …", "responsible": "TENANT"},
	},
}

// catalogColumns: Zusatzspalten der Vorschlagswerte.
var catalogColumns = []string{"code", "name", "id_prefix", "contract_types", "reading_type", "template", "doc_type", "defect_process_type",
	"with_rooms", "with_meters", "intro", "closing", "is_defect", "is_rest", "kind", "protocol_types", "hint", "source", "signs",
	"component_types", "with_process", "category", "text", "responsible", "due_days"}

type setupKey struct{}

// setupCatalogs legt fehlende Vorschlagswerte im Buchungskreis an. Ein Katalog,
// der schon Einträge hat, bekommt sie nur auf ausdrücklichen Wunsch (setupCompany).
func (m *Module) setupCatalogs(ctx context.Context, cc string) (int, error) {
	explicit := ctx.Value(setupKey{}) != nil
	n := 0
	for _, c := range catalogTables {
		if !explicit {
			if has, err := m.one(ctx, "SELECT 1 FROM inspection__"+c.Table+" WHERE company_code = ? LIMIT 1", cc); err != nil {
				return 0, err
			} else if has != "" {
				continue
			}
		}
		for i, row := range catalogDefaults[c.Table] {
			ok, err := m.exists(ctx, c.Table, cc, crud.Str(row["code"]))
			if err != nil {
				return 0, err
			}
			if ok {
				if explicit {
					k, err := m.fillDefaults(ctx, c.Table, cc, row)
					if err != nil {
						return 0, err
					}
					n += k
				}
				continue
			}
			cols := []string{"company_code", "sort_order", "is_active"}
			args := []any{cc, (i + 1) * 10, true}
			for _, k := range catalogColumns {
				if v, ok := row[k]; ok {
					cols, args = append(cols, k), append(args, v)
				}
			}
			for _, k := range boolColumns(c.Table) {
				if _, ok := row[k]; !ok {
					cols, args = append(cols, k), append(args, false)
				}
			}
			if _, err := m.db.Exec(ctx, "INSERT INTO inspection__"+c.Table+" ("+strings.Join(cols, ", ")+") VALUES ("+
				strings.TrimSuffix(strings.Repeat("?, ", len(cols)), ", ")+")", args...); err != nil {
				return 0, err
			}
			n++
		}
	}
	return n, nil
}

// boolColumns: Kennzeichen, die ein Vorschlag ohne Angabe ausdrücklich auf
// „nein“ setzt (die Tabelle hat teils „ja“ als Standard).
func boolColumns(table string) []string {
	switch table {
	case "protocol_type":
		return []string{"with_rooms", "with_meters"}
	case "participant_role":
		return []string{"signs"}
	case "responsible":
		return []string{"with_process"}
	}
	return nil
}

// fillDefaults: leere Textspalten eines vorhandenen Vorschlagseintrags ergänzen.
func (m *Module) fillDefaults(ctx context.Context, table, cc string, row map[string]any) (int, error) {
	n := 0
	for _, k := range catalogColumns {
		v, ok := row[k]
		if !ok || k == "code" || k == "name" {
			continue
		}
		if _, isText := v.(string); !isText {
			continue
		}
		res, err := m.db.Exec(ctx, "UPDATE inspection__"+table+" SET "+k+" = ? WHERE company_code = ? AND code = ? AND ("+k+" IS NULL OR "+k+" = '')", v, cc, row["code"])
		if err != nil {
			return 0, err
		}
		if res.RowsAffected > 0 {
			n++
		}
	}
	return n, nil
}

// setupCompanyAction: InspectionSetup.setupCompany {company} (Konsole inspection:setup-company).
func (m *Module) setupCompanyAction(ctx context.Context, req sdk.Request) (sdk.Response, error) {
	var in struct {
		Company     string `json:"company"`
		CompanyCode string `json:"company_code"`
		Data        struct {
			CompanyCode string `json:"company_code"`
		} `json:"data"`
	}
	if err := sdk.Decode(req.Payload, &in); err != nil {
		return sdk.Response{}, err
	}
	cc := strings.TrimSpace(in.Company + in.CompanyCode + in.Data.CompanyCode)
	if cc == "" {
		return sdk.Response{}, crud.Invalid("Buchungskreis (company) ist Pflicht")
	}
	if err := requireWrite(ctx, "InspectionType", "create", cc); err != nil {
		return sdk.Response{}, err
	}
	var n int
	err := m.db.InTx(ctx, nil, func(ctx context.Context) error {
		var err error
		n, err = m.setupCatalogs(context.WithValue(ctx, setupKey{}, true), cc)
		return err
	})
	if err != nil {
		return sdk.Response{}, err
	}
	return sdk.Response{Payload: map[string]any{"company_code": cc, "created": n,
		"message": fmt.Sprintf("Buchungskreis %s: %d Katalogeinträge der Begehungen und Protokolle angelegt bzw. ergänzt", cc, n)}}, nil
}
