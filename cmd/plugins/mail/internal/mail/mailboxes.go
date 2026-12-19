package mail

import (
	"context"
	"fmt"
	"regexp"
	"strings"
	"time"

	"github.com/coremesh-labs/coremesh/pkg/sdk"
	"github.com/coremesh-labs/coremesh/pkg/sdk/crud"
	"github.com/coremesh-labs/coremesh/pkg/sdk/metamodel"

	"github.com/coremesh-labs/coremesh-erp/pkg/mailbox"
)

// Vorgaben, wenn am Postfach nichts eingestellt ist.
const (
	defaultWindow   = 100 // offene Mails je Ordner
	defaultInlineKB = 20  // eingebettete Bilder bis … KB nicht vorausgewählt
	defaultFolders  = "INBOX, SENT"
)

// mailboxSuggest: Vorschlag in der Maske „Neu“ (nur wenn im Buchungskreis vorhanden).
var mailboxSuggest = []struct{ field, object, value string }{
	{"mail_doc_type", "DmsDocType", "LETTER"},
	{"diary_type", "ProcessType", "MIETTAGEBUCH"},
	{"entry_kind", "ProcessEntryKind", "MAIL_INTERN"},
}

var codeRe = regexp.MustCompile(`^[A-Z][A-Z0-9_]{0,23}$`)

var authOptions = []metamodel.Option{
	{Value: mailbox.AuthPassword, Label: "Passwort bzw. App-Passwort"},
	{Value: mailbox.AuthOAuth2, Label: "OAuth 2.0 (Anmeldung bei Google, ohne Passwort)"},
}

func protocolOptions() []metamodel.Option {
	var out []metamodel.Option
	for _, p := range mailbox.Protocols() {
		out = append(out, metamodel.Option{Value: p, Label: p})
	}
	return out
}

func (m *Module) mailbox() *crud.Entity {
	return &crud.Entity{
		Object: mailboxObject, Customizing: true, Title: "Postfächer", Icon: "icon-mail", Table: "mail__mailbox", Section: "Einstellungen",
		Keys: []string{"company_code", "code"}, Order: "company_code, sort_order, code", StatusField: "is_active", TitleField: "name",
		Filters: []string{"company_code"}, Search: []string{"code", "name", "user_name"},
		Fields: append(append([]crud.Field{
			{Key: "company_code", Label: "Buchungskreis", Short: "BuKr", Type: tText, Required: true, Listable: true, Immutable: true, Lookup: lookupCC},
			{Key: "code", Label: "Schlüssel", Help: "Großbuchstaben, Ziffern und _, z. B. VERWALTUNG", Short: "Schlüssel", Type: tText, Required: true, Listable: true, Immutable: true},
			{Key: "name", Label: "Bezeichnung", Type: tText, Required: true, Listable: true},
			{Key: "protocol", Label: "Protokoll", Type: tSel, Required: true, Options: protocolOptions(), Group: "Zugang"},
			{Key: "host", Label: "Server", Help: "Server für den Abruf (IMAP), bei Gmail imap.gmail.com", Short: "Server", Type: tText, Required: true, Listable: true, Group: "Zugang", Trigger: true},
			{Key: "port", Label: "Port", Help: "Leer = 993 (mit TLS)", Short: "Port", Type: tNum, Group: "Zugang"},
			{Key: "tls", Label: "Verschlüsselt (TLS)", Help: "Ohne Verschlüsselung nur für localhost, sonst ginge das Passwort offen über das Netz", Short: "TLS", Type: tBool, Group: "Zugang"},
			{Key: "user_name", Label: "Benutzer", Help: "Meist die Mailadresse", Short: "Benutzer", Type: tText, Required: true, Listable: true, Group: "Zugang"},
			{Key: "auth", Label: "Anmeldung", Type: tSel, Required: true, Options: authOptions, Group: "Zugang", Trigger: true},
			{Key: "password", Label: "Passwort bzw. App-Passwort", Short: "Passwort",
				Help: "Wird nur geschrieben und nicht wieder angezeigt; leer = unverändert\nGmail: Google-Konto → Sicherheit → Bestätigung in zwei Schritten → App-Passwörter", Type: tPass, Virtual: true, VirtualUpdate: true, Group: "Zugang", ShowIf: &metamodel.Condition{Field: "auth", Values: []string{mailbox.AuthPassword}}},
			{Key: "has_password", Label: "Passwort gespeichert", Short: "Passwort", Type: tBool, ReadOnly: true, Virtual: true, Group: "Zugang",
				ShowIf: &metamodel.Condition{Field: "auth", Values: []string{mailbox.AuthPassword}}},
			// OAuth 2.0 (seit 0.2.0)
		}, oauthFields()...), []crud.Field{
			{Key: "timeout_seconds", Label: "Zeitlimit je Schritt (Sekunden)", Help: "Leer = 60", Short: "Zeitlimit", Type: tNum, Group: "Zugang"},
			{Key: "folders", Label: "Ordner", Help: "Durch Komma getrennt. INBOX = Posteingang, SENT = Gesendet (über die Kennzeichen des Servers), sonst der Ordnername.\nLeer = INBOX, SENT",
				Short: "Ordner", Type: tText, Group: "Arbeitsfenster"},
			{Key: "window_size", Label: "Offene Mails je Ordner", Help: "Bis zu so vielen offenen Mails je Ordner lädt der Abruf ältere Mails nach: neueste zuerst, dann ältere.\nNeu eingegangene Mails kommen immer in die Liste, auch wenn sie schon voll ist – Aufräumen ist nicht nötig, damit aktuelle Rechnungen ankommen.\nLeer = 100", Short: "Fenster", Type: tNum, Group: "Arbeitsfenster"},
			{Key: "since_date", Label: "Mails ab", Help: "Ältere Mails bleiben unbeachtet; leer = alle", Short: "Ab", Type: tDate, Group: "Arbeitsfenster"},
			{Key: "fill_minutes", Label: "Abrufen alle … Minuten", Help: "Leer = nur von Hand („Postfach abrufen“, „Aktualisieren“)", Short: "Takt", Type: tNum, Group: "Arbeitsfenster"},
			{Key: "inline_limit_kb", Label: "Kleine Bilder bis … KB", Help: "Eingebettete Bilder bis zu dieser Größe (Logos u. Ä.) sind nicht vorausgewählt; Fotos von Zählerständen lassen sich trotzdem übernehmen.\nLeer = 20",
				Short: "Bilder bis", Type: tNum, Group: "Arbeitsfenster"},
			{Key: "after_file", Label: "Nach dem Ablegen", Short: "Nach Ablage", Type: tSel, Options: afterFileOptions, Group: "Aufräumen", Trigger: true,
				Help: "Was mit einer empfangenen Mail im Postfach geschieht, wenn sie abgelegt ist (Zuordnen, Ablegen, Nur ins DMS, Lesebestätigung): " +
					"„In den Ordner für Abgelegtes“ verschiebt sie beim nächsten Abruf dorthin (bei Gmail ein Label, die Mail bleibt erhalten); " +
					"„Zum Löschen vormerken“ – „Vorgemerkte im Postfach löschen“ legt sie dann in den Papierkorb. „Im Posteingang lassen“ oder leer: sie bleibt dort. " +
					"Beides braucht „Löschen im Postfach erlaubt“. Gesendete Mails bleiben in „Gesendet“."},
			{Key: "file_folder", Label: "Ordner für Abgelegtes", Short: "Ordner Abgelegt", Type: tText, Group: "Aufräumen",
				Help: "Name des Ordners bzw. Gmail-Labels, z. B. Abgelegt; fehlt er, wird er angelegt. Ohne Umlaute."},
			{Key: "delete_allowed", Label: "Löschen im Postfach erlaubt", Help: "Nur vorgemerkte Mails und nur auf Knopfdruck („Vorgemerkte im Postfach löschen“); sie kommen in den Papierkorb des Postfachs", Short: "Löschen", Type: tBool, Listable: true, Group: "Aufräumen"},
			{Key: "mail_doc_type", Label: "Dokumentart der Mail im DMS", Short: "Dokumentart", Type: tText, Required: true, Lookup: lookupDocType, Group: "Zuordnen"},
			{Key: "dms_inbox", Label: "DMS-Eingang für Anhänge", Help: "Anhänge „über den Workflow“ (z. B. Rechnungen) kommen in diesen Eingang", Short: "DMS-Eingang", Type: tText, Lookup: lookupDmsInbox, Group: "Zuordnen"},
			// seit 0.23.0
			{Key: "in_file_account", Label: "Ablage empfangener Mails", Short: "Ablage empfangen", Type: tText, Lookup: lookupFileAccount, Group: "Zuordnen",
				Help: "Für Mails und direkt abgelegte Anhänge, zu denen das DMS keine Ablage findet (z. B. ohne Vorgang) – etwa der allgemeine Schriftwechsel.\nLeer = „Ablage gesendeter Mails“; fehlt auch sie, verlangt „Nur ins DMS …“ eine Ersatzablage"},
			{Key: "skip_files", Label: "Technische Anhänge", Help: "Nie ins DMS übernehmen, z. B. Signaturen: Muster für Dateinamen (*.p7s) oder Inhaltstypen (application/pkcs7-signature), durch Komma. Am einzelnen Anhang lässt sich „Übernehmen“ trotzdem setzen",
				Short: "Technische Anhänge", Type: tArea, Group: "Zuordnen"},
			{Key: "entry_kind", Label: "Art des Verlaufseintrags", Help: "Eintragsart im Vorgang. Eine nicht öffentliche Art wählen: Mails gehen nicht an Mieter und Handwerker", Short: "Eintragsart",
				Type: tText, Lookup: lookupEntryKind, Group: "Zuordnen"},
			{Key: "diary_type", Label: "Vorgangsart des Tagebuchs je Mietverhältnis", Short: "Tagebuch", Type: tText, Lookup: lookupProcessType, Group: "Zuordnen"},
			{Key: "process_type", Label: "Vorgangsart für „Neuer Vorgang“", Help: "Vorschlag beim Anlegen aus einer Mail", Short: "Vorgangsart", Type: tText, Lookup: lookupProcessType, Group: "Zuordnen"},
			// seit 0.3.4
			{Key: "partner_exact_only", Label: "Partner nur über die genaue Adresse", Help: "Sonst auch über die Domain: info@firma.de hinterlegt → Mail von mitarbeiter@firma.de wird erkannt, wenn die Domain zu genau einem Partner gehört",
				Short: "Nur genaue Adresse", Type: tBool, Group: "Zuordnen"},
			{Key: "public_domains", Label: "Allgemeine Maildienste", Help: "Domains durch Komma (z. B. gmail.com, web.de); dort gilt nur die genaue Adresse, nie die Domain", Short: "Maildienste", Type: tArea, Group: "Zuordnen"},
			// Versand (seit 0.3.0)
			{Key: "smtp_host", Label: "Server für den Versand (SMTP)", Help: "Bei Gmail smtp.gmail.com; leer = kein Versand", Short: "SMTP", Type: tText, Group: "Versand"},
			{Key: "smtp_port", Label: "Port für den Versand", Help: "Leer = 465 (mit TLS); 587 = STARTTLS", Short: "SMTP-Port", Type: tNum, Group: "Versand"},
			{Key: "sender_name", Label: "Absendername", Help: "z. B. Hausverwaltung Faust", Short: "Absender", Type: tText, Group: "Versand"},
			{Key: "sender_email", Label: "Absenderadresse", Help: "Leer = Benutzer; bei Gmail nur eigene Adressen bzw. Aliasse", Short: "Absenderadresse", Type: tText, Group: "Versand"},
			{Key: "reply_to", Label: "Antworten an", Help: "Leer = Absender", Type: tText, Group: "Versand"},
			{Key: "signature", Label: "Signatur", Help: "Markdown; steht unter jeder Mail", Type: metamodel.TypeMarkdown, Group: "Versand", Snippets: snippetObject},
			{Key: "out_doc_type", Label: "Dokumentart gesendeter Mails", Help: "Im DMS; leer = wie empfangene Mails", Short: "Dokumentart gesendet", Type: tText, Lookup: lookupDocType, Group: "Versand"},
			{Key: "out_file_account", Label: "Ablage gesendeter Mails", Short: "Ablage gesendet", Type: tText, Lookup: lookupFileAccount, Group: "Versand",
				Help: "Wenn keine Regel unter „Ablage gesendeter Mails“ (Rolle des Empfängers) passt und das DMS keine Ablage findet (z. B. Mail ohne Vorgang und Vertrag), kommt sie hierhin – etwa der allgemeine Schriftwechsel. Leer = die Mail bleibt dann ohne Ablage im Postausgang; „Im DMS ablegen …“ holt es nach."},
			// Nachverfolgung (seit 0.5.0)
			{Key: "track_target", Label: "Ablage für Empfangsbestätigungen", Short: "Bestätigungen",
				Help: "Ziel des Moduls Sichten (Objektspeicher mit Worker, z. B. CFVUV); leer = keine Empfangsbestätigung\nLink zur Empfangsbestätigung in jeder gesendeten Mail; die Seite zeigt der Worker", Type: tText, Lookup: lookupTrackTarget, Group: "Nachverfolgung"},
			{Key: "no_confirm_link", Label: "Keinen Link zur Empfangsbestätigung einfügen", Short: "Ohne Bestätigungslink", Type: tBool, Group: "Nachverfolgung"},
			{Key: "no_mdn_file", Label: "Lesebestätigungen nicht automatisch ablegen", Short: "Lesebestätigung nicht ablegen", Type: tBool, Group: "Nachverfolgung",
				Help: "Ohne Haken legt das Postfach eine Lesebestätigung, die zu einer gesendeten Mail gehört, selbst ins DMS: zum Vorgang (und Vertrag) der " +
					"gesendeten Mail, sonst in dieselbe Ablage wie die gesendete Mail. Sie verschwindet dann aus der Liste. Mit Haken bleibt sie zum Zuordnen stehen."},
			{Key: "no_reply_file", Label: "Antworten nicht automatisch zum Vorgang ablegen", Short: "Antwort nicht ablegen", Type: tBool, Group: "Nachverfolgung",
				Help: "Ohne Haken legt der Abruf eine Antwort auf eine Mail mit Vorgang selbst zu diesem Vorgang (und Vertrag) ab – erkannt an „Antwort auf“ " +
					"(In-Reply-To): eine aus dem Postausgang gesendete Mail oder eine schon zum Vorgang abgelegte Mail. Mit Haken bleibt sie zum Zuordnen stehen."},
			{Key: "news_days", Label: "Von Hand abgelegt: neuer Eingang bis … Tage", Short: "Neuer Eingang", Type: tNum, Group: "Nachverfolgung",
				Help: "Eine Mail, die Sie einem Vorgang zuordnen, hebt ihn als „neu“ hervor, wenn sie höchstens so viele Tage alt ist und noch keine eigene Mail danach im Verlauf steht. Leer = 30; 0 = nie. Antworten, die das Postfach selbst ablegt, zählen immer."},
			{Key: "confirm_text", Label: "Text des Bestätigungslinks", Help: "Markdown; {link} = Adresse der Bestätigungsseite. Steht vor der Signatur", Short: "Bestätigungstext", Type: tArea, Group: "Nachverfolgung"},
			{Key: "track_minutes", Label: "Bestätigungen abholen alle … Minuten", Help: "Leer = 15", Short: "Abholen", Type: tNum, Group: "Nachverfolgung"},
			{Key: "no_mdn", Label: "Keine Lesebestätigung anfordern", Help: "Ohne Häkchen trägt jede Mail die Kopfzeile Disposition-Notification-To; das Programm des Empfängers fragt ihn dann bzw. ignoriert sie", Short: "Ohne Lesebestätigung", Type: tBool, Group: "Nachverfolgung"},
			{Key: "last_fill_at", Label: "Zuletzt abgerufen", Type: tText, ReadOnly: true, Listable: true, Group: "Stand"},
			{Key: "last_result", Label: "Ergebnis", Type: tText, ReadOnly: true, Wide: true, Group: "Stand"},
			{Key: "open_count", Label: "Offen in der Liste", Short: "Offen", Type: tNum, ReadOnly: true, Virtual: true, Listable: true, Group: "Stand"},
			{Key: "marked_count", Label: "Zum Löschen vorgemerkt", Short: "Vorgemerkt", Type: tNum, ReadOnly: true, Virtual: true, Listable: true, Group: "Stand"},
			{Key: "sort_order", Label: "Reihenfolge in der Liste", Type: tNum},
			{Key: "is_active", Label: "Aktiv", Type: tBool, Listable: true, ReadOnly: true},
		}...),
		Sections: []metamodel.SectionDefinition{{Key: "mails", Title: "Mails in der Liste", Relation: &metamodel.Relation{Object: messageObject, ForeignKey: "mailbox",
			Match: map[string]string{"company_code": "company_code", "mailbox": "code"}, Columns: []string{"datum", "folder", "von", "subject", "status", "partner_id"}}}},
		Actions: []crud.Action{
			{ActionConfig: metamodel.ActionConfig{Name: "fill", Label: "Postfach abrufen", Icon: "icon-refresh", Record: true}, Handle: m.fillAction},
			{ActionConfig: metamodel.ActionConfig{Name: "check", Label: "Verbindung prüfen", Icon: "icon-check", Record: true}, Handle: m.checkAction},
			{ActionConfig: metamodel.ActionConfig{Name: "oauthStart", Label: "Anmeldung starten (OAuth)", Icon: "icon-key", Record: true}, Handle: m.oauthStartAction},
			{ActionConfig: metamodel.ActionConfig{Name: "oauthFinish", Label: "Anmeldung abschließen …", Icon: "icon-key", Record: true, Fields: []string{"oauth_response"}},
				Handle: m.oauthFinishAction},
			{ActionConfig: metamodel.ActionConfig{Name: "trashMarked", Label: "Vorgemerkte im Postfach löschen", Icon: "icon-trash", Record: true,
				Confirm: "Alle zum Löschen vorgemerkten Mails dieses Postfachs in den Papierkorb des Postfachs verschieben? Dort lassen sie sich noch zurückholen (Gmail leert ihn nach 30 Tagen)."},
				Handle: m.trashMarkedAction},
		},
		Decorate: func(ctx context.Context, rec crud.Record) error {
			cc, code := crud.Str(rec["company_code"]), crud.Str(rec["code"])
			rec["password"] = nil
			rec["has_password"] = m.hasSecret(ctx, cc, code)
			m.oauthDecorate(ctx, rec)
			if r, err := m.one(ctx, "SELECT SUM(CASE WHEN decision = 'OPEN' THEN 1 ELSE 0 END), SUM(CASE WHEN delete_status = 'MARKED' THEN 1 ELSE 0 END) FROM mail__seen WHERE company_code = ? AND mailbox = ?", cc, code); err == nil && r != nil {
				rec["open_count"], rec["marked_count"] = toInt(r[0]), toInt(r[1])
			}
			return nil
		},
		FormState: m.mailboxFormState,
		Access:    access(),
		CheckRecord: func(ctx context.Context, action string, rec crud.Record) error {
			return requireWrite(ctx, mailboxObject, action, crud.Str(rec["company_code"]))
		},
		Validate: func(ctx context.Context, rec, old crud.Record) error {
			rec["code"] = trimUpper(rec["code"])
			if old == nil && !codeRe.MatchString(crud.Str(rec["code"])) {
				return crud.Invalid("Schlüssel %q: Großbuchstaben, Ziffern und _ (höchstens 24 Zeichen)", crud.Str(rec["code"]))
			}
			rec["protocol"] = firstNonEmpty(trimUpper(rec["protocol"]), "IMAP")
			known := false
			for _, p := range mailbox.Protocols() {
				known = known || p == rec["protocol"]
			}
			if !known {
				return crud.Invalid("Protokoll %q wird nicht unterstützt (%s)", crud.Str(rec["protocol"]), strings.Join(mailbox.Protocols(), ", "))
			}
			rec["auth"] = firstNonEmpty(trimUpper(rec["auth"]), mailbox.AuthPassword)
			if crud.Str(rec["after_file"]) == afterMove && strings.TrimSpace(crud.Str(rec["file_folder"])) == "" {
				return crud.Invalid("Nach dem Ablegen verschieben: Ordner für Abgelegtes angeben (z. B. Abgelegt)")
			}
			if rec["auth"] != mailbox.AuthPassword && rec["auth"] != mailbox.AuthOAuth2 {
				return crud.Invalid("Anmeldung %q gibt es nicht (PASSWORD, OAUTH2)", crud.Str(rec["auth"]))
			}
			if err := m.validateOAuth(ctx, rec); err != nil {
				return err
			}
			rec["host"] = strings.ToLower(strings.TrimSpace(crud.Str(rec["host"])))
			rec["user_name"] = strings.TrimSpace(crud.Str(rec["user_name"]))
			if !toBool(rec["tls"]) && !(rec["host"] == "localhost" || rec["host"] == "127.0.0.1" || rec["host"] == "::1") {
				return crud.Invalid("Ohne TLS nur für localhost – das Passwort ginge sonst unverschlüsselt über das Netz")
			}
			if f := strings.TrimSpace(crud.Str(rec["folders"])); f != "" {
				rec["folders"] = f
			} else {
				rec["folders"] = nil
			}
			rec["smtp_host"] = nilIfEmpty(strings.ToLower(strings.TrimSpace(crud.Str(rec["smtp_host"]))))
			for _, k := range []string{"sender_email", "reply_to"} {
				v := strings.TrimSpace(crud.Str(rec[k]))
				if v != "" {
					l, err := mailbox.ParseAddresses(v)
					if err != nil || len(l) != 1 {
						return crud.Invalid("%s: genau eine gültige Mailadresse", map[string]string{"sender_email": "Absenderadresse", "reply_to": "Antworten an"}[k])
					}
				}
				rec[k] = nilIfEmpty(v)
			}
			for _, k := range []string{"mail_doc_type", "dms_inbox", "entry_kind", "diary_type", "process_type", "out_doc_type", "track_target"} {
				rec[k] = nilIfEmpty(trimUpper(rec[k]))
			}
			for _, k := range []string{"out_file_account", "in_file_account"} {
				rec[k] = nilIfEmpty(strings.TrimSpace(crud.Str(rec[k])))
			}
			if err := checkPatterns(crud.Str(rec["skip_files"])); err != nil {
				return err
			}
			for _, k := range []string{"window_size", "inline_limit_kb", "fill_minutes", "timeout_seconds", "port", "smtp_port", "track_minutes"} {
				if rec[k] != nil && crud.Str(rec[k]) != "" && toInt(rec[k]) < 0 {
					return crud.Invalid("%s: keine negative Zahl", k)
				}
			}
			if n := toInt(rec["window_size"]); n > 1000 {
				return crud.Invalid("Offene Mails je Ordner: höchstens 1000")
			}
			cc, code := crud.Str(rec["company_code"]), crud.Str(rec["code"])
			if pw := crud.Str(rec["password"]); strings.TrimSpace(pw) != "" {
				if err := m.storeSecret(ctx, cc, code, strings.ReplaceAll(strings.TrimSpace(pw), " ", "")); err != nil {
					return err
				}
			}
			delete(rec, "password")
			rec["changed_at"], rec["changed_by"] = m.stamp(), nilIfEmpty(userOf(ctx))
			return nil
		},
	}
}

func ptr[T any](v T) *T { return &v }

// mailboxFormState: „Neu“ – Vorschläge aus den Katalogen der anderen Module, soweit vorhanden.
func (m *Module) mailboxFormState(ctx context.Context, req metamodel.FormStateRequest) (metamodel.FormState, error) {
	st := metamodel.FormState{Fields: map[string]metamodel.FieldState{}}
	if req.Values["auth"] == mailbox.AuthOAuth2 && req.Mode != "action" {
		for k, v := range oauthSuggest {
			if req.Values[k] == "" {
				st.Fields[k] = metamodel.FieldState{Value: ptr(v)}
			}
		}
	}
	// Versand: Vorschlag aus dem Server für den Abruf (imap.… → smtp.…)
	if h := strings.ToLower(strings.TrimSpace(req.Values["host"])); req.Values["smtp_host"] == "" && strings.HasPrefix(h, "imap.") && req.Mode != "action" {
		st.Fields["smtp_host"] = metamodel.FieldState{Value: ptr("smtp." + strings.TrimPrefix(h, "imap."))}
	}
	if req.Mode != "create" {
		return st, nil
	}
	cc := req.Values["company_code"]
	set := func(k, v string) {
		if req.Values[k] == "" {
			st.Fields[k] = metamodel.FieldState{Value: ptr(v)}
		}
	}
	set("protocol", "IMAP")
	set("auth", mailbox.AuthPassword)
	set("tls", "true")
	set("skip_files", defaultSkipFiles)
	for _, s := range mailboxSuggest {
		id := s.value
		if s.object != "DmsDocType" {
			id = cc + "|" + s.value
		}
		if _, err := m.services.Call(ctx, s.object, "get", map[string]any{"id": id}); err == nil {
			set(s.field, s.value)
		}
	}
	if !m.available(ctx, "Process") {
		for _, k := range []string{"entry_kind", "diary_type", "process_type"} {
			st.Fields[k] = metamodel.FieldState{Visible: ptr(false)}
		}
	}
	return st, nil
}

// box: Einstellungen eines Postfachs.
type box struct {
	CC, Code, Name                          string
	Account                                 mailbox.Account
	Folders                                 []string
	Window, InlineKB                        int
	Since                                   time.Time
	DeleteAllowed                           bool
	DocType, DmsInbox, EntryKind, DiaryType string
	ProcessType                             string
	OAuth                                   struct{ ClientID, AuthURL, TokenURL, Scope, Redirect string }
	// Versand (seit 0.3.0)
	SMTPHost                         string
	SMTPPort                         int
	SenderName, SenderEmail, ReplyTo string
	Signature, OutDocType            string
	OutFileAccount                   string   // seit 0.7.0
	InFileAccount                    string   // seit 0.23.0; leer = OutFileAccount
	SkipFiles                        []string // seit 0.23.0: technische Anhänge (Muster)
	// Partner über die Domain (seit 0.3.4)
	PartnerExactOnly bool
	PublicDomains    map[string]bool
	// Nachverfolgung (seit 0.5.0)
	TrackTarget, ConfirmText string
	NoMDN, NoConfirmLink     bool
	MDNFile                  bool   // seit 0.9.1: Lesebestätigungen selbst ablegen
	ReplyFile                bool   // seit 0.10.0: Antworten auf Mails mit Vorgang selbst ablegen
	NewsDays                 int    // seit 0.16.0: von Hand abgelegte Mails bis … Tage alt markieren den Vorgang
	AfterFile, FileFolder    string // seit 0.9.3: nach dem Ablegen verschieben bzw. vormerken
	TrackMinutes             int
}

// Nach dem Ablegen (seit 0.9.3).
const (
	afterMove = "MOVE"
	afterMark = "MARK"
)

var afterFileOptions = []metamodel.Option{{Value: "KEEP", Label: "im Posteingang lassen"}, {Value: afterMove, Label: "in den Ordner für Abgelegtes verschieben"},
	{Value: afterMark, Label: "zum Löschen vormerken"}}

func (m *Module) loadBox(ctx context.Context, cc, code string, withSecret bool) (*box, error) {
	r, err := m.one(ctx, `SELECT name, protocol, host, port, tls, user_name, auth, timeout_seconds, folders, window_size, since_date, inline_limit_kb,
		delete_allowed, mail_doc_type, dms_inbox, entry_kind, diary_type, process_type, is_active,
		oauth_client_id, oauth_auth_url, oauth_token_url, oauth_scope, oauth_redirect,
		smtp_host, smtp_port, sender_name, sender_email, reply_to, signature, out_doc_type, partner_exact_only, public_domains,
		track_target, confirm_text, no_mdn, track_minutes, no_confirm_link, COALESCE(out_file_account, ''), no_mdn_file, COALESCE(after_file, ''), COALESCE(file_folder, ''), no_reply_file, news_days,
		COALESCE(in_file_account, ''), COALESCE(skip_files, '') FROM mail__mailbox WHERE company_code = ? AND code = ?`, cc, code)
	if err != nil {
		return nil, err
	}
	if r == nil {
		return nil, crud.Invalid("Postfach %s gibt es im Buchungskreis %s nicht", code, cc)
	}
	b := &box{CC: cc, Code: code, Name: crud.Str(r[0])}
	b.Account = mailbox.Account{Protocol: crud.Str(r[1]), Host: crud.Str(r[2]), Port: toInt(r[3]), TLS: toBool(r[4]), User: crud.Str(r[5]),
		Auth: crud.Str(r[6]), Timeout: time.Duration(toInt(r[7])) * time.Second}
	for _, f := range strings.Split(firstNonEmpty(crud.Str(r[8]), defaultFolders), ",") {
		if f = strings.TrimSpace(f); f != "" {
			b.Folders = append(b.Folders, f)
		}
	}
	b.Window = toInt(r[9])
	if b.Window <= 0 {
		b.Window = defaultWindow
	}
	if d := crud.Str(r[10]); d != "" {
		if s, err := crud.ParseDate(d); err == nil {
			b.Since, _ = time.Parse(time.DateOnly, s)
		}
	}
	b.InlineKB = toInt(r[11])
	if b.InlineKB <= 0 {
		b.InlineKB = defaultInlineKB
	}
	b.DeleteAllowed = toBool(r[12])
	b.DocType, b.DmsInbox, b.EntryKind, b.DiaryType, b.ProcessType = crud.Str(r[13]), crud.Str(r[14]), crud.Str(r[15]), crud.Str(r[16]), crud.Str(r[17])
	b.OAuth.ClientID, b.OAuth.AuthURL, b.OAuth.TokenURL, b.OAuth.Scope, b.OAuth.Redirect = crud.Str(r[19]), crud.Str(r[20]), crud.Str(r[21]), crud.Str(r[22]), crud.Str(r[23])
	b.SMTPHost, b.SMTPPort, b.SenderName, b.SenderEmail = crud.Str(r[24]), toInt(r[25]), crud.Str(r[26]), crud.Str(r[27])
	b.ReplyTo, b.Signature, b.OutDocType = crud.Str(r[28]), crud.Str(r[29]), crud.Str(r[30])
	b.PartnerExactOnly, b.PublicDomains = toBool(r[31]), publicDomains(crud.Str(r[32]))
	b.TrackTarget, b.ConfirmText = crud.Str(r[33]), crud.Str(r[34])
	b.NoMDN, b.TrackMinutes, b.NoConfirmLink = toBool(r[35]), toInt(r[36]), toBool(r[37])
	b.OutFileAccount = crud.Str(r[38])
	b.InFileAccount, b.SkipFiles = firstNonEmpty(crud.Str(r[44]), b.OutFileAccount), patterns(crud.Str(r[45]))
	b.MDNFile = !toBool(r[39])
	b.ReplyFile = !toBool(r[42])
	b.NewsDays = defaultNewsDays
	if r[43] != nil {
		b.NewsDays = toInt(r[43])
	}
	b.AfterFile, b.FileFolder = crud.Str(r[40]), crud.Str(r[41])
	if withSecret {
		if !toBool(r[18]) {
			return nil, crud.Invalid("Postfach %s ist inaktiv", code)
		}
		if b.Account.Auth == mailbox.AuthOAuth2 {
			b.Account.Secret, err = m.accessToken(ctx, b)
		} else {
			b.Account.Secret, err = m.secret(ctx, cc, code)
		}
		if err != nil {
			return nil, err
		}
	}
	return b, nil
}

// connect: Sitzung zum Postfach (Fehler verständlich, ohne Passwort).
func (m *Module) connect(ctx context.Context, b *box) (mailbox.Session, error) {
	s, err := m.dial(ctx, b.Account)
	if err != nil {
		if strings.Contains(err.Error(), mailbox.ErrAuth.Error()) {
			if b.Account.Auth == mailbox.AuthOAuth2 {
				m.tokMu.Lock()
				delete(m.tokens, b.CC+"|"+b.Code) // beim nächsten Mal neu holen
				m.tokMu.Unlock()
				return nil, crud.Invalid("Postfach %s: Anmeldung mit OAuth abgelehnt – Benutzer (Mailadresse) und Berechtigung prüfen bzw. neu anmelden (%v)", b.Code, err)
			}
			return nil, crud.Invalid("Postfach %s: Anmeldung abgelehnt – Benutzer bzw. App-Passwort prüfen (%v)", b.Code, err)
		}
		return nil, crud.Invalid("Postfach %s: %v", b.Code, err)
	}
	return s, nil
}

// resolveFolders: INBOX/SENT über die Kennzeichen des Servers, sonst der Name.
func resolveFolders(fs []mailbox.Folder, want []string) ([]mailbox.Folder, []string) {
	var out []mailbox.Folder
	var missing []string
	for _, w := range want {
		role := strings.ToUpper(w)
		if role == "INBOX" || role == "SENT" {
			if role == "INBOX" {
				role = mailbox.RoleInbox
			} else {
				role = mailbox.RoleSent
			}
			if f, ok := mailbox.FolderByRole(fs, role); ok {
				out = append(out, f)
				continue
			}
			missing = append(missing, w)
			continue
		}
		found := false
		for _, f := range fs {
			if f.Name == w || f.Display == w {
				out, found = append(out, f), true
				break
			}
		}
		if !found {
			missing = append(missing, w)
		}
	}
	return out, missing
}

func (m *Module) checkAction(ctx context.Context, req sdk.Request) (sdk.Response, error) {
	var in recordInput
	if err := sdk.Decode(req.Payload, &in); err != nil {
		return sdk.Response{}, err
	}
	cc, code, err := splitKey(in.ID, "Postfach")
	if err != nil {
		return sdk.Response{}, err
	}
	if err := requireWrite(ctx, mailboxObject, "update", cc); err != nil {
		return sdk.Response{}, err
	}
	b, err := m.loadBox(ctx, cc, code, true)
	if err != nil {
		return sdk.Response{}, err
	}
	s, err := m.connect(ctx, b)
	if err != nil {
		return sdk.Response{}, err
	}
	defer s.Close()
	fs, err := s.Folders(ctx)
	if err != nil {
		return sdk.Response{}, crud.Invalid("Postfach %s: Ordner nicht lesbar – %v", code, err)
	}
	use, missing := resolveFolders(fs, b.Folders)
	var parts []string
	for _, f := range use {
		st, err := s.Open(ctx, f.Name)
		if err != nil {
			return sdk.Response{}, crud.Invalid("Ordner %s: %v", f.Display, err)
		}
		parts = append(parts, fmt.Sprintf("%s: %d Mails", f.Display, st.Count))
	}
	msg := fmt.Sprintf("Verbindung zu %s in Ordnung – %s", b.Account.Host, strings.Join(parts, ", "))
	if _, ok := mailbox.FolderByRole(fs, mailbox.RoleTrash); !ok {
		msg += "; Papierkorb nicht gefunden (Löschen nicht möglich)"
	}
	if len(missing) > 0 {
		msg += "; nicht gefunden: " + strings.Join(missing, ", ")
	}
	return sdk.Response{Payload: map[string]any{"message": msg}}, nil
}
