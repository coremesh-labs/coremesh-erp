package export

import (
	"context"
	"fmt"
	"strings"

	"github.com/coremesh-labs/coremesh-erp/pkg/cm1"
	"github.com/coremesh-labs/coremesh/pkg/sdk"
	"github.com/coremesh-labs/coremesh/pkg/sdk/crud"
	"github.com/coremesh-labs/coremesh/pkg/sdk/metamodel"
)

// Teilnehmer, Rollen und Freigaben (Konzept Ablage_Dateiformat_Konzept.txt 7.1–7.3)
//
//   - Rolle (Katalog): z. B. STB Steuerbüro, MIETER Mieter; PIN Pflicht für die PWA.
//   - Teilnehmer: wer Daten in der PWA liest (Mieter, Steuerbüro …), mit Rollen und Bezug
//     (Geschäftspartner); Einrichten erzeugt den Benutzerschlüssel und den Einrichtungslink.
//   - Freigabe je Sicht: Rolle + Bezugsregel (ALL: alle Datasets der Sicht, PARTNER: nur
//     Datasets des eigenen Geschäftspartners); ohne eigene Freigaben gilt der Vorschlag der
//     Sichtart.
//   - Zugriff: wer welches Dataset sieht (seit/bis) – daraus entsteht die Startdatei.

const (
	roleObject        = "ExportRole"
	contentTypeObject = "ExportContentType"
	participantObject = "ExportParticipant"
	partRoleObject    = "ExportParticipantRole"
	grantObject       = "ExportGrant"
	accessObject      = "ExportAccess"
	storeFileObject   = "ExportStoreFile"

	tnPrefix = "TN" // TN-JJJJ-NNNN

	tnDraft  = "DRAFT"
	tnActive = "ACTIVE"
	tnLocked = "LOCKED"

	ruleAll     = "ALL"
	rulePartner = "PARTNER"

	defaultModule = "explorer"
)

var participantStatus = []metamodel.Option{
	{Value: tnDraft, Label: "Entwurf (noch nicht eingerichtet)", Tone: metamodel.ToneInfo},
	{Value: tnActive, Label: "aktiv (eingerichtet)", Tone: metamodel.ToneSuccess},
	{Value: tnLocked, Label: "gesperrt", Tone: metamodel.ToneMuted},
}

var grantRules = []metamodel.Option{
	{Value: ruleAll, Label: "alle Datasets der Sicht"},
	{Value: rulePartner, Label: "nur Datasets des eigenen Geschäftspartners"},
	{Value: ruleParties, Label: "nur Datasets der Objekte, an denen der eigene Geschäftspartner beteiligt ist (z. B. Vorgänge)"},
}

var packingOptions = []metamodel.Option{
	{Value: cm1.PackNone, Label: "nicht packen (PDF, Bilder)"},
	{Value: cm1.PackGzip, Label: "packen (gzip; Text, JSON, CSV)"},
}

var lookupParticipant = &metamodel.Lookup{Object: participantObject, ValueField: "participant_id", LabelFields: []string{"name"},
	Filters: map[string]string{"company_code": "company_code"}}

var lookupStoreTarget = &metamodel.Lookup{Object: targetObject, ValueField: "code", LabelFields: []string{"name"},
	Filters: map[string]string{"company_code": "company_code", "kind": "=" + targetStore}}

// role: Katalog Rollen.
func (m *Module) role() *crud.Entity {
	return &crud.Entity{
		Object: roleObject, Customizing: true, Title: "Rollen der Teilnehmer", Icon: "icon-users", Table: "export__role", Section: "Einstellungen",
		Keys: []string{"company_code", "code"}, Order: "company_code, sort_order, code", StatusField: "is_active", TitleField: "name",
		Filters: []string{"company_code"}, Search: []string{"code", "name"},
		Fields: []crud.Field{
			{Key: "company_code", Label: "Buchungskreis", Short: "BuKr", Type: tText, Required: true, Listable: true, Immutable: true, Lookup: lookupCC},
			{Key: "code", Label: "Schlüssel", Type: tText, Required: true, Listable: true, Immutable: true},
			{Key: "name", Label: "Bezeichnung", Type: tText, Required: true, Listable: true},
			{Key: "pin_required", Label: "PIN in der App Pflicht", Short: "PIN", Type: tBool, Listable: true, Group: "App-Sicherheit",
				Help: "Die App speichert ihre Schlüssel nur mit der PIN verschlüsselt und fragt bei jedem Öffnen danach. Hat ein Teilnehmer mehrere Rollen, gilt die strengste Einstellung."},
			// seit 0.17.0: PIN-Regeln und Einrichtung per QR-Code
			{Key: "pin_min_length", Label: "PIN: Mindestlänge", Help: "Ziffern; leer = 6", Type: tNum, Group: "App-Sicherheit"},
			{Key: "pin_attempts", Label: "PIN: Fehlversuche", Help: "Nach so vielen falschen Eingaben löscht die App ihre Schlüssel; der Teilnehmer braucht eine neue Einladung. Leer = 5", Type: tNum, Group: "App-Sicherheit"},
			{Key: "pin_lock_minutes", Label: "PIN: erneut fragen nach (Minuten)", Help: "War die App so lange im Hintergrund, fragt sie wieder nach der PIN. Leer = 5", Type: tNum, Group: "App-Sicherheit"},
			{Key: "qr_setup", Label: "Einrichtung per QR-Code am Bildschirm", Short: "QR", Type: tBool, Group: "App-Sicherheit",
				Help: "„Gerät hinzufügen …“ bzw. „Schlüssel erneuern …“ zeigen einen QR-Code mit dem Schlüssel – nur sinnvoll, wenn das Gerät daneben liegt (z. B. Verwaltung). Aus: nur über „Einladen …“ (Link und Code getrennt)."},
			// seit 0.16.0: Einladung
			{Key: "invite_channel", Label: "Versandweg", Help: "Link per Mail und Code per Brief; hat der Teilnehmer keine Mailadresse, kommen Link und Code in zwei getrennten Briefen. Leer = Link per Mail, Code per Brief.",
				Short: "Einladung", Type: tSel, Options: inviteChannels, Group: "Einladung"},
			{Key: "invite_days", Label: "Gültig (Tage)", Help: "So lange gelten Link und Code; danach wird die Einladungsdatei gelöscht. Leer = 21", Type: tNum, Group: "Einladung"},
			{Key: "invite_template", Label: "Briefvorlage", Help: "Vorlage mit der Verwendung APP_INVITATION; leer = die erste", Type: tText, Lookup: lookupTemplate, Group: "Einladung"},
			{Key: "invite_doc_type", Label: "Dokumentart der Aktenfassung", Help: "Die Briefe kommen ohne Code ins DMS (Bezug Geschäftspartner); leer = keine Aktenfassung", Type: tText, Lookup: lookupDocType, Group: "Einladung"},
			{Key: "invite_file_account", Label: "Ablage der Aktenfassung", Help: "Leer = Ablagefindung des DMS bzw. Ablage der Dokumentart", Type: tText, Lookup: lookupFileAccount, Group: "Einladung"},
			{Key: "invite_mail_subject", Label: "Betreff der Mail", Help: "Leer = „Ihre Einladung zur App“", Type: tText, Wide: true, Group: "Einladung"},
			{Key: "invite_mail_body", Label: "Text der Mail", Help: "Markdown. Platzhalter: {link} Einladungslink, {gueltig_bis}, {name}; {{ANREDE}} und die Signatur ergänzt der Postausgang. Der QR-Code des Links steht unter dem Text. Leer = Vorgabe.",
				Type: metamodel.TypeMarkdown, Wide: true, Group: "Einladung"},
			{Key: "invite_mail_draft", Label: "Mail nur als Entwurf", Help: "Die Mail bleibt im Postausgang, bis sie dort gesendet wird; sonst geht sie gleich hinaus", Type: tBool, Group: "Einladung"},
			{Key: "invite_notify", Label: "Meldung nach dem Einrichten", Help: "Hat die App die Einrichtung gemeldet, erfährt der Teilnehmer davon – war er es nicht, kann er sich melden und das Gerät wird gesperrt. Leer = per Mail, ohne Mailadresse per Brief.",
				Type: tSel, Options: notifyOptions, Group: "Einladung"},
			{Key: "invite_done_subject", Label: "Betreff der Meldung", Help: "Leer = „Ihre App wurde eingerichtet“", Type: tText, Wide: true, Group: "Einladung"},
			{Key: "invite_done_body", Label: "Text der Meldung", Help: "Markdown. Platzhalter: {datum}, {geraet}, {name}; {{ANREDE}} und die Signatur ergänzt der Postausgang. Leer = Vorgabe.",
				Type: metamodel.TypeMarkdown, Wide: true, Group: "Einladung"},
			{Key: "note", Label: "Bemerkung", Type: tText},
			{Key: "sort_order", Label: "Reihenfolge in der Liste", Type: tNum},
			{Key: "is_active", Label: "Aktiv", Type: tBool, Listable: true, ReadOnly: true},
		},
		Access: catalogAccess(),
		CheckRecord: func(ctx context.Context, action string, rec crud.Record) error {
			return requireWrite(ctx, roleObject, action, crud.Str(rec["company_code"]))
		},
		Validate: func(ctx context.Context, rec, old crud.Record) error {
			if c := crud.Str(rec["invite_channel"]); c != "" && !validOption(inviteChannels, c) {
				return crud.Invalid("Versandweg %q gibt es nicht", c)
			}
			if c := crud.Str(rec["invite_notify"]); c != "" && !validOption(notifyOptions, c) {
				return crud.Invalid("Meldung %q gibt es nicht", c)
			}
			for _, k := range []string{"invite_days", "pin_min_length", "pin_attempts", "pin_lock_minutes"} {
				if d := toInt(rec[k]); rec[k] != nil && d < 1 {
					rec[k] = nil
				}
			}
			if n := toInt(rec["pin_min_length"]); n > 12 {
				return crud.Invalid("PIN: höchstens 12 Ziffern")
			}
			for _, k := range []string{"invite_channel", "invite_template", "invite_doc_type", "invite_file_account", "invite_mail_subject", "invite_mail_body",
				"invite_notify", "invite_done_subject", "invite_done_body"} {
				rec[k] = nilIfEmpty(strings.TrimSpace(crud.Str(rec[k])))
			}
			return codeCheck(rec, old)
		},
	}
}

// contentType: Katalog Content-Types (Packen, Endung).
func (m *Module) contentType() *crud.Entity {
	return &crud.Entity{
		Object: contentTypeObject, Customizing: true, Title: "Content-Types der Ablage", Icon: "icon-file", Table: "export__content_type", Section: "Einstellungen",
		Keys: []string{"company_code", "content_type"}, Order: "company_code, sort_order, content_type", StatusField: "is_active", TitleField: "name",
		Filters: []string{"company_code"}, Search: []string{"content_type", "name"},
		Fields: []crud.Field{
			{Key: "company_code", Label: "Buchungskreis", Short: "BuKr", Type: tText, Required: true, Listable: true, Immutable: true, Lookup: lookupCC},
			{Key: "content_type", Label: "Content-Type", Help: "Z. B. application/pdf, image/* für alle Bilder, *+json für alle JSON-Arten", Short: "Content-Type", Type: tText, Required: true, Listable: true, Immutable: true},
			{Key: "name", Label: "Bezeichnung", Type: tText, Required: true, Listable: true},
			{Key: "packing", Label: "Packen", Type: tSel, Required: true, Listable: true, Options: packingOptions},
			{Key: "extension", Label: "Endung", Help: "Z. B. .pdf", Short: "Endung", Type: tText, Listable: true},
			{Key: "note", Label: "Bemerkung", Type: tText},
			{Key: "sort_order", Label: "Reihenfolge in der Liste", Type: tNum},
			{Key: "is_active", Label: "Aktiv", Type: tBool, Listable: true, ReadOnly: true},
		},
		Access: catalogAccess(),
		CheckRecord: func(ctx context.Context, action string, rec crud.Record) error {
			return requireWrite(ctx, contentTypeObject, action, crud.Str(rec["company_code"]))
		},
		Validate: func(ctx context.Context, rec, old crud.Record) error {
			ct := strings.ToLower(strings.TrimSpace(crud.Str(rec["content_type"])))
			if old == nil {
				if !strings.Contains(ct, "/") && !strings.HasPrefix(ct, "*+") {
					return crud.Invalid("Content-Type %q: Art/Unterart erwartet (z. B. application/pdf, image/*, *+json)", ct)
				}
				rec["content_type"] = ct
			}
			rec["packing"] = strings.ToLower(strings.TrimSpace(crud.Str(rec["packing"])))
			if !validOption(packingOptions, crud.Str(rec["packing"])) {
				return crud.Invalid("Packen %q gibt es nicht (none, gzip)", crud.Str(rec["packing"]))
			}
			rec["extension"] = nilIfEmpty(strings.ToLower(strings.TrimSpace(crud.Str(rec["extension"]))))
			return nil
		},
	}
}

// packingFor: Packart nach dem Katalog (genau, dann art/*, dann *+suffix), sonst none.
func (m *Module) packingFor(ctx context.Context, cc, ct string) string {
	ct = strings.ToLower(strings.TrimSpace(strings.SplitN(ct, ";", 2)[0]))
	cands := []string{ct}
	if a, _, ok := strings.Cut(ct, "/"); ok {
		cands = append(cands, a+"/*")
	}
	if i := strings.LastIndex(ct, "+"); i > 0 {
		cands = append(cands, "*"+ct[i:])
	}
	for _, c := range cands {
		if r, err := m.one(ctx, "SELECT packing FROM export__content_type WHERE company_code = ? AND content_type = ? AND is_active = ?", cc, c, true); err == nil && r != nil {
			return crud.Str(r[0])
		}
	}
	return cm1.PackNone
}

// participant: Teilnehmer mit Rollen; Einrichten, Sperren.
func (m *Module) participant() *crud.Entity {
	return &crud.Entity{
		Object: participantObject, Title: "Teilnehmer (App)", Icon: "icon-users", Table: "export__participant", Section: "Sichten",
		Keys: []string{"company_code", "participant_id"}, Order: "company_code, participant_id", TitleField: "name",
		Filters: []string{"company_code", "status", "partner_id", "target"}, Search: []string{"participant_id", "name", "email"},
		Fields: []crud.Field{
			{Key: "company_code", Label: "Buchungskreis", Short: "BuKr", Type: tText, Required: true, Listable: true, Immutable: true, Lookup: lookupCC},
			{Key: "participant_id", Label: "Teilnehmer", Short: "Nr.", Type: tText, Listable: true, ReadOnly: true},
			{Key: "name", Label: "Name", Help: "Erscheint in der App", Short: "Name", Type: tText, Required: true, Listable: true, Wide: true},
			{Key: "app_context", Label: "Zusammenhang in der App", Help: "Unter dem Namen, z. B. Haus und Wohnung", Short: "Zusammenhang", Type: tText, Wide: true},
			{Key: "partner_id", Label: "Geschäftspartner", Help: "Bezug, z. B. der Mieter", Short: "Partner", Type: tText, Listable: true, Lookup: lookupPartner},
			{Key: "user_id", Label: "Benutzer der Anmeldung (optional)", Short: "Benutzer", Type: tText, Lookup: crud.LookupUser},
			{Key: "email", Label: "E-Mail", Type: tText},
			{Key: "target", Label: "Ablage", Help: "Ziel der Art Objektspeicher", Short: "Ablage", Type: tText, Required: true, Listable: true, Lookup: lookupStoreTarget},
			{Key: "status", Label: "Status", Type: tSel, Listable: true, ReadOnly: true, Options: participantStatus},
			{Key: "note", Label: "Bemerkung", Type: tArea},
			{Key: "setup_at", Label: "Zuletzt eingerichtet am", Type: tText, Listable: true, ReadOnly: true, Group: "App"},
			{Key: "setup_by", Label: "Eingerichtet von", Type: tText, ReadOnly: true, Group: "App", Lookup: crud.LookupUser},
			{Key: "locked_at", Label: "Gesperrt am", Type: tText, ReadOnly: true, Group: "App"},
			{Key: "created_at", Label: "Angelegt am", Type: tText, ReadOnly: true},
			{Key: "created_by", Label: "Angelegt von", Type: tText, ReadOnly: true, Lookup: crud.LookupUser},
			{Key: "log", Label: "Protokoll", Type: tArea, ReadOnly: true},
			// seit 0.16.0: „Einladen …“
			{Key: "invite_device", Label: "Gerät", Help: "Bezeichnung des Geräts, für das die Einladung gilt; leer = Handy. Eine Einladung gilt für ein Gerät.",
				Type: tText, ActionOnly: true},
			{Key: "invite_process", Label: "Vorgang", Help: "Optional: Mail und Aktenfassung kommen an den Vorgang (Verlauf), z. B. „App-Einführung“",
				Type: tText, ActionOnly: true, Lookup: lookupProcess},
		},
		Sections: []metamodel.SectionDefinition{
			{Key: "rollen", Title: "Rollen", Relation: &metamodel.Relation{Object: partRoleObject, ForeignKey: "participant_id",
				Match: match("participant_id", "participant_id"), Columns: []string{"role_no", "role", "partner_id", "valid_from", "valid_to"}}},
			{Key: "geraete", Title: "Geräte", Relation: &metamodel.Relation{Object: deviceObject, ForeignKey: "participant_id",
				Match: match("participant_id", "participant_id"), Columns: []string{"device_no", "name", "status", "setup_at", "start_at"}}},
			{Key: "sieht", Title: "Sieht (Datasets)", Relation: &metamodel.Relation{Object: accessObject, ForeignKey: "participant_id",
				Match: match("participant_id", "participant_id"), Columns: []string{"dataset_id", "role", "since", "until"}}},
			// seit 0.23.3: aus dem Modul Technische Objekte – wessen Zähler er im Modul „Ablesen“ sieht
			{Key: "ableser", Title: "Liest Zähler ab", Collapsed: true, Relation: &metamodel.Relation{Object: "MeterReader", Module: "techobj", ForeignKey: "participant_id",
				Match: match("participant_id", "participant_id"), Columns: []string{"location_id", "all_locations", "valid_from", "valid_to"}}},
		},
		Actions: []crud.Action{
			{ActionConfig: metamodel.ActionConfig{Name: "setup", Label: "Gerät hinzufügen …", Icon: "icon-key", Record: true,
				Confirm: "Einrichtungslink für ein weiteres Gerät erzeugen? Die bisherigen Geräte bleiben eingerichtet (unter „Geräte“ je Gerät Schlüssel erneuern oder sperren)."}, Handle: m.participantSetupAction},
			{ActionConfig: metamodel.ActionConfig{Name: "invite", Label: "Einladen …", Icon: "icon-mail", Record: true, Bulk: true,
				Fields: []string{"invite_device", "invite_process"}}, Handle: m.participantInviteAction},
			{ActionConfig: metamodel.ActionConfig{Name: "lock", Label: "Sperren", Icon: "icon-lock", Record: true,
				Confirm: "Teilnehmer sperren? Die App löscht auf allen seinen Geräten beim nächsten Öffnen alle Daten."}, Handle: m.participantLockAction},
		},
		Prepare: func(ctx context.Context, rec crud.Record) error {
			cc := strings.TrimSpace(crud.Str(rec["company_code"]))
			if cc == "" {
				return nil
			}
			id, err := m.nextNumber(ctx, "export__participant", "participant_id", cc, tnPrefix, m.today()[:4])
			if err != nil {
				return err
			}
			rec["participant_id"], rec["status"], rec["created_at"], rec["created_by"] = id, tnDraft, m.stamp(), nilIfEmpty(userOf(ctx))
			return nil
		},
		Access: &crud.Access{Object: participantObject, Records: true, CompanyCode: "company_code"},
		CheckRecord: func(ctx context.Context, action string, rec crud.Record) error {
			return requireWrite(ctx, participantObject, action, crud.Str(rec["company_code"]))
		},
		Validate: func(ctx context.Context, rec, old crud.Record) error {
			rec["name"] = strings.TrimSpace(crud.Str(rec["name"]))
			for _, k := range []string{"partner_id", "user_id", "email", "note", "app_context"} {
				rec[k] = nilIfEmpty(strings.TrimSpace(crud.Str(rec[k])))
			}
			rec["target"] = trimUpper(rec["target"])
			if _, err := m.storeTarget(ctx, crud.Str(rec["company_code"]), crud.Str(rec["target"])); err != nil {
				return err
			}
			if old != nil && crud.Str(old["status"]) != tnDraft && crud.Str(old["target"]) != crud.Str(rec["target"]) {
				return crud.Invalid("Die Ablage eines eingerichteten Teilnehmers ist fest – für eine andere Ablage einen neuen Teilnehmer anlegen")
			}
			return nil
		},
	}
}

// participantRole: Rolle eines Teilnehmers mit Bezug und Gültigkeit.
func (m *Module) participantRole() *crud.Entity {
	return &crud.Entity{
		Object: partRoleObject, Title: "Rollen der Teilnehmer", Icon: "icon-users", Table: "export__participant_role", Section: "Sichten",
		Keys: []string{"company_code", "participant_id", "role_no"}, Order: "company_code, participant_id, role_no",
		Filters: []string{"company_code", "participant_id", "role"},
		Fields: []crud.Field{
			{Key: "company_code", Label: "Buchungskreis", Short: "BuKr", Type: tText, Required: true, Listable: true, Immutable: true, Lookup: lookupCC},
			{Key: "participant_id", Label: "Teilnehmer", Type: tText, Required: true, Listable: true, Immutable: true, Lookup: lookupParticipant},
			{Key: "role_no", Label: "Nr.", Type: tNum, Required: true, Listable: true, Immutable: true},
			{Key: "role", Label: "Rolle", Type: tText, Required: true, Listable: true, Lookup: catalogLookup(roleObject)},
			{Key: "partner_id", Label: "Bezug: Geschäftspartner", Help: "Leer = der des Teilnehmers", Short: "Bezug", Type: tText, Listable: true, Lookup: lookupPartner},
			{Key: "valid_from", Label: "Gültig ab", Short: "ab", Type: tDate, Listable: true},
			{Key: "valid_to", Label: "Gültig bis", Help: "Leer = unbegrenzt", Short: "bis", Type: tDate, Listable: true},
			{Key: "note", Label: "Bemerkung", Type: tText},
		},
		Access: &crud.Access{Object: participantObject, Records: true, CompanyCode: "company_code"},
		CheckRecord: func(ctx context.Context, action string, rec crud.Record) error {
			return requireWrite(ctx, participantObject, action, crud.Str(rec["company_code"]))
		},
		Validate: func(ctx context.Context, rec, old crud.Record) error {
			rec["role"] = trimUpper(rec["role"])
			rec["partner_id"] = nilIfEmpty(strings.TrimSpace(crud.Str(rec["partner_id"])))
			if toInt(rec["role_no"]) <= 0 {
				return crud.Invalid("Nr. der Rolle: 1 oder größer")
			}
			for _, k := range []string{"valid_from", "valid_to"} {
				d, err := dateOrNil(rec[k])
				if err != nil {
					return err
				}
				rec[k] = d
			}
			if f, t := crud.Str(rec["valid_from"]), crud.Str(rec["valid_to"]); f != "" && t != "" && t < f {
				return crud.Invalid("Gültig bis liegt vor gültig ab")
			}
			r, err := m.one(ctx, "SELECT 1 FROM export__role WHERE company_code = ? AND code = ? AND is_active = ?", crud.Str(rec["company_code"]), rec["role"], true)
			if err != nil {
				return err
			}
			if r == nil {
				return crud.Invalid("Rolle %s gibt es nicht (Katalog Rollen der Teilnehmer)", crud.Str(rec["role"]))
			}
			return nil
		},
	}
}

// grant: Freigabe einer Sicht für eine Rolle.
func (m *Module) grant() *crud.Entity {
	return &crud.Entity{
		Object: grantObject, Title: "Freigaben der Sichten", Icon: "icon-share", Table: "export__grant", Section: "Sichten",
		Keys: []string{"company_code", "view_id", "grant_no"}, Order: "company_code, view_id, grant_no", StatusField: "is_active",
		Filters: []string{"company_code", "view_id", "role"},
		Fields: []crud.Field{
			{Key: "company_code", Label: "Buchungskreis", Short: "BuKr", Type: tText, Required: true, Listable: true, Immutable: true, Lookup: lookupCC},
			{Key: "view_id", Label: "Sicht", Type: tText, Required: true, Listable: true, Immutable: true, Lookup: catalogViewLookup},
			{Key: "grant_no", Label: "Nr.", Type: tNum, Required: true, Listable: true, Immutable: true},
			{Key: "role", Label: "Rolle", Type: tText, Required: true, Listable: true, Lookup: catalogLookup(roleObject)},
			{Key: "rule", Label: "Welche Datasets", Short: "Regel", Type: tSel, Required: true, Listable: true, Options: grantRules},
			{Key: "module", Label: "Modul der App", Help: "Leer = Modul der Sichtart, sonst explorer, der File Explorer", Short: "Modul", Type: tText, Listable: true, Lookup: lookupModule},
			{Key: "process_roles", Label: "Regel BETEILIGTE: Rollen am Objekt", Help: "Komma, z. B. TENANT, REQUESTER; leer = alle Beteiligten", Short: "Rollen am Objekt", Type: tText},
			{Key: "valid_to", Label: "Freigabe bis", Help: "Leer = solange das Dataset besteht", Short: "bis", Type: tDate, Listable: true},
			{Key: "note", Label: "Bemerkung", Type: tText},
			{Key: "is_active", Label: "Aktiv", Type: tBool, Listable: true, ReadOnly: true},
		},
		Access: &crud.Access{Object: viewObject, Records: true, CompanyCode: "company_code"},
		CheckRecord: func(ctx context.Context, action string, rec crud.Record) error {
			return requireWrite(ctx, viewObject, action, crud.Str(rec["company_code"]))
		},
		Validate: func(ctx context.Context, rec, old crud.Record) error {
			rec["role"], rec["rule"] = trimUpper(rec["role"]), trimUpper(rec["rule"])
			rec["module"] = nilIfEmpty(strings.ToLower(strings.TrimSpace(crud.Str(rec["module"]))))
			if toInt(rec["grant_no"]) <= 0 {
				return crud.Invalid("Nr. der Freigabe: 1 oder größer")
			}
			if !validOption(grantRules, crud.Str(rec["rule"])) {
				return crud.Invalid("Regel %q gibt es nicht (ALL, PARTNER, BETEILIGTE)", crud.Str(rec["rule"]))
			}
			rec["process_roles"] = nilIfEmpty(strings.Join(splitCodes(crud.Str(rec["process_roles"])), ", "))
			d, err := dateOrNil(rec["valid_to"])
			if err != nil {
				return err
			}
			rec["valid_to"] = d
			r, err := m.one(ctx, "SELECT 1 FROM export__role WHERE company_code = ? AND code = ? AND is_active = ?", crud.Str(rec["company_code"]), rec["role"], true)
			if err != nil {
				return err
			}
			if r == nil {
				return crud.Invalid("Rolle %s gibt es nicht (Katalog Rollen der Teilnehmer)", crud.Str(rec["role"]))
			}
			if mod := crud.Str(rec["module"]); mod != "" {
				if r, err := m.one(ctx, "SELECT 1 FROM export__module WHERE company_code = ? AND module_id = ?", crud.Str(rec["company_code"]), mod); err != nil {
					return err
				} else if r == nil {
					return crud.Invalid("Modul %s gibt es nicht (Katalog Module der App)", mod)
				}
			}
			return nil
		},
	}
}

// access: wer welches Dataset sieht (entsteht beim Veröffentlichen).
func (m *Module) access() *crud.Entity {
	return &crud.Entity{
		Object: accessObject, Title: "Zugriffe der Teilnehmer", Icon: "icon-eye", Table: "export__access", Section: "Sichten", ReadOnly: true,
		Keys: []string{"company_code", "participant_id", "dataset_id"}, Order: "company_code, participant_id, dataset_id",
		Filters: []string{"company_code", "participant_id", "dataset_id"},
		Fields: []crud.Field{
			{Key: "company_code", Label: "Buchungskreis", Short: "BuKr", Type: tText, Listable: true, ReadOnly: true, Lookup: lookupCC},
			{Key: "participant_id", Label: "Teilnehmer", Type: tText, Listable: true, ReadOnly: true, Lookup: lookupParticipant},
			{Key: "dataset_id", Label: "Dataset", Type: tText, Listable: true, ReadOnly: true,
				Lookup: &metamodel.Lookup{Object: datasetObject, ValueField: "dataset_id", LabelFields: []string{"name"}, Filters: map[string]string{"company_code": "company_code"}}},
			{Key: "role", Label: "über Rolle", Short: "Rolle", Type: tText, Listable: true, ReadOnly: true, Lookup: catalogLookup(roleObject)},
			{Key: "since", Label: "Sieht seit", Short: "seit", Type: tText, Listable: true, ReadOnly: true},
			{Key: "until", Label: "Bis (Berechtigung entzogen)", Short: "bis", Type: tText, Listable: true, ReadOnly: true},
		},
		Access: &crud.Access{Object: participantObject, Records: true, CompanyCode: "company_code"},
	}
}

// nextNumber: PREFIX-JJJJ-NNNN fortlaufend je Buchungskreis und Jahr.
func (m *Module) nextNumber(ctx context.Context, table, col, cc, prefix, year string) (string, error) {
	stem := prefix + "-" + year + "-"
	r, err := m.one(ctx, "SELECT MAX("+col+") FROM "+table+" WHERE company_code = ? AND "+col+" LIKE ?", cc, stem+"%")
	if err != nil {
		return "", err
	}
	n := 0
	if r != nil && crud.Str(r[0]) != "" {
		fmt.Sscanf(strings.TrimPrefix(crud.Str(r[0]), stem), "%d", &n)
	}
	return fmt.Sprintf("%s%04d", stem, n+1), nil
}

// participantLockAction: ExportParticipant.lock – Startdatei leeren, Zugriffe entziehen.
func (m *Module) participantLockAction(ctx context.Context, req sdk.Request) (sdk.Response, error) {
	var in recordInput
	if err := sdk.Decode(req.Payload, &in); err != nil {
		return sdk.Response{}, err
	}
	cc, id, err := splitKey(in.ID, "Teilnehmer")
	if err != nil {
		return sdk.Response{}, err
	}
	if err := requireWrite(ctx, participantObject, "lock", cc); err != nil {
		return sdk.Response{}, err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := m.migrateDevices(ctx, cc); err != nil {
		return sdk.Response{}, err
	}
	p, err := m.one(ctx, "SELECT status, COALESCE(target, '') FROM export__participant WHERE company_code = ? AND participant_id = ?", cc, id)
	if err != nil {
		return sdk.Response{}, err
	}
	if p == nil {
		return sdk.Response{}, fmt.Errorf("%w: Teilnehmer %s", sdk.ErrNotFound, in.ID)
	}
	if crud.Str(p[0]) == tnLocked {
		return sdk.Response{}, crud.Invalid("Teilnehmer %s ist schon gesperrt", id)
	}
	if _, err := m.db.Exec(ctx, `UPDATE export__participant SET status = ?, locked_at = ?, log = CASE WHEN COALESCE(log, '') = '' THEN '' ELSE log || ? END || ?
		WHERE company_code = ? AND participant_id = ?`, tnLocked, m.stamp(), "\n", fmt.Sprintf("%s gesperrt von %s", m.stamp(), firstNonEmpty(userOf(ctx), "System")), cc, id); err != nil {
		return sdk.Response{}, err
	}
	// alle Geräte mit: ein späteres „Gerät hinzufügen“ belebt sie nicht wieder
	if _, err := m.db.Exec(ctx, "UPDATE export__device SET status = ?, locked_at = ? WHERE company_code = ? AND participant_id = ? AND status = ?",
		devLocked, m.stamp(), cc, id, devActive); err != nil {
		return sdk.Response{}, err
	}
	msg := fmt.Sprintf("Teilnehmer %s gesperrt", id)
	if crud.Str(p[0]) == tnActive {
		out, err := m.publish(ctx, cc, crud.Str(p[1]))
		if err != nil {
			return sdk.Response{}, err
		}
		msg += " – " + out
	}
	return sdk.Response{Payload: map[string]any{"message": msg}}, nil
}
