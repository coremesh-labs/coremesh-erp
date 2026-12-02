package legal

import (
	"fmt"
	"strings"
)

// Schema des Moduls Recht (Atlas HCL, Präfix legal__, keine DROPs).
//
//   - Kataloge je Buchungskreis (catalogTables): Schlüssel (company_code, code). Was ein
//     Status bedeutet (Entwurf, eingetragen, angefochten …), steht als Art im Katalog.
//   - Beschlusssammlung (collection) je WEG; darunter Versammlungen (meeting), Beschlüsse
//     (resolution) mit Änderungsprotokoll (resolution_change), Beschlussvorschläge (proposal)
//     und KI-Gespräche (chat).
//   - Rechtsquellen (source) mit Verknüpfungen (source_link) zu Beschluss, Vorschlag, Vorgang.
//   - Einstellungen je Buchungskreis (setting): KI-Anfrage für das Gespräch.

// catalogTable: ein Katalog je Buchungskreis mit Zusatzspalten.
type catalogTable struct {
	Table, Object, Title string
	Extra                string // weitere HCL-Spalten
}

var catalogTables = []catalogTable{
	{Table: "meeting_type", Object: "LegalMeetingType", Title: "Arten der Versammlung"},
	{Table: "resolution_kind", Object: "LegalResolutionKind", Title: "Beschlussarten"},
	{Table: "resolution_status", Object: "LegalResolutionStatus", Title: "Status der Beschlüsse", Extra: `
  # Art: DRAFT (Entwurf, änderbar) | VALID (eingetragen) | CHALLENGED (angefochten) | VOID (aufgehoben) | DONE (erledigt)
  column "kind" {
    type    = text
    default = "VALID"
  }`},
	{Table: "proposal_status", Object: "LegalProposalStatus", Title: "Status der Beschlussvorschläge", Extra: `
  # Art: OPEN (in Arbeit) | READY (abstimmungsreif) | DECIDED (als Beschluss übernommen) | DROPPED (verworfen)
  column "kind" {
    type    = text
    default = "OPEN"
  }`},
	{Table: "vote_basis", Object: "LegalVoteBasis", Title: "Stimmprinzipien"},
	{Table: "majority", Object: "LegalMajority", Title: "Erforderliche Mehrheiten"},
	{Table: "result", Object: "LegalResult", Title: "Ergebnisse der Abstimmung", Extra: `
  # der Beschluss ist zustande gekommen (sonst abgelehnt bzw. nicht zustande gekommen)
  column "accepted" {
    type    = boolean
    default = false
  }`},
	{Table: "source_kind", Object: "LegalSourceKind", Title: "Quellenarten", Extra: `
  # gerichtliche Entscheidung: mit Gericht, Datum und Aktenzeichen
  column "is_decision" {
    type    = boolean
    default = false
  }
  # höchste Zahl der Zeichen im Wortlaut (geschützte Texte); 0 = beliebig
  column "max_text" {
    type    = bigint
    default = 0
  }`},
}

func catalogHCL() string {
	var b strings.Builder
	for _, c := range catalogTables {
		fmt.Fprintf(&b, `
table "legal__%s" {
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

// numbers: Zahlenspalten, die leer bleiben dürfen.
func numbers(cols ...string) string {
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

// dates: Datumsspalten, die leer bleiben dürfen.
func dates(cols ...string) string {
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

var schemaHCL = catalogHCL() + `
# Beschlusssammlung: je WEG eine (entity_id bzw. partner_id höchstens einmal je Buchungskreis)
table "legal__collection" {
  schema = schema.main
  column "company_code"  { type = text }
  column "collection_id" { type = text }
  column "designation"   { type = text }` + optional("entity_id", "partner_id", "note") + `
  column "is_active" {
    type    = boolean
    default = true
  }
  primary_key { columns = [column.company_code, column.collection_id] }
}

# Versammlung der Eigentümer (auch ein Umlaufverfahren als Rahmen mehrerer Beschlüsse)
table "legal__meeting" {
  schema = schema.main
  column "company_code"  { type = text }
  column "collection_id" { type = text }
  column "meeting_no"    { type = bigint }
  column "meeting_date"  { type = date }
  column "meeting_type"  { type = text }
  column "title"         { type = text }` + optional("place", "chair", "process_id", "note", "changed_at", "changed_by") + `
  primary_key { columns = [column.company_code, column.collection_id, column.meeting_no] }
  foreign_key "legal__meeting_collection" {
    columns     = [column.company_code, column.collection_id]
    ref_columns = [table.legal__collection.column.company_code, table.legal__collection.column.collection_id]
  }
}

# Beschluss. resolution_no ist die technische Nummer (auch der Entwürfe); entry_no die
# laufende Nummer der Sammlung, vergeben beim Eintragen. Danach ändern nur noch
# Berichtigung und Vermerk (mit Protokoll in legal__resolution_change).
table "legal__resolution" {
  schema = schema.main
  column "company_code"    { type = text }
  column "collection_id"   { type = text }
  column "resolution_no"   { type = bigint }
  column "resolution_date" { type = date }
  column "kind"            { type = text }
  column "title"           { type = text }
  column "status"          { type = text }` + numbers("entry_no", "meeting_no", "proposal_no") +
	optional("top", "ballot", "text", "votes_yes", "votes_no", "votes_abstain", "vote_basis", "majority", "result", "note",
		"posted_at", "posted_by", "changed_at", "changed_by") + `
  primary_key { columns = [column.company_code, column.collection_id, column.resolution_no] }
  foreign_key "legal__resolution_collection" {
    columns     = [column.company_code, column.collection_id]
    ref_columns = [table.legal__collection.column.company_code, table.legal__collection.column.collection_id]
  }
  index "legal__resolution_meeting" {
    columns = [column.company_code, column.collection_id, column.meeting_no]
  }
}

# Protokoll je Beschluss: Eintragung, Berichtigung (mit Grund, Stand vorher), Vermerk
table "legal__resolution_change" {
  schema = schema.main
  column "company_code"  { type = text }
  column "collection_id" { type = text }
  column "resolution_no" { type = bigint }
  column "change_no"     { type = bigint }
  column "kind"          { type = text }
  column "changed_at"    { type = text }` + optional("changed_by", "reason", "before_text", "after_text") + `
  primary_key { columns = [column.company_code, column.collection_id, column.resolution_no, column.change_no] }
  foreign_key "legal__resolution_change_resolution" {
    columns     = [column.company_code, column.collection_id, column.resolution_no]
    ref_columns = [table.legal__resolution.column.company_code, table.legal__resolution.column.collection_id, table.legal__resolution.column.resolution_no]
  }
}

# Beschlussvorschlag: eine Idee Schritt für Schritt zum abstimmungsreifen Antrag
table "legal__proposal" {
  schema = schema.main
  column "company_code"  { type = text }
  column "collection_id" { type = text }
  column "proposal_no"   { type = bigint }
  column "title"         { type = text }
  column "status"        { type = text }` + numbers("meeting_no", "resolution_no") +
	optional("occasion", "goal", "draft_text", "reasoning", "costs", "majority", "open_points", "note", "changed_at", "changed_by") + `
  primary_key { columns = [column.company_code, column.collection_id, column.proposal_no] }
  foreign_key "legal__proposal_collection" {
    columns     = [column.company_code, column.collection_id]
    ref_columns = [table.legal__collection.column.company_code, table.legal__collection.column.collection_id]
  }
}

# KI-Gespräch: Frage zur Beschlusssammlung mit Antwort; der Benutzer kann es löschen
table "legal__chat" {
  schema = schema.main
  column "company_code"  { type = text }
  column "collection_id" { type = text }
  column "chat_no"       { type = bigint }
  column "asked_at"      { type = text }
  column "question"      { type = text }
  column "status"        { type = text }` + numbers("resolutions") + optional("asked_by", "provider", "answer", "log_id") + `
  primary_key { columns = [column.company_code, column.collection_id, column.chat_no] }
  foreign_key "legal__chat_collection" {
    columns     = [column.company_code, column.collection_id]
    ref_columns = [table.legal__collection.column.company_code, table.legal__collection.column.collection_id]
  }
}

# Rechtsquelle: Gesetz, Urteil, Kommentar … (seit 0.4.0)
table "legal__source" {
  schema = schema.main
  column "company_code" { type = text }
  column "source_no"    { type = bigint }
  column "kind"         { type = text }
  column "citation"     { type = text }
  column "title"        { type = text }` + dates("decision_date", "as_of", "checked_on") +
	optional("summary", "text", "court", "file_ref", "keywords", "url", "note", "changed_at", "changed_by") + `
  column "is_active" {
    type    = boolean
    default = true
  }
  primary_key { columns = [column.company_code, column.source_no] }
}

# Verknüpfung einer Rechtsquelle mit genau einem Ziel: Vorgang, Beschluss oder Beschlussvorschlag
table "legal__source_link" {
  schema = schema.main
  column "company_code" { type = text }
  column "source_no"    { type = bigint }
  column "link_no"      { type = bigint }` + numbers("resolution_no", "proposal_no") + optional("collection_id", "process_id", "reason") + `
  primary_key { columns = [column.company_code, column.source_no, column.link_no] }
  foreign_key "legal__source_link_source" {
    columns     = [column.company_code, column.source_no]
    ref_columns = [table.legal__source.column.company_code, table.legal__source.column.source_no]
  }
  index "legal__source_link_target" {
    columns = [column.company_code, column.collection_id, column.resolution_no]
  }
  index "legal__source_link_process" {
    columns = [column.company_code, column.process_id]
  }
}

# Einstellungen je Buchungskreis
table "legal__setting" {
  schema = schema.main
  column "company_code" { type = text }` + optional("ai_request") + `
  # Entwürfe bzw. offene Beschlussvorschläge im KI-Gespräch mitgeben
  column "ai_with_drafts" {
    type    = boolean
    default = true
  }
  column "ai_with_proposals" {
    type    = boolean
    default = false
  }
  # verknüpfte Rechtsquellen im KI-Gespräch mitgeben (seit 0.4.0)
  column "ai_with_sources" {
    type    = boolean
    default = true
  }
  primary_key { columns = [column.company_code] }
}
`
