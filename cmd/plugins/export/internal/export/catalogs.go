package export

import (
	"context"
	"fmt"
	"strings"

	"github.com/coremesh-labs/coremesh/pkg/sdk"
	"github.com/coremesh-labs/coremesh/pkg/sdk/crud"
	"github.com/coremesh-labs/coremesh/pkg/sdk/metamodel"
	"github.com/coremesh-labs/coremesh/pkg/sdk/module"
)

// Parameter einer Sicht: Schlüssel im Katalog (params, ref_param) → Feld der Sicht.
var paramFields = map[string]string{
	"period": "date_from", "building": "building_id", "object": "object_id",
	"contract": "contract_id", "partner": "partner_id", "process": "process_id",
}

var paramOptions = []metamodel.Option{
	{Value: "building", Label: "Gebäude"}, {Value: "object", Label: "Mietobjekt"}, {Value: "contract", Label: "Vertrag"},
	{Value: "partner", Label: "Partner"}, {Value: "process", Label: "Vorgang"},
}

var sortOptions = []metamodel.Option{
	{Value: "DATE", Label: "nach Belegdatum"},
	{Value: "TYPE", Label: "nach Dokumentart, dann Belegdatum"},
	{Value: "PARTNER", Label: "nach Partner, dann Belegdatum"},
	{Value: "RULE", Label: "nach Regel, dann Belegdatum"},
	{Value: "FILED", Label: "nach Ablagedatum"},
}

var targetKinds = []metamodel.Option{
	{Value: targetDir, Label: "Verzeichnis auf dem Server"},
	{Value: targetZip, Label: "zip (Download; mit Pfad als Datei dort)"},
	{Value: targetStore, Label: "Objektspeicher (Ablage für die App, verschlüsselt)"},
}

const patternHelp = "Platzhalter: {lfd} {belegdatum} {jahr} {monat} {dokumentart} {kategorie} {partner} {titel} {ablage} {regel} {name}"

func catalogAccess() *crud.Access { return &crud.Access{Records: true, CompanyCode: "company_code"} }

func codeCheck(rec, old crud.Record) error {
	if old != nil {
		return nil
	}
	rec["code"] = trimUpper(rec["code"])
	if !codeRe.MatchString(crud.Str(rec["code"])) {
		return crud.Invalid("Schlüssel %q: A–Z, 0–9, _ (höchstens 24 Zeichen)", crud.Str(rec["code"]))
	}
	return nil
}

// viewType: Katalog Sichtarten mit Regeln.
func (m *Module) viewType() *crud.Entity {
	return &crud.Entity{
		Object: viewTypeObject, Customizing: true, Title: "Sichtarten", Icon: "icon-layers", Table: "export__view_type", Section: "Einstellungen",
		Keys: []string{"company_code", "code"}, Order: "company_code, sort_order, code", StatusField: "is_active", TitleField: "name",
		Filters: []string{"company_code"}, Search: []string{"code", "name"},
		Fields: []crud.Field{
			{Key: "company_code", Label: "Buchungskreis", Short: "BuKr", Type: tText, Required: true, Listable: true, Immutable: true, Lookup: lookupCC},
			{Key: "code", Label: "Schlüssel", Type: tText, Required: true, Listable: true, Immutable: true},
			{Key: "name", Label: "Bezeichnung", Type: tText, Required: true, Listable: true},
			{Key: "params", Label: "Pflichtangaben der Sicht", Help: "Komma: period = Zeitraum, building, object, contract, partner, process", Short: "Pflichtangaben", Type: tText, Listable: true},
			{Key: "folder_pattern", Label: "Gliederung: Ordner", Help: "Leer = keine Ordner; " + patternHelp, Short: "Ordner", Type: tText},
			{Key: "file_pattern", Label: "Benennung: Dateiname ohne Endung", Help: patternHelp, Short: "Dateiname", Type: tText, Required: true},
			{Key: "sort_by", Label: "Reihenfolge (laufende Nummer)", Short: "Reihenfolge", Type: tSel, Required: true, Options: sortOptions},
			{Key: "note", Label: "Bemerkung", Help: "Wofür die Sicht gedacht ist", Short: "Bemerkung", Type: tArea},
			{Key: "key_by", Label: "Schlüssel: ein Dataset je …", Short: "Schlüssel", Type: tSel, Listable: true, Options: keyOptions, Group: "Datasets"},
			{Key: "dataset_pattern", Label: "Name des Datasets (" + datasetPatternHelp + "; leer = Sicht und Schlüssel)", Short: "Name", Type: tText, Group: "Datasets"},
			{Key: "rhythm", Label: "Rhythmus der Erneuerung", Help: "Vorschlag für neue Datasets", Short: "Rhythmus", Type: tSel, Listable: true, Options: rhythmOptions, Group: "Datasets"},
			{Key: "lifetime_months", Label: "Lebensdauer: löschen … Monate nach dem Ende des Zeitraums bzw. dem Abschluss", Help: "Leer = bleibt", Short: "Lebensdauer", Type: tNum, Group: "Datasets"},
			{Key: "end_field", Label: "Ende: Feld am Vorgang, das den Abschluss zeigt", Help: "Z. B. closed_on; nur Schlüssel je Vorgang", Short: "Ende", Type: tText, Group: "Datasets"},
			{Key: "end_days", Label: "Nach dem Abschluss löschen nach … Tagen", Help: "Leer = nach der Lebensdauer", Short: "Tage", Type: tNum, Group: "Datasets"},
			{Key: "refresh_call", Label: "Vor dem Sammeln erzeugen", Help: "Object.Aktion mit dem Schlüssel, z. B. Process.storeSheet", Short: "Erzeugen", Type: tText, Group: "Datasets"},
			{Key: "export_call", Label: "Objektdaten: das Fachmodul liefert das Objekt als JSON", Help: "Object.Aktion, z. B. Process.exportData", Short: "Objektdaten", Type: tText, Group: "Datasets"},
			{Key: "scope", Label: "Objektdaten: Umfang", Help: "Vorschlag für Sichten ohne eigenen", Short: "Umfang", Type: tText, Group: "Datasets", Lookup: lookupScope},
			{Key: "keys_call", Label: "Schlüssel aus dem Fachmodul für „je Fachobjekt“", Help: "Object.Aktion, z. B. Contract.tenantKeys", Short: "Schlüssel aus", Type: tText, Group: "Datasets"},
			{Key: "participants_call", Label: "Beteiligte am Objekt für die Regel BETEILIGTE", Help: "Object.Aktion, z. B. Process.participants", Short: "Beteiligte", Type: tText, Group: "Datasets"},
			{Key: "replace_same", Label: "Neues Dokument gleicher Art, gleichen Partners und gleicher Datei ersetzt das alte (Kennzeichen „ersetzt“)", Short: "ersetzt", Type: tBool, Group: "Datasets"},
			{Key: "grant_role", Label: "Freigabe für die App: Rolle", Help: "Vorschlag für Sichten ohne eigene Freigaben", Short: "Rolle", Type: tText, Group: "Ablage für die App", Lookup: catalogLookup(roleObject)},
			{Key: "grant_rule", Label: "Freigabe für die App: welche Datasets", Short: "Regel", Type: tSel, Options: grantRules, Group: "Ablage für die App"},
			{Key: "grant_process_roles", Label: "Freigabe für die App: Rollen am Objekt bei der Regel BETEILIGTE", Help: "Komma, z. B. TENANT, REQUESTER; leer = alle Beteiligten",
				Short: "Rollen am Objekt", Type: tText, Group: "Ablage für die App"},
			{Key: "app_module", Label: "Modul der App, das die Datasets zeigt", Help: "Leer = explorer", Short: "Modul", Type: tText, Group: "Ablage für die App", Lookup: lookupModule},
			{Key: "info_calls", Label: "Zusatzangaben je Dokument", Short: "Zusatzangaben", Type: tText, Group: "Ablage für die App", Wide: true,
				Help: "Systemaufrufe der Fachmodule, durch Komma getrennt, z. B. BankTransaction.documentPayments (Zahlung aus dem Kontoauszug: Betreff, Betrag) " +
					"und JournalReference.documents (Buchungssätze). Die App zeigt die Angaben am Dokument; kommt eine Zahlung später, wird nachgeliefert. " +
					"Leer bzw. „-“ = keine. Nur für Sichtarten, deren Empfänger diese Angaben sehen dürfen (z. B. Steuerbüro)."},
			{Key: "push", Label: "Push-Meldungen", Short: "Push", Type: tBool, Group: "Ablage für die App",
				Help: "Liefert das Fachmodul zu einem Dataset Meldungen (z. B. ein neuer Aushang), schickt der Server sie nach dem Veröffentlichen als Benachrichtigung " +
					"an alle Geräte mit Zugriff, die Benachrichtigungen erlaubt haben. Ausgeschaltet merkt er sich die Meldungen nur, schickt aber nichts."},
			{Key: "sort_order", Label: "Reihenfolge in der Liste", Type: tNum},
			{Key: "is_active", Label: "Aktiv", Type: tBool, Listable: true, ReadOnly: true},
		},
		Sections: []metamodel.SectionDefinition{{Key: "regeln", Title: "Regeln", Relation: &metamodel.Relation{Object: ruleObject, ForeignKey: "view_type",
			Match: match("view_type", "code"), Columns: []string{"rule_no", "name", "doc_type", "ref_object", "ref_param", "by_partner", "in_period", "exclude", "folder"}}}},
		Access: catalogAccess(),
		CheckRecord: func(ctx context.Context, action string, rec crud.Record) error {
			return requireWrite(ctx, viewTypeObject, action, crud.Str(rec["company_code"]))
		},
		Validate: func(ctx context.Context, rec, old crud.Record) error {
			if err := codeCheck(rec, old); err != nil {
				return err
			}
			var ps []string
			for _, p := range splitCodes(strings.ToLower(crud.Str(rec["params"]))) {
				if _, ok := paramFields[p]; !ok {
					return crud.Invalid("Pflichtangabe %q gibt es nicht (period, building, object, contract, partner, process)", p)
				}
				ps = append(ps, p)
			}
			rec["params"] = nilIfEmpty(strings.Join(ps, ", "))
			if err := checkPattern(crud.Str(rec["folder_pattern"])); err != nil {
				return err
			}
			rec["key_by"], rec["rhythm"] = trimUpper(rec["key_by"]), trimUpper(rec["rhythm"])
			if rec["key_by"] == "" {
				rec["key_by"] = keySicht
			}
			if rec["rhythm"] == "" {
				rec["rhythm"] = rhManual
			}
			if !validOption(keyOptions, crud.Str(rec["key_by"])) {
				return crud.Invalid("Schlüssel %q gibt es nicht", crud.Str(rec["key_by"]))
			}
			if !validOption(rhythmOptions, crud.Str(rec["rhythm"])) {
				return crud.Invalid("Rhythmus %q gibt es nicht", crud.Str(rec["rhythm"]))
			}
			for _, k := range []string{"dataset_pattern", "refresh_call", "end_field", "export_call", "participants_call", "keys_call"} {
				rec[k] = nilIfEmpty(strings.TrimSpace(crud.Str(rec[k])))
			}
			if rc := crud.Str(rec["refresh_call"]); rc != "" && !strings.Contains(rc, ".") {
				return crud.Invalid("Erzeugen: Object.Aktion erwartet (z. B. Process.storeSheet)")
			}
			for _, k := range []string{"export_call", "participants_call", "keys_call"} {
				if rc := crud.Str(rec[k]); rc != "" && !strings.Contains(rc, ".") {
					return crud.Invalid("%s: Object.Aktion erwartet (z. B. Process.exportData)", k)
				}
			}
			rec["scope"], rec["app_module"] = nilIfEmpty(trimUpper(rec["scope"])), nilIfEmpty(strings.ToLower(strings.TrimSpace(crud.Str(rec["app_module"]))))
			rec["grant_process_roles"] = nilIfEmpty(strings.Join(splitCodes(crud.Str(rec["grant_process_roles"])), ", "))
			for _, k := range []string{"lifetime_months", "end_days"} {
				if n := intPtr(rec[k]); n == nil {
					rec[k] = nil
				} else if *n < 0 {
					return crud.Invalid("Lebensdauer und Tage: 0 oder mehr")
				}
			}
			if err := checkDatasetPattern(crud.Str(rec["dataset_pattern"])); err != nil {
				return err
			}
			rec["grant_role"], rec["grant_rule"] = nilIfEmpty(trimUpper(rec["grant_role"])), nilIfEmpty(trimUpper(rec["grant_rule"]))
			if rec["grant_role"] != nil && rec["grant_rule"] == nil {
				rec["grant_rule"] = ruleAll
			}
			if r := crud.Str(rec["grant_rule"]); r != "" && !validOption(grantRules, r) {
				return crud.Invalid("Regel %q gibt es nicht (ALL, PARTNER, BETEILIGTE)", r)
			}
			if strings.TrimSpace(crud.Str(rec["file_pattern"])) == "" {
				return crud.Invalid("Dateiname fehlt (z. B. {lfd}_{belegdatum}_{partner}_{titel})")
			}
			return checkPattern(crud.Str(rec["file_pattern"]))
		},
	}
}

// rule: Regel einer Sichtart.
func (m *Module) rule() *crud.Entity {
	return &crud.Entity{
		Object: ruleObject, Customizing: true, Title: "Regeln der Sichtarten", Icon: "icon-filter", Table: "export__rule", Section: "Einstellungen",
		Keys: []string{"company_code", "view_type", "rule_no"}, Order: "company_code, view_type, rule_no", StatusField: "is_active",
		Filters: []string{"company_code", "view_type"},
		Fields: []crud.Field{
			{Key: "company_code", Label: "Buchungskreis", Short: "BuKr", Type: tText, Required: true, Listable: true, Immutable: true, Lookup: lookupCC},
			{Key: "view_type", Label: "Sichtart", Type: tText, Required: true, Listable: true, Immutable: true, Lookup: catalogLookup(viewTypeObject)},
			{Key: "rule_no", Label: "Nr.", Type: tNum, Required: true, Listable: true, Immutable: true},
			{Key: "name", Label: "Bezeichnung", Help: "Z. B. Belege des Jahres", Short: "Bezeichnung", Type: tText, Listable: true},
			{Key: "doc_type", Label: "Dokumentart", Help: "Leer = alle", Short: "Dokumentart", Type: tText, Listable: true, Lookup: lookupDocType},
			{Key: "doc_category", Label: "Dokumentkategorie", Help: "Leer = alle", Short: "Kategorie", Type: tText, Lookup: lookupCategory},
			{Key: "file_account", Label: "Ablage", Help: "Nummer bzw. Anfang, z. B. 72 für alle Unterablagen; leer = alle", Short: "Ablage", Type: tText},
			{Key: "ref_param", Label: "Bezug auf die Angabe der Sicht", Help: "Dokument verknüpft mit …", Short: "Bezug", Type: tSel, Listable: true, Options: paramOptions},
			{Key: "ref_object", Label: "… als Object im DMS", Help: "Z. B. Contract, RentObject, Building, Process", Short: "Object", Type: tText, Listable: true},
			{Key: "docs_call", Label: "Dokumente aus dem Fachmodul", Short: "Abruf", Type: tText,
				Help: "Object.Aktion, z. B. Process.noticeDocuments: das Fachmodul nennt die Dokumente zur Angabe des Bezugs (statt der Verknüpfung im DMS)"},
			{Key: "by_partner", Label: "Partner des Dokuments = Partner der Sicht", Short: "Partner", Type: tBool, Listable: true},
			{Key: "in_period", Label: "Nur Belegdatum im Zeitraum der Sicht", Short: "Zeitraum", Type: tBool, Listable: true},
			{Key: "exclude", Label: "Treffer ausschließen (statt aufnehmen)", Short: "Ausschluss", Type: tBool, Listable: true},
			{Key: "folder", Label: "Ordner für diese Treffer (übersteuert die Gliederung der Sichtart; " + patternHelp + ")", Short: "Ordner", Type: tText, Listable: true},
			{Key: "is_active", Label: "Aktiv", Type: tBool, Listable: true, ReadOnly: true},
		},
		Access: catalogAccess(),
		CheckRecord: func(ctx context.Context, action string, rec crud.Record) error {
			return requireWrite(ctx, ruleObject, action, crud.Str(rec["company_code"]))
		},
		Validate: func(ctx context.Context, rec, old crud.Record) error {
			for _, k := range []string{"name", "doc_type", "doc_category", "file_account", "ref_object", "folder", "docs_call"} {
				rec[k] = nilIfEmpty(strings.TrimSpace(crud.Str(rec[k])))
			}
			p := strings.ToLower(strings.TrimSpace(crud.Str(rec["ref_param"])))
			rec["ref_param"] = nilIfEmpty(p)
			if p != "" {
				if _, ok := paramFields[p]; !ok || p == "period" {
					return crud.Invalid("Bezug %q gibt es nicht (building, object, contract, partner, process)", p)
				}
				if rec["ref_object"] == nil && rec["docs_call"] == nil {
					return crud.Invalid("Bezug auf %s: Object im DMS fehlt (z. B. Contract)", p)
				}
			}
			if toInt(rec["rule_no"]) <= 0 {
				return crud.Invalid("Nr. der Regel: 1 oder größer")
			}
			return checkPattern(crud.Str(rec["folder"]))
		},
	}
}

// target: Katalog Ziele.
func (m *Module) target() *crud.Entity {
	return &crud.Entity{
		Object: targetObject, Customizing: true, Title: "Ziele", Icon: "icon-share", Table: "export__target", Section: "Einstellungen",
		Keys: []string{"company_code", "code"}, Order: "company_code, sort_order, code", StatusField: "is_active", TitleField: "name",
		Filters: []string{"company_code", "kind"}, Search: []string{"code", "name"},
		Fields: []crud.Field{
			{Key: "company_code", Label: "Buchungskreis", Short: "BuKr", Type: tText, Required: true, Listable: true, Immutable: true, Lookup: lookupCC},
			{Key: "code", Label: "Schlüssel", Type: tText, Required: true, Listable: true, Immutable: true},
			{Key: "name", Label: "Bezeichnung", Type: tText, Required: true, Listable: true},
			{Key: "kind", Label: "Art", Type: tSel, Required: true, Listable: true, Options: targetKinds},
			{Key: "path", Label: "Verzeichnis auf dem Server", Help: "Pflicht bei „Verzeichnis“ und Objektspeicher im Verzeichnis; je Lauf ein Unterordner bzw. eine zip-Datei", Short: "Verzeichnis", Type: tText, Listable: true},
			{Key: "note", Label: "Bemerkung", Help: "Z. B. wer das Ziel bekommt", Short: "Bemerkung", Type: tText},
			{Key: "provider", Label: "Anbieter des Objektspeichers", Short: "Anbieter", Type: tSel, Options: providerOptions, Group: "Ablage für die App"},
			{Key: "public_url", Label: "Adresse der Ablage, wie die App sie liest", Help: "Z. B. https://192.168.178.52:8443/files/ablage/", Short: "Adresse", Type: tText, Group: "Ablage für die App"},
			{Key: "pwa_url", Label: "Adresse der App", Help: "Einrichtungslink, z. B. https://192.168.178.52:8443/app/", Short: "App", Type: tText, Group: "Ablage für die App"},
			{Key: "keep_days", Label: "Nicht mehr gebrauchte Dateien löschen nach … Tagen", Help: "Leer = 7", Short: "Aufbewahrung", Type: tNum, Group: "Ablage für die App"},
			{Key: "app_path", Label: "Verzeichnis der App auf dem Server", Help: "Z. B. App des Testservers; leer = App nicht bereitstellen", Short: "App-Verzeichnis", Type: tText, Group: "Ablage für die App"},
			{Key: "app_at", Label: "App bereitgestellt am", Type: tText, ReadOnly: true, Group: "Ablage für die App"},
			{Key: "r2_account", Label: "R2: Account-ID", Help: "Cloudflare-Dashboard, 32 Zeichen", Short: "Account", Type: tText, Group: "Cloudflare R2",
				ShowIf: &metamodel.Condition{Field: "provider", Values: []string{providerR2}}},
			{Key: "r2_bucket", Label: "R2: Bucket", Short: "Bucket", Type: tText, Group: "Cloudflare R2",
				ShowIf: &metamodel.Condition{Field: "provider", Values: []string{providerR2}}},
			{Key: "r2_key_id", Label: "R2: Access Key ID des API-Tokens", Help: "Nur „Object Read & Write“ für diesen Bucket", Short: "Access Key ID", Type: tText, Group: "Cloudflare R2",
				ShowIf: &metamodel.Condition{Field: "provider", Values: []string{providerR2}}},
			{Key: "r2_secret", Label: "R2: Secret Access Key", Help: "Nur schreiben, wird nicht wieder angezeigt; leer = unverändert", Short: "Secret", Type: tPass, Group: "Cloudflare R2",
				Virtual: true, VirtualUpdate: true, ShowIf: &metamodel.Condition{Field: "provider", Values: []string{providerR2}}},
			{Key: "has_r2_secret", Label: "R2: Secret gespeichert", Short: "Secret", Type: tBool, ReadOnly: true, Virtual: true, Group: "Cloudflare R2",
				ShowIf: &metamodel.Condition{Field: "provider", Values: []string{providerR2}}},
			{Key: "msg_minutes", Label: "Nachrichten der App abholen alle … Minuten", Help: "Leer = 5", Short: "Abholen", Type: tNum, Group: "Rückkanal"},
			{Key: "msg_retries", Label: "Bei Fehler bis zu … Versuche, danach angehalten", Help: "Leer = 5", Short: "Versuche", Type: tNum, Group: "Rückkanal"},
			{Key: "msg_retry_minutes", Label: "Erster neuer Versuch nach … Minuten, danach jeweils doppelt so lang, höchstens ein Tag", Help: "Leer = 15", Short: "Wiederholen nach", Type: tNum, Group: "Rückkanal"},
			{Key: "msg_keep_days", Label: "Verarbeitete Nachrichten im Eingang löschen nach … Tagen", Help: "Leer = 30", Short: "Eingang aufbewahren", Type: tNum, Group: "Rückkanal"},
			// seit 0.18.0: Sicherheit (Worker vor der Ablage, signierte App)
			{Key: "sec_signature", Label: "Signierte Abrufe", Short: "Signatur", Type: tSel, Options: secSignatureOptions, Group: "Sicherheit",
				Help: "Die App signiert jeden Abruf mit dem Schlüssel ihres Geräts; der Worker prüft das gegen die Geräteliste, die der Server in die Ablage legt (w/geraete.json). Falsche Signaturen, unbekannte oder gesperrte Geräte und alte Zeitstempel lehnt er ab und meldet sie (Sicherheitsmeldungen). Leer = prüfen."},
			{Key: "sec_window", Label: "Zeitfenster der Signatur (Sekunden)", Help: "So weit darf die Uhr des Geräts abweichen bzw. eine Anfrage alt sein. Leer = 300", Type: tNum, Group: "Sicherheit"},
			{Key: "sec_tls", Label: "TLS-Merkmale beobachten", Short: "TLS", Type: tBool, Group: "Sicherheit",
				Help: "Der Worker merkt sich je Gerät die Verschlüsselungsverfahren, die der Browser anbietet. Kommt bei gleicher Browserkennung plötzlich eine andere Liste, kann ein Abfang-Proxy dazwischen sitzen (Warnung). Ändert sich auch die Browserkennung, ist es meist ein Update (Hinweis)."},
			{Key: "modules_version", Label: "Fassung der Modulliste", Type: tNum, ReadOnly: true, Group: "Ablage für die App"},
			{Key: "sort_order", Label: "Reihenfolge in der Liste", Type: tNum},
			{Key: "is_active", Label: "Aktiv", Type: tBool, Listable: true, ReadOnly: true},
		},
		Sections: []metamodel.SectionDefinition{{Key: "dateien", Title: "Dateien in der Ablage", Relation: &metamodel.Relation{Object: storeFileObject, ForeignKey: "target",
			Match: match("target", "code"), Columns: []string{"path", "kind", "dataset_id", "file_name", "size", "written_at", "unused_since", "deleted_at"}}}},
		Actions: []crud.Action{
			{ActionConfig: metamodel.ActionConfig{Name: "publish", Label: "Startdateien schreiben und aufräumen", Icon: "icon-refresh", Record: true}, Handle: m.targetPublishAction},
			{ActionConfig: metamodel.ActionConfig{Name: "messages", Label: "Nachrichten abholen und verarbeiten", Icon: "icon-inbox", Record: true}, Handle: m.targetMessagesAction},
			{ActionConfig: metamodel.ActionConfig{Name: "masterKey", Label: "Hauptschlüssel sichern …", Icon: "icon-key", Record: true,
				Confirm: "Den Hauptschlüssel der Ablage anzeigen? Nur an einem sicheren Ort ausdrucken bzw. speichern."}, Handle: m.targetMasterAction},
			{ActionConfig: metamodel.ActionConfig{Name: "app", Label: "App herunterladen", Icon: "icon-download", Record: true}, Handle: m.targetAppAction},
			{ActionConfig: metamodel.ActionConfig{Name: "check", Label: "Verbindung prüfen", Icon: "icon-check", Record: true,
				Confirm: "Eine Prüfdatei in die Ablage schreiben und wieder löschen?"}, Handle: m.targetCheckAction},
		},
		Decorate: func(ctx context.Context, rec crud.Record) error {
			rec["r2_secret"] = nil
			rec["has_r2_secret"] = m.hasSecret(ctx, crud.Str(rec["company_code"]), crud.Str(rec["code"]), secretR2)
			return nil
		},
		Access: catalogAccess(),
		// seit 0.12.0: Nachverfolgung von Mails (Plugin mail), ohne Schaltfläche
		Routes: map[string]module.HandlerFunc{"trackPut": m.trackPutAction, "trackEvents": m.trackEventsAction},
		CheckRecord: func(ctx context.Context, action string, rec crud.Record) error {
			return requireWrite(ctx, targetObject, action, crud.Str(rec["company_code"]))
		},
		Validate: func(ctx context.Context, rec, old crud.Record) error {
			if err := codeCheck(rec, old); err != nil {
				return err
			}
			rec["kind"] = trimUpper(rec["kind"])
			rec["path"] = nilIfEmpty(strings.TrimSpace(crud.Str(rec["path"])))
			switch rec["kind"] {
			case targetDir:
				if rec["path"] == nil {
					return crud.Invalid("Ziel „Verzeichnis“: Verzeichnis auf dem Server fehlt")
				}
			case targetZip:
			case targetStore:
				rec["provider"] = firstNonEmpty(trimUpper(rec["provider"]), providerLocal)
				if !validOption(providerOptions, crud.Str(rec["provider"])) {
					return crud.Invalid("Anbieter %q gibt es nicht (LOCAL, R2)", crud.Str(rec["provider"]))
				}
				if rec["provider"] == providerLocal && rec["path"] == nil {
					return crud.Invalid("Objektspeicher im Verzeichnis: Verzeichnis auf dem Server fehlt")
				}
				if rec["provider"] == providerR2 {
					rec["r2_account"] = strings.ToLower(strings.TrimSpace(crud.Str(rec["r2_account"])))
					rec["r2_bucket"] = strings.ToLower(strings.TrimSpace(crud.Str(rec["r2_bucket"])))
					rec["r2_key_id"] = strings.TrimSpace(crud.Str(rec["r2_key_id"]))
					if !accountRe.MatchString(crud.Str(rec["r2_account"])) {
						return crud.Invalid("R2: Account-ID %q – 32 Zeichen 0–9, a–f (Cloudflare-Dashboard, Übersicht rechts)", crud.Str(rec["r2_account"]))
					}
					if !bucketRe.MatchString(crud.Str(rec["r2_bucket"])) {
						return crud.Invalid("R2: Bucket %q – Kleinbuchstaben, Ziffern, Bindestrich", crud.Str(rec["r2_bucket"]))
					}
					if rec["r2_key_id"] == "" {
						return crud.Invalid("R2: Access Key ID fehlt (R2 → API-Tokens verwalten)")
					}
					if sec := strings.TrimSpace(crud.Str(rec["r2_secret"])); sec != "" {
						if err := m.storeSecret(ctx, crud.Str(rec["company_code"]), crud.Str(rec["code"]), secretR2, sec); err != nil {
							return err
						}
					} else if !m.hasSecret(ctx, crud.Str(rec["company_code"]), crud.Str(rec["code"]), secretR2) {
						return crud.Invalid("R2: Secret Access Key fehlt (aus dem API-Token; nach einer Fehlermeldung bitte erneut eintragen – das Feld wird nie wieder angezeigt)")
					}
					if strings.TrimSpace(crud.Str(rec["public_url"])) == "" {
						return crud.Invalid("R2: Adresse der Ablage fehlt (Worker, z. B. https://<worker>.<konto>.workers.dev/)")
					}
				}
				delete(rec, "r2_secret")
				for _, k := range []string{"public_url", "pwa_url"} {
					u := strings.TrimSpace(crud.Str(rec[k]))
					if u != "" && !strings.HasPrefix(u, "https://") && !strings.HasPrefix(u, "http://localhost") {
						return crud.Invalid("Adresse %s: https:// erwartet (die App braucht HTTPS)", u)
					}
					if k == "public_url" && u != "" && !strings.HasSuffix(u, "/") {
						u += "/"
					}
					rec[k] = nilIfEmpty(u)
				}
				rec["app_path"] = nilIfEmpty(strings.TrimSpace(crud.Str(rec["app_path"])))
				if n := intPtr(rec["keep_days"]); n != nil && *n < 0 {
					return crud.Invalid("Aufbewahrung: 0 oder mehr Tage")
				}
			default:
				return crud.Invalid("Art %q gibt es nicht (DIRECTORY, ZIP, OBJECTSTORE)", crud.Str(rec["kind"]))
			}
			if rec["kind"] != targetStore {
				rec["provider"], rec["public_url"], rec["pwa_url"], rec["app_path"] = nil, nil, nil, nil
			}
			if rec["provider"] != providerR2 {
				rec["r2_account"], rec["r2_bucket"], rec["r2_key_id"] = nil, nil, nil
			}
			for _, k := range []string{"r2_account", "r2_bucket", "r2_key_id"} {
				rec[k] = nilIfEmpty(crud.Str(rec[k]))
			}
			delete(rec, "r2_secret")
			return nil
		},
	}
}

// --- Vorschlagswerte (setup-company) -----------------------------------------------------

type ruleDef struct {
	no                                 int
	name, docType, refParam, refObject string
	byPartner, inPeriod, exclude       bool
	folder, docsCall                   string
}

type typeDef struct {
	code, name, params, folder, file, sort, note string
	rules                                        []ruleDef
	// Datasets (seit 0.3.0)
	keyBy, rhythm, pattern, refresh, endField string
	lifetime, endDays                         *int
	replace                                   bool
	// Ablage (seit 0.4.0): Freigabe-Vorschlag
	grantRole, grantRule string
	// Objektdaten (seit 0.6.0); oldRefresh: bisheriges Erzeugen, das die Objektdaten ablösen
	exportCall, participantsCall, appModule, scope, grantProcessRoles, oldRefresh string
	keysCall                                                                      string // seit 0.8.0: je Fachobjekt
	infoCalls                                                                     string // seit 0.15.0: Zusatzangaben je Dokument
}

func intp(v int) *int { return &v }

var typeDefaults = []typeDef{
	{code: "STEUERBUERO", name: "Steuerbüro (Belege eines Zeitraums)", params: "period", folder: "{dokumentart}",
		file: "{lfd}_{belegdatum}_{partner}_{titel}", sort: "TYPE", keyBy: keyYear, rhythm: rhQuarterly, pattern: "Steuerunterlagen {jahr}", grantRole: "STB", grantRule: ruleAll,
		note:      "Buchhaltungsbelege mit Belegdatum im Zeitraum (Dokumentarten des DMS-Vorschlags), je Dokumentart ein Ordner; Verträge und Schriftverkehr nur über eigene Regeln.",
		infoCalls: "BankTransaction.documentPayments, JournalReference.documents", // seit 0.15.0: Zahlung und Buchungssatz je Beleg
		rules: []ruleDef{{no: 10, name: "Rechnungen", docType: "INVOICE", inPeriod: true}, {no: 20, name: "Rechnungen aus Verträgen", docType: "CONTRACT_INVOICE", inPeriod: true},
			{no: 30, name: "Gutschriften", docType: "CREDIT_NOTE", inPeriod: true}, {no: 40, name: "Gutschriften aus Verträgen", docType: "CONTRACT_CREDIT", inPeriod: true},
			{no: 50, name: "Barbelege", docType: "CASH_RECEIPT", inPeriod: true}, {no: 60, name: "Kontoauszüge", docType: "BANK", inPeriod: true},
			{no: 70, name: "Abrechnungen", docType: "STATEMENT", inPeriod: true}, {no: 80, name: "Bescheide", docType: "NOTICE", inPeriod: true}}},
	{code: "VERBRAUCHSINFO", name: "Energie-Monitor (Verbrauchsinformationen § 6a HeizkostenV)", params: "period", folder: "{partner}",
		file: "{belegdatum}_{titel}", sort: "PARTNER", keyBy: keyPartnerMonth, rhythm: rhMonthly, pattern: "Energie-Monitor {partner} {monat}",
		lifetime: intp(18), replace: true, grantRole: "MIETER", grantRule: rulePartner,
		note: "Monatliche Verbrauchsinformationen (Dokumentart Verbrauchsinformation) je Mieter und Monat; für das Jahr eine zweite Sicht mit Schlüssel „je Partner und Jahr“. " +
			"Sichtbar bis 18 Monate nach dem Monat; ein neuer Druck ersetzt den alten.",
		rules: []ruleDef{{no: 10, name: "Verbrauchsinformationen", docType: "CONSUMPTION_INFO", inPeriod: true}}},
	{code: "VERTRAG", name: "Vertrag mit Schriftverkehr", params: "contract", folder: "{dokumentart}",
		file: "{lfd}_{belegdatum}_{titel}", sort: "DATE",
		note:  "Alles, was mit dem Vertrag verknüpft ist.",
		rules: []ruleDef{{no: 10, name: "verknüpft mit dem Vertrag", refParam: "contract", refObject: "Contract"}}},
	{code: "RECHTSSTREIT", name: "Rechtsstreit (Vertrag und Partner, chronologisch)", params: "contract", folder: "",
		file: "{lfd}_{belegdatum}_{dokumentart}_{titel}", sort: "DATE",
		note: "Vertrag mit Nachträgen und Schriftverkehr, dazu die Dokumente des Partners im Zeitraum; chronologisch mit Manifest.",
		rules: []ruleDef{{no: 10, name: "verknüpft mit dem Vertrag", refParam: "contract", refObject: "Contract"},
			{no: 20, name: "Dokumente des Partners im Zeitraum", byPartner: true, inPeriod: true}}},
	{code: "MIETOBJEKT", name: "Mietobjekt (Wohnung, Stellplatz)", params: "object", folder: "{dokumentart}",
		file: "{lfd}_{belegdatum}_{titel}", sort: "DATE",
		rules: []ruleDef{{no: 10, name: "verknüpft mit dem Mietobjekt", refParam: "object", refObject: "RentObject", inPeriod: true}}},
	{code: "GEBAEUDE", name: "Gebäude (z. B. Verkauf, Datenraum)", params: "building", folder: "{dokumentart}",
		file: "{lfd}_{belegdatum}_{titel}", sort: "TYPE",
		rules: []ruleDef{{no: 10, name: "verknüpft mit dem Gebäude", refParam: "building", refObject: "Building", inPeriod: true}}},
	{code: "VORGANG", name: "Vorgang (z. B. Versicherungsfall)", params: "process", folder: "",
		file: "{lfd}_{belegdatum}_{dokumentart}_{titel}", sort: "DATE", keyBy: keyProcess, rhythm: rhChange, pattern: "Vorgang {vorgang}",
		endField: "closed_on", endDays: intp(0), replace: true,
		exportCall: "Process.exportData", participantsCall: "Process.participants", appModule: "vorgang", scope: "MIETER",
		grantRole: "MIETER", grantRule: ruleParties, grantProcessRoles: "TENANT, REQUESTER", oldRefresh: "Process.storeSheet",
		note: "Je Vorgang ein Dataset: bei jeder Änderung liefert das Vorgangsmodul den Vorgang als Objektdaten (JSON, das alte gilt als ersetzt), dazu seine Dokumente; " +
			"Mieter sehen die Vorgänge, an denen sie beteiligt sind (Rollen Mieter, Anfragender); mit dem Abschluss des Vorgangs wird das Dataset gelöscht.",
		rules: []ruleDef{{no: 10, name: "verknüpft mit dem Vorgang", refParam: "process", refObject: "Process"}}},
	// seit 0.8.0: Mieter-App – privat je Vertrag, Haus je Gebäude (Mieter_Modul_Konzept.txt)
	{code: "MIETER_VERTRAG", name: "Mieter-App: Mietverhältnis (je Vertrag)", folder: "{dokumentart}", file: "{belegdatum}_{titel}", sort: "DATE",
		keyBy: keyObject, rhythm: rhDaily, pattern: "Mietverhältnis {name}", lifetime: intp(3),
		keysCall: "Contract.tenantKeys", exportCall: "Contract.exportTenant", participantsCall: "Contract.participants", appModule: "mieter", scope: "MIETER_APP",
		grantRole: "MIETER", grantRule: ruleParties,
		rules: []ruleDef{{no: 10, name: "verknüpft mit dem Vertrag", refParam: "contract", refObject: "Contract"}},
		note: "Je Mietvertrag ein Dataset mit mieter.json (Mietobjekt, Konditionen und Anpassungen, Zahlweg, Kaution) für die Vertragspartner; " +
			"drei Monate nach Vertragsende gelöscht."},
	{code: "MIETER_OBJEKT", name: "Mieter-App: Haus (je Gebäude)", folder: "", file: "{belegdatum}_{titel}", sort: "DATE",
		keyBy: keyObject, rhythm: rhDaily, pattern: "Haus {name}",
		keysCall: "Contract.tenantBuildings", exportCall: "Building.exportProperty", participantsCall: "Contract.buildingTenants", appModule: "mieter", scope: "MIETER_APP",
		grantRole: "MIETER", grantRule: ruleParties,
		// seit 0.13.1: nur Mieterinformationen – „verknüpft mit dem Gebäude“ allein brächte alle Unterlagen
		// des Hauses (Verträge, Rechnungen, Bescheide) zu den Mietern
		rules: []ruleDef{{no: 10, name: "Mieterinformationen zum Gebäude (z. B. Hausordnung)", docType: "TENANT_INFO", refParam: "building", refObject: "Building"}},
		note: "Je Gebäude ein Dataset mit objekt.json (Ansprechpartner, Notdienst, Aushänge) für alle Mieter mit gültigem Vertrag im Haus; " +
			"dazu die mit dem Gebäude verknüpften Dokumente der Art Mieterinformation (TENANT_INFO)."},
	// seit 0.13.0: Modul „Aushang“ – Aushänge je Haus an die aktuellen Mieter, bei jeder Änderung
	{code: "AUSHANG", name: "Mieter-App: Aushänge (je Gebäude)", folder: "", file: "{belegdatum}_{titel}", sort: "DATE",
		keyBy: keyObject, rhythm: rhChange, pattern: "Aushänge {name}",
		keysCall: "Contract.tenantBuildings", exportCall: "Process.exportNotices", participantsCall: "Contract.buildingTenants", appModule: "aushang",
		grantRole: "MIETER", grantRule: ruleParties,
		rules: []ruleDef{{no: 10, name: "Dokumente der laufenden Aushänge", refParam: "building", docsCall: "Process.noticeDocuments"}},
		note: "Je Gebäude ein Dataset mit aushang.json (laufende und angekündigte Aushänge des Hauses und seiner Wirtschaftseinheit) und den Dokumenten der Aushänge, " +
			"für alle Mieter mit gültigem Vertrag im Haus; erneuert bei jedem Lauf des Zeitgebers."},
}

var roleDefaults = []struct {
	code, name string
	pin        bool
}{
	{"STB", "Steuerbüro", true}, {"MIETER", "Mieter", false}, {"EIGENTUEMER", "Eigentümer", false},
	{"BEIRAT", "Verwaltungsbeirat", false}, {"HANDWERKER", "Handwerker", false},
	{"ABLESER", "Zählerableser", false}, // seit 0.23.3: Modul „Ablesen“; welche Häuser, sagt techobj (Ableser)
}

// contentTypeDefaults: Content-Type, Bezeichnung, Packen, Endung.
var contentTypeDefaults = [][4]string{
	{"application/pdf", "PDF", "none", ".pdf"}, {"image/*", "Bilder", "none", ""}, {"text/csv", "CSV", "gzip", ".csv"},
	{"text/plain", "Text", "gzip", ".txt"}, {"application/json", "JSON", "gzip", ".json"}, {"*+json", "JSON-Arten (Objektdaten)", "gzip", ".json"},
	{"application/xml", "XML", "gzip", ".xml"}, {"*+xml", "XML-Arten", "gzip", ".xml"},
}

var markDefaults = []map[string]any{
	{"code": "STORNO_ER", "name": "Eingangsrechnung storniert oder verworfen", "ref_object": "SupplierInvoice", "key_field": "invoice_id",
		"status_field": "status", "statuses": "CANCELLED,DISCARDED", "mark_label": "storniert"},
}

var targetDefaults = []map[string]any{
	{"code": "ZIP", "name": "Download (zip)", "kind": targetZip},
}

func (m *Module) setupCatalogs(ctx context.Context, cc string) (int, error) {
	n := 0
	for i, t := range typeDefaults {
		row, err := m.one(ctx, "SELECT 1 FROM export__view_type WHERE company_code = ? AND code = ?", cc, t.code)
		if err != nil {
			return 0, err
		}
		keyBy, rhythm := firstNonEmpty(t.keyBy, keySicht), firstNonEmpty(t.rhythm, rhManual)
		if row != nil {
			// seit 0.3.0: Angaben zu den Datasets nachtragen, solange sie fehlen
			res, err := m.db.Exec(ctx, `UPDATE export__view_type SET key_by = ?, rhythm = ?, dataset_pattern = ?, refresh_call = ?, end_field = ?, lifetime_months = ?,
				end_days = ?, replace_same = ?, note = COALESCE(?, note) WHERE company_code = ? AND code = ? AND key_by IS NULL`, keyBy, rhythm, nilIfEmpty(t.pattern),
				nilIfEmpty(t.refresh), nilIfEmpty(t.endField), intOrNil(t.lifetime), intOrNil(t.endDays), t.replace, nilIfEmpty(t.note), cc, t.code)
			if err != nil {
				return 0, err
			}
			n += int(res.RowsAffected)
			if t.infoCalls != "" {
				// seit 0.15.0: Zusatzangaben vorschlagen, solange nichts eingetragen ist („-“ = keine)
				res, err := m.db.Exec(ctx, "UPDATE export__view_type SET info_calls = ? WHERE company_code = ? AND code = ? AND info_calls IS NULL", t.infoCalls, cc, t.code)
				if err != nil {
					return 0, err
				}
				n += int(res.RowsAffected)
			}
			if t.exportCall != "" {
				// seit 0.6.0: Objektdaten statt des bisherigen Erzeugens (z. B. PDF ins DMS), solange nichts eingetragen ist
				res, err := m.db.Exec(ctx, `UPDATE export__view_type SET export_call = ?, participants_call = ?, app_module = COALESCE(app_module, ?), scope = COALESCE(scope, ?),
					refresh_call = CASE WHEN refresh_call = ? THEN NULL ELSE refresh_call END, note = ?
					WHERE company_code = ? AND code = ? AND export_call IS NULL`, t.exportCall, nilIfEmpty(t.participantsCall), nilIfEmpty(t.appModule), nilIfEmpty(t.scope),
					t.oldRefresh, nilIfEmpty(t.note), cc, t.code)
				if err != nil {
					return 0, err
				}
				n += int(res.RowsAffected)
			}
			continue
		}
		if _, err := m.db.Exec(ctx, `INSERT INTO export__view_type (company_code, code, name, params, folder_pattern, file_pattern, sort_by, note, sort_order, is_active,
			key_by, rhythm, dataset_pattern, refresh_call, end_field, lifetime_months, end_days, replace_same, grant_role, grant_rule,
			export_call, participants_call, app_module, scope, grant_process_roles, keys_call, info_calls)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`, cc, t.code, t.name, nilIfEmpty(t.params), nilIfEmpty(t.folder), t.file, t.sort, nilIfEmpty(t.note), (i+1)*10, true,
			keyBy, rhythm, nilIfEmpty(t.pattern), nilIfEmpty(t.refresh), nilIfEmpty(t.endField), intOrNil(t.lifetime), intOrNil(t.endDays), t.replace,
			nilIfEmpty(t.grantRole), nilIfEmpty(t.grantRule), nilIfEmpty(t.exportCall), nilIfEmpty(t.participantsCall), nilIfEmpty(t.appModule), nilIfEmpty(t.scope),
			nilIfEmpty(t.grantProcessRoles), nilIfEmpty(t.keysCall), nilIfEmpty(t.infoCalls)); err != nil {
			return 0, err
		}
		n++
		for _, r := range t.rules {
			if _, err := m.db.Exec(ctx, `INSERT INTO export__rule (company_code, view_type, rule_no, name, doc_type, ref_param, ref_object, by_partner, in_period, exclude, folder,
				docs_call, is_active) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`, cc, t.code, r.no, nilIfEmpty(r.name), nilIfEmpty(r.docType), nilIfEmpty(r.refParam),
				nilIfEmpty(r.refObject), r.byPartner, r.inPeriod, r.exclude, nilIfEmpty(r.folder), nilIfEmpty(r.docsCall), true); err != nil {
				return 0, err
			}
		}
	}
	for _, t := range typeDefaults {
		if t.grantRole == "" {
			continue
		}
		res, err := m.db.Exec(ctx, `UPDATE export__view_type SET grant_role = ?, grant_rule = ?, grant_process_roles = ? WHERE company_code = ? AND code = ?
			AND grant_role IS NULL AND grant_rule IS NULL`, t.grantRole, t.grantRule, nilIfEmpty(t.grantProcessRoles), cc, t.code)
		if err != nil {
			return 0, err
		}
		n += int(res.RowsAffected)
	}
	for i, r := range roleDefaults {
		row, err := m.one(ctx, "SELECT 1 FROM export__role WHERE company_code = ? AND code = ?", cc, r.code)
		if err != nil {
			return 0, err
		}
		if row != nil {
			continue
		}
		if _, err := m.db.Exec(ctx, "INSERT INTO export__role (company_code, code, name, pin_required, qr_setup, sort_order, is_active) VALUES (?, ?, ?, ?, ?, ?, ?)",
			cc, r.code, r.name, r.pin, false, (i+1)*10, true); err != nil {
			return 0, err
		}
		n++
	}
	for i, c := range contentTypeDefaults {
		row, err := m.one(ctx, "SELECT 1 FROM export__content_type WHERE company_code = ? AND content_type = ?", cc, c[0])
		if err != nil {
			return 0, err
		}
		if row != nil {
			continue
		}
		if _, err := m.db.Exec(ctx, "INSERT INTO export__content_type (company_code, content_type, name, packing, extension, sort_order, is_active) VALUES (?, ?, ?, ?, ?, ?, ?)",
			cc, c[0], c[1], c[2], nilIfEmpty(c[3]), (i+1)*10, true); err != nil {
			return 0, err
		}
		n++
	}
	k, err := m.ensureBundledModules(ctx, cc)
	if err != nil {
		return 0, err
	}
	n += k
	if k, err = m.setupMessageTypes(ctx, cc); err != nil {
		return 0, err
	}
	n += k
	if k, err = m.setupScopes(ctx, cc); err != nil {
		return 0, err
	}
	n += k
	for i, r := range markDefaults {
		row, err := m.one(ctx, "SELECT 1 FROM export__mark_rule WHERE company_code = ? AND code = ?", cc, r["code"])
		if err != nil {
			return 0, err
		}
		if row != nil {
			continue
		}
		if _, err := m.db.Exec(ctx, `INSERT INTO export__mark_rule (company_code, code, name, ref_object, key_field, status_field, statuses, mark_label, sort_order, is_active)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`, cc, r["code"], r["name"], r["ref_object"], r["key_field"], r["status_field"], r["statuses"], r["mark_label"], (i+1)*10, true); err != nil {
			return 0, err
		}
		n++
	}
	for i, t := range targetDefaults {
		row, err := m.one(ctx, "SELECT 1 FROM export__target WHERE company_code = ? AND code = ?", cc, t["code"])
		if err != nil {
			return 0, err
		}
		if row != nil {
			continue
		}
		if _, err := m.db.Exec(ctx, `INSERT INTO export__target (company_code, code, name, kind, sort_order, is_active) VALUES (?, ?, ?, ?, ?, ?)`,
			cc, t["code"], t["name"], t["kind"], (i+1)*10, true); err != nil {
			return 0, err
		}
		n++
	}
	return n, nil
}

// setupCompanyAction: ExportSetup.setupCompany {company} (Konsole export:setup-company).
func (m *Module) setupCompanyAction(ctx context.Context, req sdk.Request) (sdk.Response, error) {
	var in struct {
		Company     string `json:"company"`
		CompanyCode string `json:"company_code"`
	}
	if err := sdk.Decode(req.Payload, &in); err != nil {
		return sdk.Response{}, err
	}
	cc := strings.TrimSpace(in.Company + in.CompanyCode)
	if cc == "" {
		return sdk.Response{}, crud.Invalid("Buchungskreis (company) ist Pflicht")
	}
	if err := requireWrite(ctx, viewTypeObject, "create", cc); err != nil {
		return sdk.Response{}, err
	}
	if _, err := m.services.Call(ctx, "CompanyCode", "get", map[string]any{"id": cc}); err != nil && !errorsIsUnimplemented(err) {
		return sdk.Response{}, crud.Invalid("Buchungskreis %s gibt es nicht", cc)
	}
	var n int
	err := m.db.InTx(ctx, nil, func(ctx context.Context) error {
		var err error
		n, err = m.setupCatalogs(ctx, cc)
		return err
	})
	if err != nil {
		return sdk.Response{}, err
	}
	m.mu.Lock()
	err = m.migrateRuns(ctx)
	m.mu.Unlock()
	if err != nil {
		return sdk.Response{}, fmt.Errorf("Läufe in Datasets übernehmen: %w", err)
	}
	return sdk.Response{Payload: map[string]any{"company_code": cc, "created": n,
		"message": fmt.Sprintf("Buchungskreis %s: %d Sichtarten, Kennzeichenregeln bzw. Ziele angelegt oder ergänzt", cc, n)}}, nil
}

func intOrNil(p *int) any {
	if p == nil {
		return nil
	}
	return *p
}
