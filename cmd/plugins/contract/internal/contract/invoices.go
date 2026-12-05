package contract

import (
	"context"
	"fmt"
	"strings"

	"github.com/coremesh-labs/coremesh/pkg/sdk"
	"github.com/coremesh-labs/coremesh/pkg/sdk/crud"
	"github.com/coremesh-labs/coremesh/pkg/sdk/docservice"
	"github.com/coremesh-labs/coremesh/pkg/sdk/events"
	"github.com/coremesh-labs/coremesh/pkg/sdk/metamodel"
)

// Rechnungen zum Vertrag (seit 0.61.0): eine Rechnung bzw. Gutschrift des
// Vertragspartners direkt am Vertrag buchen – ohne das Modul Beschaffung (Privat-
// Edition: Stromrechnung, Nebenkostenabrechnung des Vermieters, Beitragsbescheid).
//
//   - Erfasst werden Belegdatum, Rechnungsnummer, Betrag (brutto; negativ =
//     Gutschrift bzw. Guthaben), Sachkonto und Text; Partner, Rolle, Währung, Vertrag
//     und Objekt kommen aus dem Vertrag. Sachkonto leer = das eine Sachkonto der
//     heute gültigen Konditionen.
//   - „Buchen“: Verbindlichkeit (wir zahlen) – Aufwand an Kreditor (Belegart der
//     Sollstellung der Vertragsart, sonst KR; Gutschrift KG); Forderung – Debitor an
//     Ertrag (DR/DG). Abstimmkonto aus den Buchungskreisdaten des Partners in der
//     Rolle der Vertragsart. Kontierung Vertrag und Hauptobjekt, soweit der Feldstatus
//     des Kontos sie zulässt. Der offene Posten wird mit der Zahlung ausgeglichen.
//   - Keine Buchung ohne Beleg: ein Dokument muss an der Rechnung hängen (Feld
//     DMS-Dokument oder Abschnitt Dokumente).
//   - „Rechnung buchen …“ am Vertrag erfasst und bucht in einem Schritt; die
//     Oberfläche zeigt die Aktion nur ohne Beschaffung (dort „Eingangsrechnung
//     erfassen …“).
//   - „Stornieren …“ storniert den Beleg im Hauptbuch.

const (
	invoiceObject    = "ContractInvoice"
	invoiceOpen      = "OPEN"
	invoicePosted    = "POSTED"
	invoiceCancelled = "CANCELLED"
	postInvoiceName  = "postInvoice"
)

var invoiceStatusOptions = []metamodel.Option{{Value: invoiceOpen, Label: "erfasst", Tone: metamodel.ToneAttention},
	{Value: invoicePosted, Label: "gebucht", Tone: metamodel.ToneSuccess}, {Value: invoiceCancelled, Label: "storniert", Tone: metamodel.ToneMuted}}

// defaultObjectPosting: Kontierungsfeld je Objektart, wenn der Katalog ObjectPosting
// (Beschaffung) fehlt oder die Art nicht nennt – wie contract-billing; Objekte
// (Plugin asset) in die eigene Spalte.
var defaultObjectPosting = map[string]string{"RentObject": "rent_object_id", "Building": "dimension_custom_1",
	"BusinessEntity": "dimension_custom_2", "Asset": "asset_id"}

var invoiceSection = metamodel.SectionDefinition{Key: "rechnungen", Title: "Rechnungen", Collapsed: true,
	Relation: &metamodel.Relation{Object: invoiceObject, ForeignKey: "contract_id", Match: match(),
		Columns: []string{"invoice_date", "reference", "amount", "account_number", "status", "posted_document_number"}}}

var dmsLookup = &metamodel.Lookup{Object: "DmsDocument", ValueField: "id", LabelFields: []string{"name"},
	Columns: []string{"doc_date", "name", "title", "doc_type", "status"}}

// dmsPartnerLookup: im Formular „Rechnung buchen …“ nur Dokumente des Partners (Feld ci_partner).
var dmsPartnerLookup = &metamodel.Lookup{Object: "DmsDocument", ValueField: "id", LabelFields: []string{"name"},
	Columns: []string{"doc_date", "name", "title", "doc_type", "status"}, Filters: map[string]string{"partner_id": "ci_partner"}}

func (m *Module) invoice() *crud.Entity {
	return &crud.Entity{
		Object: invoiceObject, Title: "Rechnungen zum Vertrag", Icon: "icon-file", Table: "contract__invoice", Section: "Verträge",
		Keys: []string{"id"}, Surrogate: true, Order: "invoice_date DESC, changed_at DESC", TitleField: "item_text", Events: true,
		Filters: []string{"company_code", "contract_id", "status"}, Search: []string{"reference", "item_text"},
		Fields: []crud.Field{
			{Key: "id", Label: "ID", Type: tText, ReadOnly: true},
			{Key: "company_code", Label: "Buchungskreis", Short: "BuKr", Type: tText, Required: true, Listable: true, Immutable: true, Lookup: lookupCC},
			{Key: "contract_id", Label: "Vertrag", Type: tText, Required: true, Listable: true, Immutable: true, Lookup: contractLookup},
			{Key: "invoice_date", Label: "Belegdatum", Help: "Datum auf der Rechnung", Short: "Datum", Type: tDate, Required: true, Listable: true},
			{Key: "posting_date", Label: "Buchungsdatum", Help: "Leer = Belegdatum", Type: tDate},
			{Key: "reference", Label: "Rechnungsnummer", Help: "Nummer auf der Rechnung des Partners", Short: "Rechnungsnr.", Type: tText, Listable: true},
			{Key: "amount", Label: "Betrag (brutto)", Help: "Wie auf der Rechnung zu zahlen; negativ = Gutschrift bzw. Guthaben", Short: "Betrag",
				Type: tText, Required: true, Listable: true},
			{Key: "currency", Label: "Währung", Help: "Die des Vertrags", Short: "Währ.", Type: tText, ReadOnly: true},
			{Key: "account_number", Label: "Sachkonto", Help: "Aufwand bzw. Ertrag; leer = das Sachkonto der Konditionen des Vertrags", Short: "Konto",
				Type: tText, Listable: true, Lookup: glLookup},
			{Key: "item_text", Label: "Text", Help: "Leer = Bezeichnung des Vertrags", Short: "Text", Type: tText, Listable: true},
			{Key: "dms_document", Label: "DMS-Dokument", Help: "Die Rechnung im DMS; sie bekommt den Bezug zur Rechnung und zum Beleg", Short: "Dokument",
				Type: tText, Lookup: dmsLookup},
			{Key: "status", Label: "Status", Type: tSel, ReadOnly: true, Listable: true, Options: invoiceStatusOptions},
			{Key: "document_type", Label: "Belegart", Type: tText, ReadOnly: true},
			{Key: "posted_document_id", Label: "Beleg", Type: tText, ReadOnly: true,
				Lookup: &metamodel.Lookup{Object: "JournalEntry", ValueField: "id", LabelFields: []string{"document_number"}}},
			{Key: "posted_document_number", Label: "Belegnummer", Short: "Beleg", Type: tText, ReadOnly: true, Listable: true},
			{Key: "reversal_document_id", Label: "Stornobeleg", Type: tText, ReadOnly: true,
				Lookup: &metamodel.Lookup{Object: "JournalEntry", ValueField: "id", LabelFields: []string{"document_number"}}},
			{Key: "reversal_date", Label: "Storno zum", Help: "Buchungsdatum des Stornobelegs", Type: tDate, ActionOnly: true},
			// Für das DMS: Objekt des Dokuments (Objekt-Ebene im Archiv)
			{Key: "object_type", Label: "Objektart", Type: tText, Virtual: true, ReadOnly: true},
			{Key: "object_id", Label: "Objekt", Type: tText, Virtual: true, ReadOnly: true},
			{Key: "changed_by", Label: "Geändert von", Type: tText, ReadOnly: true, Lookup: crud.LookupUser},
			{Key: "changed_at", Label: "Geändert am", Type: tText, ReadOnly: true},
		},
		Sections: []metamodel.SectionDefinition{
			{Key: "kopf", Title: "Rechnung", Fields: []string{"company_code", "contract_id", "invoice_date", "reference", "amount", "currency",
				"account_number", "item_text", "dms_document", "posting_date"}},
			{Key: "buchung", Title: "Buchung", Fields: []string{"status", "document_type", "posted_document_id", "posted_document_number", "reversal_document_id"}},
			{Key: "dokumente", Title: "Dokumente", Collapsed: true, Documents: true},
			{Key: "protokoll", Title: "Protokoll", Collapsed: true, Fields: []string{"changed_by", "changed_at", "id"}},
		},
		Actions: []crud.Action{
			{ActionConfig: metamodel.ActionConfig{Name: "post", Label: "Buchen", Record: true,
				Confirm: "Rechnung jetzt buchen? Danach ist sie nicht mehr änderbar."}, Handle: m.invoicePostAction},
			{ActionConfig: metamodel.ActionConfig{Name: "cancel", Label: "Stornieren …", Record: true, Fields: []string{"reversal_date"}},
				Handle: m.invoiceCancelAction},
		},
		Access: &crud.Access{Object: "Contract", Records: true, CompanyCode: "company_code"},
		CheckRecord: func(ctx context.Context, action string, rec crud.Record) error {
			if action == "get" || action == "list" {
				return nil
			}
			if action == "update" && crud.Str(rec["status"]) != invoiceOpen && crud.Str(rec["status"]) != "" {
				return crud.Invalid("Rechnung ist %s und nicht mehr änderbar", statusLabel(crud.Str(rec["status"])))
			}
			return requireWrite(ctx, "Contract", "post", crud.Str(rec["company_code"]))
		},
		Validate:    m.checkInvoice,
		AfterCreate: m.linkInvoiceDocument,
		AfterUpdate: m.linkInvoiceDocument,
		Decorate: func(ctx context.Context, rec crud.Record) error {
			if t, id := m.invoiceObjectOf(ctx, crud.Str(rec["company_code"]), crud.Str(rec["contract_id"])); id != "" {
				rec["object_type"], rec["object_id"] = t, id
			}
			rec["_locked"] = crud.Str(rec["status"]) != invoiceOpen
			return nil
		},
	}
}

func statusLabel(s string) string {
	for _, o := range invoiceStatusOptions {
		if o.Value == s {
			return o.Label
		}
	}
	return s
}

func (m *Module) checkInvoice(ctx context.Context, rec, old crud.Record) error {
	cc := crud.Str(rec["company_code"])
	c, err := m.contractOf(ctx, cc, crud.Str(rec["contract_id"]))
	if err != nil {
		return err
	}
	if old == nil {
		rec["status"] = invoiceOpen
	}
	rec["currency"] = c.Currency
	dec := m.currencyDecimals(ctx, c.Currency)
	n, err := parseAmount(crud.Str(rec["amount"]), dec)
	if err != nil {
		return crud.Invalid("%v", err)
	}
	if n == 0 {
		return crud.Invalid("Betrag 0 – nichts zu buchen")
	}
	rec["amount"] = formatAmount(n, dec)
	acc := strings.TrimSpace(crud.Str(rec["account_number"]))
	if acc == "" {
		if acc = m.invoiceAccount(ctx, cc, c.ID); acc == "" {
			return crud.Invalid("Sachkonto: die Konditionen des Vertrags nennen keines bzw. mehrere – bitte angeben")
		}
	}
	if recon, err := m.reconciliationType(ctx, cc, acc); err != nil {
		return crud.Invalid("Sachkonto %s: %v", acc, err)
	} else if recon != "NONE" && recon != "" {
		return crud.Invalid("Sachkonto %s ist ein Abstimmkonto – Aufwand bzw. Ertrag angeben", acc)
	}
	rec["account_number"] = acc
	for _, k := range []string{"reference", "item_text", "posting_date", "dms_document"} {
		rec[k] = nilIfEmpty(strings.TrimSpace(crud.Str(rec[k])))
	}
	if ref := crud.Str(rec["reference"]); ref != "" {
		dup := m.text(ctx, `SELECT id FROM contract__invoice WHERE company_code = ? AND contract_id = ? AND reference = ? AND status <> ? AND id <> ?`,
			cc, c.ID, ref, invoiceCancelled, crud.Str(rec["id"]))
		if dup != "" {
			return crud.Invalid("Rechnungsnummer %s ist am Vertrag %s schon erfasst", ref, c.ID)
		}
	}
	rec["changed_at"], rec["changed_by"] = now(), nilIfEmpty(sdk.CallFromContext(ctx).UserID)
	return nil
}

// invoiceAccount: das eine Sachkonto der heute gültigen Konditionen (eigenes Konto
// der Kondition, sonst Kontenfindung der Vertragsart); "" bei keinem oder mehreren.
func (m *Module) invoiceAccount(ctx context.Context, cc, contract string) string {
	res, err := m.db.Query(ctx, `SELECT DISTINCT COALESCE(k.account_number, a.account_number) FROM contract__condition k
		LEFT JOIN contract__account a ON a.company_code = k.company_code AND a.contract_type = k.contract_type
			AND a.condition_type = k.condition_type AND a.is_active = ? AND a.is_default = ?
		WHERE k.company_code = ? AND k.contract_id = ? AND k.valid_from <= ? AND k.valid_to >= ?`,
		true, true, cc, contract, crud.KeyDate(ctx), crud.KeyDate(ctx))
	if err != nil || len(res.Rows) != 1 {
		return ""
	}
	return crud.Str(res.Rows[0][0])
}

// invoiceObjectOf: Hauptobjekt des Vertrags heute (sonst das zuletzt gültige).
func (m *Module) invoiceObjectOf(ctx context.Context, cc, contract string) (string, string) {
	res, err := m.db.Query(ctx, `SELECT object_type, object_id FROM contract__object WHERE company_code = ? AND contract_id = ? AND is_main = ?
		ORDER BY CASE WHEN valid_from <= ? AND valid_to >= ? THEN 0 ELSE 1 END, valid_to DESC LIMIT 1`,
		cc, contract, true, crud.KeyDate(ctx), crud.KeyDate(ctx))
	if err != nil || len(res.Rows) == 0 {
		return "", ""
	}
	return crud.Str(res.Rows[0][0]), crud.Str(res.Rows[0][1])
}

// deferLink: „Rechnung buchen …“ legt den Bezug erst nach der Buchung an – scheitert
// sie, bleibt im DMS kein Bezug auf eine Rechnung, die es nicht gibt.
type deferLink struct{}

// linkInvoiceDocument: Bezug des DMS-Dokuments zur Rechnung (ohne DMS: nichts).
func (m *Module) linkInvoiceDocument(ctx context.Context, rec crud.Record) error {
	if doc := crud.Str(rec["dms_document"]); doc != "" && ctx.Value(deferLink{}) == nil {
		m.dmsRef(ctx, doc, invoiceObject, crud.Str(rec["id"]))
	}
	return nil
}

// dmsRef: Bezug am DMS-Dokument; ein schon vorhandener oder ein fehlendes DMS ist kein Fehler.
func (m *Module) dmsRef(ctx context.Context, doc, object, key string) {
	if _, err := m.services.Call(ctx, "DmsDocument", "addRef", map[string]any{"id": doc,
		"data": map[string]any{"ref_object": object, "ref_key": key}}); err != nil {
		m.log.InfoContext(ctx, "Bezug im DMS nicht angelegt", "document", doc, "object", object, "key", key, "err", err.Error())
	}
}

type invoiceRow struct {
	ID, CompanyCode, Contract, Date, PostingDate, Reference, Amount, Currency, Account, Text, DmsDoc, Status, DocumentID, DocumentNumber string
}

func (m *Module) invoiceOf(ctx context.Context, id string) (*invoiceRow, error) {
	res, err := m.db.Query(ctx, `SELECT id, company_code, contract_id, invoice_date, posting_date, reference, amount, currency, account_number,
		item_text, dms_document, status, posted_document_id, posted_document_number FROM contract__invoice WHERE id = ?`, id)
	if err != nil {
		return nil, err
	}
	if len(res.Rows) == 0 {
		return nil, fmt.Errorf("%w: Rechnung %s", sdk.ErrNotFound, id)
	}
	r := res.Rows[0]
	s := func(i int) string { return crud.Str(r[i]) }
	return &invoiceRow{ID: s(0), CompanyCode: s(1), Contract: s(2), Date: dateOf(s(3)), PostingDate: dateOf(s(4)), Reference: s(5), Amount: s(6),
		Currency: s(7), Account: s(8), Text: s(9), DmsDoc: s(10), Status: s(11), DocumentID: s(12), DocumentNumber: s(13)}, nil
}

// hasDocument: Beleg vorhanden – DMS-Dokument im Feld oder ein Verweis an der Rechnung.
func (m *Module) hasDocument(ctx context.Context, inv *invoiceRow) bool {
	if inv.DmsDoc != "" {
		return true
	}
	l, err := docservice.New(m.services).List(ctx, docservice.ListRequest{EntityType: invoiceObject, EntityID: inv.ID})
	return err == nil && len(l.Items) > 0
}

func (m *Module) invoicePostAction(ctx context.Context, req sdk.Request) (sdk.Response, error) {
	var in struct {
		ID string `json:"id"`
	}
	if err := sdk.Decode(req.Payload, &in); err != nil {
		return sdk.Response{}, err
	}
	inv, err := m.invoiceOf(ctx, in.ID)
	if err != nil {
		return sdk.Response{}, err
	}
	var out map[string]any
	err = m.db.InTx(ctx, nil, func(ctx context.Context) error {
		var err error
		out, err = m.postInvoice(ctx, inv)
		return err
	})
	if err != nil {
		return sdk.Response{}, err
	}
	m.afterInvoicePosted(ctx, inv, out, false)
	return sdk.Response{Payload: out}, nil
}

// postInvoice: Vorerfassung mit zwei Positionen anlegen und buchen, Rechnung vermerken.
func (m *Module) postInvoice(ctx context.Context, inv *invoiceRow) (map[string]any, error) {
	if err := requireWrite(ctx, "Contract", "post", inv.CompanyCode); err != nil {
		return nil, err
	}
	if inv.Status != invoiceOpen {
		return nil, crud.Invalid("Rechnung ist %s", statusLabel(inv.Status))
	}
	if !m.hasDocument(ctx, inv) {
		return nil, crud.Invalid("Keine Buchung ohne Beleg: die Rechnung im DMS wählen (Feld DMS-Dokument) bzw. unter Dokumente anhängen")
	}
	c, err := m.contractOf(ctx, inv.CompanyCode, inv.Contract)
	if err != nil {
		return nil, err
	}
	ct, err := m.contractTypeOf(ctx, inv.CompanyCode, c.Type)
	if err != nil {
		return nil, err
	}
	if c.Partner == "" {
		return nil, crud.Invalid("Vertrag %s hat keinen Vertragspartner", c.ID)
	}
	recon, err := m.partnerRecon(ctx, inv.CompanyCode, c.Partner, ct.MainRole)
	if err != nil {
		return nil, err
	}
	dec := m.currencyDecimals(ctx, inv.Currency)
	amount, err := parseAmount(inv.Amount, dec)
	if err != nil {
		return nil, crud.Invalid("%v", err)
	}
	credit := amount < 0
	if credit {
		amount = -amount
	}
	payable := c.Direction == dirPayable
	docType := m.invoiceDocType(ctx, inv.CompanyCode, c.Type, payable, credit)
	// Seiten: Verbindlichkeit – Aufwand Soll, Kreditor Haben; Forderung umgekehrt; Gutschrift dreht.
	expSide, partnerSide := "S", "H"
	if payable == credit {
		expSide, partnerSide = "H", "S"
	}
	partnerField := "sd_customer_id"
	if payable {
		partnerField = "supplier_id"
	}
	text := firstNonEmpty(inv.Text, c.Designation)
	kont := map[string]string{"rent_contract_id": c.ID, partnerField: c.Partner}
	if t, id := m.invoiceObjectOf(ctx, inv.CompanyCode, c.ID); id != "" {
		if f := m.objectPostingField(ctx, inv.CompanyCode, t); f != "" {
			kont[f] = id
		}
	}
	posting := firstNonEmpty(inv.PostingDate, inv.Date)
	header := strings.TrimSpace("Rechnung " + inv.Reference + " " + c.ID)
	draft, err := m.services.Call(ctx, "JournalDraft", "create", map[string]any{"data": map[string]any{
		"company_code_id": inv.CompanyCode, "document_type": docType, "posting_date": posting, "document_date": inv.Date,
		"currency": inv.Currency, "header_text": header, "reference": nilIfEmpty(inv.Reference)}})
	if err != nil {
		return nil, unavailable("Hauptbuch", err)
	}
	draftID := fieldOf(draft.Payload, "id")
	fs := fieldStatus{m: m, cc: inv.CompanyCode, groups: map[string]map[string]bool{}}
	for _, l := range []struct{ acc, side string }{{inv.Account, expSide}, {recon, partnerSide}} {
		data := map[string]any{"draft_id": draftID, "account_number": l.acc, "shkzg": l.side, "amount": formatAmount(amount, dec), "item_text": text}
		allowed, err := fs.allowed(ctx, l.acc)
		if err != nil {
			return nil, err
		}
		for k, v := range kont {
			if allowed[k] {
				data[k] = v
			}
		}
		if _, err := m.services.Call(ctx, "JournalDraftItem", "create", map[string]any{"data": data}); err != nil {
			return nil, fmt.Errorf("Position %s: %w", l.acc, err)
		}
	}
	res, err := m.services.Call(ctx, "JournalDraft", "post", map[string]any{"id": draftID})
	if err != nil {
		return nil, err
	}
	docID, docNo := fieldOf(res.Payload, "id"), fieldOf(res.Payload, "document_number")
	if _, err := m.db.Exec(ctx, `UPDATE contract__invoice SET status = ?, document_type = ?, posted_document_id = ?, posted_document_number = ?,
		changed_at = ?, changed_by = ? WHERE id = ?`, invoicePosted, docType, nilIfEmpty(docID), nilIfEmpty(docNo), now(),
		nilIfEmpty(sdk.CallFromContext(ctx).UserID), inv.ID); err != nil {
		return nil, err
	}
	what := "Rechnung"
	if credit {
		what = "Gutschrift"
	}
	return map[string]any{"id": inv.ID, "entry_id": docID, "document_number": docNo, "draft_id": draftID,
		"message": fmt.Sprintf("%s gebucht: Beleg %s (%s %s %s, Konto %s an %s)", what, docNo, docType, formatAmount(amount, dec), inv.Currency, inv.Account, recon)}, nil
}

// afterInvoicePosted: Bezug des DMS-Dokuments zum Beleg, Event.
func (m *Module) afterInvoicePosted(ctx context.Context, inv *invoiceRow, out map[string]any, linkInvoice bool) {
	if inv.DmsDoc != "" && linkInvoice {
		m.dmsRef(ctx, inv.DmsDoc, invoiceObject, inv.ID)
	}
	if inv.DmsDoc != "" && crud.Str(out["entry_id"]) != "" {
		m.dmsRef(ctx, inv.DmsDoc, "JournalEntry", crud.Str(out["entry_id"]))
	}
	if err := events.Push(ctx, m.services, events.Event{Object: invoiceObject, Action: "post", CompanyCode: inv.CompanyCode, EntityID: inv.ID, Source: Name,
		Data: map[string]any{"contract_id": inv.Contract, "posted_document_id": out["entry_id"], "document_number": out["document_number"]}}); err != nil {
		m.log.WarnContext(ctx, "SystemEvent nicht gemeldet", "invoice", inv.ID, "err", err.Error())
	}
}

func (m *Module) invoiceCancelAction(ctx context.Context, req sdk.Request) (sdk.Response, error) {
	var in struct {
		ID   string `json:"id"`
		Data struct {
			Date string `json:"reversal_date"`
		} `json:"data"`
	}
	if err := sdk.Decode(req.Payload, &in); err != nil {
		return sdk.Response{}, err
	}
	inv, err := m.invoiceOf(ctx, in.ID)
	if err != nil {
		return sdk.Response{}, err
	}
	if err := requireWrite(ctx, "Contract", "post", inv.CompanyCode); err != nil {
		return sdk.Response{}, err
	}
	switch inv.Status {
	case invoiceOpen:
		return sdk.Response{}, crud.Invalid("Rechnung ist nicht gebucht – ändern oder inaktivieren statt stornieren")
	case invoiceCancelled:
		return sdk.Response{}, crud.Invalid("Rechnung ist schon storniert")
	}
	d := strings.TrimSpace(in.Data.Date)
	if d == "" {
		return sdk.Response{}, crud.Invalid("„Storno zum“ ist Pflicht")
	}
	var msg string
	err = m.db.InTx(ctx, nil, func(ctx context.Context) error {
		res, err := m.services.Call(ctx, "JournalEntry", "reverse", map[string]any{"id": inv.DocumentID,
			"data": map[string]any{"posting_date": d, "header_text": "Storno Rechnung " + inv.Reference}})
		if err != nil {
			return err
		}
		msg = fmt.Sprintf("Rechnung storniert, Stornobeleg %s", fieldOf(res.Payload, "document_number"))
		_, err = m.db.Exec(ctx, `UPDATE contract__invoice SET status = ?, reversal_document_id = ?, changed_at = ?, changed_by = ? WHERE id = ?`,
			invoiceCancelled, nilIfEmpty(fieldOf(res.Payload, "id")), now(), nilIfEmpty(sdk.CallFromContext(ctx).UserID), inv.ID)
		return err
	})
	if err != nil {
		return sdk.Response{}, err
	}
	return sdk.Response{Payload: map[string]any{"id": inv.ID, "message": msg}}, nil
}

// invoiceDocType: Belegart der Vertragsart (Sollstellung bzw. Gutschrift), sonst KR/KG bzw. DR/DG.
func (m *Module) invoiceDocType(ctx context.Context, cc, typ string, payable, credit bool) string {
	col, def := "posting_document_type", map[bool]string{true: "KR", false: "DR"}[payable]
	if credit {
		col, def = "credit_document_type", map[bool]string{true: "KG", false: "DG"}[payable]
	}
	return firstNonEmpty(m.text(ctx, `SELECT `+col+` FROM contract__contract_type WHERE company_code = ? AND code = ?`, cc, typ), def)
}

// partnerRecon: Abstimmkonto des Partners in der Rolle (Buchungskreisdaten).
func (m *Module) partnerRecon(ctx context.Context, cc, partner, role string) (string, error) {
	resp, err := m.services.Call(ctx, "PartnerCompanyCode", "list", map[string]any{"query": map[string]any{
		"bp_id": partner, "company_code": cc, "role_code": role}})
	if err != nil {
		return "", unavailable("Partnermodul", err)
	}
	var out struct {
		Items []struct {
			Account      string `json:"reconciliation_account"`
			PostingBlock bool   `json:"posting_block"`
		} `json:"items"`
	}
	if err := sdk.Decode(resp.Payload, &out); err != nil {
		return "", err
	}
	if len(out.Items) == 0 || out.Items[0].Account == "" {
		return "", crud.Invalid("Vertragspartner %s hat in der Rolle %s keine Buchungskreisdaten im Buchungskreis %s (Abstimmkonto) – "+
			"im Partnermodul unter „Buchungskreisdaten“ ergänzen", m.partnerLabel(ctx, partner), role, cc)
	}
	if out.Items[0].PostingBlock {
		return "", crud.Invalid("Vertragspartner %s: Buchungssperre im Buchungskreis %s", m.partnerLabel(ctx, partner), cc)
	}
	return out.Items[0].Account, nil
}

// objectPostingField: Kontierungsfeld der Objektart (Katalog ObjectPosting, sonst Standard).
func (m *Module) objectPostingField(ctx context.Context, cc, typ string) string {
	resp, err := m.services.Call(ctx, "ObjectPosting", "list", map[string]any{"query": map[string]any{"company_code": cc}})
	if err == nil {
		var out struct {
			Items []struct {
				Type  string `json:"object_type"`
				Field string `json:"ledger_field"`
			} `json:"items"`
		}
		if sdk.Decode(resp.Payload, &out) == nil {
			for _, it := range out.Items {
				if it.Type == typ && it.Field != "" {
					return it.Field
				}
			}
		}
	}
	return defaultObjectPosting[typ]
}

// fieldStatus: Kontierungsfelder, die der Feldstatus des Kontos zulässt.
type fieldStatus struct {
	m      *Module
	cc     string
	groups map[string]map[string]bool
}

func (f *fieldStatus) allowed(ctx context.Context, account string) (map[string]bool, error) {
	resp, err := f.m.services.Call(ctx, "GLAccountCompany", "list", map[string]any{"query": map[string]any{"company_code_id": f.cc, "account_number": account}})
	if err != nil {
		return nil, unavailable("Hauptbuch", err)
	}
	var acc struct {
		Items []struct {
			AccountNumber string `json:"account_number"`
			Group         string `json:"field_status_group"`
		} `json:"items"`
	}
	if err := sdk.Decode(resp.Payload, &acc); err != nil {
		return nil, err
	}
	group := "STD"
	for _, it := range acc.Items {
		if sameAccount(it.AccountNumber, account) && it.Group != "" {
			group = it.Group
		}
	}
	if a, ok := f.groups[group]; ok {
		return a, nil
	}
	resp, err = f.m.services.Call(ctx, "FieldStatus", "list", map[string]any{"query": map[string]any{"group_id": group}})
	if err != nil {
		return nil, unavailable("Hauptbuch", err)
	}
	var out struct {
		Items []struct {
			Field  string `json:"field_name"`
			Status string `json:"status"`
		} `json:"items"`
	}
	if err := sdk.Decode(resp.Payload, &out); err != nil {
		return nil, err
	}
	a := map[string]bool{}
	for _, it := range out.Items {
		a[it.Field] = it.Status == "OPTIONAL" || it.Status == "REQUIRED" || it.Status == "ONE_OF"
	}
	f.groups[group] = a
	return a, nil
}

// fieldOf: Textfeld einer Antwort.
func fieldOf(payload any, key string) string {
	var p map[string]any
	if sdk.Decode(payload, &p) != nil {
		return ""
	}
	return crud.Str(p[key])
}

// --- „Rechnung buchen …“ am Vertrag -----------------------------------------------------

func (m *Module) postInvoiceFormState(ctx context.Context, req metamodel.FormStateRequest) (metamodel.FormState, error) {
	st := metamodel.FormState{Fields: map[string]metamodel.FieldState{}}
	key, err := m.set.Entity("Contract").ParseID(req.ID)
	if err != nil {
		return st, nil
	}
	cc, id := crud.Str(key["company_code"]), crud.Str(key["contract_id"])
	if req.Values["ci_date"] == "" {
		today := crud.KeyDate(ctx)
		st.Fields["ci_date"] = metamodel.FieldState{Value: &today}
	}
	if c, err := m.contractOf(ctx, cc, id); err == nil && req.Values["ci_partner"] == "" && c.Partner != "" {
		st.Fields["ci_partner"] = metamodel.FieldState{Value: &c.Partner}
	}
	if req.Values["ci_account"] == "" {
		if acc := m.invoiceAccount(ctx, cc, id); acc != "" {
			st.Fields["ci_account"] = metamodel.FieldState{Value: &acc}
		}
	}
	c, err := m.contractOf(ctx, cc, id)
	if err != nil {
		return st, nil
	}
	if c.Direction == dirPayable {
		st.Message = "Bucht Aufwand an den Vertragspartner (offener Posten, Ausgleich mit der Zahlung). Negativer Betrag = Gutschrift bzw. Guthaben."
	} else {
		st.Message = "Bucht den Vertragspartner an Ertrag (offener Posten, Ausgleich mit dem Zahlungseingang). Negativer Betrag = Gutschrift."
	}
	return st, nil
}

func (m *Module) postInvoiceAction(ctx context.Context, req sdk.Request) (sdk.Response, error) {
	var in struct {
		ID   string `json:"id"`
		Data struct {
			Date      string `json:"ci_date"`
			Reference string `json:"ci_reference"`
			Amount    string `json:"ci_amount"`
			Account   string `json:"ci_account"`
			Text      string `json:"ci_text"`
			Document  string `json:"ci_document"`
		} `json:"data"`
	}
	if err := sdk.Decode(req.Payload, &in); err != nil {
		return sdk.Response{}, err
	}
	key, err := m.set.Entity("Contract").ParseID(in.ID)
	if err != nil {
		return sdk.Response{}, err
	}
	cc, id := crud.Str(key["company_code"]), crud.Str(key["contract_id"])
	if err := requireWrite(ctx, "Contract", "post", cc); err != nil {
		return sdk.Response{}, err
	}
	if strings.TrimSpace(in.Data.Document) == "" {
		return sdk.Response{}, crud.Invalid("Keine Buchung ohne Beleg: die Rechnung im DMS wählen")
	}
	var out map[string]any
	var inv *invoiceRow
	err = m.db.InTx(context.WithValue(ctx, deferLink{}, true), nil, func(ctx context.Context) error {
		resp, err := m.set.Entity(invoiceObject).Create(ctx, map[string]any{"data": map[string]any{"company_code": cc, "contract_id": id,
			"invoice_date": in.Data.Date, "reference": in.Data.Reference, "amount": in.Data.Amount, "account_number": in.Data.Account,
			"item_text": in.Data.Text, "dms_document": in.Data.Document}})
		if err != nil {
			return err
		}
		rec, _ := resp.Payload.(crud.Record)
		if inv, err = m.invoiceOf(ctx, crud.Str(rec["id"])); err != nil {
			return err
		}
		out, err = m.postInvoice(ctx, inv)
		return err
	})
	if err != nil {
		return sdk.Response{}, err
	}
	m.afterInvoicePosted(ctx, inv, out, true)
	return sdk.Response{Payload: out}, nil
}
