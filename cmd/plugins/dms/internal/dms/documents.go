package dms

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"net/url"
	"os"
	"strings"
	"time"

	"github.com/coremesh-labs/coremesh/pkg/sdk"
	"github.com/coremesh-labs/coremesh/pkg/sdk/crud"
	"github.com/coremesh-labs/coremesh/pkg/sdk/docservice"
	"github.com/coremesh-labs/coremesh/pkg/sdk/metamodel"
	"github.com/coremesh-labs/coremesh/pkg/sdk/module"
)

// Dokumente: im Eingang (Datei im Eingangsverzeichnis, Felder änderbar) oder
// abgelegt (Datei im Archiv, nur lesbar; Kopf fest, Bezüge und Notiz änderbar).
// Die Detailansicht zeigt Kopfzeile, Aktionen und das Dokument (Viewer);
// fester Link: /file/DmsDocument/<id>.

const secDocs = "Dokumente"

var (
	statusOptions = []metamodel.Option{
		{Value: stInbox, Label: "Im Eingang", Tone: metamodel.ToneAttention},
		{Value: stFiled, Label: "Abgelegt", Tone: metamodel.ToneSuccess},
		{Value: stRemoved, Label: "Gelöscht (Frist abgelaufen)", Tone: metamodel.ToneMuted},
		{Value: stDiscarded, Label: "Verworfen", Tone: metamodel.ToneMuted},
		{Value: stForwarded, Label: "Weitergeleitet", Tone: metamodel.ToneMuted},
	}
	wfStatusOptions = []metamodel.Option{
		{Value: wfRunning, Label: "Läuft", Tone: metamodel.ToneInfo},
		{Value: wfWaiting, Label: "Wartet auf Eingabe", Short: "wartet", Tone: metamodel.ToneAttention},
		{Value: wfDone, Label: "Fertig", Tone: metamodel.ToneSuccess},
		{Value: wfFailed, Label: "Fehler", Tone: metamodel.ToneDanger},
	}
	// Eingangsweg eines Dokuments (wie es in den Eingang kam)
	receivedViaOptions = []metamodel.Option{
		{Value: viaScan, Label: "Aus dem Verzeichnis eingelesen"},
		{Value: viaUpload, Label: "Im Browser hochgeladen"},
		{Value: viaGenerated, Label: "Im System erzeugt (z. B. Auftragsschreiben)"},
	}
	lookupFileAccount = &metamodel.Lookup{Object: accountObject, ValueField: "number", LabelFields: []string{"name"},
		Columns: []string{"plan", "number", "name", "is_leaf"}}
	refObjects = []string{"Contract", "Building", "RentObject", "BusinessEntity", "SupplierInvoice", "JournalDraft", "JournalEntry", "BusinessPartner", "BankAccount", "ContractInvoice",
		"PurchaseQuote", "PurchaseOrder", "Process"}
)

// headFields: Kopf eines Dokuments – nach der Ablage fest.
var headFields = []string{"title", "doc_category", "doc_type", "file_account", "partner_id", "doc_date", "retention"}

func (m *Module) document() *crud.Entity {
	return &crud.Entity{
		Object: docObject, Title: "Dokumente", Icon: "icon-file", Table: "dms__document", Section: secDocs,
		Keys: []string{"id"}, Surrogate: true, NoCreate: true, Order: "company_code, created_at DESC", TitleField: "title",
		Filters: []string{"company_code", "property", "status", "file_account", "doc_category", "doc_type", "partner_id", "inbox", "received_via", "received_inbox", "wf_status", "ref_object", "ref_key",
			// seit 0.34.0: Bezug „Object|Schlüssel“ in einem Eintrag, Belegdatum von/bis (Sichten/Export)
			"ref", "date_from", "date_to",
			// seit 0.36.0: Änderungszeiger der Sichten – abgelegt ab, geändert (abgelegt, gelöscht, verworfen, weitergeleitet) ab
			"filed_since", "changed_since"},
		// Suche auch im erkannten Text (eigene Tabelle).
		Search: []string{"name", "title", "note", "file_name",
			"(SELECT t.text FROM dms__document_text t WHERE t.document_id = dms__document.id)",
			// seit 0.15.0: Texte der Bezüge und des Geschäftspartners (search.go)
			"(SELECT s.text FROM dms__document_search s WHERE s.document_id = dms__document.id)"},
		FilterExpr: map[string]func(v any) (string, []any){
			"ref_object": func(v any) (string, []any) {
				return "EXISTS (SELECT 1 FROM dms__document_ref r WHERE r.document_id = dms__document.id AND r.is_active = ? AND r.object = ?)", []any{true, crud.Str(v)}
			},
			"ref_key": func(v any) (string, []any) {
				return "EXISTS (SELECT 1 FROM dms__document_ref r WHERE r.document_id = dms__document.id AND r.is_active = ? AND r.object_key = ?)", []any{true, crud.Str(v)}
			},
			"ref": func(v any) (string, []any) {
				obj, key, _ := strings.Cut(crud.Str(v), "|")
				return "EXISTS (SELECT 1 FROM dms__document_ref r WHERE r.document_id = dms__document.id AND r.is_active = ? AND r.object = ? AND r.object_key = ?)",
					[]any{true, obj, key}
			},
			"date_from":   func(v any) (string, []any) { return "doc_date >= ?", []any{crud.Str(v)} },
			"date_to":     func(v any) (string, []any) { return "doc_date <= ?", []any{crud.Str(v)} },
			"filed_since": func(v any) (string, []any) { return "filed_at >= ?", []any{crud.Str(v)} },
			"changed_since": func(v any) (string, []any) {
				return "COALESCE(removed_at, filed_at, created_at) >= ?", []any{crud.Str(v)}
			},
		},
		Fields: []crud.Field{
			{Key: "id", Label: "ID", Type: tText, ReadOnly: true},
			{Key: "company_code", Label: "Buchungskreis", Short: "BuKr", Type: tText, Listable: true, ReadOnly: true, Lookup: lookupCC},
			{Key: "title", Label: "Titel", Type: tText, Listable: true},
			{Key: "doc_category", Label: "Dokumentkategorie", Short: "Kategorie", Type: tText, Listable: true, Ref: refCategory},
			{Key: "doc_type", Label: "Dokumentart", Short: "Art", Type: tText, Listable: true, Ref: refDocType},
			{Key: "file_account", Label: "Ablage", Type: tText, Listable: true, Lookup: lookupFileAccount},
			{Key: "property", Label: "Objekt", Help: "Aus den Bezügen", Short: "Objekt", Type: tText, Listable: true, ReadOnly: true, Lookup: lookupProperty},
			{Key: "partner_id", Label: "Geschäftspartner", Short: "Partner", Type: tText, Listable: true, Lookup: lookupPartner},
			{Key: "doc_date", Label: "Dokumentdatum", Type: tDate, Listable: true},
			{Key: "status", Label: "Status", Type: tSel, Listable: true, ReadOnly: true, Options: statusOptions},
			{Key: "name", Label: "Dokumentname", Help: "Ort im Archiv", Type: tText, Listable: true, ReadOnly: true},
			{Key: "note", Label: "Notiz", Type: tArea},
			{Key: "name_override", Label: "Dokumentname bestätigt", Help: "Ohne Endung; leer = nach Muster", Type: tText},
			{Key: "retention", Label: "Ablagefrist", Help: "Leer = aus Ablage bzw. Dokumentart", Short: "Frist", Type: tText, Ref: refRetention},
			{Key: "retain_until", Label: "Aufzubewahren bis", Help: "Leer = dauerhaft", Type: tDate, ReadOnly: true},
			{Key: "archive", Label: "Archiv", Type: tText, ReadOnly: true, Ref: refArchive},
			{Key: "location", Label: "Ort im Archiv", Type: tText, ReadOnly: true},
			{Key: "link", Label: "Fester Link", Type: tText, ReadOnly: true, Virtual: true},
			{Key: "filed_at", Label: "Abgelegt am", Type: tText, ReadOnly: true},
			{Key: "filed_by", Label: "Abgelegt von", Type: tText, ReadOnly: true, Lookup: crud.LookupUser},
			{Key: "wf_code", Label: "Workflow", Type: tText, ReadOnly: true, Ref: refWorkflow},
			{Key: "wf_step", Label: "Schritt", Type: tText, ReadOnly: true},
			{Key: "wf_status", Label: "Workflow-Status", Short: "Workflow", Type: tSel, Listable: true, ReadOnly: true, Options: wfStatusOptions},
			{Key: "wf_question", Label: "Offene Frage", Type: tText, ReadOnly: true, Virtual: true},
			{Key: "wf_log", Label: "Verlauf", Type: tArea, ReadOnly: true},
			{Key: "file_name", Label: "Datei (eingelesen)", Type: tText, ReadOnly: true},
			{Key: "content_type", Label: "Inhaltstyp", Short: "Typ", Type: tText, ReadOnly: true},
			{Key: "size", Label: "Größe (Bytes)", Type: tNum, ReadOnly: true},
			{Key: "sha256", Label: "Prüfsumme (SHA-256)", Type: tText, ReadOnly: true},
			{Key: "source_sha256", Label: "Prüfsumme der eingelesenen Datei", Help: "Vor der Aufbereitung", Type: tText, ReadOnly: true},
			{Key: "inbox", Label: "Eingangsverzeichnis", Short: "Eingang", Type: tText, ReadOnly: true,
				Lookup: &metamodel.Lookup{Object: inboxObject, ValueField: "code", LabelFields: []string{"name"}}},
			{Key: "inbox_file", Label: "Datei im Eingang", Type: tText, ReadOnly: true},
			{Key: "received_via", Label: "Eingangsweg", Short: "Weg", Type: tSel, ReadOnly: true, Options: receivedViaOptions},
			{Key: "received_inbox", Label: "Eingegangen über", Short: "Herkunft", Type: tText, ReadOnly: true,
				Lookup: &metamodel.Lookup{Object: inboxObject, ValueField: "code", LabelFields: []string{"name"}}},
			{Key: "created_at", Label: "Eingelesen am", Type: tText, ReadOnly: true},
			{Key: "created_by", Label: "Eingelesen von", Type: tText, ReadOnly: true, Lookup: crud.LookupUser},
			{Key: "removed_at", Label: "Gelöscht am", Type: tText, ReadOnly: true},
			{Key: "removed_by", Label: "Gelöscht von", Type: tText, ReadOnly: true, Lookup: crud.LookupUser},
			{Key: "forwarded_to", Label: "Weitergeleitet als", Type: tText, ReadOnly: true},
			// Eingaben der Aktionen
			{Key: "wf_search", Label: "Suchen", Help: "Lädt die Auswahl neu – auch eben Angelegtes", Type: tText, ActionOnly: true, Trigger: true},
			{Key: "wf_choice", Label: "Auswahl", Type: tSel, ActionOnly: true, Trigger: true},
			{Key: "wf_choices", Label: "Auswahl (mehrere)", Type: tSel, Multiple: true, ActionOnly: true}, // seit 0.40.0
			{Key: "wf_text", Label: "Eingabe", Type: tText, ActionOnly: true, Wide: true},                 // seit 0.16.3: z. B. Dokumentname
			{Key: "wf_date", Label: "Datum", Type: tDate, ActionOnly: true},
			{Key: "ai_choice", Label: "Was soll entstehen?", Type: tSel, ActionOnly: true, Required: true, Trigger: true},
			{Key: "contract_items", Label: "Positionen aus dem Vertrag übernehmen", Type: tBool, ActionOnly: true, Trigger: true},
			{Key: "ref_object", Label: "Bezug: Object", Type: tText, ActionOnly: true, Required: true, Lookup: lookupRefObject},
			{Key: "ref_key", Label: "Bezug: Schlüssel", Help: "Z. B. GS-2026-0009, ROBro1", Type: tText, ActionOnly: true, Required: true},
			{Key: "handover_inbox", Label: "Eingangsverzeichnis", Help: "Z. B. Scan statt Original-PDF", Type: tText, ActionOnly: true, Required: true,
				Lookup: &metamodel.Lookup{Object: inboxObject, ValueField: "code", LabelFields: []string{"name"}}},
			{Key: "keep_pages", Label: "Seiten", Help: "Diese Seiten bleiben im Dokument, die übrigen fallen weg, z. B. 1-12 oder 1-3,5. Zum Beispiel, wenn versehentlich weitere Belege mitgescannt wurden.", Type: tText, ActionOnly: true, Required: true},
			{Key: "forward_target", Label: "Weiterleitungsziel", Type: tText, ActionOnly: true, Required: true,
				Lookup: &metamodel.Lookup{Object: forwardObject, ValueField: "code", LabelFields: []string{"name"}}},
			{Key: "rename_name", Label: "Neuer Name", Help: "Leer = nach Muster aus Ablage, Bezügen und Kopf", Type: tText, ActionOnly: true, Wide: true},
			{Key: "rename_account", Label: "Neue Ablage", Help: "Leer = bleibt", Type: tText, ActionOnly: true, Lookup: lookupFileAccount},
			{Key: "redate_date", Label: "Richtiges Dokumentdatum", Help: "Datum, das auf dem Dokument steht (z. B. Bescheiddatum); Aufbewahrungsfrist, Titel und Name richten sich danach", Type: tDate, ActionOnly: true, Required: true},
			{Key: "redate_title", Label: "Neuer Titel", Help: "Leer = altes Datum im Titel durch das neue ersetzt, sonst bleibt der Titel", Type: tText, ActionOnly: true, Wide: true},
			{Key: "restart_workflow", Label: "Workflow", Help: "Leer = der des Eingangsverzeichnisses", Type: tText, ActionOnly: true, Ref: refWorkflow},
		},
		Sections: []metamodel.SectionDefinition{
			{Key: "kopf", Title: "Kopfdaten", Fields: []string{"title", "doc_category", "doc_type", "file_account", "property", "partner_id", "doc_date", "status", "name", "link",
				"received_via", "received_inbox", "inbox"}},
			// Der wartende Workflow-Schritt direkt im Dokument; nach dem Absenden der nächste.
			{Key: "schritt", Title: "Nächster Schritt", Action: "continue", Buttons: []string{"back", "startOver"}},
			{Key: "dokument", Title: "Dokument", Viewer: true},
			{Key: "ablauf", Title: "Ablauf", Relation: &metamodel.Relation{Object: docStepObject, ForeignKey: "document_id",
				Columns: []string{"step", "name", "kind", "status", "outcome", "value", "info"}}},
			{Key: "bezuege", Title: "Bezüge", Relation: &metamodel.Relation{Object: refObject, ForeignKey: "document_id",
				Columns: []string{"object", "object_key", "doc_ref_id", "is_active"}}},
			{Key: "workflow", Title: "Workflow", Collapsed: true, Fields: []string{"wf_code", "wf_step", "wf_status", "wf_question", "wf_log"}},
			{Key: "ablage", Title: "Ablage", Collapsed: true, Fields: []string{"company_code", "retention", "retain_until", "archive", "location", "filed_at", "filed_by", "note", "name_override"}},
			{Key: "datei", Title: "Datei", Collapsed: true, Fields: []string{"id", "file_name", "content_type", "size", "sha256", "source_sha256", "inbox_file",
				"created_at", "created_by", "removed_at", "removed_by", "forwarded_to"}},
			{Key: "text", Title: "Erkannter Text", Collapsed: true, Relation: &metamodel.Relation{Object: textObject, ForeignKey: "document_id",
				Columns: []string{"text"}}},
		},
		Access:    &crud.Access{Records: true, CompanyCode: "company_code"},
		Validate:  m.checkDocument,
		Decorate:  m.decorateDocument,
		FormState: m.documentFormState,
		AfterUpdate: func(ctx context.Context, rec crud.Record) error {
			m.refreshSearch(ctx, crud.Str(rec["id"])) // Partner geändert
			return nil
		},
		Actions: []crud.Action{
			{ActionConfig: metamodel.ActionConfig{Name: "continue", Label: "Weiter …", Record: true, FormState: true,
				Fields: []string{"wf_search", "wf_choice", "wf_choices", "wf_text", "wf_date"}}, Handle: m.continueAction},
			{ActionConfig: metamodel.ActionConfig{Name: "prepare", Label: "Vom Agenten vorbereiten", Icon: "icon-message-circle", Record: true, Bulk: true, Requires: []string{agentObject}}, Handle: m.prepareAction},
			{ActionConfig: metamodel.ActionConfig{Name: "back", Label: "Zurück", Record: true}, Handle: m.backAction},
			{ActionConfig: metamodel.ActionConfig{Name: "startOver", Label: "Von vorn", Record: true}, Handle: m.startOverAction},
			{ActionConfig: metamodel.ActionConfig{Name: "aiCreateLater", Label: "Objekt mit KI anlegen …", Record: true, FormState: true,
				Fields: []string{"ai_choice", "contract_items"}}, Handle: m.aiCreateLaterAction},
			{ActionConfig: metamodel.ActionConfig{Name: "file", Label: "Ablegen", Record: true,
				Confirm: "Dokument im Archiv ablegen? Danach ist die Datei nur lesbar und der Kopf fest."}, Handle: m.fileAction},
			{ActionConfig: metamodel.ActionConfig{Name: "addRef", Label: "Bezug hinzufügen …", Record: true,
				Fields: []string{"ref_object", "ref_key"}}, Handle: m.addRefAction},
			{ActionConfig: metamodel.ActionConfig{Name: "recognize", Label: "Text erkennen", Record: true,
				Confirm: "Text des Dokuments erkennen (pdftotext, sonst Texterkennung)?"}, Handle: m.recognizeAction},
			{ActionConfig: metamodel.ActionConfig{Name: "keepPages", Label: "Seiten behalten …", Record: true, Fields: []string{"keep_pages"},
				Confirm: "Nur diese Seiten behalten? Die übrigen Seiten fallen aus der Datei; das Original bleibt bis zur Ablage aufgehoben."}, Handle: m.keepPagesAction},
			{ActionConfig: metamodel.ActionConfig{Name: "handover", Label: "An Eingang übergeben …", Record: true,
				Fields: []string{"handover_inbox"}}, Handle: m.handoverAction},
			{ActionConfig: metamodel.ActionConfig{Name: "restart", Label: "Workflow neu starten …", Record: true,
				Fields: []string{"restart_workflow"}}, Handle: m.restartAction},
			{ActionConfig: metamodel.ActionConfig{Name: "discard", Label: "Endgültig verwerfen", Record: true,
				Confirm: "Dokument endgültig verwerfen? Die Datei im Eingang wird gelöscht; erneut eingelesen gilt sie als verworfen."}, Handle: m.discardAction},
			{ActionConfig: metamodel.ActionConfig{Name: "forward", Label: "Weiterleiten …", Record: true, Fields: []string{"forward_target"},
				Confirm: "Dokument weiterleiten? Die Datei zieht in das Weiterleitungsziel um; das Dokument bleibt als „weitergeleitet“ nachvollziehbar."}, Handle: m.forwardAction},
			{ActionConfig: metamodel.ActionConfig{Name: "handOut", Label: "Herausgeben …", Record: true, Fields: []string{"forward_target"},
				Confirm: "Dokument gehört nicht ins Archiv? Die Datei zieht aus dem Archiv in das Weiterleitungsziel, die Bezüge entfallen; das Dokument bleibt als „weitergeleitet“ nachvollziehbar."},
				Handle: m.handOutAction},
			{ActionConfig: metamodel.ActionConfig{Name: "redate", Label: "Dokumentdatum berichtigen …", Record: true, Fields: []string{"redate_date", "redate_title"}},
				Handle: m.redateAction},
			{ActionConfig: metamodel.ActionConfig{Name: "reopen", Label: "Wieder aufnehmen", Record: true,
				Confirm: "Verworfenes Dokument wieder aufnehmen? Dieselbe Datei muss wieder in einem Eingang liegen; der Workflow beginnt von vorn."}, Handle: m.reopenAction},
			{ActionConfig: metamodel.ActionConfig{Name: "relocate", Label: "Ablageort korrigieren", Record: true,
				Confirm: "Dokument im Archiv in das Verzeichnis verschieben, das Ablage und Bezüge heute ergeben? Name und Inhalt bleiben."}, Handle: m.relocateAction},
			{ActionConfig: metamodel.ActionConfig{Name: "rename", Label: "Neu benennen …", Record: true, Fields: []string{"rename_account", "rename_name"}},
				Handle: m.renameAction},
			{ActionConfig: metamodel.ActionConfig{Name: "remove", Label: "Nach Fristablauf löschen", Record: true,
				Confirm: "Dokument endgültig aus dem Archiv löschen? Nur nach Ablauf der Ablagefrist möglich."}, Handle: m.removeAction},
		},
		Routes: map[string]module.HandlerFunc{metamodel.ContentAction: m.contentAction, "store": m.storeAction, "storeAccount": m.storeAccountAction, "fileAccounts": m.fileAccountsAction, "transfer": m.transferAction,
			"text": m.textAction, "readText": m.readTextAction, "guide": m.guideAction},
	}
}

// lookupRefObject: Auswahl der Bezugs-Objects aus den kaufmännischen Objekten der
// Dokumentkategorien (seit 0.23.0); erlaubt sind sie und die Grundliste refObjects.
var lookupRefObject = &metamodel.Lookup{Object: docTypeObjObject, ValueField: "object", LabelFields: []string{"label"}}

// checkRefObject: Object eines Bezugs – aus der Grundliste refObjects oder ein aktives
// kaufmännisches Object einer Dokumentkategorie (Katalog, z. B. ContractPlan).
func (m *Module) checkRefObject(ctx context.Context, object string) error {
	if contains(refObjects, object) {
		return nil
	}
	res, err := m.db.Query(ctx, `SELECT DISTINCT object FROM dms__category_object WHERE is_active = ? ORDER BY object`, true)
	if err != nil {
		return err
	}
	allowed := append([]string{}, refObjects...)
	for _, r := range res.Rows {
		if o := crud.Str(r[0]); o == object {
			return nil
		} else if !contains(allowed, o) {
			allowed = append(allowed, o)
		}
	}
	return crud.Invalid("Bezug: Object %q nicht vorgesehen (%s; weitere unter Dokumentkategorien → Kaufmännische Objekte)", object, strings.Join(allowed, ", "))
}

func (m *Module) checkDocument(ctx context.Context, rec, old crud.Record) error {
	if old != nil && crud.Str(old["status"]) != stInbox {
		for _, k := range headFields {
			if crud.Str(rec[k]) != crud.Str(old[k]) {
				return crud.Invalid("Dokument ist %s – Kopfdaten sind fest (nur Notiz und Bezüge änderbar)",
					strings.ToLower(optionLabel(statusOptions, crud.Str(old["status"]))))
			}
		}
		return nil
	}
	rec["file_account"] = nilIfEmpty(strings.TrimSpace(crud.Str(rec["file_account"])))
	if a := crud.Str(rec["file_account"]); a != "" {
		cfg, err := m.companyConfig(ctx, crud.Str(rec["company_code"]))
		if err != nil {
			return err
		}
		if _, err := m.accountPath(ctx, cfg.Plan, a); err != nil {
			return err
		}
	}
	rec["partner_id"] = nilIfEmpty(strings.TrimSpace(crud.Str(rec["partner_id"])))
	rec["name_override"] = nilIfEmpty(strings.TrimSpace(crud.Str(rec["name_override"])))
	if n := crud.Str(rec["name_override"]); n != "" && (old == nil || n != crud.Str(old["name_override"])) {
		d := &docRow{ID: crud.Str(rec["id"]), CC: crud.Str(rec["company_code"]), FileName: crud.Str(rec["file_name"]), Account: crud.Str(rec["file_account"])}
		v, err := m.checkName(ctx, d, n)
		if err != nil {
			return err
		}
		rec["name_override"] = v
	}
	return m.checkCategory(ctx, rec)
}

// checkCategory: Dokumentart passt zur Kategorie; ohne Kategorie die der Dokumentart.
func (m *Module) checkCategory(ctx context.Context, rec crud.Record) error {
	dt := crud.Str(rec["doc_type"])
	if dt == "" {
		return nil
	}
	res, err := m.db.Query(ctx, `SELECT category FROM dms__doc_type WHERE code = ?`, dt)
	if err != nil || len(res.Rows) == 0 {
		return err
	}
	cat := crud.Str(res.Rows[0][0])
	switch c := crud.Str(rec["doc_category"]); {
	case c == "":
		rec["doc_category"] = nilIfEmpty(cat)
	case cat != "" && c != cat:
		return crud.Invalid("Dokumentart %s gehört zur Kategorie %s, nicht zu %s", dt, cat, c)
	}
	return nil
}

func optionLabel(opts []metamodel.Option, v string) string {
	for _, o := range opts {
		if o.Value == v {
			return o.Label
		}
	}
	return v
}

func (m *Module) decorateDocument(ctx context.Context, rec crud.Record) error {
	rec["link"] = fileLink(crud.Str(rec["id"]))
	if crud.Str(rec["wf_status"]) == wfWaiting {
		if st, err := m.loadStep(ctx, crud.Str(rec["wf_code"]), crud.Str(rec["wf_step"])); err == nil {
			if d, err := m.loadDoc(ctx, crud.Str(rec["id"])); err == nil {
				rec["wf_question"] = m.stepTitle(ctx, d, st)
			}
		}
	} else {
		rec["_hidden_sections"] = []any{"schritt"} // kein wartender Schritt
	}
	hidden, _ := rec["_hidden_actions"].([]any)
	for _, a := range unavailableActions(crud.Str(rec["status"]), crud.Str(rec["wf_status"]), dateOf(rec["retain_until"]), time.Now().Format(time.DateOnly)) {
		hidden = append(hidden, a)
	}
	rec["_hidden_actions"] = hidden
	return nil
}

// unavailableActions: Aktionen, die im Zustand des Dokuments nicht möglich sind
// (in Listen und Detailansicht ausgeblendet; die Aktionen prüfen selbst noch einmal).
//
//	Eingang:   Weiter/Zurück nur bei wartendem Schritt; nicht Löschen nach Fristablauf, Wieder aufnehmen
//	abgelegt:  Bezug, Text erkennen, Objekt mit KI anlegen, Ablageort korrigieren, Herausgeben, Datum berichtigen; Löschen erst nach Ablauf der Frist
//	verworfen, weitergeleitet: nur Wieder aufnehmen
func unavailableActions(status, wfStatus, retainUntil, today string) []any {
	inbox := []string{"prepare", "continue", "back", "startOver", "file", "keepPages", "handover", "restart", "discard", "forward"}
	var out []any
	add := func(names ...string) {
		for _, n := range names {
			out = append(out, n)
		}
	}
	switch status {
	case stInbox:
		add("remove", "reopen", "relocate", "rename", "handOut", "redate")
		if wfStatus != wfWaiting {
			add("prepare", "continue", "back")
		}
	case stFiled:
		add(inbox...)
		add("reopen")
		if retainUntil == "" || retainUntil >= today {
			add("remove")
		}
	case stDiscarded, stForwarded:
		add(inbox...)
		add("remove", "addRef", "recognize", "aiCreateLater", "relocate", "rename", "handOut", "redate")
	default:
		add(inbox...)
		add("remove", "reopen", "addRef", "recognize", "aiCreateLater", "relocate", "rename", "handOut", "redate")
	}
	return out
}

// fileLink: fester Link des Dokuments.
func fileLink(id string) string { return "/file/" + docObject + "/" + url.PathEscape(id) }

// --- Dokument lesen ------------------------------------------------------------------

// docRow ist ein Dokument für die Verarbeitung.
type docRow struct {
	ID, CC, Name, Title, DocType, Account, Partner, DocDate, Retention, Archive, Location string
	FileName, ContentType, SHA, Status, Inbox, InboxFile, WfCode, WfStep, WfStatus, WfLog string
	NameOverride, Category                                                                string
	Size                                                                                  int64
}

const docCols = `id, company_code, name, title, doc_type, file_account, partner_id, doc_date, retention, archive, location,
	file_name, content_type, sha256, status, inbox, inbox_file, wf_code, wf_step, wf_status, wf_log, size, name_override, doc_category`

func scanDoc(r []any) *docRow {
	s := func(i int) string { return crud.Str(r[i]) }
	return &docRow{ID: s(0), CC: s(1), Name: s(2), Title: s(3), DocType: s(4), Account: s(5), Partner: s(6), DocDate: dateOf(r[7]),
		Retention: s(8), Archive: s(9), Location: s(10), FileName: s(11), ContentType: s(12), SHA: s(13), Status: s(14), Inbox: s(15),
		InboxFile: s(16), WfCode: s(17), WfStep: s(18), WfStatus: s(19), WfLog: s(20), Size: toInt(r[21]), NameOverride: s(22), Category: s(23)}
}

// loadDoc liest ein Dokument ohne Rechteprüfung (die prüft der Aufrufer).
func (m *Module) loadDoc(ctx context.Context, id string) (*docRow, error) {
	res, err := m.db.Query(ctx, `SELECT `+docCols+` FROM dms__document WHERE id = ?`, id)
	if err != nil {
		return nil, err
	}
	if len(res.Rows) == 0 {
		return nil, fmt.Errorf("%w: Dokument %s", sdk.ErrNotFound, id)
	}
	return scanDoc(res.Rows[0]), nil
}

// readableDoc: Dokument über die Entity (Leserecht im Buchungskreis) – id oder Dokumentname.
func (m *Module) readableDoc(ctx context.Context, idOrName string) (*docRow, error) {
	e := m.set.Entity(docObject)
	id := idOrName
	if _, err := e.Get(ctx, map[string]any{"id": id}); err != nil {
		if !errors.Is(err, sdk.ErrNotFound) {
			return nil, err
		}
		res, qerr := m.db.Query(ctx, `SELECT id FROM dms__document WHERE name = ?`, idOrName)
		if qerr != nil {
			return nil, qerr
		}
		if len(res.Rows) != 1 {
			return nil, err
		}
		id = crud.Str(res.Rows[0][0])
		if _, err := e.Get(ctx, map[string]any{"id": id}); err != nil {
			return nil, err
		}
	}
	return m.loadDoc(ctx, id)
}

// writableDoc: Dokument mit Recht action im Buchungskreis.
func (m *Module) writableDoc(ctx context.Context, payload any, action string) (*docRow, error) {
	var in struct {
		ID string `json:"id"`
	}
	if err := sdk.Decode(payload, &in); err != nil {
		return nil, err
	}
	d, err := m.readableDoc(ctx, in.ID)
	if err != nil {
		return nil, err
	}
	if err := requireWrite(ctx, docObject, action, d.CC); err != nil {
		return nil, err
	}
	return d, nil
}

// content: Inhalt aus dem Eingangsverzeichnis bzw. dem Archiv.
func (m *Module) content(ctx context.Context, d *docRow) ([]byte, error) {
	switch d.Status {
	case stInbox:
		b, err := os.ReadFile(d.InboxFile)
		if err != nil {
			return nil, crud.Invalid("Datei im Eingang nicht lesbar (%s): %v", d.InboxFile, err)
		}
		return b, nil
	case stFiled:
		a, err := m.archiveByCode(ctx, d.Archive)
		if err != nil {
			return nil, err
		}
		return a.Load(d.Location)
	}
	return nil, crud.Invalid("Dokument %s ist gelöscht", d.ID)
}

func (m *Module) contentAction(ctx context.Context, req sdk.Request) (sdk.Response, error) {
	var in struct {
		ID string `json:"id"`
	}
	if err := sdk.Decode(req.Payload, &in); err != nil {
		return sdk.Response{}, err
	}
	d, err := m.readableDoc(ctx, in.ID)
	if err != nil {
		return sdk.Response{}, err
	}
	b, err := m.content(ctx, d)
	if err != nil {
		return sdk.Response{}, err
	}
	name := d.Name
	if name == "" {
		name = d.FileName
	}
	return sdk.Response{Payload: metamodel.Content{Content: base64.StdEncoding.EncodeToString(b), ContentType: d.ContentType, FileName: name}}, nil
}

// textAction (seit 0.45.0): DmsDocument.text {id} – der erkannte Text eines
// Dokuments (Text-Ebene bzw. Texterkennung), z. B. für den Bankimport eines
// Kontoauszugs als PDF. Ohne erkannten Text leer.
func (m *Module) textAction(ctx context.Context, req sdk.Request) (sdk.Response, error) {
	var in struct {
		ID string `json:"id"`
	}
	if err := sdk.Decode(req.Payload, &in); err != nil {
		return sdk.Response{}, err
	}
	d, err := m.readableDoc(ctx, in.ID)
	if err != nil {
		return sdk.Response{}, err
	}
	return sdk.Response{Payload: map[string]any{"id": d.ID, "name": d.Name, "doc_date": d.DocDate,
		"text": m.text(ctx, `SELECT text FROM dms__document_text WHERE document_id = ?`, d.ID)}}, nil
}

// --- Einlesen --------------------------------------------------------------------------

// ingestRequest: neue Datei im Eingangsverzeichnis.
type ingestRequest struct {
	CC, Inbox, FileName, ContentType, Path string
	Via                                    string // Eingangsweg: viaScan, viaUpload
	Content                                []byte
}

// ingest legt das Dokument im Eingang an (Status INBOX), übernimmt die
// Vorgaben des Eingangsverzeichnisses und startet dessen Workflow. Ist der
// Inhalt schon bekannt (Prüfsumme), liefert es das vorhandene Dokument.
func (m *Module) ingest(ctx context.Context, r ingestRequest) (id string, duplicate bool, err error) {
	sum := sha256.Sum256(r.Content)
	sha := hex.EncodeToString(sum[:])
	res, err := m.db.Query(ctx, `SELECT id FROM dms__document WHERE company_code = ? AND (sha256 = ? OR source_sha256 = ?) AND status <> ?`,
		r.CC, sha, sha, stRemoved)
	if err != nil {
		return "", false, err
	}
	if len(res.Rows) > 0 {
		return crud.Str(res.Rows[0][0]), true, nil
	}
	ib, err := m.loadInbox(ctx, r.CC, r.Inbox)
	if err != nil {
		return "", false, err
	}
	id = crud.NewID()
	call := sdk.CallFromContext(ctx)
	if _, err := m.db.Exec(ctx, `INSERT INTO dms__document (id, company_code, file_name, content_type, size, sha256, source_sha256, status, inbox, inbox_file,
		received_via, received_inbox, wf_code, created_at, created_by) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`, id, r.CC, r.FileName,
		orDefault(r.ContentType, "application/octet-stream"), len(r.Content), sha, sha, stInbox, r.Inbox, r.Path, nilIfEmpty(r.Via), r.Inbox, nilIfEmpty(map[bool]string{false: ib.Workflow}[ib.Discard]), now(), nilIfEmpty(call.UserID)); err != nil {
		return "", false, err
	}
	if err := m.applyInboxParams(ctx, id, ib); err != nil {
		return "", false, err
	}
	if ib.Discard {
		m.appendLog(ctx, id, "Zum Verwerfen vorgemerkt – endgültig verwerfen oder an einen anderen Eingang übergeben")
	} else if ib.Workflow != "" {
		if err := m.startWorkflow(ctx, id, ib.Workflow); err != nil {
			m.log.WarnContext(ctx, "Workflow nicht gestartet", "document", id, "err", err.Error())
		}
	}
	return id, false, nil
}

// --- Ablegen -----------------------------------------------------------------------------

func (m *Module) fileAction(ctx context.Context, req sdk.Request) (sdk.Response, error) {
	d, err := m.writableDoc(ctx, req.Payload, "file")
	if err != nil {
		return sdk.Response{}, err
	}
	name, warnings, err := m.fileDocument(ctx, d.ID)
	if err != nil {
		return sdk.Response{}, err
	}
	// seit 0.30.1: von Hand abgelegt – ein wartender Workflow ist damit zu Ende
	if d.WfStatus == wfWaiting || d.WfStatus == wfRunning || d.WfStatus == wfFailed {
		if err := m.setWorkflow(ctx, d.ID, "", wfDone); err != nil {
			return sdk.Response{}, err
		}
		m.appendLog(ctx, d.ID, "Von Hand abgelegt – Workflow beendet")
	}
	msg := "Abgelegt: " + name
	if len(warnings) > 0 {
		msg += " – " + strings.Join(warnings, "; ")
	}
	return sdk.Response{Payload: map[string]any{"name": name, "message": msg}}, nil
}

// fileDocument legt ein Dokument im Archiv ab: Ablage (unterste Ebene,
// aktiv im Buchungskreis), Dokumentart und -datum sind Pflicht. Liefert den
// Dokumentnamen und Hinweise (z. B. Verweise, die nicht angelegt werden konnten).
func (m *Module) fileDocument(ctx context.Context, id string) (string, []string, error) {
	return m.fileDocumentWith(ctx, id, nil)
}

// fileDocumentWith: wie fileDocument; content statt der Datei im Eingang (erzeugte Dokumente).
func (m *Module) fileDocumentWith(ctx context.Context, id string, content []byte) (string, []string, error) {
	d, err := m.loadDoc(ctx, id)
	if err != nil {
		return "", nil, err
	}
	if d.Status != stInbox {
		return "", nil, crud.Invalid("Dokument ist schon abgelegt bzw. gelöscht (%s)", d.Status)
	}
	var missing []string
	for _, f := range [][2]string{{d.Account, "Ablage"}, {d.DocType, "Dokumentart"}, {d.DocDate, "Dokumentdatum"}} {
		if f[0] == "" {
			missing = append(missing, f[1])
		}
	}
	if len(missing) > 0 {
		return "", nil, crud.Invalid("Zum Ablegen fehlt: %s", strings.Join(missing, ", "))
	}
	cfg, err := m.companyConfig(ctx, d.CC)
	if err != nil {
		return "", nil, err
	}
	acc, err := m.companyAccount(ctx, cfg, d.Account)
	if err != nil {
		return "", nil, err
	}
	dt, err := m.docTypeOf(ctx, d.DocType)
	if err != nil {
		return "", nil, err
	}
	retention := firstOf(d.Retention, acc.Retention, dt.Retention)
	until, err := m.retainUntil(ctx, retention, d.DocDate)
	if err != nil {
		return "", nil, err
	}
	if content == nil {
		if content, err = m.content(ctx, d); err != nil {
			return "", nil, err
		}
	}
	refs, err := m.activeRefs(ctx, d.ID)
	if err != nil {
		return "", nil, err
	}
	partner := m.partnerFilePart(ctx, d.Partner)
	account, err := m.nameAccount(ctx, cfg, d.Account)
	if err != nil {
		return "", nil, err
	}
	parts := nameParts{"account": account, "company": firstOf(cfg.ShortName, cfg.CC), "date": strings.ReplaceAll(d.DocDate, "-", ""),
		"year": d.DocDate[:4], "doctype": dt.Short, "doctype_name": dt.Name, "partner": partner, "title": d.Title,
		"category": m.categoryOf(ctx, d)}
	parts["property"] = m.propertyPart(ctx, cfg, d)
	var refKeys []string
	for _, r := range refs {
		refKeys = append(refKeys, r.Object+" "+r.Key)
	}
	if len(refs) > 0 {
		parts["object"] = m.objectPart(ctx, d.CC, refs[0])
	}
	if parts["object"] == parts["property"] {
		delete(parts, "object") // Bezug ist das Objekt selbst: nicht doppelt
	}
	base := buildName(cfg.Pattern, parts)
	if d.NameOverride != "" {
		base = d.NameOverride // im Workflow bestätigt
	}
	a, err := m.archiveByCode(ctx, acc.Archive)
	if err != nil {
		return "", nil, err
	}
	path := acc.Path
	if lvl := m.objectLevel(ctx, cfg, d); lvl != nil {
		path = append(append([]Level{}, acc.Path...), *lvl) // Objekt-Ebene unter der Ablage
	}
	title := firstOf(d.Title, dt.Name+" "+d.DocDate)
	call := sdk.CallFromContext(ctx)
	// Nie zwei Dokumente mit gleichem Namen: belegt die Datenbank oder das Archiv
	// (gleichzeitiges Ablegen, anderer Buchungskreis im selben Archiv) den Namen,
	// gilt der nächste freie (_2, _3 …).
	var name string
	tried := map[string]bool{}
	for attempt := 0; ; attempt++ {
		if name, err = m.uniqueName(ctx, d.CC, base, extOf(d.FileName), tried); err != nil {
			return "", nil, err
		}
		tried[name] = true
		loc, err := a.Store(StoreRequest{Content: content, Name: name, FileAccount: d.Account, Path: path, References: refKeys,
			DocDate: d.DocDate, RetainUntil: until, DocType: d.DocType, Partner: d.Partner})
		if err != nil {
			if errors.Is(err, errNameTaken) && attempt < 20 {
				continue
			}
			return "", nil, err
		}
		_, err = m.db.Exec(ctx, `UPDATE dms__document SET name = ?, title = ?, archive = ?, location = ?, status = ?, retention = ?, retain_until = ?,
			filed_at = ?, filed_by = ?, inbox_file = NULL WHERE id = ? AND status = ?`, name, title, acc.Archive, loc, stFiled, nilIfEmpty(retention),
			nilIfEmpty(until), now(), nilIfEmpty(call.UserID), d.ID, stInbox)
		if err == nil {
			break
		}
		if rerr := a.Remove(loc); rerr != nil {
			m.log.ErrorContext(ctx, "Archiv: Datei nach Fehler nicht entfernt", "location", loc, "err", rerr.Error())
		}
		if !strings.Contains(strings.ToLower(err.Error()), "unique") || attempt >= 20 {
			return "", nil, err
		}
	}
	var warnings []string
	if d.InboxFile != "" {
		dropOriginal(d)
		if err := os.Remove(d.InboxFile); err != nil && !errors.Is(err, os.ErrNotExist) {
			warnings = append(warnings, "Datei im Eingang nicht entfernt: "+err.Error())
		}
	}
	d.Name, d.Title, d.Status = name, title, stFiled
	for _, r := range refs {
		if err := m.attachRef(ctx, d, dt, r); err != nil {
			warnings = append(warnings, fmt.Sprintf("Verweis an %s %s nicht angelegt: %v", r.Object, r.Key, err))
		}
	}
	m.refreshSearch(ctx, d.ID)
	return name, warnings, nil
}

func firstOf(vals ...string) string {
	for _, v := range vals {
		if strings.TrimSpace(v) != "" {
			return v
		}
	}
	return ""
}

// uniqueName: Dokumentname im Buchungskreis; vorhanden → _2, _3 …
func (m *Module) uniqueName(ctx context.Context, cc, base, ext string, skip map[string]bool) (string, error) {
	if base == "" {
		return "", crud.Invalid("Dokumentname ist leer – Muster des Dateinamens prüfen")
	}
	for i := 1; i < 1000; i++ {
		name := base + ext
		if i > 1 {
			name = fmt.Sprintf("%s_%d%s", base, i, ext)
		}
		if skip[name] {
			continue
		}
		res, err := m.db.Query(ctx, `SELECT 1 FROM dms__document WHERE company_code = ? AND name = ?`, cc, name)
		if err != nil {
			return "", err
		}
		if len(res.Rows) == 0 {
			return name, nil
		}
	}
	return "", crud.Invalid("Kein freier Dokumentname für %s", base)
}

// docTypeInfo ist eine Dokumentart.
type docTypeInfo struct{ Code, Name, Retention, RefKind, Short string }

func (m *Module) docTypeOf(ctx context.Context, code string) (*docTypeInfo, error) {
	res, err := m.db.Query(ctx, `SELECT name, retention, ref_kind, short FROM dms__doc_type WHERE code = ? AND is_active = ?`, code, true)
	if err != nil {
		return nil, err
	}
	if len(res.Rows) == 0 {
		return nil, crud.Invalid("Dokumentart %s gibt es nicht", code)
	}
	r := res.Rows[0]
	return &docTypeInfo{Code: code, Name: crud.Str(r[0]), Retention: crud.Str(r[1]), RefKind: crud.Str(r[2]), Short: firstOf(crud.Str(r[3]), code)}, nil
}

// retainUntil: Ende der Ablagefrist (leer = dauerhaft bzw. ohne Frist).
func (m *Module) retainUntil(ctx context.Context, code, docDate string) (string, error) {
	if code == "" {
		return "", nil
	}
	res, err := m.db.Query(ctx, `SELECT years, months, start FROM dms__retention WHERE code = ?`, code)
	if err != nil {
		return "", err
	}
	if len(res.Rows) == 0 {
		return "", crud.Invalid("Ablagefrist %s gibt es nicht", code)
	}
	r := res.Rows[0]
	return retentionEnd(crud.Str(r[2]), int(toInt(r[0])), int(toInt(r[1])), docDate)
}

// retentionEnd: Fristende ab Dokumentdatum bzw. ab Ende des Kalenderjahres.
func retentionEnd(start string, years, months int, docDate string) (string, error) {
	if start == "FOREVER" {
		return "", nil
	}
	d, err := time.Parse(time.DateOnly, docDate)
	if err != nil {
		return "", crud.Invalid("Dokumentdatum %q ungültig", docDate)
	}
	if start == "END_OF_YEAR" {
		d = time.Date(d.Year(), 12, 31, 0, 0, 0, 0, time.UTC)
	}
	return d.AddDate(years, months, 0).Format(time.DateOnly), nil
}

// partnerName: Suchbegriff bzw. Name des Partners (leer, wenn unbekannt).
func (m *Module) partnerName(ctx context.Context, id string) string {
	if id == "" {
		return ""
	}
	resp, err := m.services.Call(ctx, "BusinessPartner", "get", map[string]any{"id": id})
	if err != nil {
		return id
	}
	var bp struct {
		Abbreviation string `json:"abbreviation"`
		SearchTerm   string `json:"search_term"`
		Name1        string `json:"name1"`
	}
	if sdk.Decode(resp.Payload, &bp) != nil {
		return id
	}
	return firstOf(bp.Abbreviation, bp.SearchTerm, bp.Name1, id)
}

// partnerFilePart: Partner im Dateinamen – Kürzel, sonst Name in CamelCase (StadtMusterstadt).
func (m *Module) partnerFilePart(ctx context.Context, id string) string {
	if id == "" {
		return ""
	}
	resp, err := m.services.Call(ctx, "BusinessPartner", "get", map[string]any{"id": id})
	if err != nil {
		return id
	}
	var bp struct {
		Abbreviation string `json:"abbreviation"`
		Name1        string `json:"name1"`
	}
	if sdk.Decode(resp.Payload, &bp) != nil {
		return id
	}
	return firstOf(bp.Abbreviation, camelName(bp.Name1), id)
}

// --- Löschen nach Fristablauf ----------------------------------------------------------

func (m *Module) removeAction(ctx context.Context, req sdk.Request) (sdk.Response, error) {
	d, err := m.writableDoc(ctx, req.Payload, "remove")
	if err != nil {
		return sdk.Response{}, err
	}
	if d.Status != stFiled {
		return sdk.Response{}, crud.Invalid("Nur abgelegte Dokumente lassen sich nach Fristablauf löschen")
	}
	res, err := m.db.Query(ctx, `SELECT retain_until FROM dms__document WHERE id = ?`, d.ID)
	if err != nil {
		return sdk.Response{}, err
	}
	until := dateOf(res.Rows[0][0])
	if until == "" {
		return sdk.Response{}, crud.Invalid("Dokument %s ist dauerhaft aufzubewahren", d.Name)
	}
	if until >= today() {
		return sdk.Response{}, crud.Invalid("Dokument %s ist bis %s aufzubewahren", d.Name, until)
	}
	if err := m.removeFiled(ctx, d); err != nil {
		return sdk.Response{}, err
	}
	return sdk.Response{Payload: map[string]any{"message": "Gelöscht: " + d.Name}}, nil
}

// removeFiled: Datei aus dem Archiv, Dokument „gelöscht“, Verweise weg (Frist prüft der Aufrufer).
func (m *Module) removeFiled(ctx context.Context, d *docRow) error {
	a, err := m.archiveByCode(ctx, d.Archive)
	if err != nil {
		return err
	}
	if err := a.Remove(d.Location); err != nil {
		return err
	}
	call := sdk.CallFromContext(ctx)
	if _, err := m.db.Exec(ctx, `UPDATE dms__document SET status = ?, removed_at = ?, removed_by = ? WHERE id = ?`,
		stRemoved, now(), nilIfEmpty(call.UserID), d.ID); err != nil {
		return err
	}
	refs, err := m.activeRefs(ctx, d.ID)
	if err != nil {
		return err
	}
	for _, r := range refs {
		m.detachRef(ctx, r)
	}
	return nil
}

// --- Bezüge ------------------------------------------------------------------------------

const textObject = "DmsDocumentText"

func (m *Module) documentText() *crud.Entity {
	return &crud.Entity{
		Object: textObject, Title: "Erkannter Text", Icon: "icon-file-text", Table: "dms__document_text", Section: secDocs,
		Keys: []string{"document_id"}, ReadOnly: true, Filters: []string{"document_id"},
		Fields: []crud.Field{
			{Key: "document_id", Label: "Dokument", Type: tText, Listable: true},
			{Key: "text", Label: "Text", Type: tArea, Listable: true},
		},
		Access: &crud.Access{Object: docObject},
	}
}

func (m *Module) documentRef() *crud.Entity {
	return &crud.Entity{
		Object: refObject, Title: "Bezüge", Icon: "icon-link", Table: "dms__document_ref", Section: secDocs,
		Keys: []string{"document_id", "line_no"}, Order: "document_id, line_no", StatusField: "is_active",
		Filters: []string{"document_id", "object", "object_key"},
		Fields: []crud.Field{
			{Key: "document_id", Label: "Dokument", Type: tText, Required: true, Listable: true, Immutable: true,
				Lookup: &metamodel.Lookup{Object: docObject, ValueField: "id", LabelFields: []string{"title"}}},
			{Key: "line_no", Label: "Nr.", Type: tNum, ReadOnly: true},
			{Key: "company_code", Label: "Buchungskreis", Short: "BuKr", Type: tText, ReadOnly: true},
			{Key: "object", Label: "Object", Type: tText, Required: true, Listable: true, Immutable: true, Lookup: lookupRefObject},
			{Key: "object_key", Label: "Schlüssel", Type: tText, Required: true, Listable: true, Immutable: true},
			{Key: "doc_ref_id", Label: "Verweis", Help: "Plugin document", Type: tText, ReadOnly: true},
			{Key: "is_active", Label: "Aktiv", Type: tBool, Listable: true, ReadOnly: true},
		},
		Access:      &crud.Access{Object: docObject, Records: true, CompanyCode: "company_code"},
		Validate:    m.checkRef,
		AfterCreate: m.afterRefCreate,
		OnEnd: func(ctx context.Context, _ string, rec crud.Record) (map[string]any, error) {
			m.detachRef(ctx, refRow{DocID: crud.Str(rec["document_id"]), Line: toInt(rec["line_no"]), Object: crud.Str(rec["object"]),
				Key: crud.Str(rec["object_key"]), DocRefID: crud.Str(rec["doc_ref_id"])})
			// Suchtext ohne den Bezug (das Beenden schreibt is_active danach noch einmal)
			if _, err := m.db.Exec(ctx, `UPDATE dms__document_ref SET is_active = ? WHERE document_id = ? AND line_no = ?`,
				false, rec["document_id"], rec["line_no"]); err != nil {
				return nil, err
			}
			m.refreshSearch(ctx, crud.Str(rec["document_id"]))
			m.afterRefRemoved(ctx, crud.Str(rec["document_id"]), crud.Str(rec["object"])+" "+crud.Str(rec["object_key"]))
			return map[string]any{"doc_ref_id": nil}, nil
		},
	}
}

func (m *Module) checkRef(ctx context.Context, rec, old crud.Record) error {
	if old != nil {
		return nil
	}
	d, err := m.loadDoc(ctx, crud.Str(rec["document_id"]))
	if err != nil {
		return err
	}
	if d.Status == stRemoved {
		return crud.Invalid("Dokument ist gelöscht")
	}
	rec["object"] = strings.TrimSpace(crud.Str(rec["object"]))
	if err := m.checkRefObject(ctx, crud.Str(rec["object"])); err != nil {
		return err
	}
	key, err := m.resolveRef(ctx, d.CC, crud.Str(rec["object"]), crud.Str(rec["object_key"]))
	if err != nil {
		return err
	}
	res, err := m.db.Query(ctx, `SELECT COALESCE(MAX(line_no), 0) + 1, SUM(CASE WHEN object = ? AND object_key = ? AND is_active = ? THEN 1 ELSE 0 END)
		FROM dms__document_ref WHERE document_id = ?`, rec["object"], key, true, d.ID)
	if err != nil {
		return err
	}
	if toInt(res.Rows[0][1]) > 0 {
		return crud.Invalid("Bezug %s %s gibt es schon", crud.Str(rec["object"]), key)
	}
	rec["line_no"], rec["company_code"], rec["object_key"] = toInt(res.Rows[0][0]), d.CC, key
	return nil
}

// resolveRef: Schlüssel eines Bezugs prüfen – ohne Buchungskreis eingegeben
// (GS-2026-0009) wird er ergänzt (2000|GS-2026-0009).
func (m *Module) resolveRef(ctx context.Context, cc, object, key string) (string, error) {
	key = strings.TrimSpace(key)
	if object == "" || key == "" {
		return "", crud.Invalid("Bezug: Object und Schlüssel angeben")
	}
	try := []string{key}
	if !strings.HasPrefix(key, cc+"|") {
		try = append(try, cc+"|"+key)
	}
	var last error
	for _, k := range try {
		resp, err := m.services.Call(ctx, object, "get", map[string]any{"id": k})
		if err == nil {
			var rec struct {
				ID any `json:"id"`
			}
			if sdk.Decode(resp.Payload, &rec) == nil && crud.Str(rec.ID) != "" {
				return crud.Str(rec.ID), nil
			}
			return k, nil
		}
		last = err
	}
	return "", crud.Invalid("Bezug %s %s nicht gefunden: %v", object, key, last)
}

func (m *Module) afterRefCreate(ctx context.Context, rec crud.Record) error {
	m.refreshSearch(ctx, crud.Str(rec["document_id"]))
	d, err := m.loadDoc(ctx, crud.Str(rec["document_id"]))
	if err != nil {
		return err
	}
	if d.Status != stFiled {
		return m.folderOnRef(ctx, d, crud.Str(rec["object"]), crud.Str(rec["object_key"]))
	}
	m.attachFiledRef(ctx, d, refRow{DocID: d.ID, Line: toInt(rec["line_no"]), Object: crud.Str(rec["object"]), Key: crud.Str(rec["object_key"])})
	return nil
}

func (m *Module) addRefAction(ctx context.Context, req sdk.Request) (sdk.Response, error) {
	var in struct {
		ID   string `json:"id"`
		Data struct {
			Object string `json:"ref_object"`
			Key    string `json:"ref_key"`
		} `json:"data"`
	}
	if err := sdk.Decode(req.Payload, &in); err != nil {
		return sdk.Response{}, err
	}
	d, err := m.writableDoc(ctx, req.Payload, "update")
	if err != nil {
		return sdk.Response{}, err
	}
	if _, err := m.set.Entity(refObject).Create(ctx, map[string]any{"data": map[string]any{"document_id": d.ID, "object": in.Data.Object,
		"object_key": in.Data.Key}}); err != nil {
		return sdk.Response{}, err
	}
	return sdk.Response{Payload: map[string]any{"message": "Bezug " + in.Data.Object + " " + in.Data.Key + " hinzugefügt"}}, nil
}

// refRow ist ein Bezug.
type refRow struct {
	DocID       string
	Line        int64
	Object, Key string
	DocRefID    string
}

func (m *Module) activeRefs(ctx context.Context, docID string) ([]refRow, error) {
	res, err := m.db.Query(ctx, `SELECT line_no, object, object_key, doc_ref_id FROM dms__document_ref WHERE document_id = ? AND is_active = ?
		ORDER BY line_no`, docID, true)
	if err != nil {
		return nil, err
	}
	out := make([]refRow, 0, len(res.Rows))
	for _, r := range res.Rows {
		out = append(out, refRow{DocID: docID, Line: toInt(r[0]), Object: crud.Str(r[1]), Key: crud.Str(r[2]), DocRefID: crud.Str(r[3])})
	}
	return out, nil
}

// attachRef: Verweis am Ziel (Object Documents) mit Dokumentname und festem Link.
func (m *Module) attachRef(ctx context.Context, d *docRow, dt *docTypeInfo, r refRow) error {
	if r.DocRefID != "" {
		return nil
	}
	doc, err := docservice.New(m.services).Attach(ctx, docservice.AttachRequest{EntityType: r.Object, EntityID: r.Key,
		Document: docservice.Document{DocType: firstOf(dt.RefKind, "OTHER"), Title: firstOf(d.Title, d.Name), DocDate: d.DocDate,
			Location: d.Name, Link: fileLink(d.ID), Note: "DMS"}})
	if err != nil {
		return err
	}
	_, err = m.db.Exec(ctx, `UPDATE dms__document_ref SET doc_ref_id = ? WHERE document_id = ? AND line_no = ?`, doc.ID, r.DocID, r.Line)
	return err
}

func (m *Module) detachRef(ctx context.Context, r refRow) {
	if r.DocRefID == "" {
		return
	}
	if err := docservice.New(m.services).Detach(ctx, docservice.DetachRequest{ID: r.DocRefID}); err != nil {
		m.log.WarnContext(ctx, "Verweis nicht entfernt", "ref", r.DocRefID, "err", err.Error())
	}
}

// relocateAction: Ablageort korrigieren (seit 0.23.0) – ein abgelegtes Dokument zieht
// im Archiv in das Verzeichnis, das Ablage und Bezüge heute ergeben (z. B. die
// Objekt-Ebene nach einem nachgetragenen Bezug). Name, Inhalt und Kopf bleiben;
// die Datei wird erst neu geschrieben und geprüft, dann die alte entfernt.
func (m *Module) relocateAction(ctx context.Context, req sdk.Request) (sdk.Response, error) {
	d, err := m.writableDoc(ctx, req.Payload, "update")
	if err != nil {
		return sdk.Response{}, err
	}
	if d.Status != stFiled {
		return sdk.Response{}, crud.Invalid("Nur abgelegte Dokumente haben einen Ablageort")
	}
	path, err := m.filedPath(ctx, d)
	if err != nil {
		return sdk.Response{}, err
	}
	if path.dir() == pathDir(d.Location) {
		return sdk.Response{Payload: map[string]any{"message": "Ablageort stimmt: " + d.Location}}, nil
	}
	loc, err := m.restore(ctx, d, d.Name, path)
	if err != nil {
		return sdk.Response{}, err
	}
	line := "Ablageort korrigiert: " + d.Location + " → " + loc
	m.appendLog(ctx, d.ID, line)
	return sdk.Response{Payload: map[string]any{"message": line}}, nil
}

// renameAction: Neu benennen (seit 0.24.0) – ein abgelegtes Dokument erhält den
// Namen nach dem Muster, wie Ablage, Bezüge und Kopf ihn heute ergeben (z. B. nach
// einem umbenannten oder ersetzten Bezug), oder einen eingegebenen Namen. Die Datei
// zieht dabei auch in das Verzeichnis von heute; Verweise an den Bezügen tragen
// danach den neuen Namen. Seit 0.25.0 auch in eine andere Ablage (rename_account).
func (m *Module) renameAction(ctx context.Context, req sdk.Request) (sdk.Response, error) {
	d, err := m.writableDoc(ctx, req.Payload, "update")
	if err != nil {
		return sdk.Response{}, err
	}
	if d.Status != stFiled {
		return sdk.Response{}, crud.Invalid("Nur abgelegte Dokumente lassen sich neu benennen")
	}
	var p struct {
		Data struct {
			Name    string `json:"rename_name"`
			Account string `json:"rename_account"`
		} `json:"data"`
	}
	_ = sdk.Decode(req.Payload, &p)
	// Andere Ablage: Kopfdaten des abgelegten Dokuments bleiben sonst fest; die
	// Aufbewahrungsfrist (retain_until) bleibt die der ersten Ablage.
	oldAccount := d.Account
	if acct := strings.TrimSpace(p.Data.Account); acct != "" && acct != d.Account {
		cfg, err := m.companyConfig(ctx, d.CC)
		if err != nil {
			return sdk.Response{}, err
		}
		if _, err := m.companyAccount(ctx, cfg, acct); err != nil {
			return sdk.Response{}, err
		}
		d.Account = acct
	}
	ext := extOf(d.FileName)
	base := strings.TrimSpace(p.Data.Name)
	if base == "" {
		if base, err = m.proposeName(ctx, d); err != nil {
			return sdk.Response{}, err
		}
	}
	if own := strings.TrimSuffix(d.Name, ext); own == strings.TrimSuffix(base, ext) || sameBase(own, strings.TrimSuffix(base, ext)) {
		return sdk.Response{Payload: map[string]any{"message": "Name stimmt: " + d.Name}}, nil
	}
	if strings.TrimSpace(p.Data.Name) != "" {
		v, err := m.checkName(ctx, d, base)
		if err != nil {
			return sdk.Response{}, err
		}
		base = v
	}
	name, err := m.uniqueName(ctx, d.CC, strings.TrimSuffix(base, ext), ext, nil)
	if err != nil {
		return sdk.Response{}, err
	}
	path, err := m.filedPath(ctx, d)
	if err != nil {
		return sdk.Response{}, err
	}
	loc, err := m.restore(ctx, d, name, path)
	if err != nil {
		return sdk.Response{}, err
	}
	oldName := d.Name
	d.Name, d.Location = name, loc
	if d.Account != oldAccount {
		if _, err := m.db.Exec(ctx, `UPDATE dms__document SET file_account = ? WHERE id = ?`, d.Account, d.ID); err != nil {
			return sdk.Response{}, err
		}
	}
	if err := m.renewRefs(ctx, d); err != nil {
		return sdk.Response{}, err
	}
	m.refreshSearch(ctx, d.ID)
	line := "Neu benannt: " + oldName + " → " + name
	if d.Account != oldAccount {
		line += " (Ablage " + oldAccount + " → " + d.Account + ")"
	}
	m.appendLog(ctx, d.ID, line)
	return sdk.Response{Payload: map[string]any{"message": line, "name": name, "location": loc}}, nil
}

// renewRefs: Verweise an den Bezügen neu schreiben (Name, Titel, Datum von heute).
func (m *Module) renewRefs(ctx context.Context, d *docRow) error {
	dt, err := m.docTypeOf(ctx, d.DocType)
	if err != nil {
		return nil
	}
	refs, _ := m.activeRefs(ctx, d.ID)
	for _, r := range refs {
		// Erst den Verweis am Bezug leeren, dann am Ziel entfernen: Das Event
		// Documents.detach beendet sonst den Bezug, der gerade erneuert wird.
		if _, err := m.db.Exec(ctx, `UPDATE dms__document_ref SET doc_ref_id = NULL WHERE document_id = ? AND line_no = ?`, d.ID, r.Line); err != nil {
			return err
		}
		m.detachRef(ctx, r)
		r.DocRefID = ""
		if err := m.attachRef(ctx, d, dt, r); err != nil {
			m.log.WarnContext(ctx, "Verweis nicht erneuert", "object", r.Object, "key", r.Key, "err", err.Error())
		}
	}
	return nil
}

// sameBase: name ist base mit Zählzusatz (_2, _3 …) aus uniqueName.
func sameBase(name, base string) bool {
	rest, ok := strings.CutPrefix(name, base+"_")
	if !ok || rest == "" {
		return false
	}
	for _, c := range rest {
		if c < '0' || c > '9' {
			return false
		}
	}
	return true
}

// archivePath: Verzeichnis-Ebenen eines Orts im Archiv.
type archivePath []Level

func (p archivePath) dir() string {
	dirs := make([]string, len(p))
	for i, l := range p {
		dirs[i] = DirName(l)
	}
	return strings.Join(dirs, "/")
}

// filedPath: Verzeichnis, das Ablage und Bezüge eines Dokuments heute ergeben.
func (m *Module) filedPath(ctx context.Context, d *docRow) (archivePath, error) {
	cfg, err := m.companyConfig(ctx, d.CC)
	if err != nil {
		return nil, err
	}
	acc, err := m.companyAccount(ctx, cfg, d.Account)
	if err != nil {
		return nil, err
	}
	path := archivePath(append([]Level{}, acc.Path...))
	if lvl := m.objectLevel(ctx, cfg, d); lvl != nil {
		path = append(path, *lvl)
	}
	return path, nil
}

// restore: abgelegtes Dokument unter Name und Verzeichnis neu ins Archiv schreiben,
// Name und Ort am Dokument setzen, dann den alten Ort entfernen.
func (m *Module) restore(ctx context.Context, d *docRow, name string, path archivePath) (string, error) {
	a, err := m.archiveByCode(ctx, d.Archive)
	if err != nil {
		return "", err
	}
	content, err := a.Load(d.Location)
	if err != nil {
		return "", err
	}
	refs, err := m.activeRefs(ctx, d.ID)
	if err != nil {
		return "", err
	}
	var refKeys []string
	for _, r := range refs {
		refKeys = append(refKeys, r.Object+" "+r.Key)
	}
	res, err := m.db.Query(ctx, `SELECT retain_until FROM dms__document WHERE id = ?`, d.ID)
	if err != nil {
		return "", err
	}
	loc, err := a.Store(StoreRequest{Content: content, Name: name, FileAccount: d.Account, Path: path, References: refKeys,
		DocDate: d.DocDate, RetainUntil: dateOf(res.Rows[0][0]), DocType: d.DocType, Partner: d.Partner})
	if err != nil {
		return "", err
	}
	if _, err := m.db.Exec(ctx, `UPDATE dms__document SET name = ?, location = ? WHERE id = ? AND status = ?`, name, loc, d.ID, stFiled); err != nil {
		if rerr := a.Remove(loc); rerr != nil {
			m.log.ErrorContext(ctx, "Archiv: Datei nach Fehler nicht entfernt", "location", loc, "err", rerr.Error())
		}
		return "", err
	}
	if loc != d.Location {
		if err := a.Remove(d.Location); err != nil {
			m.log.WarnContext(ctx, "Archiv: alter Ablageort nicht entfernt", "location", d.Location, "err", err.Error())
		}
	}
	return loc, nil
}

// pathDir: Verzeichnis eines Orts im Archiv (Schrägstriche).
func pathDir(location string) string {
	if i := strings.LastIndex(location, "/"); i >= 0 {
		return location[:i]
	}
	return ""
}
