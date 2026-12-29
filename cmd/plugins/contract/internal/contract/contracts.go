package contract

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"
	"unicode"

	"github.com/coremesh-labs/coremesh/pkg/sdk"
	"github.com/coremesh-labs/coremesh/pkg/sdk/crud"
	"github.com/coremesh-labs/coremesh/pkg/sdk/events"
	"github.com/coremesh-labs/coremesh/pkg/sdk/hook"
	"github.com/coremesh-labs/coremesh/pkg/sdk/metamodel"
	"github.com/coremesh-labs/coremesh/pkg/sdk/module"
	"github.com/coremesh-labs/coremesh/pkg/sdk/numrange"
)

const (
	statusDraft      = "DRAFT"
	statusActive     = "ACTIVE"
	statusTerminated = "TERMINATED"
)

var (
	statusOptions = []metamodel.Option{
		{Value: statusDraft, Label: "Entwurf"}, {Value: statusActive, Label: "aktiv"}, {Value: statusTerminated, Label: "gekündigt"}}
	terminatedByOptions = []metamodel.Option{
		{Value: "PARTNER", Label: "Vertragspartner", Short: "Partner"}, {Value: "US", Label: "wir"}, {Value: "MUTUAL", Label: "einvernehmlich (Aufhebung)"}}
)

// --- Vertrag -------------------------------------------------------------------------

func (m *Module) contract() *crud.Entity {
	return &crud.Entity{
		Object: "Contract", Title: "Verträge", Icon: "icon-file", Table: "contract__contract", Section: "Verträge",
		Keys: []string{"company_code", "contract_id"}, Order: "company_code, contract_id DESC", TitleField: "designation",
		Filters: []string{"company_code", "contract_type", "status", "partner_id", "direction", "parent_contract_id", "successor_contract_id", "term"},
		Search:  []string{"contract_id", "external_number", "customer_number", "designation"},
		// Partner (seit 0.37.2): Hauptpartner oder weiterer Vertragspartner (z. B. Mitmieter).
		FilterExpr: map[string]func(v any) (string, []any){"partner_id": func(v any) (string, []any) {
			p := strings.TrimSpace(crud.Str(v))
			return `(partner_id = ? OR EXISTS (SELECT 1 FROM contract__partner cp WHERE cp.company_code = contract__contract.company_code
				AND cp.contract_id = contract__contract.contract_id AND cp.partner_id = ?))`, []any{p, p}
		}, "term": termFilter}, // Laufzeit (seit 0.56.0, Dashboard)
		Events: true, CompanyCodeField: "company_code", EventFields: []string{"contract_type", "direction", "status", "partner_id", "valid_from", "valid_to"},
		Fields: []crud.Field{
			{Key: "company_code", Label: "Buchungskreis", Short: "BuKr", Type: tText, Required: true, Listable: true, Immutable: true, Lookup: lookupCC},
			{Key: "contract_type", Label: "Vertragsart", Type: tText, Required: true, Listable: true, Immutable: true, Lookup: catalogLookup("ContractType")},
			{Key: "term", Label: "Laufzeit", Type: tSel, Virtual: true, FilterOnly: true, Options: termOptions},
			{Key: "contract_id", Label: "Vertragsnummer", Help: "Intern, aus dem Nummernkreis", Short: "Vertrag", Type: tText, Listable: true, ReadOnly: true},
			{Key: "external_number", Label: "Externe Vertragsnummer", Help: "Leer = Vertragsart-Partner-Nummer", Short: "Ext. Nr.", Type: tText, Listable: true},
			{Key: "customer_number", Label: "Unsere Kundennummer beim Partner", Type: tText},
			{Key: "designation", Label: "Bezeichnung", Type: tText, Required: true, Listable: true},
			{Key: "parent_contract_id", Label: "Bezugsvertrag", Help: "Z. B. Mietvertrag der Kaution", Short: "Bezug", Type: tText, Listable: true, Immutable: true,
				Lookup: contractLookup},
			{Key: "partner_id", Label: "Vertragspartner", Help: "Pflicht je Vertragsart", Short: "Partner", Type: tText, Listable: true, Immutable: true,
				Lookup: &metamodel.Lookup{Object: "BusinessPartner", ValueField: "id", LabelFields: []string{"name1", "name2"},
					Filters: map[string]string{"role": "contract_type.main_role"}}},
			{Key: "direction", Label: "Richtung", Type: tSel, Listable: true, ReadOnly: true, Options: directionOptions},
			{Key: "currency", Label: "Währung", Type: tText, Immutable: true,
				Lookup: &metamodel.Lookup{Object: "Currency", ValueField: "code", LabelFields: []string{"name"}}},
			{Key: "status", Label: "Status", Type: tSel, Listable: true, ReadOnly: true, Options: statusOptions},
			{Key: "valid_from", Label: "Beginn", Type: tDate, Required: true, Listable: true, Group: "Laufzeit"},
			{Key: "valid_to", Label: "Ende", Help: "Leer = unbefristet", Type: tDate, Listable: true, Group: "Laufzeit"},
			{Key: "signed_date", Label: "Unterschrieben am", Type: tDate, Group: "Laufzeit"},
			{Key: "successor_contract_id", Label: "Folgevertrag", Help: "Ersetzt diesen Vertrag; keine Erinnerungen mehr", Short: "Folgevertrag", Type: tText,
				Group: "Laufzeit", Lookup: contractLookup},
			{Key: "payment_method", Label: "Zahlweg", Help: "Einstellungen → Zahlwege; Erinnerungsregeln je Zahlweg", Short: "Zahlweg", Type: tText,
				Lookup: paymentMethodLookup, Group: "Laufzeit", Trigger: true},
			{Key: "mandate_ref", Label: "Mandatsreferenz", Help: "Lastschrift – das Bankmodul prüft Abbuchungen dagegen", Short: "Mandat", Type: tText,
				Group: "Laufzeit"},
			{Key: "creditor_id", Label: "Gläubiger-ID des Abbuchenden", Short: "Gläubiger-ID", Type: tText, Group: "Laufzeit"},
			{Key: "mandate_date", Label: "Mandat erteilt am", Type: tDate, Group: "Laufzeit"},
			{Key: "billing_start", Label: "Sollstellung ab", Help: "Übernahme aus einem Altsystem; leer = Beginn", Type: tDate, Group: "Laufzeit"},
			{Key: "notice_received", Label: "Kündigung eingegangen am", Type: tDate, ReadOnly: true, Group: "Kündigung"},
			{Key: "terminated_by", Label: "Gekündigt von", Type: tSel, ReadOnly: true, Options: terminatedByOptions, Group: "Kündigung"},
			{Key: "termination_reason", Label: "Kündigungsgrund", Type: tText, ReadOnly: true, Group: "Kündigung"},
			{Key: "note", Label: "Bemerkung", Type: tArea},
			{Key: "changed_at", Label: "Geändert am", Type: tText, ReadOnly: true},
			{Key: "changed_by", Label: "Geändert von", Type: tText, ReadOnly: true, Lookup: crud.LookupUser},
			// Vertragsklauseln (seit 0.39.0): Stand der Kopie aus dem Klauselset
			{Key: "clause_set", Label: "Klauselset", Type: tText, ReadOnly: true, Group: "Vertragsklauseln", Lookup: catalogLookup(clauseSetObject)},
			{Key: "clauses_at", Label: "Klauseln kopiert am (Fassung)", Type: tText, ReadOnly: true, Group: "Vertragsklauseln"},
			{Key: "clauses_by", Label: "Klauseln kopiert von", Type: tText, ReadOnly: true, Group: "Vertragsklauseln", Lookup: crud.LookupUser},
			{Key: "clause_state", Label: "Stand der Klauseln", Type: tText, ReadOnly: true, Virtual: true, Group: "Vertragsklauseln"},
			{Key: "cl_set", Label: "Klauselset", Type: tSel, ActionOnly: true, Required: true},
			{Key: "cl_template", Label: "Vorlage", Type: tSel, ActionOnly: true, Required: true},
			{Key: "cl_reason", Label: "Grund", Type: tSel, ActionOnly: true, Required: true, Options: clauseDeleteOptions},
			// nur im Formular „Buchen …“ (Sollstellung bis zu diesem Fälligkeitsdatum)
			{Key: "post_until", Label: "Buchen bis (Fälligkeit)", Type: tDate, ActionOnly: true},
			{Key: "transfer_date", Label: "Stand am", Help: "Leer = heute; z. B. der Tag einer Betragsänderung", Type: tDate, ActionOnly: true},
			// Eingaben der Aktion „Eingangsrechnung erfassen …“ (Vertragsart mit Rechnungen aus Vorlagen)
			{Key: "inv_template", Label: "Vorlagen", Help: "Positionen der Rechnung", Type: tSel, Multiple: true, ActionOnly: true, Required: true},
			{Key: "loan_template", Label: "Ausgabe als", Help: "Leer = Tabelle anzeigen", Type: tSel, ActionOnly: true},
			{Key: "loan_until", Label: "Plan bis", Help: "Vorschlag: Vertragsende; unbefristet: 30 Jahre", Type: tDate, ActionOnly: true},
			// Eingaben der Aktion „Jahresaufstellung …“ (Darlehen)
			{Key: "yr_year", Label: "Jahr", Help: "Kalenderjahr der Aufstellung; im Januar das Vorjahr vorgeschlagen", Type: tNum, ActionOnly: true},
			{Key: "yr_date", Label: "Briefdatum", Help: "Leer = heute", Type: tDate, ActionOnly: true},
			{Key: "yr_template", Label: "Vorlage", Help: "Verwendung LOAN_STATEMENT; Vorschlag von der Vertragsart", Type: tSel, ActionOnly: true},
			{Key: "yr_store", Label: "Im DMS ablegen", Help: "Mit Bezug zum Vertrag; Dokumentart an der Vertragsart. Aus = nur ansehen bzw. herunterladen", Type: tBool, ActionOnly: true},
			// Eingaben der Auswertungen „Vertragskonto …“ und „Darlehensstand …“
			{Key: "statement_from", Label: "Von", Help: "Leer = erster Posten", Type: tDate, ActionOnly: true},
			{Key: "statement_to", Label: "Bis", Help: "Leer = heute", Type: tDate, ActionOnly: true},
			{Key: "status_date", Label: "Stichtag", Help: "Leer = heute", Type: tDate, ActionOnly: true},
			// Eingaben von „Rechnung buchen …“ (seit 0.61.0, invoices.go)
			{Key: "ci_document", Label: "Rechnung im DMS", Help: "Keine Buchung ohne Beleg: das Dokument der Rechnung", Type: tText, ActionOnly: true,
				Required: true, Lookup: dmsPartnerLookup},
			{Key: "ci_partner", Label: "Dokumente von", Help: "Schränkt die Auswahl der Rechnung im DMS ein; leer = alle Dokumente", Type: tText, ActionOnly: true,
				Lookup: &metamodel.Lookup{Object: "BusinessPartner", ValueField: "id", LabelFields: []string{"name1", "name2"}}},
			{Key: "ci_date", Label: "Belegdatum", Help: "Datum auf der Rechnung", Type: tDate, ActionOnly: true, Required: true},
			{Key: "ci_reference", Label: "Rechnungsnummer", Type: tText, ActionOnly: true},
			{Key: "ci_amount", Label: "Betrag (brutto)", Help: "Wie auf der Rechnung zu zahlen; negativ = Gutschrift bzw. Guthaben", Type: tText,
				ActionOnly: true, Required: true},
			{Key: "ci_account", Label: "Sachkonto", Help: "Aufwand bzw. Ertrag; vorgeschlagen: das Sachkonto der Konditionen", Type: tText, ActionOnly: true,
				Lookup: glLookup},
			{Key: "ci_text", Label: "Text", Help: "Leer = Bezeichnung des Vertrags", Type: tText, ActionOnly: true},
			{Key: "inv_reference", Label: "Rechnungsnummer des Lieferanten", Type: tText, ActionOnly: true, Required: true},
			{Key: "inv_date", Label: "Rechnungsdatum", Type: tDate, ActionOnly: true},
			{Key: "inv_amount", Label: "Rechnungsbetrag laut Beleg, brutto", Help: "Leer = Summe der Positionen", Type: tText, ActionOnly: true},
			{Key: "inv_service_from", Label: "Leistung von", Help: "Die Vorlagen gelten zu diesem Tag (leer = Rechnungsdatum) – z. B. Beitragsrechnung im Dezember für das Folgejahr", Type: tDate, ActionOnly: true},
			{Key: "inv_service_to", Label: "Leistung bis", Type: tDate, ActionOnly: true},
			{Key: "inv_posting_date", Label: "Buchungsdatum", Help: "Leer = Rechnungsdatum; das Jahr bestimmt die Rechnungsnummer", Type: tDate, ActionOnly: true},
			{Key: "inv_payment_ref", Label: "Zahlungsnummer laut Rechnung", Help: "Z. B. Referenznummer einer Versicherung; steht vorn im Verwendungszweck", Type: tText, ActionOnly: true},
			{Key: "target_contract_id", Label: "Zielvertrag", Help: "Leer = diesen Vertrag fortschreiben", Type: tText, ActionOnly: true, Lookup: contractLookup},
			{Key: "new_contract_type", Label: "Neue Vertragsart", Type: tText, ActionOnly: true, Required: true, Lookup: catalogLookup("ContractType")},
			// nur im Formular „Vertragspartner wechseln …“ (seit 0.38.0)
			{Key: "new_partner_id", Label: "Neuer Vertragspartner", Type: tSel, ActionOnly: true, Required: true},
			{Key: "partner_change_date", Label: "Stichtag", Help: "Vertragspartner an diesem Tag", Type: tDate, ActionOnly: true, Trigger: true},
			{Key: "source_date", Label: "Konditionen gültig am", Help: "Leer = Stichtag", Type: tDate, ActionOnly: true},
			{Key: "copy_from", Label: "Gültig ab", Help: "Z. B. Beginn des Wirtschaftsjahres", Type: tDate, ActionOnly: true},
			{Key: "copy_to", Label: "Gültig bis", Help: "Leer = unbefristet", Type: tDate, ActionOnly: true},
			{Key: "rescale_by", Label: "Anteil neu rechnen nach Bemessung", Help: "Z. B. WFL, MEA; leer = Beträge übernehmen", Type: tText, ActionOnly: true,
				Lookup: catalogLookup("MeasurementType")},
		},
		Sections: []metamodel.SectionDefinition{
			{Key: "partner", Title: "Partner", Relation: &metamodel.Relation{Object: "ContractPartner", ForeignKey: "contract_id",
				Match: match(), Columns: []string{"role_code", "partner_id", "share", "valid_from", "valid_to"}}},
			{Key: "objekte", Title: "Objekte", Relation: &metamodel.Relation{Object: "ContractObject", ForeignKey: "contract_id",
				Match: match(), Columns: []string{"object_type", "object_id", "is_main", "valid_from", "valid_to"}}},
			{Key: "konditionen", Title: "Konditionen", Relation: &metamodel.Relation{Object: "ContractCondition", ForeignKey: "contract_id",
				Match: match("contract_type"), Columns: []string{"condition_type", "quantity", "unit", "unit_price", "total", "frequency", "account_number", "valid_from", "valid_to"}}},
			{Key: "kuendigungsregeln", Title: "Kündigungsregeln", Collapsed: true, Relation: &metamodel.Relation{Object: "ContractNoticeTerm", ForeignKey: "contract_id",
				Match: match(), Columns: []string{"notice_period_months", "notice_deadline_day", "minimum_duration_months", "has_renewal_option", "valid_from", "valid_to"}}},
			{Key: "darlehen", Title: "Darlehen", Collapsed: true, Relation: &metamodel.Relation{Object: loanObject, ForeignKey: "contract_id",
				Match: match(), Columns: []string{"principal", "repayment_type", "interest_rate", "installment", "valid_from", "valid_to"}}},
			{Key: "sondertilgungen", Title: "Sondertilgungen", Collapsed: true, Relation: &metamodel.Relation{Object: loanPaymentObject, ForeignKey: "contract_id",
				Match: match(), Columns: []string{"payment_date", "amount", "note"}}},
			{Key: "abschreibung", Title: "Abschreibung", Collapsed: true, Relation: &metamodel.Relation{Object: depreciationObject, ForeignKey: "contract_id",
				Match: match(), Columns: []string{"base_amount", "method", "rate", "start_date", "valid_from", "valid_to"}}},
			personsSection,
			bankAccountSection,
			portalSection,
			{Key: "wirtschaftsplaene", Title: "Pläne / Leistungsverzeichnisse", Collapsed: true, Relation: &metamodel.Relation{Object: planObject, ForeignKey: "contract_id",
				Match: match(), Columns: []string{"period_from", "period_to", "plan_date", "reference", "total_amount", "reserve_amount", "monthly_amount"}}},
			{Key: "abrechnungen", Title: "Abrechnungen", Collapsed: true, Relation: &metamodel.Relation{Object: settlementObject, ForeignKey: "contract_id",
				Match: match(), Columns: []string{"period_from", "period_to", "settlement_date", "reference", "stated_result", "status"}}},
			{Key: "zugehoerige", Title: "Zugehörige Verträge", Collapsed: true, Relation: &metamodel.Relation{Object: "Contract", ForeignKey: "parent_contract_id",
				Match:   map[string]string{"company_code": "company_code", "parent_contract_id": "contract_id"},
				Columns: []string{"contract_type", "contract_id", "designation", "status", "valid_from", "valid_to"}}},
			{Key: "sollstellungen", Title: "Sollstellungen", Collapsed: true, Relation: &metamodel.Relation{Object: postingObject, ForeignKey: "contract_id",
				Match: match(), Columns: []string{"condition_type", "period_from", "period_to", "due_date", "amount", "status", "document_number"}}},
			invoiceSection,
			{Key: "erinnerungen", Title: "Erinnerungen", Collapsed: true, Relation: &metamodel.Relation{Object: reminderObject, ForeignKey: "contract_id",
				Match: match(), Columns: []string{"remind_date", "status", "condition_type", "occasion", "due_date", "description", "detail"}}},
			{Key: "vorgaenger", Title: "Vorgängerverträge", Collapsed: true, Relation: &metamodel.Relation{Object: "Contract", ForeignKey: "successor_contract_id",
				Match:   map[string]string{"company_code": "company_code", "successor_contract_id": "contract_id"},
				Columns: []string{"contract_type", "contract_id", "designation", "status", "valid_from", "valid_to"}}},
			// seit 0.59.0: Zähler aus dem Modul Technische Objekte, z. B. am Liefervertrag
			{Key: "technik", Title: "Zähler und technische Objekte", Collapsed: true, Relation: &metamodel.Relation{Object: "TechLink", Module: "techobj", ForeignKey: "object_id",
				Match: map[string]string{"company_code": "company_code", "object_id": "contract_id"}, Filter: map[string]string{"object": "Contract"},
				Columns: []string{"source_id", "source_info", "role_code", "valid_from", "valid_to"}}},
			{Key: "staende", Title: "Zählerstände", Collapsed: true, Relation: &metamodel.Relation{Object: "MeterReading", Module: "techobj", ForeignKey: "object_id",
				Match: map[string]string{"company_code": "company_code", "object_id": "contract_id"}, Filter: map[string]string{"object": "Contract"},
				Columns: []string{"read_on", "point_id", "equipment_id", "register_code", "value", "unit", "consumption", "billing", "billing_unit", "reading_type", "reported_on"},
				Filters: []string{"medium", "year"}}},
			clauseCopySection,
			{Key: "merkmale", Title: "Merkmale", Tags: true},
			{Key: "dokumente", Title: "Dokumente", Collapsed: true, Documents: true},
			{Key: "texte", Title: "Texte", Collapsed: true, Texts: true},
		},
		Access: &crud.Access{Object: "Contract", Records: true, CompanyCode: "company_code", Fields: []string{"contract_type"}},
		CheckRecord: func(ctx context.Context, action string, rec crud.Record) error {
			return requireWrite(ctx, "Contract", action, crud.Str(rec["company_code"]))
		},
		// Nummern vor der Transaktion ziehen (numrange vergibt in einer eigenen).
		Prepare:     func(ctx context.Context, rec crud.Record) error { return m.checkContract(ctx, rec, nil) },
		Validate:    m.checkContract,
		AfterCreate: m.afterCreateContract,
		FormState:   m.contractFormState,
		Decorate:    m.decorateClauses,
		// Mieter-App (seit 0.54.0, tenantapp.go): Abrufe des Exports
		Routes: map[string]module.HandlerFunc{"tenantKeys": m.tenantKeysAction, "tenantBuildings": m.tenantBuildingsAction,
			"exportTenant": m.exportTenantAction, "participants": m.participantsAction, "buildingTenants": m.buildingTenantsAction},
		Actions: []crud.Action{
			{ActionConfig: metamodel.ActionConfig{Name: "activate", Label: "Aktivieren", Record: true,
				Confirm: "Vertrag aktivieren? Geprüft werden Vertragspartner, Objekte und Konditionen."}, Handle: m.activateAction},
			{ActionConfig: metamodel.ActionConfig{Name: "terminate", Label: "Kündigen …", Record: true,
				Fields: []string{"notice_received", "terminated_by", "termination_reason", "valid_to"}}, Handle: m.terminateAction},
			{ActionConfig: metamodel.ActionConfig{Name: transferAction, Label: "Überweisung / Dauerauftrag …", Record: true, Fields: []string{"transfer_date"}},
				Handle: m.transferAction},
			{ActionConfig: metamodel.ActionConfig{Name: "post", Label: "Buchen …", Record: true, Fields: []string{"post_until"}, FormState: true},
				Handle: m.postAction},
			{ActionConfig: metamodel.ActionConfig{Name: "invoiceFromTemplate", Label: "Eingangsrechnung erfassen …", Record: true, FormState: true,
				Fields:   []string{"inv_date", "inv_service_from", "inv_service_to", "inv_template", "inv_reference", "inv_payment_ref", "inv_posting_date", "inv_amount"},
				Requires: []string{"SupplierInvoice"}}, Handle: m.invoiceFromTemplateAction}, // seit 0.60.1: ohne Beschaffung ausgeblendet
			{ActionConfig: metamodel.ActionConfig{Name: postInvoiceName, Label: "Rechnung buchen …", Record: true, FormState: true,
				Fields: []string{"ci_partner", "ci_document", "ci_date", "ci_reference", "ci_amount", "ci_account", "ci_text"},
				Unless: []string{"SupplierInvoice"}}, Handle: m.postInvoiceAction}, // seit 0.61.0: nur ohne Beschaffung
			{ActionConfig: metamodel.ActionConfig{Name: "loanSchedule", Label: "Tilgungsplan …", Record: true, FormState: true,
				Fields: []string{"loan_until", "loan_template"}}, Handle: m.loanScheduleAction},
			{ActionConfig: metamodel.ActionConfig{Name: loanStatementAction, Label: "Jahresaufstellung …", Record: true, FormState: true,
				Fields: []string{"yr_year", "yr_date", "yr_template", "yr_store"}}, Handle: m.loanStatementAction},
			{ActionConfig: metamodel.ActionConfig{Name: "loanStatus", Label: "Darlehensstand …", Record: true,
				Fields: []string{"status_date"}}, Handle: m.loanStatusAction},
			{ActionConfig: metamodel.ActionConfig{Name: "contractAccount", Label: "Vertragskonto …", Record: true,
				Fields: []string{"statement_from", "statement_to"}}, Handle: m.contractAccountAction},
			{ActionConfig: metamodel.ActionConfig{Name: "depreciationSchedule", Label: "Abschreibungsplan", Record: true}, Handle: m.depreciationScheduleAction},
			{ActionConfig: metamodel.ActionConfig{Name: "changeType", Label: "Vertragsart ändern …", Record: true,
				Fields: []string{"new_contract_type"}}, Handle: m.changeTypeAction},
			{ActionConfig: metamodel.ActionConfig{Name: changePartnerAction, Label: "Vertragspartner wechseln …", Record: true, FormState: true,
				Fields: []string{"new_partner_id", "partner_change_date"}}, Handle: m.changePartnerAction},
			{ActionConfig: metamodel.ActionConfig{Name: "delete", Label: "Löschen", Record: true,
				Confirm: "Vertrag mit allen Partnern, Objekten und Konditionen endgültig löschen? Nur möglich, wenn nichts dazu gebucht ist."},
				Handle: m.deleteAction},
			{ActionConfig: metamodel.ActionConfig{Name: "createClauses", Label: "Vertragsklauseln erstellen …", Record: true, FormState: true,
				Fields: []string{"cl_set"}}, Handle: m.createClausesAction},
			{ActionConfig: metamodel.ActionConfig{Name: "renewClauses", Label: "Vertragsklauseln erneuern", Record: true,
				Confirm: "Vertragsklauseln neu aus dem Klauselset kopieren? Die bisherige Kopie wird ersetzt."}, Handle: m.renewClausesAction},
			{ActionConfig: metamodel.ActionConfig{Name: "clauseDocument", Label: "Vertragsdokument (PDF) …", Record: true, FormState: true,
				Fields: []string{"cl_template"}}, Handle: m.clauseDocumentAction},
			{ActionConfig: metamodel.ActionConfig{Name: "deleteClauses", Label: "Vertragsklauseln löschen …", Record: true,
				Fields: []string{"cl_reason"}}, Handle: m.deleteClausesAction},
			{ActionConfig: metamodel.ActionConfig{Name: "copyConditions", Label: "Konditionen kopieren …", Record: true,
				Fields: []string{"target_contract_id", "source_date", "copy_from", "copy_to", "rescale_by"}}, Handle: m.copyConditionsAction},
		},
	}
}

// match: Unter-Objekte hängen über Buchungskreis und Vertragsnummer am Vertrag
// (zusätzliche Felder werden mit übernommen, z. B. die Vertragsart).
func match(extra ...string) map[string]string {
	out := map[string]string{"company_code": "company_code", "contract_id": "contract_id"}
	for _, f := range extra {
		out[f] = f
	}
	return out
}

func (m *Module) checkContract(ctx context.Context, rec, old crud.Record) error {
	cc := crud.Str(rec["company_code"])
	if crud.Str(rec["valid_to"]) == "" {
		rec["valid_to"] = crud.DateMax
	}
	from, err := crud.ParseDate(rec["valid_from"])
	if err != nil {
		return err
	}
	to, err := crud.ParseDate(rec["valid_to"])
	if err != nil {
		return err
	}
	if to < from {
		return crud.Invalid("Ende (%s) liegt vor dem Beginn (%s)", to, from)
	}
	rec["valid_from"], rec["valid_to"] = from, to
	if bs := crud.Str(rec["billing_start"]); bs != "" {
		d, err := crud.ParseDate(bs)
		if err != nil {
			return err
		}
		if d < from {
			return crud.Invalid("Sollstellung ab %s liegt vor dem Beginn %s", d, from)
		}
		rec["billing_start"] = d
	} else {
		rec["billing_start"] = nil
	}
	rec["external_number"] = strings.TrimSpace(crud.Str(rec["external_number"]))
	if err := m.checkPaymentMethod(ctx, rec, old); err != nil {
		return err
	}
	if err := checkMandate(rec); err != nil {
		return err
	}
	rec["changed_at"], rec["changed_by"] = now(), nilIfEmpty(sdk.CallFromContext(ctx).UserID)
	if err := m.checkSuccessor(ctx, rec); err != nil {
		return err
	}
	if old != nil {
		if crud.Str(old["status"]) != statusDraft && (from != crud.Str(old["valid_from"])) {
			return crud.Invalid("Beginn eines aktiven Vertrags ist fest")
		}
		if crud.Str(old["status"]) != statusDraft && to != crud.Str(old["valid_to"]) {
			return crud.Invalid("Ende eines aktiven Vertrags über „Kündigen …“ setzen")
		}
		if rec["external_number"] == "" {
			return crud.Invalid("Externe Vertragsnummer ist Pflicht")
		}
		return nil
	}
	// Neuanlage: Vertragsart, Vertragspartner in der Hauptrolle, Nummern.
	rec["contract_type"] = trimUpper(rec["contract_type"])
	ct, err := m.contractTypeOf(ctx, cc, crud.Str(rec["contract_type"]))
	if err != nil {
		return err
	}
	role, err := m.roleSetting(ctx, cc, ct.MainRole)
	if err != nil {
		return err
	}
	partner := strings.TrimSpace(crud.Str(rec["partner_id"]))
	rec["partner_id"] = nilIfEmpty(partner)
	if partner == "" && ct.PartnerRequired {
		return crud.Invalid("Vertragspartner ist Pflicht (Vertragsart %s)", ct.Code)
	}
	if partner != "" {
		if err := m.requirePartnerRole(ctx, partner, ct.MainRole, role.Name, from, to); err != nil {
			return err
		}
	}
	if ct.AccountRequired && partner != "" {
		if err := m.requirePartnerAccount(ctx, cc, partner, ct.MainRole, "Vertragspartner"); err != nil {
			return err
		}
	}
	if err := m.checkParent(ctx, rec, ct); err != nil {
		return err
	}
	rec["direction"], rec["status"] = ct.Direction, statusDraft
	if crud.Str(rec["currency"]) == "" {
		rec["currency"] = "EUR"
	}
	rec["currency"] = trimUpper(rec["currency"])
	if crud.Str(rec["contract_id"]) != "" {
		return nil // Nummern schon vergeben (Prepare, vor der Transaktion)
	}
	nr, err := numrange.Next(ctx, m.services, numrange.Request{Object: rangeContract, CompanyCode: cc, Key: ct.RangeKey,
		Reference: crud.Str(rec["designation"])})
	if err != nil {
		return unavailable("Nummernkreis", err)
	}
	rec["contract_id"] = nr.Number
	if rec["external_number"] == "" {
		partnerOrDesignation := crud.Str(rec["designation"])
		if partner != "" {
			partnerOrDesignation = m.partnerName(ctx, partner)
		}
		ext, err := m.externalNumber(ctx, cc, ct.Code, partnerOrDesignation, nr.Number)
		if err != nil {
			return err
		}
		rec["external_number"] = ext
	}
	return nil
}

// externalNumber: <Vertragsart>-<3 Buchstaben des Partnernamens (ohne Partner:
// der Bezeichnung)>-<nnn>, die laufende Nummer je Vertragsart und Kürzel aus dem
// Nummernkreis ContractExternal.
func (m *Module) externalNumber(ctx context.Context, cc, typ, name, ref string) (string, error) {
	abbr := nameAbbr(name)
	key := typ + "_" + abbr
	if len(key) > 12 {
		key = key[:12]
	}
	nr, err := numrange.Next(ctx, m.services, numrange.Request{Object: rangeExternal, CompanyCode: cc, Key: key, Reference: ref})
	if err != nil {
		return "", unavailable("Nummernkreis", err)
	}
	return typ + "-" + abbr + "-" + nr.Number, nil
}

// nameAbbr: die ersten drei Buchstaben des Namens, groß, Umlaute ausgeschrieben
// ("Müller" → MUE); zu kurz: mit X aufgefüllt.
func nameAbbr(name string) string {
	r := strings.NewReplacer("ä", "ae", "ö", "oe", "ü", "ue", "Ä", "Ae", "Ö", "Oe", "Ü", "Ue", "ß", "ss")
	var b strings.Builder
	for _, c := range r.Replace(name) {
		if c < unicode.MaxASCII && unicode.IsLetter(c) {
			b.WriteRune(unicode.ToUpper(c))
			if b.Len() == 3 {
				break
			}
		}
	}
	return (b.String() + "XXX")[:3]
}

// afterCreateContract: Der Vertragspartner steht in der Hauptrolle für die
// ganze Laufzeit im Abschnitt Partner (ohne Partner: nichts).
func (m *Module) afterCreateContract(ctx context.Context, rec crud.Record) error {
	cc := crud.Str(rec["company_code"])
	if crud.Str(rec["partner_id"]) == "" {
		return nil
	}
	ct, err := m.contractTypeOf(ctx, cc, crud.Str(rec["contract_type"]))
	if err != nil {
		return err
	}
	_, err = m.db.Exec(ctx, `INSERT INTO contract__partner (company_code, contract_id, role_code, partner_id, valid_from, valid_to, share)
		VALUES (?, ?, ?, ?, ?, ?, ?)`, cc, rec["contract_id"], ct.MainRole, rec["partner_id"], rec["valid_from"], rec["valid_to"], nil)
	return err
}

// contractRow: Kopf eines Vertrags.
type contractRow struct {
	CompanyCode, ID, Type, Status, Direction, Currency, Partner, ValidFrom, ValidTo, Designation string
}

func (m *Module) contractOf(ctx context.Context, cc, id string) (*contractRow, error) {
	res, err := m.db.Query(ctx, `SELECT contract_id, contract_type, status, direction, currency, partner_id, valid_from, valid_to, designation
		FROM contract__contract WHERE company_code = ? AND contract_id = ?`, cc, id)
	if err != nil {
		return nil, err
	}
	if len(res.Rows) == 0 {
		return nil, crud.Invalid("Vertrag %s gibt es im Buchungskreis %s nicht", id, cc)
	}
	r := res.Rows[0]
	from, _ := crud.ParseDate(r[6])
	to, _ := crud.ParseDate(r[7])
	return &contractRow{CompanyCode: cc, ID: crud.Str(r[0]), Type: crud.Str(r[1]), Status: crud.Str(r[2]), Direction: crud.Str(r[3]),
		Currency: crud.Str(r[4]), Partner: crud.Str(r[5]), ValidFrom: from, ValidTo: to, Designation: crud.Str(r[8])}, nil
}

// contractOfID: Vertrag aus der Record-ID "<Buchungskreis>|<Vertragsnummer>".
func (m *Module) contractOfID(ctx context.Context, id string) (*contractRow, error) {
	cc, nr, ok := strings.Cut(id, "|")
	if !ok {
		return nil, crud.Invalid("Vertrag %q: <Buchungskreis>|<Vertragsnummer> erwartet", id)
	}
	return m.contractOf(ctx, cc, nr)
}

// --- Aktivieren ----------------------------------------------------------------------

// ActivateHookData: Daten des Hooks contract.activate.
type ActivateHookData struct {
	CompanyCode  string           `json:"company_code"`
	ContractID   string           `json:"contract_id"`
	ContractType string           `json:"contract_type"`
	Direction    string           `json:"direction"`
	ValidFrom    string           `json:"valid_from"`
	ValidTo      string           `json:"valid_to"`
	Partners     []map[string]any `json:"partners"`
	Objects      []map[string]any `json:"objects"`
}

func (m *Module) activateAction(ctx context.Context, req sdk.Request) (sdk.Response, error) {
	var in struct {
		ID string `json:"id"`
	}
	if err := sdk.Decode(req.Payload, &in); err != nil {
		return sdk.Response{}, err
	}
	c, err := m.contractOfID(ctx, in.ID)
	if err != nil {
		return sdk.Response{}, err
	}
	if err := requireWrite(ctx, "Contract", "activate", c.CompanyCode); err != nil {
		return sdk.Response{}, err
	}
	if c.Status != statusDraft {
		return sdk.Response{}, crud.Invalid("Vertrag %s ist nicht im Entwurf", c.ID)
	}
	ct, err := m.contractTypeOf(ctx, c.CompanyCode, c.Type)
	if err != nil {
		return sdk.Response{}, err
	}
	// Vertragspartner in der Hauptrolle lückenlos über die Laufzeit.
	partners, err := m.db.Query(ctx, `SELECT role_code, partner_id, valid_from, valid_to, share FROM contract__partner
		WHERE company_code = ? AND contract_id = ? ORDER BY valid_from`, c.CompanyCode, c.ID)
	if err != nil {
		return sdk.Response{}, err
	}
	var main [][2]string
	data := ActivateHookData{CompanyCode: c.CompanyCode, ContractID: c.ID, ContractType: c.Type, Direction: c.Direction,
		ValidFrom: c.ValidFrom, ValidTo: c.ValidTo, Partners: []map[string]any{}, Objects: []map[string]any{}}
	for _, r := range partners.Rows {
		f, _ := crud.ParseDate(r[2])
		t, _ := crud.ParseDate(r[3])
		if crud.Str(r[0]) == ct.MainRole {
			main = append(main, [2]string{f, t})
		}
		data.Partners = append(data.Partners, map[string]any{"role_code": r[0], "partner_id": r[1], "valid_from": f, "valid_to": t, "share": r[4]})
	}
	if gap := coverageGap(main, c.ValidFrom, c.ValidTo); gap != "" && ct.PartnerRequired {
		return sdk.Response{}, crud.Invalid("Vertragspartner in der Rolle %s fehlt ab %s", ct.MainRole, gap)
	}
	if ct.AccountRequired {
		if err := m.requireAccounts(ctx, c, ct); err != nil {
			return sdk.Response{}, err
		}
	}
	objects, err := m.db.Query(ctx, `SELECT object_type, object_id, is_main, valid_from, valid_to FROM contract__object
		WHERE company_code = ? AND contract_id = ?`, c.CompanyCode, c.ID)
	if err != nil {
		return sdk.Response{}, err
	}
	if ct.NeedsObject && len(objects.Rows) == 0 {
		return sdk.Response{}, crud.Invalid("Vertragsart %s braucht ein Objekt (Abschnitt Objekte)", ct.Name)
	}
	for _, r := range objects.Rows {
		f, _ := crud.ParseDate(r[3])
		t, _ := crud.ParseDate(r[4])
		data.Objects = append(data.Objects, map[string]any{"object_type": r[0], "object_id": r[1], "is_main": crud.AsBool(r[2]), "valid_from": f, "valid_to": t})
	}
	// Etwas zu berechnen: Konditionen, Darlehens- oder Abschreibungskonditionen.
	conds, err := m.db.Query(ctx, `SELECT (SELECT COUNT(*) FROM contract__condition WHERE company_code = ? AND contract_id = ?)
		+ (SELECT COUNT(*) FROM contract__loan WHERE company_code = ? AND contract_id = ?)
		+ (SELECT COUNT(*) FROM contract__depreciation WHERE company_code = ? AND contract_id = ?)`,
		c.CompanyCode, c.ID, c.CompanyCode, c.ID, c.CompanyCode, c.ID)
	if err != nil {
		return sdk.Response{}, err
	}
	if toInt(conds.Rows[0][0]) == 0 && !ct.WithoutConditions {
		return sdk.Response{}, crud.Invalid("Vertrag %s hat weder Konditionen noch Darlehens- oder Abschreibungskonditionen "+
			"(an der Vertragsart %s einstellbar: „Aktivieren ohne Konditionen erlaubt“)", c.ID, ct.Code)
	}
	res, err := hook.Call(ctx, m.services, hookActivate, hook.PhaseCheck, data)
	if err != nil {
		return sdk.Response{}, err
	}
	if res.HasErrors() {
		return sdk.Response{}, res.Err()
	}
	if _, err := m.db.Exec(ctx, `UPDATE contract__contract SET status = ?, changed_at = ?, changed_by = ? WHERE company_code = ? AND contract_id = ?`,
		statusActive, now(), nilIfEmpty(sdk.CallFromContext(ctx).UserID), c.CompanyCode, c.ID); err != nil {
		return sdk.Response{}, err
	}
	m.pushEvent(ctx, c, "activate", statusActive)
	commit, _ := hook.Call(ctx, m.services, hookActivate, hook.PhaseCommit, data)
	msg := fmt.Sprintf("Vertrag %s ist aktiv", c.ID)
	if w := messagesText(commit.Messages); w != "" {
		msg += " – " + w
	}
	return sdk.Response{Payload: map[string]any{"id": in.ID, "status": statusActive, "message": msg}}, nil
}

// coverageGap: erster Tag in [from, to], den keine der Zeitscheiben abdeckt ("" = lückenlos).
func coverageGap(slices [][2]string, from, to string) string {
	covered := from
	for {
		advanced := false
		for _, s := range slices {
			if s[0] <= covered && s[1] >= covered {
				if s[1] >= to {
					return ""
				}
				covered, advanced = nextDay(s[1]), true
			}
		}
		if !advanced {
			return covered
		}
	}
}

func messagesText(ms []hook.Message) string {
	var out []string
	for _, msg := range ms {
		out = append(out, msg.Text)
	}
	return strings.Join(out, "; ")
}

// --- Kündigen ------------------------------------------------------------------------

func (m *Module) terminateAction(ctx context.Context, req sdk.Request) (sdk.Response, error) {
	var in struct {
		ID   string `json:"id"`
		Data struct {
			NoticeReceived string `json:"notice_received"`
			TerminatedBy   string `json:"terminated_by"`
			Reason         string `json:"termination_reason"`
			ValidTo        string `json:"valid_to"`
		} `json:"data"`
	}
	if err := sdk.Decode(req.Payload, &in); err != nil {
		return sdk.Response{}, err
	}
	c, err := m.contractOfID(ctx, in.ID)
	if err != nil {
		return sdk.Response{}, err
	}
	if err := requireWrite(ctx, "Contract", "terminate", c.CompanyCode); err != nil {
		return sdk.Response{}, err
	}
	if c.Status != statusActive {
		return sdk.Response{}, crud.Invalid("Nur aktive Verträge lassen sich kündigen (Status %s)", c.Status)
	}
	received, err := crud.ParseDate(in.Data.NoticeReceived)
	if err != nil || in.Data.NoticeReceived == "" {
		return sdk.Response{}, crud.Invalid("Eingang der Kündigung ist Pflicht")
	}
	by := strings.ToUpper(strings.TrimSpace(in.Data.TerminatedBy))
	if by != "PARTNER" && by != "US" && by != "MUTUAL" {
		return sdk.Response{}, crud.Invalid("Gekündigt von: Vertragspartner, wir oder einvernehmlich")
	}
	earliest, err := m.earliestEnd(ctx, c, received)
	if err != nil {
		return sdk.Response{}, err
	}
	end := earliest
	if strings.TrimSpace(in.Data.ValidTo) != "" {
		if end, err = crud.ParseDate(in.Data.ValidTo); err != nil {
			return sdk.Response{}, err
		}
	}
	switch {
	case end < c.ValidFrom:
		return sdk.Response{}, crud.Invalid("Ende %s liegt vor dem Vertragsbeginn %s", end, c.ValidFrom)
	case end > c.ValidTo:
		return sdk.Response{}, crud.Invalid("Ende %s liegt nach dem bisherigen Vertragsende %s", end, c.ValidTo)
	case end < earliest && by != "MUTUAL":
		return sdk.Response{}, crud.Invalid("Frühestes Ende nach den Kündigungsregeln: %s (bei Aufhebung „einvernehmlich“ wählen)", earliest)
	}
	err = m.db.InTx(ctx, nil, func(ctx context.Context) error {
		if _, err := m.db.Exec(ctx, `UPDATE contract__contract SET status = ?, valid_to = ?, notice_received = ?, terminated_by = ?, termination_reason = ?,
			changed_at = ?, changed_by = ? WHERE company_code = ? AND contract_id = ?`, statusTerminated, end, received, by,
			nilIfEmpty(strings.TrimSpace(in.Data.Reason)), now(), nilIfEmpty(sdk.CallFromContext(ctx).UserID), c.CompanyCode, c.ID); err != nil {
			return err
		}
		// Zeitscheiben über das neue Ende hinaus enden mit dem Vertrag.
		for _, t := range []string{"contract__partner", "contract__object", "contract__condition", "contract__notice_term"} {
			if _, err := m.db.Exec(ctx, "UPDATE "+t+" SET valid_to = ? WHERE company_code = ? AND contract_id = ? AND valid_to > ? AND valid_from <= ?",
				end, c.CompanyCode, c.ID, end, end); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return sdk.Response{}, err
	}
	c.ValidTo = end
	m.pushEvent(ctx, c, "terminate", statusTerminated)
	return sdk.Response{Payload: map[string]any{"id": in.ID, "status": statusTerminated, "valid_to": end,
		"message": fmt.Sprintf("Vertrag %s gekündigt zum %s (frühestens möglich: %s)", c.ID, end, earliest)}}, nil
}

// earliestEnd: frühestes Vertragsende bei Eingang der Kündigung am received –
// Monatsende nach der Kündigungsfrist (Eingang nach dem Stichtag des Monats
// zählt ab dem Folgemonat), nicht vor Ablauf der Mindestlaufzeit. Die Laufzeit
// zählt seit 0.62.0 ab dem Beginn der Kündigungsregel (z. B. Lieferbeginn, neue
// Police); mit Verlängerungsoption endet der Vertrag danach nur zum Ende eines
// Verlängerungszeitraums (z. B. 5 Jahre Fernwärme, 1 Jahr Versicherung).
func (m *Module) earliestEnd(ctx context.Context, c *contractRow, received string) (string, error) {
	res, err := m.db.Query(ctx, `SELECT notice_period_months, notice_deadline_day, minimum_duration_months, valid_from,
		has_renewal_option, renewal_months FROM contract__notice_term
		WHERE company_code = ? AND contract_id = ? AND valid_from <= ? AND valid_to >= ?`, c.CompanyCode, c.ID, received, received)
	if err != nil {
		return "", err
	}
	if len(res.Rows) == 0 {
		return received, nil // ohne Regeln: jederzeit
	}
	row := res.Rows[0]
	period, deadline, minimum := int(toInt(row[0])), int(toInt(row[1])), int(toInt(row[2]))
	start, err := crud.ParseDate(row[3])
	if err != nil || start == "" {
		start = c.ValidFrom
	}
	renewal := 0
	if crud.AsBool(row[4]) {
		renewal = int(toInt(row[5]))
	}
	r, _ := time.Parse(time.DateOnly, received)
	months := period
	if deadline > 0 && r.Day() > deadline {
		months++
	}
	end := time.Date(r.Year(), r.Month()+time.Month(months)+1, 0, 0, 0, 0, 0, time.UTC) // letzter Tag des Monats
	return termEnd(start, minimum, renewal, end).Format(time.DateOnly), nil
}

// termEnd: frühestes zulässiges Ende ab notice (Ende nach der Kündigungsfrist) –
// Ablauf der Mindestlaufzeit ab start, mit Verlängerung das erste Ende eines
// Verlängerungszeitraums, das nicht vor notice liegt.
func termEnd(start string, minimum, renewal int, notice time.Time) time.Time {
	s, err := time.Parse(time.DateOnly, start)
	if err != nil || (minimum <= 0 && renewal <= 0) {
		return notice
	}
	first := minimum
	if first <= 0 {
		first = renewal
	}
	end := s.AddDate(0, first, -1)
	if renewal <= 0 {
		if end.After(notice) {
			return end
		}
		return notice
	}
	for k := 1; end.Before(notice) && k < 1200; k++ {
		end = s.AddDate(0, first+k*renewal, -1)
	}
	return end
}

func nextDay(d string) string {
	t, err := time.Parse(time.DateOnly, d)
	if err != nil {
		return d
	}
	return t.AddDate(0, 0, 1).Format(time.DateOnly)
}

// pushEvent meldet Statuswechsel (eigene Actions laufen an crud vorbei).
func (m *Module) pushEvent(ctx context.Context, c *contractRow, action, status string) {
	err := events.Push(ctx, m.services, events.Event{Object: "Contract", Action: action, CompanyCode: c.CompanyCode,
		EntityID: c.CompanyCode + "|" + c.ID, Source: Name,
		Data: map[string]any{"id": c.CompanyCode + "|" + c.ID, "contract_type": c.Type, "direction": c.Direction, "status": status,
			"partner_id": c.Partner, "valid_from": c.ValidFrom, "valid_to": c.ValidTo}})
	if err != nil {
		m.log.WarnContext(ctx, "SystemEvent nicht gemeldet", "contract", c.ID, "err", err.Error())
	}
}

// --- Kündigungsregeln ----------------------------------------------------------------

func (m *Module) noticeTerm() *crud.Entity {
	return &crud.Entity{
		Object: "ContractNoticeTerm", Title: "Kündigungsregeln", Icon: "icon-calendar", Table: "contract__notice_term", Section: "Verträge",
		Keys: []string{"company_code", "contract_id", "valid_from"}, TimeSlice: true, Order: "company_code, contract_id, valid_from",
		Filters: []string{"company_code", "contract_id"},
		Events:  true, CompanyCodeField: "company_code", EventFields: []string{"contract_id", "valid_from", "valid_to"},
		Fields: crud.WithTimeSlice(
			crud.Field{Key: "company_code", Label: "Buchungskreis", Short: "BuKr", Type: tText, Required: true, Listable: true, Immutable: true, Lookup: lookupCC},
			crud.Field{Key: "contract_id", Label: "Vertrag", Type: tText, Required: true, Listable: true, Immutable: true, Lookup: contractLookup},
			crud.Field{Key: "notice_period_months", Label: "Kündigungsfrist (Monate)", Short: "Kündigung", Type: tNum, Required: true, Listable: true},
			crud.Field{Key: "notice_deadline_day", Label: "Eingang bis zum … Tag des Monats", Help: "0 = egal", Short: "Stichtag", Type: tNum, Listable: true},
			crud.Field{Key: "minimum_duration_months", Label: "Mindestlaufzeit (Monate)", Help: "Zählt ab „Gültig ab“ dieser Regel (Beginn der Laufzeit, z. B. Lieferbeginn oder neue Police)", Short: "Laufzeit", Type: tNum, Listable: true},
			crud.Field{Key: "has_renewal_option", Label: "Verlängerungsoption", Help: "Verlängert sich der Vertrag nach der Mindestlaufzeit um feste Zeiträume, ist eine Kündigung nur zu deren Ende möglich", Short: "Verlängerung", Type: tBool, Listable: true},
			crud.Field{Key: "renewal_months", Label: "Verlängerung um (Monate)", Help: "Z. B. 12 = jährlich; ohne Mindestlaufzeit zählen die Zeiträume ab „Gültig ab“", Type: tNum},
		),
		Access: &crud.Access{Object: "Contract", Records: true, CompanyCode: "company_code"},
		CheckRecord: func(ctx context.Context, action string, rec crud.Record) error {
			return requireWrite(ctx, "Contract", action, crud.Str(rec["company_code"]))
		},
		Validate: func(ctx context.Context, rec, _ crud.Record) error {
			c, err := m.contractOf(ctx, crud.Str(rec["company_code"]), crud.Str(rec["contract_id"]))
			if err != nil {
				return err
			}
			for k, def := range map[string]int64{"notice_period_months": 3, "notice_deadline_day": 3, "minimum_duration_months": 0, "renewal_months": 0} {
				if rec[k] == nil || crud.Str(rec[k]) == "" {
					rec[k] = def
				}
				if toInt(rec[k]) < 0 {
					return crud.Invalid("%s darf nicht negativ sein", k)
				}
			}
			if rec["has_renewal_option"] == nil {
				rec["has_renewal_option"] = false
			}
			if d := toInt(rec["notice_deadline_day"]); d > 31 {
				return crud.Invalid("Stichtag 0 bis 31")
			}
			return within("Kündigungsregel", crud.Str(rec["valid_from"]), endAtContract(rec, c), c)
		},
	}
}

// contractLookup: Auswahl eines Vertrags im Buchungskreis.
var contractLookup = &metamodel.Lookup{Object: "Contract", ValueField: "contract_id", LabelFields: []string{"designation"},
	Filters: map[string]string{"company_code": "company_code"}}

// requireAccounts: Vertragspartner in der Rolle der Vertragsart und
// abweichende Zahler der Konditionen haben ein Partnerkonto im Buchungskreis.
func (m *Module) requireAccounts(ctx context.Context, c *contractRow, ct *typeRow) error {
	res, err := m.db.Query(ctx, `SELECT DISTINCT partner_id, 'Vertragspartner' FROM contract__partner
		WHERE company_code = ? AND contract_id = ? AND role_code = ?
		UNION SELECT DISTINCT payer_id, 'Zahler' FROM contract__condition
		WHERE company_code = ? AND contract_id = ? AND payer_id IS NOT NULL AND payer_id <> ''`,
		c.CompanyCode, c.ID, ct.MainRole, c.CompanyCode, c.ID)
	if err != nil {
		return err
	}
	for _, r := range res.Rows {
		if err := m.requirePartnerAccount(ctx, c.CompanyCode, crud.Str(r[0]), ct.MainRole, crud.Str(r[1])); err != nil {
			return err
		}
	}
	return nil
}

// checkSuccessor: Folgevertrag (seit 0.44.0) – ein anderer Vertrag desselben Buchungskreises.
func (m *Module) checkSuccessor(ctx context.Context, rec crud.Record) error {
	next := strings.TrimSpace(crud.Str(rec["successor_contract_id"]))
	rec["successor_contract_id"] = nilIfEmpty(next)
	if next == "" {
		return nil
	}
	if next == crud.Str(rec["contract_id"]) {
		return crud.Invalid("Folgevertrag: ein anderer Vertrag als dieser")
	}
	_, err := m.contractOf(ctx, crud.Str(rec["company_code"]), next)
	return err
}

// checkParent: Bezugsvertrag – Pflicht, wenn die Vertragsart Bezugsvertragsarten
// nennt (z. B. Kaution → Mietvertrag; „Bezugsvertrag Pflicht“ aus: nur erlaubt,
// z. B. späterer Kauf → erster Kauf), sonst nicht erlaubt; gleicher Buchungskreis.
func (m *Module) checkParent(ctx context.Context, rec crud.Record, ct *typeRow) error {
	parent := strings.TrimSpace(crud.Str(rec["parent_contract_id"]))
	rec["parent_contract_id"] = nilIfEmpty(parent)
	if len(ct.ParentTypes) == 0 {
		if parent != "" {
			return crud.Invalid("Vertragsart %s hat keinen Bezugsvertrag (Vertragsarten → Bezugsvertrag)", ct.Name)
		}
		return nil
	}
	if parent == "" && !ct.ParentRequired {
		return nil
	}
	if parent == "" {
		return crud.Invalid("Vertragsart %s braucht einen Bezugsvertrag der Art %s", ct.Name, strings.Join(ct.ParentTypes, ", "))
	}
	p, err := m.contractOf(ctx, crud.Str(rec["company_code"]), parent)
	if err != nil {
		return err
	}
	if !slices.Contains(ct.ParentTypes, p.Type) {
		return crud.Invalid("Bezugsvertrag %s ist ein Vertrag der Art %s – erlaubt: %s", parent, p.Type, strings.Join(ct.ParentTypes, ", "))
	}
	return nil
}
