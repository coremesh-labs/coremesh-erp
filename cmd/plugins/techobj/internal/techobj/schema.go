package techobj

import (
	"fmt"
	"strings"
)

// Schema der technischen Objekte (Atlas HCL, Präfix techobj__, keine DROPs).
//
// Drei getrennte Sichten, weil sie in der Praxis nie zusammenfallen:
//   - Lagebaum (location): wo man etwas findet – Gebäude › Keller › Zählerschrank,
//   - Messpunkte (point) mit Versorgungsbaum (point_relation): was gemessen
//     wird und wer an wem hängt – unabhängig vom eingebauten Gerät,
//   - technische Objekte (equipment) mit Gerätetyp, Nummern, Zählwerken; der
//     Einbau (installation) setzt ein Gerät mit Zeitscheibe in einen Messpunkt.
//
// Objekte anderer Module (Mietobjekt, Gebäude, Objekt, Vertrag, Partner …)
// hängen nur über die Brücke (link) daran – ohne Fremdschlüssel, geprüft über
// den Dienst des zuständigen Moduls.

type catalogTable struct {
	Table, Object, Title string
	Extra                string // weitere HCL-Spalten
}

var catalogTables = []catalogTable{
	{Table: "object_class", Object: "TechObjectClass", Title: "Objektklassen", Extra: `
  # Kürzel für sprechende IDs der technischen Objekte (z. B. ZA → ZA0001)
  column "id_prefix" { type = text }
  # Zähler: hat Zählwerke und wird in Messpunkte eingebaut
  column "is_meter" {
    type    = boolean
    default = false
  }`},
	{Table: "status", Object: "TechObjectStatus", Title: "Status", Extra: `
  # Vorschlag für neue Datensätze (höchstens einer)
  column "is_default" {
    type    = boolean
    default = false
  }`},
	{Table: "id_prefix", Object: "TechIdPrefix", Title: "Kürzel der IDs", Extra: `
  # Kürzel der sprechenden IDs je Object (Schlüssel: LOCATION, TYPE, POINT)
  column "id_prefix" { type = text }`},
	{Table: "reading_status", Object: "TechReadingStatus", Title: "Status der Ablesung", Extra: `
  # Vorschlag für neue Ablesungen
  column "is_default" {
    type    = boolean
    default = false
  }
  # verworfen: zählt weder für Verbrauch noch für die Prüfung der Stände
  column "is_rejected" {
    type    = boolean
    default = false
  }`},
	{Table: "link_source", Object: "TechLinkSource", Title: "Verknüpfbar aus diesem Modul", Extra: `
  # Object dieses Moduls (MeterPoint, TechLocation, TechObject)
  column "source_object" { type = text }`},
	{Table: "location_level", Object: "TechLocationLevel", Title: "Lageebenen"},
	{Table: "ownership", Object: "TechOwnership", Title: "Eigentum / Betrieb", Extra: `
  # Tausch durch uns: die Tauschgrenzen der Zählerart gelten (sonst tauscht der Eigentümer, z. B. Versorger)
  column "replace_by_us" {
    type    = boolean
    default = false
  }
  # im Rundgang der App: diese Zähler lesen wir selbst ab
  column "in_app" {
    type    = boolean
    default = false
  }
  # seit 0.10.0: Rolle, in der ein Vertrag zugeordnet sein muss (leer = keiner nötig)
  column "contract_role" {
    type = text
    null = true
  }`},
	{Table: "plant_type", Object: "TechPlantType", Title: "Anlagenarten", Extra: `
  # Ebene beim Aufbau aus den Immobilien: BUILDING (Gebäude), RENTOBJ (Mietobjekt), ROOM (Raum)
  column "build_level" {
    type = text
    null = true
  }`},
	{Table: "unit", Object: "TechUnit", Title: "Einheiten", Extra: `
  column "decimals" {
    type    = bigint
    default = 0
  }
  # seit 0.4.2: Kurzzeichen hinter Zahlen (z. B. Einh., m³, kWh; leer = Bezeichnung)
  column "symbol" {
    type = text
    null = true
  }`},
	{Table: "medium", Object: "TechMedium", Title: "Sparten", Extra: `
  # seit 0.6.2: Abrechnungseinheit (z. B. Gas: erfasst in m³, abgerechnet in kWh)
  column "billing_unit" {
    type = text
    null = true
  }
  # Einheit des Hauptzählwerks (Katalog Einheiten)
  column "unit" {
    type = text
    null = true
  }
  # Eichfrist in Jahren (0 = keine)
  column "calibration_years" {
    type    = bigint
    default = 0
  }
  # Zählwerk eines neuen Zählers ohne Vorlage im Gerätetyp (leer = keins)
  column "register_code" {
    type = text
    null = true
  }
  # Verbrauchsauswertung: auffällig ab so viel Prozent über dem üblichen Tagesverbrauch
  column "alert_percent" {
    type    = bigint
    default = 50
  }
  # jahreszeitabhängig (Heizung): Auffälligkeit je Jahr statt je Ablesezeitraum
  column "is_seasonal" {
    type    = boolean
    default = false
  }
  # Übersicht: Ablesung fällig, wenn die letzte älter ist (Tage; 0 = nie)
  column "reading_days" {
    type    = bigint
    default = 365
  }
  # seit 0.6.1: raumbezogen – beim Aufbau der Anlagen an den Raum (z. B. Heizkostenverteiler)
  column "per_room" {
    type    = boolean
    default = false
  }
  # seit 0.6.2: Tausch nach Jahren ab Eichjahr (sonst Baujahr, sonst erstem Einbau) –
  # empfohlen, Pflicht (leer = Eichfrist), untragbar
  column "replace_should_years" {
    type = bigint
    null = true
  }
  column "replace_must_years" {
    type = bigint
    null = true
  }
  column "replace_critical_years" {
    type = bigint
    null = true
  }`},
	{Table: "number_type", Object: "TechNumberType", Title: "Nummernarten"},
	{Table: "relation_type", Object: "TechRelationType", Title: "Beziehungsarten (Versorgungsbaum)", Extra: `
  # im übergeordneten Messpunkt enthalten: Verbrauchsauswertung zeigt den Rest
  column "is_contained" {
    type    = boolean
    default = false
  }`},
	{Table: "reading_type", Object: "TechReadingType", Title: "Ablesearten", Extra: `
  # Vorschlag beim Zählertausch: Endstand des alten (REMOVE) bzw. Anfangsstand des neuen Geräts (INSTALL)
  column "replace_role" {
    type = text
    null = true
  }
  # ohne Ablesemitteilung: Stand stammt vom Versorger oder ist nachgetragen bzw. geschätzt
  column "skip_notice" {
    type    = boolean
    default = false
  }
  # in der App wählbar
  column "in_app" {
    type    = boolean
    default = false
  }
  # Dokumentart im DMS für Fotos aus der App (leer = ohne Foto)
  column "photo_doc_type" {
    type = text
    null = true
  }`},
	{Table: "link_object", Object: "TechLinkObject", Title: "Verknüpfbare Objekte", Extra: `
  # Object des anderen Moduls (Dienst), z. B. RentObject, Contract, BusinessPartner
  column "service_object" { type = text }
  # Schlüssel im Dienst mit Buchungskreis (<BuKr>|<ID>), sonst nur die ID
  column "company_scoped" {
    type    = boolean
    default = true
  }
  # Auswahl im Formular: Schlüsselfeld und Bezeichnungsfelder (durch Komma) der Liste
  column "value_field" {
    type = text
    null = true
  }
  column "label_fields" {
    type = text
    null = true
  }
  # Vertragsarten, deren Partner Nutzer des Objekts ist (z. B. MV,GM,SP) – zeigt
  # beim Messpunkt den Mieter aus dem laufenden Vertrag; leer = keiner
  column "tenant_contract_types" {
    type = text
    null = true
  }
  # Ablesemitteilung: Feld mit dem Geschäftspartner (Empfänger) und mit der
  # Kunden-/Vertragsnummer beim Partner, z. B. partner_id und external_number
  column "partner_field" {
    type = text
    null = true
  }
  column "reference_field" {
    type = text
    null = true
  }`},
	{Table: "link_role", Object: "TechLinkRole", Title: "Rollen der Verknüpfung", Extra: `
  # erlaubte verknüpfbare Objekte (Schlüssel, durch Komma; leer = alle)
  column "object_types" {
    type = text
    null = true
  }
  # seit 0.10.0: Vertragsarten zur Auswahl (durch Komma; leer = alle)
  column "contract_types" {
    type = text
    null = true
  }
  # höchstens ein Objekt je Rolle und Stichtag (z. B. Lieferant)
  column "is_exclusive" {
    type    = boolean
    default = false
  }
  # „misst für“: erscheint am Messpunkt, im Rundgang und in „Wo ist der Zähler?“
  column "is_user" {
    type    = boolean
    default = false
  }
  # erscheint in „Wo ist der Zähler?“
  column "show_in_where" {
    type    = boolean
    default = false
  }`},
	{Table: "maintenance_type", Object: "TechMaintenanceType", Title: "Wartungs- und Prüfarten", Extra: `
  # für diese Objektklassen (Schlüssel, durch Komma)
  column "object_classes" { type = text }
  # Abstand in Monaten
  column "interval_months" {
    type    = bigint
    default = 12
  }
  # in der Übersicht so viele Tage vor der Fälligkeit
  column "lead_days" {
    type    = bigint
    default = 30
  }
  # gesetzlich vorgeschrieben (Hinweis in der Übersicht)
  column "is_legal" {
    type    = boolean
    default = false
  }
  # Vorgangsart beim Beauftragen (Modul process; leer = kein Vorgang)
  column "process_type" {
    type = text
    null = true
  }`},
	// seit 0.7.0: Importprofil für Ablesungen (Export des Messdienstes, Monatswerte)
	{Table: "import_profile", Object: "TechImportProfile", Title: "Importprofile (Ablesungen einlesen)", Extra: `
  # LONG: eine Zeile je Stand; WIDE: eine Zeile je Gerät, Datum in der Kopfzeile ab Spalte Stand
  column "layout" {
    type    = text
    default = "LONG"
  }
  column "separator" {
    type    = text
    default = ";"
  }
  column "header_rows" {
    type    = bigint
    default = 1
  }
  # Spalten (ab 1); Zählwerk leer = Zählwerk aus dem Profil bzw. einziges Zählwerk des Geräts
  column "col_number" { type = bigint }
  column "col_register" {
    type = bigint
    null = true
  }
  column "col_date" {
    type = bigint
    null = true
  }
  column "col_value" { type = bigint }
  # TT.MM.JJJJ, JJJJ-MM-TT, MM.JJJJ … (ohne Tag = Monatsletzter)
  column "date_format" {
    type    = text
    default = "TT.MM.JJJJ"
  }
  column "decimal_comma" {
    type    = boolean
    default = true
  }
  # STAND: Zählerstand; CONSUMPTION: Verbrauch seit dem vorigen Stand
  column "value_kind" {
    type    = text
    default = "STAND"
  }
  column "number_type" {
    type = text
    null = true
  }
  column "register_code" {
    type = text
    null = true
  }
  column "reading_type" { type = text }
  column "reader" {
    type = text
    null = true
  }`},
	{Table: "notice_type", Object: "TechNoticeType", Title: "Mitteilungsarten (Ablesemitteilung)", Extra: `
  # Empfänger: das in dieser Rolle verknüpfte Objekt (z. B. Liefervertrag → Partner)
  column "link_role" { type = text }
  # Nummernart, die im Brief als Zählernummer steht (leer = alle Nummern)
  column "number_type" {
    type = text
    null = true
  }
  # Vorlage (Code|Sprache, Verwendung LETTER; leer = erste der Verwendung)
  column "template" {
    type = text
    null = true
  }
  # Dokumentart im DMS (leer = nicht ablegen)
  column "doc_type" {
    type = text
    null = true
  }
  column "subject" { type = text }
  column "body"    { type = text }
  # seit 0.11.0: Versandweg (LETTER, MAIL; leer = Brief) und Rahmen der Mail um den Text
  column "channel" {
    type = text
    null = true
  }
  column "mail_body" {
    type = text
    null = true
  }`},
}

func catalogHCL() string {
	var b strings.Builder
	for _, c := range catalogTables {
		fmt.Fprintf(&b, `
table "techobj__%s" {
  schema = schema.main
  column "company_code" { type = text }
  column "code"         { type = text }
  column "name"         { type = text }
  column "sort_order" {
    type    = bigint
    default = 0
  }
  column "is_active" {
    type    = boolean
    default = true
  }%s
  primary_key { columns = [column.company_code, column.code] }
}
`, c.Table, c.Extra)
	}
	return b.String()
}

// optional: Textspalten, die leer bleiben dürfen.
func optional(cols ...string) string {
	var b strings.Builder
	for _, c := range cols {
		fmt.Fprintf(&b, `
  column %q {
    type = text
    null = true
  }`, c)
	}
	return b.String()
}

func optNum(cols ...string) string {
	var b strings.Builder
	for _, c := range cols {
		fmt.Fprintf(&b, `
  column %q {
    type = double
    null = true
  }`, c)
	}
	return b.String()
}

const validity = `
  column "valid_from" { type = date }
  column "valid_to"   { type = date }`

var schemaHCL = catalogHCL() + `
# Lagebaum: Gebäude › Geschoss › Raum › Zählerschrank – mit Wegbeschreibung
# und Zugang, damit man den Zähler findet.
table "techobj__location" {
  schema = schema.main
  column "company_code" { type = text }
  column "location_id"  { type = text }
  column "designation"  { type = text }` +
	optional("parent_id", "level", "directions", "access_info", "contact_id", "note", "status") + validity +
	optional("changed_at", "changed_by") + `
  primary_key { columns = [column.company_code, column.location_id] }
  index "techobj__location_parent" {
    columns = [column.company_code, column.parent_id]
  }
}

# Anlage (seit 0.6.0): fasst Messpunkte zusammen und besteht aus Teilanlagen
# (Verweis auf die übergeordnete Anlage) – z. B. Heizkostenverteilung Haus ›
# Nutzeinheit WE 04 › Zählergruppe 1. Auf jeder Ebene hängen Messpunkte.
table "techobj__plant" {
  schema = schema.main
  column "company_code" { type = text }
  column "plant_id"     { type = text }
  column "designation"  { type = text }` +
	optional("plant_type", "parent_id", "location_id", "room_no", "room_type", "note", "status") + validity +
	optional("changed_at", "changed_by") + `
  # seit 0.6.2: Reihenfolge unter der übergeordneten Anlage (Zimmer: aus dem Raumbuch)
  column "sort_order" {
    type    = bigint
    default = 0
  }
  # seit 0.6.5: Tausch Pflicht nach Jahren für alle Geräte der Anlage und ihrer
  # Teilanlagen (z. B. Vertrag mit dem Messdienst; leer = Gerätetyp bzw. Sparte)
  column "replace_must_years" {
    type = bigint
    null = true
  }
  primary_key { columns = [column.company_code, column.plant_id] }
  index "techobj__plant_parent" {
    columns = [column.company_code, column.parent_id]
  }
}

# Messpunkte einer Anlage (Zeitscheibe); ein Messpunkt kann mehreren Anlagen angehören.
table "techobj__plant_point" {
  schema = schema.main
  column "company_code" { type = text }
  column "plant_id"     { type = text }
  column "point_id"     { type = text }` + validity + optional("note") + `
  primary_key { columns = [column.company_code, column.plant_id, column.point_id, column.valid_from] }
  index "techobj__plant_point_point" {
    columns = [column.company_code, column.point_id]
  }
  foreign_key "techobj__plant_point_plant_fk" {
    columns     = [column.company_code, column.plant_id]
    ref_columns = [table.techobj__plant.column.company_code, table.techobj__plant.column.plant_id]
  }
  foreign_key "techobj__plant_point_point_fk" {
    columns     = [column.company_code, column.point_id]
    ref_columns = [table.techobj__point.column.company_code, table.techobj__point.column.point_id]
  }
}

# Technische Objekte einer Anlage (seit 0.6.2, Zeitscheibe) – z. B. Rauchwarnmelder im
# Zimmer, Heizungsanlage im Haus; Kategorie ist die Objektklasse.
table "techobj__plant_object" {
  schema = schema.main
  column "company_code" { type = text }
  column "plant_id"     { type = text }
  column "equipment_id" { type = text }` + validity + optional("note") + `
  primary_key { columns = [column.company_code, column.plant_id, column.equipment_id, column.valid_from] }
  index "techobj__plant_object_eq" {
    columns = [column.company_code, column.equipment_id]
  }
  foreign_key "techobj__plant_object_plant_fk" {
    columns     = [column.company_code, column.plant_id]
    ref_columns = [table.techobj__plant.column.company_code, table.techobj__plant.column.plant_id]
  }
  foreign_key "techobj__plant_object_eq_fk" {
    columns     = [column.company_code, column.equipment_id]
    ref_columns = [table.techobj__equipment.column.company_code, table.techobj__equipment.column.equipment_id]
  }
}

# Gerätetyp (Modell): Hersteller, Modell, Vorlage der Zählwerke; hier hängen
# Datenblatt, Anleitung, Zulassung für alle Geräte des Typs.
table "techobj__equipment_type" {
  schema = schema.main
  column "company_code" { type = text }
  column "type_id"      { type = text }
  column "object_class" { type = text }
  column "designation"  { type = text }` +
	optional("manufacturer", "model", "medium", "principle", "ownership", "note", "status") + `
  column "calibration_years" {
    type = bigint
    null = true
  }
  column "lifetime_years" {
    type = bigint
    null = true
  }
  # seit 0.6.2: Tausch nach Jahren ab Eichjahr (sonst Baujahr, sonst erstem Einbau) –
  # empfohlen, Pflicht (leer = Eichfrist), untragbar
  column "replace_should_years" {
    type = bigint
    null = true
  }
  column "replace_must_years" {
    type = bigint
    null = true
  }
  column "replace_critical_years" {
    type = bigint
    null = true
  }` + optional("changed_at", "changed_by") + `
  primary_key { columns = [column.company_code, column.type_id] }
}

# Zählwerke eines Gerätetyps (Vorlage) bzw. eines Geräts.
table "techobj__type_register" {
  schema = schema.main
  column "company_code"  { type = text }
  column "type_id"       { type = text }
  column "register_code" { type = text }
  column "designation"   { type = text }
  column "unit"          { type = text }
  column "decimals" {
    type    = bigint
    default = 0
  }` + optNum("overflow", "factor") + `
  primary_key { columns = [column.company_code, column.type_id, column.register_code] }
  foreign_key "techobj__type_register_type_fk" {
    columns     = [column.company_code, column.type_id]
    ref_columns = [table.techobj__equipment_type.column.company_code, table.techobj__equipment_type.column.type_id]
  }
}

# Technisches Objekt (Exemplar): Zähler, Heizung, Aufzug, Rauchwarnmelder …
table "techobj__equipment" {
  schema = schema.main
  column "company_code" { type = text }
  column "equipment_id" { type = text }
  column "object_class" { type = text }
  column "designation"  { type = text }` +
	optional("type_id", "location_id", "position", "ownership", "note", "status") + `
  column "build_year" {
    type = bigint
    null = true
  }
  column "calibration_year" {
    type = bigint
    null = true
  }` + validity + optional("changed_at", "changed_by") + `
  primary_key { columns = [column.company_code, column.equipment_id] }
  index "techobj__equipment_type_idx" {
    columns = [column.company_code, column.type_id]
  }
}

# Nummern je Gerät: Seriennummer, Zählernummer, Funk-ID, Nummer beim Messdienst …
table "techobj__equipment_number" {
  schema = schema.main
  column "company_code" { type = text }
  column "equipment_id" { type = text }
  column "number_type"  { type = text }
  column "number"       { type = text }` + optional("note") + `
  primary_key { columns = [column.company_code, column.equipment_id, column.number_type, column.number] }
  index "techobj__equipment_number_no" {
    columns = [column.company_code, column.number]
  }
  foreign_key "techobj__equipment_number_eq_fk" {
    columns     = [column.company_code, column.equipment_id]
    ref_columns = [table.techobj__equipment.column.company_code, table.techobj__equipment.column.equipment_id]
  }
}

table "techobj__register" {
  schema = schema.main
  column "company_code"  { type = text }
  column "equipment_id"  { type = text }
  column "register_code" { type = text }
  column "designation"   { type = text }
  column "unit"          { type = text }
  column "decimals" {
    type    = bigint
    default = 0
  }` + optNum("overflow", "factor") + `
  primary_key { columns = [column.company_code, column.equipment_id, column.register_code] }
  foreign_key "techobj__register_eq_fk" {
    columns     = [column.company_code, column.equipment_id]
    ref_columns = [table.techobj__equipment.column.company_code, table.techobj__equipment.column.equipment_id]
  }
}

# Messpunkt (Zählerplatz): bleibt am Ort, auch ohne eingebautes Gerät.
table "techobj__point" {
  schema = schema.main
  column "company_code" { type = text }
  column "point_id"     { type = text }
  column "designation"  { type = text }
  column "medium"       { type = text }` +
	optional("object_class", "registers", "market_location", "provider_number", "host_id", "note", "status") + validity +
	optional("changed_at", "changed_by") + `
  primary_key { columns = [column.company_code, column.point_id] }
}

# Lage des Messpunkts (Zeitscheibe): Knoten im Lagebaum und Position dort.
table "techobj__point_location" {
  schema = schema.main
  column "company_code" { type = text }
  column "point_id"     { type = text }
  column "location_id"  { type = text }` + validity + optional("position") + `
  primary_key { columns = [column.company_code, column.point_id, column.valid_from] }
  index "techobj__point_location_loc" {
    columns = [column.company_code, column.location_id]
  }
  foreign_key "techobj__point_location_point_fk" {
    columns     = [column.company_code, column.point_id]
    ref_columns = [table.techobj__point.column.company_code, table.techobj__point.column.point_id]
  }
  foreign_key "techobj__point_location_loc_fk" {
    columns     = [column.company_code, column.location_id]
    ref_columns = [table.techobj__location.column.company_code, table.techobj__location.column.location_id]
  }
}

# Versorgungsbaum (Zeitscheibe): übergeordneter ↔ untergeordneter Messpunkt.
table "techobj__point_relation" {
  schema = schema.main
  column "company_code"  { type = text }
  column "parent_id"     { type = text }
  column "child_id"      { type = text }
  column "relation_type" { type = text }` + validity + optional("note") + `
  primary_key { columns = [column.company_code, column.parent_id, column.child_id, column.valid_from] }
  index "techobj__point_relation_child" {
    columns = [column.company_code, column.child_id]
  }
  foreign_key "techobj__point_relation_parent_fk" {
    columns     = [column.company_code, column.parent_id]
    ref_columns = [table.techobj__point.column.company_code, table.techobj__point.column.point_id]
  }
  foreign_key "techobj__point_relation_child_fk" {
    columns     = [column.company_code, column.child_id]
    ref_columns = [table.techobj__point.column.company_code, table.techobj__point.column.point_id]
  }
}

# Einbau (Zeitscheibe): Gerät ↔ Messpunkt.
table "techobj__installation" {
  schema = schema.main
  column "company_code" { type = text }
  column "point_id"     { type = text }
  column "equipment_id" { type = text }` + validity + optional("note") + `
  primary_key { columns = [column.company_code, column.point_id, column.equipment_id, column.valid_from] }
  index "techobj__installation_eq" {
    columns = [column.company_code, column.equipment_id]
  }
  foreign_key "techobj__installation_point_fk" {
    columns     = [column.company_code, column.point_id]
    ref_columns = [table.techobj__point.column.company_code, table.techobj__point.column.point_id]
  }
  foreign_key "techobj__installation_eq_fk" {
    columns     = [column.company_code, column.equipment_id]
    ref_columns = [table.techobj__equipment.column.company_code, table.techobj__equipment.column.equipment_id]
  }
}

# Ablesung je Zählwerk und Tag: neutrales Faktum (wann, welcher Stand, woher,
# wer). Abrechnung, Tarife, Preise gehören nicht hierher.
table "techobj__reading" {
  schema = schema.main
  column "company_code"  { type = text }
  column "equipment_id"  { type = text }
  column "register_code" { type = text }
  column "read_on"       { type = date }
  column "reading_type"  { type = text }
  column "value"         { type = double }` +
	optional("read_time", "point_id", "reader", "source", "reported_to", "note", "status", "changed_at", "changed_by", "reported_on", "report_document", "report_mail") + optNum("billed_value") + `
  primary_key { columns = [column.company_code, column.equipment_id, column.register_code, column.read_on, column.reading_type] }
  index "techobj__reading_point" {
    columns = [column.company_code, column.point_id, column.read_on]
  }
  foreign_key "techobj__reading_register_fk" {
    columns     = [column.company_code, column.equipment_id, column.register_code]
    ref_columns = [table.techobj__register.column.company_code, table.techobj__register.column.equipment_id, table.techobj__register.column.register_code]
  }
}

# Umrechnung (Zeitscheibe, seit 0.6.2): erfasster Verbrauch → Abrechnungseinheit,
# z. B. Gas m³ × Brennwert × Zustandszahl = kWh, Werte aus der Versorgerrechnung.
table "techobj__conversion" {
  schema = schema.main
  column "company_code" { type = text }
  column "point_id"     { type = text }` + validity + optNum("calorific_value", "z_number", "factor") + optional("unit", "source", "note", "changed_at", "changed_by") + `
  primary_key { columns = [column.company_code, column.point_id, column.valid_from] }
}

# Ableser (seit 0.9.4): Teilnehmer der App ↔ Haus (Lage mit allem darunter) oder alle Häuser
table "techobj__reader" {
  schema = schema.main
  column "company_code"   { type = text }
  column "participant_id" { type = text }
  column "reader_no"      { type = bigint }
  column "all_locations" {
    type    = boolean
    default = false
  }` + validity + optional("location_id", "note", "changed_at", "changed_by") + `
  primary_key { columns = [column.company_code, column.participant_id, column.reader_no] }
}

# Wartungen und Prüfungen eines technischen Objekts (Nachweis, nächste Fälligkeit).
table "techobj__maintenance" {
  schema = schema.main
  column "company_code"     { type = text }
  column "equipment_id"     { type = text }
  column "maintenance_type" { type = text }
  column "done_on"          { type = date }` + optional("performed_by", "partner_id", "result", "next_due", "process_id", "note", "changed_at", "changed_by") + `
  primary_key { columns = [column.company_code, column.equipment_id, column.maintenance_type, column.done_on] }
  foreign_key "techobj__maintenance_eq_fk" {
    columns     = [column.company_code, column.equipment_id]
    ref_columns = [table.techobj__equipment.column.company_code, table.techobj__equipment.column.equipment_id]
  }
}

# Brücke (Zeitscheibe): Messpunkt, Lageknoten oder technisches Objekt ↔ Objekt
# eines anderen Moduls in einer Rolle (Standort, misst für, Lieferant,
# Netzbetreiber, Messdienst, Wartung …).
table "techobj__link" {
  schema = schema.main
  column "company_code" { type = text }
  column "source_kind"  { type = text }
  column "source_id"    { type = text }
  column "role_code"    { type = text }
  column "object_type"  { type = text }
  column "object_id"    { type = text }` + validity + optional("note") + `
  primary_key { columns = [column.company_code, column.source_kind, column.source_id, column.role_code, column.object_type, column.object_id, column.valid_from] }
  index "techobj__link_target" {
    columns = [column.company_code, column.object_type, column.object_id]
  }
}
`
