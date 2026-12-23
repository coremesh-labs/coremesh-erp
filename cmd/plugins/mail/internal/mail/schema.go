package mail

import (
	"fmt"
	"strings"
)

// Schema des Posteingangs (Atlas HCL, Präfix mail__, keine DROPs).
//
//   - mailbox: Postfach je Buchungskreis (Zugang, Ordner, Fenster, Löschen erlaubt …),
//     secret: Passwort bzw. App-Passwort, mit dem Hauptschlüssel verschlüsselt;
//   - seen: Gedächtnis – je Mail und Ordner Kennungen, Kopf und Entscheidung, ohne Inhalt;
//     bleibt dauerhaft, damit eine entschiedene Mail nie wieder in die Liste kommt;
//   - message: Arbeitsfenster – aufbereitete Mails (Text, Kopf, Partner) mit dem
//     Original (gzip) bis zur Entscheidung; weitergeleitete Mails als eigene Zeilen;
//   - part: Anhänge und eingebettete Bilder einer Mail im Fenster mit der Auswahl
//     fürs DMS (übernehmen, Weg, Dokumentart, eigene Bezüge);
//   - seit 0.3.0: outgoing (Postausgang: Entwürfe und gesendete Mails), rule (Regeln des
//     Posteingangs), snippet (Textbausteine), target (Zuordnungsziele);
//   - seit 0.4.0: handling (Verfahren für Anhänge), part.handling; seit 0.17.0 rule.handling.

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
    type = bigint
    null = true
  }`, c)
	}
	return b.String()
}

func flag(col string, def bool) string {
	return fmt.Sprintf(`
  column %q {
    type    = boolean
    default = %t
  }`, col, def)
}

// defaultPublicDomains: Vorgabe der allgemeinen Maildienste für neue und bestehende
// Postfächer (Spaltenvorgabe; am Postfach pflegbar).
const defaultPublicDomains = "gmail.com, googlemail.com, gmx.de, gmx.net, gmx.at, gmx.ch, gmx.com, web.de, t-online.de, freenet.de, arcor.de, " +
	"yahoo.com, yahoo.de, outlook.com, outlook.de, hotmail.com, hotmail.de, live.com, live.de, icloud.com, me.com, mac.com, " +
	"aol.com, posteo.de, mailbox.org, mail.de, email.de, online.de, vodafone.de, kabelmail.de, proton.me, protonmail.com"

// defaultSkipFiles (seit 0.23.0): technische Anhänge, die nie ins DMS gehen – Signaturen
// (S/MIME, PGP); sie stecken in der abgelegten Mail. Spaltenvorgabe, am Postfach pflegbar.
const defaultSkipFiles = "*.p7s, signature.asc, application/pkcs7-signature, application/x-pkcs7-signature, application/pgp-signature"

var schemaHCL = `
table "mail__mailbox" {
  schema = schema.main
  column "company_code" { type = text }
  column "code"         { type = text }
  column "name"         { type = text }
  column "protocol" {
    type    = text
    default = "IMAP"
  }
  column "auth" {
    type    = text
    default = "PASSWORD"
  }` + optional("host", "user_name", "folders", "since_date", "mail_doc_type", "dms_inbox", "diary_type", "entry_kind",
	"process_type", "last_fill_at", "last_result", "changed_at", "changed_by",
	// seit 0.2.0: OAuth 2.0
	"oauth_client_id", "oauth_auth_url", "oauth_token_url", "oauth_scope", "oauth_redirect",
	// seit 0.3.0: Versand
	"smtp_host", "sender_name", "sender_email", "reply_to", "signature", "out_doc_type",
	// seit 0.7.0: Ablage gesendeter Mails, wenn das DMS keine findet
	"out_file_account",
	// seit 0.23.0: Ablage empfangener Mails, wenn das DMS keine findet
	"in_file_account") +
	optNum("port", "window_size", "inline_limit_kb", "fill_minutes", "timeout_seconds", "smtp_port") +
	flag("tls", true) + flag("delete_allowed", false) +
	// seit 0.3.4: Partner über die Domain; allgemeine Maildienste (Vorgabe, am Postfach änderbar)
	flag("partner_exact_only", false) +
	// seit 0.5.0: Empfangsbestätigung (Ablage des Moduls Sichten, Bestätigungslink) und Lesebestätigung
	optional("track_target") +
	// 0.5.0 Signaturbild, seit 0.5.1 ungenutzt (Spalten bleiben – der Host löscht keine Spalten)
	optional("sig_image", "sig_image_type") + optNum("track_minutes") + flag("no_mdn", false) + flag("no_confirm_link", false) + flag("no_mdn_file", false) + optional("after_file", "file_folder") + flag("no_reply_file", false) + optNum("news_days") + `
  column "confirm_text" {
    type    = text
    null    = true
    default = "` + defaultConfirmText + `"
  }
  column "skip_files" {
    type    = text
    null    = true
    default = "` + defaultSkipFiles + `"
  }
  column "public_domains" {
    type    = text
    null    = true
    default = "` + defaultPublicDomains + `"
  }
  column "sort_order" {
    type    = bigint
    default = 0
  }` + flag("is_active", true) + `
  primary_key { columns = [column.company_code, column.code] }
}

table "mail__secret" {
  schema = schema.main
  column "company_code" { type = text }
  column "mailbox"      { type = text }
  column "value"        { type = text }
  column "changed_at"   { type = text }
  primary_key { columns = [column.company_code, column.mailbox] }
}

# seit 0.2.0: OAuth 2.0 je Postfach – Clientschlüssel und Erneuerungstoken verschlüsselt,
# PKCE-Prüfwert und state der laufenden Anmeldung.
table "mail__oauth" {
  schema = schema.main
  column "company_code" { type = text }
  column "mailbox"      { type = text }` + optional("client_secret", "refresh_token", "verifier", "state", "started_at", "token_at") + `
  primary_key { columns = [column.company_code, column.mailbox] }
}

table "mail__seen" {
  schema = schema.main
  column "company_code" { type = text }
  column "seen_id"      { type = text }
  column "mailbox"      { type = text }
  column "folder"       { type = text }
  column "uid_validity" { type = bigint }
  column "uid"          { type = bigint }
  column "decision" {
    type    = text
    default = "OPEN"
  }
  column "delete_status" {
    type    = text
    default = "NONE"
  }
  column "first_seen_at" { type = text }` + optional("folder_role", "provider_id", "message_ident", "mail_date", "sender", "subject", "reason",
	"decided_at", "decided_by", "refs", "documents", "delete_reason", "deleted_at", "delete_error", "duplicate_of",
	"ack_status", "ack_process", "ack_at", "ack_by") + ` // seit 0.11.0: selbst abgelegt, zur Kenntnis
  primary_key { columns = [column.company_code, column.seen_id] }
  index "mail__seen_uid" {
    columns = [column.company_code, column.mailbox, column.folder, column.uid_validity, column.uid]
  }
  index "mail__seen_provider" {
    columns = [column.company_code, column.mailbox, column.provider_id]
  }
  index "mail__seen_open" {
    columns = [column.company_code, column.mailbox, column.decision]
  }
}

table "mail__message" {
  schema = schema.main
  column "company_code" { type = text }
  column "msg_id"       { type = text }
  column "seen_id"      { type = text }
  column "mailbox"      { type = text }
  column "folder"       { type = text }
  column "status" {
    type    = text
    default = "OPEN"
  }
  column "direction" {
    type    = text
    default = "IN"
  }
  column "fetched_at" { type = text }` + optional("folder_role", "parent_id", "fwd_path", "mail_date", "sender_name", "sender_email", "recipients",
	"cc", "subject", "body", "partner_id", "reason", "message_ident", "in_reply_to", "raw_gz", "forward_kind",
	// seit 0.6.0: vorgemerkte Ablage (zwei Schritte: zuordnen, dann ablegen)
	"plan_action", "plan_data", "plan_label",
	// seit 0.6.2: Vorgang und Vertrag der Vormerkung als eigene Felder
	"plan_process", "plan_contract") + optNum("size", "parts", "forwarded") +
	flag("from_html", false) + flag("newsletter", false) + `
  primary_key { columns = [column.company_code, column.msg_id] }
  index "mail__message_seen" {
    columns = [column.company_code, column.seen_id]
  }
}

table "mail__part" {
  schema = schema.main
  column "company_code" { type = text }
  column "msg_id"       { type = text }
  column "part_no"      { type = bigint }
  column "name"         { type = text }` + optional("content_type", "content_id", "doc_type", "contract_id", "equipment_id", "point_id", "asset_id", "note",
	// seit 0.4.0: Verfahren (MailHandling)
	"handling") +
	optNum("size") + flag("inline", false) + flag("take", true) + flag("workflow", false) + `
  primary_key { columns = [column.company_code, column.msg_id, column.part_no] }
  foreign_key "mail__part_message" {
    columns     = [column.company_code, column.msg_id]
    ref_columns = [table.mail__message.column.company_code, table.mail__message.column.msg_id]
  }
}

# seit 0.3.0: Postausgang – Entwurf in Markdown, gesendet als Text und HTML.
table "mail__outgoing" {
  schema = schema.main
  column "company_code" { type = text }
  column "out_id"       { type = text }
  column "mailbox"      { type = text }
  column "status" {
    type    = text
    default = "DRAFT"
  }
  column "created_at" { type = text }` + optional("partner_id", "recipients", "cc", "bcc", "subject", "body", "contract_id", "process_id",
	"reply_msg", "in_reply_to", "refs_ident", "message_ident", "sent_at", "sent_by", "error", "document_id", "document_name", "seen_id",
	"created_by", "changed_at", "changed_by",
	// seit 0.5.0: Empfangsbestätigung
	"track_id", "confirmed_at", "confirm_note",
	// 0.5.0 „geöffnet“, seit 0.5.1 ungenutzt
	"opened_at",
	// seit 0.7.0: gesendete Mail (gzip, base64) und Lesebestätigung per Mail (MDN)
	"raw_gz", "mdn_at", "mdn_by", "mdn_note", "mdn_msg",
	// seit 0.9.0: QR-Codes unter dem Text (JSON)
	"qr_codes",
	// seit 0.18.0: Rückmeldung an das anlegende Modul (Object, Daten als JSON)
	"origin_object", "origin_data",
	// seit 0.19.0: Anhänge aus dem DMS (Dokument-IDs, eine je Zeile)
	"attachments") + optNum("open_count") + `
  primary_key { columns = [column.company_code, column.out_id] }
  index "mail__outgoing_track" {
    columns = [column.company_code, column.track_id]
  }
  index "mail__outgoing_ident" {
    columns = [column.company_code, column.message_ident]
  }
}

# seit 0.3.0: Regeln des Posteingangs (Reihenfolge; die erste passende gilt).
table "mail__rule" {
  schema = schema.main
  column "company_code" { type = text }
  column "code"         { type = text }
  column "name"         { type = text }
  column "criterion"    { type = text }
  column "result"       { type = text }` + optional("value", "mailbox", "folder_role", "last_hit_at", "changed_at", "changed_by",
	// seit 0.3.1: Vorschläge (OPEN, REJECTED) mit Begründung
	"proposal", "proposal_reason",
	// seit 0.17.0: Verfahren für die Anhänge
	"handling") + optNum("hits") + `
  column "sort_order" {
    type    = bigint
    default = 0
  }` + flag("is_active", true) + `
  primary_key { columns = [column.company_code, column.code] }
}

# seit 0.4.0: Verfahren für Anhänge je Buchungskreis (direkt ablegen, Workflow, nicht übernehmen).
table "mail__handling" {
  schema = schema.main
  column "company_code" { type = text }
  column "code"         { type = text }
  column "name"         { type = text }
  column "kind"         { type = text }` + optional("doc_type", "account_doc_type", "file_account", "dms_inbox", "match", "changed_at", "changed_by",
	// seit 0.23.0: Vorschlag nur für Absender mit einer dieser Rollen
	"roles") +
	flag("need_contract", false) + flag("need_process", false) + `
  column "sort_order" {
    type    = bigint
    default = 0
  }` + flag("is_active", true) + `
  primary_key { columns = [column.company_code, column.code] }
}

# seit 0.8.0: Ablage gesendeter Mails nach der Rolle des Empfängers.
table "mail__file_rule" {
  schema = schema.main
  column "company_code" { type = text }
  column "code"         { type = text }
  column "name"         { type = text }
  column "role_code"    { type = text }
  column "file_account" { type = text }` + optional("mailbox", "changed_at", "changed_by") + flag("with_process", false) + `
  column "sort_order" {
    type    = bigint
    default = 0
  }` + flag("is_active", true) + `
  primary_key { columns = [column.company_code, column.code] }
}

# seit 0.3.0: Textbausteine des Mail-Editors (Vorlage mit Platzhaltern).
table "mail__snippet" {
  schema = schema.main
  column "code"  { type = text }
  column "label" { type = text }` + optional("object", "template", "changed_at", "changed_by") + flag("ref", false) + `
  column "sort_order" {
    type    = bigint
    default = 0
  }` + flag("is_active", true) + `
  primary_key { columns = [column.code] }
}

# seit 0.3.0: Zuordnungsziele (Object und Bezeichnung; vuv bzw. privat).
table "mail__target" {
  schema = schema.main
  column "code"   { type = text }
  column "name"   { type = text }
  column "object" { type = text }` + optional("key_field", "label_field", "changed_at", "changed_by") + flag("per_company", true) + `
  column "sort_order" {
    type    = bigint
    default = 0
  }` + flag("is_active", true) + `
  primary_key { columns = [column.code] }
}

# seit 0.25.0: Briefsendungen (Einschreiben) und Katalog der Versandarten.
table "mail__shipment_kind" {
  schema = schema.main
  column "code" { type = text }
  column "name" { type = text }` + flag("track", false) + optNum("first_days", "every_days", "warn_days") + optional("track_url", "status_doc_type", "proof_doc_type", "changed_at", "changed_by") + `
  column "sort_order" {
    type    = bigint
    default = 0
  }` + flag("is_active", true) + `
  primary_key { columns = [column.code] }
}

table "mail__shipment" {
  schema = schema.main
  column "company_code" { type = text }
  column "ship_id"      { type = text }
  column "kind"         { type = text }
  column "status"       { type = text }
  column "posted_on"    { type = text }` + optional("tracking_no", "partner_id", "subject", "contract_id", "process_id", "doc_id", "deadline", "deadline_text", "risk_from",
	"next_check", "last_check", "delivered_on", "proof_docs", "note", "created_at", "created_by", "changed_at", "changed_by") + `
  primary_key { columns = [column.company_code, column.ship_id] }
}
`
