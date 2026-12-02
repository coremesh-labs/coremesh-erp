package export

import (
	"fmt"
	"strings"
)

// Schema der Sichten (Atlas HCL, Präfix export__, keine DROPs).
//
//	view_type ──< rule          Sichtart (Katalog je Buchungskreis) mit Auswahlregeln
//	target                      Ziele (Verzeichnis, zip)
//	view                        gespeicherte Sicht: Sichtart + Parameter
//	run ──< item                Lauf zu einem Stichtag mit seinen Dokumenten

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

func intCols(cols ...string) string {
	var b strings.Builder
	for _, c := range cols {
		fmt.Fprintf(&b, `
  column %q {
    type = bigint
    null = true
  }`, c)
	}
	return b.String()
}

func dateCols(cols ...string) string {
	var b strings.Builder
	for _, c := range cols {
		fmt.Fprintf(&b, `
  column %q {
    type = date
    null = true
  }`, c)
	}
	return b.String()
}

func boolCol(name string, def bool) string {
	return fmt.Sprintf(`
  column %q {
    type    = boolean
    default = %v
  }`, name, def)
}

const catalogTail = `
  column "sort_order" {
    type    = bigint
    default = 0
  }
  column "is_active" {
    type    = boolean
    default = true
  }
  primary_key { columns = [column.company_code, column.code] }
}
`

var schemaHCL = `
# Sichtart: was zusammengestellt wird (Regeln), wie gegliedert (Ordner) und benannt (Datei).
# params: Parameter, die eine Sicht dieser Art braucht (Komma: period, building, object, contract, partner, process).
table "export__view_type" {
  schema = schema.main
  column "company_code" { type = text }
  column "code"         { type = text }
  column "name"         { type = text }` + optional("params", "folder_pattern", "file_pattern", "sort_by", "note",
	// seit 0.3.0: Datasets – Schlüssel, Rhythmus, Name, Erzeugen vor dem Sammeln, Ende und Lebensdauer
	"key_by", "rhythm", "dataset_pattern", "refresh_call", "end_field",
	// seit 0.4.0: Freigabe (Vorschlag) für Sichten ohne eigene Freigaben
	"grant_role", "grant_rule",
	// seit 0.6.0: Objektdaten (JSON eines Fachobjekts), Beteiligte, Modul der App, Umfang, Vorgangsrollen (BETEILIGTE)
	"export_call", "participants_call", "app_module", "scope", "grant_process_roles", "keys_call") + intCols("lifetime_months", "end_days") + boolCol("replace_same", false) +
	// seit 0.14.0: Meldungen des Fachmoduls als Push an die Geräte
	boolCol("push", true) +
	// seit 0.15.0: Zusatzangaben je Dokument (Systemaufrufe, Komma)
	optional("info_calls") + catalogTail + `
# Regel einer Sichtart: Dokumente des Buchungskreises (abgelegt), eingeschränkt nach
# Dokumentart, Kategorie, Ablage (Anfang der Nummer), Bezug (Object + Parameter der Sicht),
# Partner und Zeitraum; exclude nimmt Treffer wieder heraus; folder übersteuert die Gliederung.
table "export__rule" {
  schema = schema.main
  column "company_code" { type = text }
  column "view_type"    { type = text }
  column "rule_no"      { type = bigint }` + optional("name", "doc_type", "doc_category", "file_account", "ref_object", "ref_param", "folder",
	// seit 0.13.0: Dokumente aus dem Fachmodul (Object.Aktion, z. B. Process.noticeDocuments)
	"docs_call") +
	boolCol("by_partner", false) + boolCol("in_period", true) + boolCol("exclude", false) + boolCol("is_active", true) + `
  primary_key { columns = [column.company_code, column.view_type, column.rule_no] }
  foreign_key "export__rule_type_fk" {
    columns     = [column.company_code, column.view_type]
    ref_columns = [table.export__view_type.column.company_code, table.export__view_type.column.code]
  }
}

# Ziel: DIRECTORY (Ordner auf dem Server) oder ZIP (Download; mit Pfad als Datei dort).
table "export__target" {
  schema = schema.main
  column "company_code" { type = text }
  column "code"         { type = text }
  column "name"         { type = text }
  column "kind"         { type = text }` + optional("path", "note",
	// seit 0.4.0: Objektspeicher (Ablage für die PWA): Anbieter, Adressen, Aufbewahrung
	"provider", "public_url", "pwa_url",
	// seit 0.5.0: Modulliste (Fassung, Inhalt) und App-Verzeichnis
	"modules_hash", "app_path", "app_sha", "app_at",
	// seit 0.7.0: Cloudflare R2 (Konto, Bucket, Access Key ID; das Secret in export__secret)
	"r2_account", "r2_bucket", "r2_key_id") + intCols("keep_days", "warn_mb", "modules_version",
	// seit 0.11.0: Rückkanal (abholen, wiederholen, aufbewahren)
	"msg_minutes", "msg_retries", "msg_retry_minutes", "msg_keep_days",
	// seit 0.18.0: Sicherheit (Zeitfenster der Signatur in Sekunden)
	"sec_window") + optional("sec_signature", "worker_hash", "app_sig") + boolCol("sec_tls", true) + catalogTail + `
# seit 0.18.0: Sicherheitsmeldungen (Worker vor der Ablage, App)
table "export__alarm" {
  schema = schema.main
  column "company_code" { type = text }
  column "alarm_id"     { type = text }
  column "status"       { type = text }` + optional("target", "source", "kind", "severity", "key_name", "participant_id", "occurred_at", "agent", "net", "country",
	"path", "details", "checked_at", "checked_by", "note", "created_at") + intCols("device_no") + `
  primary_key { columns = [column.company_code, column.alarm_id] }
}

# Gespeicherte Sicht, z. B. „Steuerbüro 2025“.
table "export__view" {
  schema = schema.main
  column "company_code" { type = text }
  column "view_id"      { type = text }
  column "name"         { type = text }
  column "view_type"    { type = text }` + dateCols("date_from", "date_to") +
	optional("building_id", "object_id", "contract_id", "partner_id", "process_id", "target", "note", "last_run",
		// seit 0.3.0: Schlüssel und Rhythmus (leer = Sichtart), Sammelzeiger für neue Schlüssel
		"key_by", "rhythm", "pointer", "checked_at",
		// seit 0.6.0: Umfang der Objektdaten (leer = Sichtart)
		"scope") + intCols("lifetime_months", "event_seq") + boolCol("is_active", true) + `
  primary_key { columns = [column.company_code, column.view_id] }
  foreign_key "export__view_type_fk" {
    columns     = [column.company_code, column.view_type]
    ref_columns = [table.export__view_type.column.company_code, table.export__view_type.column.code]
  }
}

# Lauf: die Sicht zu einem Stichtag ausgeführt; params hält die Parameter fest (JSON).
# Status OPEN (nachbessern) bzw. EXPORTED; Ausgaben stehen im Protokoll (log).
table "export__run" {
  schema = schema.main
  column "company_code" { type = text }
  column "run_id"       { type = text }
  column "view_id"      { type = text }
  column "name"         { type = text }
  column "status"       { type = text }
  column "key_date"     { type = date }
  column "created_at"   { type = text }` +
	optional("view_type", "params", "created_by", "exported_at", "exported_by", "target", "export_path", "manifest_sha256", "message", "log",
		"dataset_id") + intCols("item_count", "excluded_count", "total_size", "state_no", "new_count", "marked_count") + `
  primary_key { columns = [column.company_code, column.run_id] }
}

# Dokument eines Laufs: Ordner und Dateiname nach der Sichtart, Prüfsumme aus dem DMS.
table "export__item" {
  schema = schema.main
  column "company_code" { type = text }
  column "run_id"       { type = text }
  column "item_no"      { type = bigint }
  column "document_id"  { type = text }` +
	optional("folder", "file_name", "title", "doc_type", "doc_category", "partner_id", "partner_name", "file_account", "sha256", "reason",
		// seit 0.3.0: Kennzeichen (storniert, ersetzt, gelöscht …), ersetzt durch, Stand der Aufnahme
		"mark", "mark_note", "mark_on", "replaced_by", "first_run", "source_name") +
	dateCols("doc_date") + intCols("rule_no", "size") + boolCol("excluded", false) + boolCol("added", false) + boolCol("is_new", false) + `
  primary_key { columns = [column.company_code, column.run_id, column.item_no] }
  index "export__item_document" {
    columns = [column.company_code, column.run_id, column.document_id]
  }
  foreign_key "export__item_run_fk" {
    columns     = [column.company_code, column.run_id]
    ref_columns = [table.export__run.column.company_code, table.export__run.column.run_id]
  }
}
` + datasetHCL + ablageHCL

// Dataset (seit 0.3.0): dauerhaftes Ergebnis einer Sicht je Schlüssel; die Läufe sind
// seine Stände. Kennzeichenregeln markieren Elemente (z. B. storniert) über den Status
// eines verknüpften Objekts.
var datasetHCL = `
table "export__dataset" {
  schema = schema.main
  column "company_code" { type = text }
  column "dataset_id"   { type = text }
  column "view_id"      { type = text }
  column "name"         { type = text }
  column "status"       { type = text }
  column "created_at"   { type = text }` +
	optional("key_value", "view_type", "key_by", "rhythm", "partner_id", "process_id", "pointer", "created_by", "closed_at", "deleted_at", "deleted_by",
		"last_run", "last_delivery", "refreshed_at", "note", "log",
		// seit 0.4.0: in der Ablage (Objektspeicher) – ID, Ziel, Zeitpunkt, letzter Index
		"store_id", "store_target", "store_at", "store_index",
		// seit 0.14.0: Push – Kennungen des letzten Abbilds, noch zu sendende Meldungen
		"push_ids", "push_pending",
		// seit 0.15.0: Prüfsumme der Zusatzangaben im Index
		"info_hash") +
	dateCols("period_from", "period_to", "next_due", "delete_after") + intCols("item_count", "marked_count", "state_count", "store_version") + boolCol("pending", false) + `
  primary_key { columns = [column.company_code, column.dataset_id] }
  index "export__dataset_key" {
    columns = [column.company_code, column.view_id, column.key_value]
  }
}

table "export__mark_rule" {
  schema = schema.main
  column "company_code" { type = text }
  column "code"         { type = text }
  column "name"         { type = text }` + optional("ref_object", "key_field", "status_field", "statuses", "mark_label", "note") + catalogTail

// Ablage für die PWA (seit 0.4.0, Konzept Ablage_Dateiformat_Konzept.txt Abschnitt 7):
// Rollen und Teilnehmer, Freigaben je Sicht, Zugriffe, Schlüssel, Dateien der Ablage.
var ablageHCL = `
table "export__role" {
  schema = schema.main
  column "company_code" { type = text }
  column "code"         { type = text }
  column "name"         { type = text }` + optional("note",
	// seit 0.16.0: Einladung (Versandweg, Vorlage, Aktenfassung im DMS, Mail)
	"invite_channel", "invite_template", "invite_doc_type", "invite_file_account", "invite_mail_subject", "invite_mail_body",
	// seit 0.17.0: Meldung nach dem Einrichten
	"invite_notify", "invite_done_subject", "invite_done_body") +
	intCols("invite_days", "pin_min_length", "pin_attempts", "pin_lock_minutes") + boolCol("invite_mail_draft", false) + boolCol("pin_required", false) +
	boolCol("qr_setup", true) + catalogTail + `
# seit 0.16.0: Einladungen der Teilnehmer (Link per Mail bzw. Brief, Code per Brief)
table "export__invitation" {
  schema = schema.main
  column "company_code"   { type = text }
  column "invitation_id"  { type = text }
  column "participant_id" { type = text }
  column "status"         { type = text }` + optional("channel", "target", "file_path", "valid_until", "mail_out", "letter_job", "letter_doc", "process_id",
	"redeemed_at", "closed_at", "created_at", "created_by", "note", "notified") + intCols("device_no") + `
  primary_key { columns = [column.company_code, column.invitation_id] }
}

table "export__content_type" {
  schema = schema.main
  column "company_code" { type = text }
  column "content_type" { type = text }
  column "name"         { type = text }` + optional("packing", "extension", "note") + `
  column "sort_order" {
    type    = bigint
    default = 0
  }
  column "is_active" {
    type    = boolean
    default = true
  }
  primary_key { columns = [column.company_code, column.content_type] }
}

table "export__participant" {
  schema = schema.main
  column "company_code"   { type = text }
  column "participant_id" { type = text }
  column "name"           { type = text }
  column "status"         { type = text }
  column "created_at"     { type = text }` +
	optional("partner_id", "user_id", "email", "target", "start_id", "uid", "user_key", "user_public", "created_by", "setup_at", "setup_by",
		"locked_at", "start_hash", "start_at", "note", "log", "app_context",
		// seit 0.22.0: Stand für Module (zuletzt veröffentlicht) und deren Push-Meldungen
		"module_state", "push_ids", "push_pending") + intCols("key_no", "start_version") + `
  primary_key { columns = [column.company_code, column.participant_id] }
}

table "export__device" {
  schema = schema.main
  column "company_code"   { type = text }
  column "participant_id" { type = text }
  column "device_no"      { type = bigint }
  column "name"           { type = text }
  column "status"         { type = text }` +
	optional("user_key", "user_public", "start_id", "start_hash", "start_at", "setup_at", "setup_by", "locked_at", "note", "sign_key",
		// seit 0.14.0: Push-Anmeldung des Browsers (PushSubscription als JSON)
		"push_sub", "push_at") + intCols("key_no", "start_version") + `
  primary_key { columns = [column.company_code, column.participant_id, column.device_no] }
  foreign_key "export__device_fk" {
    columns     = [column.company_code, column.participant_id]
    ref_columns = [table.export__participant.column.company_code, table.export__participant.column.participant_id]
  }
}

# Rückkanal (seit 0.10.0): Nachrichtenarten der App und Eingang.
table "export__message_type" {
  schema = schema.main
  column "company_code" { type = text }
  column "code"         { type = text }
  column "name"         { type = text }` + optional("handler", "ref_kind", "note", "follow_up", "status_call") +
	// seit 0.14.0: von der App selbst (ohne Modul), z. B. PUSH_ABO
	boolCol("from_app", false) + catalogTail + `
table "export__message" {
  schema = schema.main
  column "company_code" { type = text }
  column "path"         { type = text }
  column "target"       { type = text }
  column "received_at"  { type = text }
  column "status"       { type = text }` + optional("message_id", "participant_id", "art", "module_id", "object_id", "sent_at", "result", "processed_at",
	// seit 0.11.0: Eingangsqueue (Objekt, Reihenfolge, Wiederholung, Inhalt)
	"queue_key", "next_at", "signed_by", "content") +
	intCols("device_no", "attempts", "size", "queue_ts") + `
  primary_key { columns = [column.company_code, column.path] }
}

table "export__participant_role" {
  schema = schema.main
  column "company_code"   { type = text }
  column "participant_id" { type = text }
  column "role_no"        { type = bigint }
  column "role"           { type = text }` + optional("partner_id", "note") + dateCols("valid_from", "valid_to") + `
  primary_key { columns = [column.company_code, column.participant_id, column.role_no] }
  foreign_key "export__participant_role_fk" {
    columns     = [column.company_code, column.participant_id]
    ref_columns = [table.export__participant.column.company_code, table.export__participant.column.participant_id]
  }
}

table "export__grant" {
  schema = schema.main
  column "company_code" { type = text }
  column "view_id"      { type = text }
  column "grant_no"     { type = bigint }
  column "role"         { type = text }
  column "rule"         { type = text }` + optional("module", "note",
	// seit 0.6.0: Regel BETEILIGTE – Rollen am Fachobjekt (Komma, leer = alle Beteiligten)
	"process_roles") + dateCols("valid_to") + boolCol("is_active", true) + `
  primary_key { columns = [column.company_code, column.view_id, column.grant_no] }
}

# seit 0.7.0: Geheimnisse der Ziele (z. B. R2-Secret), mit dem Hauptschlüssel verschlüsselt (x1:).
table "export__secret" {
  schema = schema.main
  column "company_code" { type = text }
  column "target"       { type = text }
  column "name"         { type = text }
  column "value"        { type = text }
  column "changed_at"   { type = text }
  primary_key { columns = [column.company_code, column.target, column.name] }
}

# seit 0.6.0: Umfang der Objektdaten – was ein Abbild (z. B. Vorgang process/1) enthält.
table "export__data_scope" {
  schema = schema.main
  column "company_code" { type = text }
  column "code"         { type = text }
  column "name"         { type = text }` + optional("note", "parties", "history", "children", "parts") + intCols("history_max", "years") +
	boolCol("description", false) + boolCol("assignee", false) + boolCol("steps", false) + boolCol("texts", false) + boolCol("documents", false) + catalogTail + `
# seit 0.6.0: Objektdaten eines Stands (Element mit document_id obj:…); Verweise auf
# Dokumente stehen als "ref":"doc:<id>" und werden beim Schreiben ersetzt.
table "export__object" {
  schema = schema.main
  column "company_code" { type = text }
  column "object_id"    { type = text }
  column "dataset_id"   { type = text }
  column "content_type" { type = text }
  column "data"         { type = text }
  column "created_at"   { type = text }` + optional("stand", "art_code", "art_name", "file_name") + `
  primary_key { columns = [column.company_code, column.object_id] }
  index "export__object_dataset" {
    columns = [column.company_code, column.dataset_id]
  }
}

table "export__access" {
  schema = schema.main
  column "company_code"   { type = text }
  column "participant_id" { type = text }
  column "dataset_id"     { type = text }
  column "role"           { type = text }
  column "since"          { type = text }` + optional("until") + `
  primary_key { columns = [column.company_code, column.participant_id, column.dataset_id] }
}

table "export__key" {
  schema = schema.main
  column "key_name"   { type = text }
  column "kind"       { type = text }
  column "created_at" { type = text }` + optional("company_code", "dataset_id", "participant_id", "public", "secret", "revoked_at", "note",
	"module_id") + intCols("version") + `
  primary_key { columns = [column.key_name] }
}

table "export__store_file" {
  schema = schema.main
  column "company_code" { type = text }
  column "target"       { type = text }
  column "path"         { type = text }
  column "kind"         { type = text }` +
	optional("dataset_id", "document_id", "source_sha", "key_name", "content_type", "file_name", "written_at", "unused_since", "deleted_at") + intCols("size") + `
  primary_key { columns = [column.company_code, column.target, column.path] }
  index "export__store_file_dataset" {
    columns = [column.company_code, column.target, column.dataset_id]
  }
}

# seit 0.5.0: Module der App (Paket, Rollen) und wer welches Modul hat
table "export__module" {
  schema = schema.main
  column "company_code" { type = text }
  column "module_id"    { type = text }
  column "name"         { type = text }` + optional("version", "entry", "content_types", "view_types", "back_channel", "package", "package_sha", "origin",
	"uploaded_at", "uploaded_by", "note") + intCols("api", "size") + boolCol("all_roles", false) + `
  column "sort_order" {
    type    = bigint
    default = 0
  }
  column "is_active" {
    type    = boolean
    default = true
  }
  primary_key { columns = [column.company_code, column.module_id] }
}

table "export__module_role" {
  schema = schema.main
  column "company_code" { type = text }
  column "module_id"    { type = text }
  column "role"         { type = text }` + optional("note") + `
  primary_key { columns = [column.company_code, column.module_id, column.role] }
  foreign_key "export__module_role_fk" {
    columns     = [column.company_code, column.module_id]
    ref_columns = [table.export__module.column.company_code, table.export__module.column.module_id]
  }
}

table "export__module_access" {
  schema = schema.main
  column "company_code"   { type = text }
  column "participant_id" { type = text }
  column "module_id"      { type = text }
  column "since"          { type = text }` + optional("until") + `
  primary_key { columns = [column.company_code, column.participant_id, column.module_id] }
}
`
