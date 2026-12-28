package procurement

import (
	"fmt"
	"strings"
	"testing"

	"github.com/coremesh-labs/coremesh/pkg/sdk"
	"github.com/coremesh-labs/coremesh/pkg/sdk/crud"
	"github.com/coremesh-labs/coremesh/pkg/sdk/events"
	"github.com/coremesh-labs/coremesh/pkg/sdk/metamodel"
)

func (e *env) setupCompany() {
	e.t.Helper()
	r := e.must(setupObject, "setupCompany", map[string]any{"company": "1000"})
	if r["invoice_types"] != len(defaultInvoiceTypes) {
		e.t.Fatalf("Einrichtung: %v", r)
	}
}

// TestQuote: Angebot mit Nummer, annehmen/ablehnen, danach fest.
func TestQuote(t *testing.T) {
	e := setup(t)
	e.setupCompany()
	q := e.create(quoteObject, map[string]any{"company_code": "1000", "supplier_id": "HW1", "description": "Austausch Steigleitung",
		"quote_date": "2026-09-15", "amount": "4.850,00", "object_type": "Building", "object_id": "LpzBrn1", "cost_category": "instand"})
	if q["quote_id"] != "AN-2026-00001" || q["status"] != quoteOpen || q["amount"] != "4850.00" || q["cost_category"] != "INSTAND" {
		t.Fatalf("Angebot: %v", q)
	}
	expect(t, e.try(quoteObject, map[string]any{"company_code": "1000", "supplier_id": "XX", "description": "x", "quote_date": "2026-09-15", "amount": "1"}),
		sdk.ErrInvalidArgument, "unbekannter Lieferant")
	expect(t, e.try(quoteObject, map[string]any{"company_code": "1000", "supplier_id": "HW1", "description": "x", "quote_date": "2026-09-15", "amount": "1",
		"object_type": "RentObject", "object_id": "GIBTSNICHT"}), sdk.ErrInvalidArgument, "unbekanntes Objekt")
	_, err := e.call(quoteObject, "accept", map[string]any{"id": "1000|AN-2026-00001", "data": map[string]any{"planned_from": "2026-11-10", "planned_to": "2026-11-01"}})
	expect(t, err, sdk.ErrInvalidArgument, "Ausführung bis vor von")
	e.must(quoteObject, "accept", map[string]any{"id": "1000|AN-2026-00001", "data": map[string]any{"planned_from": "2026-11-02", "planned_to": "2026-11-20"}})
	if q := e.must(quoteObject, "get", map[string]any{"id": "1000|AN-2026-00001"}); q["status"] != quoteAccepted || q["planned_to"] != "2026-11-20" {
		t.Fatalf("angenommen: %v", q)
	}
	// Termin verschiebt sich: auch nach dem Annehmen änderbar
	e.must(quoteObject, "plan", map[string]any{"id": "1000|AN-2026-00001", "data": map[string]any{"planned_from": "2027-01-11", "planned_to": "2027-02-05"}})
	if q := e.must(quoteObject, "get", map[string]any{"id": "1000|AN-2026-00001"}); q["planned_from"] != "2027-01-11" || q["planned_to"] != "2027-02-05" {
		t.Fatalf("verschoben: %v", q)
	}
	_, err = e.call(quoteObject, "reject", map[string]any{"id": "1000|AN-2026-00001"})
	expect(t, err, sdk.ErrInvalidArgument, "zweimal entscheiden")
	_, err = e.call(quoteObject, "update", map[string]any{"id": "1000|AN-2026-00001", "data": map[string]any{"description": "neu"}})
	expect(t, err, sdk.ErrInvalidArgument, "entschiedenes Angebot ändern")
}

// TestInvoicePosting: Rechnung erfassen (Doppelerfassung, Angebot, Positionen
// mit Vorschlägen der Kostenart), buchen über die Vorerfassung, Feldstatus,
// Events aus dem Hauptbuch, Storno.
func TestInvoicePosting(t *testing.T) {
	e := setup(t)
	e.setupCompany()
	e.create(quoteObject, map[string]any{"company_code": "1000", "supplier_id": "HW1", "description": "Steigleitung", "quote_date": "2026-09-15", "amount": "4.850,00"})
	inv := map[string]any{"company_code": "1000", "invoice_type": "ER", "supplier_id": "HW1", "supplier_reference": "R-2026-118",
		"invoice_date": "2026-10-05", "object_type": "Building", "object_id": "LpzBrn1", "quote_id": "AN-2026-00001"}
	expect(t, e.try(invoiceObject, inv), sdk.ErrInvalidArgument, "Angebot nicht angenommen")
	e.must(quoteObject, "accept", map[string]any{"id": "1000|AN-2026-00001"})
	r := e.create(invoiceObject, inv)
	id := r["invoice_id"].(string)
	if id != "ER-2026-00001" || r["posting_date"] != "2026-10-05" || r["status"] != invoiceOpen {
		t.Fatalf("Rechnung: %v", r)
	}
	expect(t, e.try(invoiceObject, inv), sdk.ErrInvalidArgument, "doppelt erfasst")

	_, err := e.call(invoiceObject, "post", map[string]any{"id": "1000|" + id})
	expect(t, err, sdk.ErrInvalidArgument, "ohne Positionen")

	it := e.create(itemObject, map[string]any{"company_code": "1000", "invoice_id": id, "cost_category": "INSTAND", "amount": "4.850,00",
		"item_text": "Steigleitung Vorderhaus"})
	if it["line_no"] != int64(1) || it["account_number"] != "6300" || it["object_id"] != "LpzBrn1" || it["amount"] != "4850.00" {
		t.Fatalf("Position 1: %v", it)
	}
	e.create(itemObject, map[string]any{"company_code": "1000", "invoice_id": id, "account_number": "6400", "amount": "-50,00",
		"object_type": "RentObject", "object_id": "LpzBrn1WG001", "allocable": true, "service_from": "2026-01-01", "service_to": "2026-12-31", "cost_center": "HV"})
	expect(t, e.try(itemObject, map[string]any{"company_code": "1000", "invoice_id": id, "amount": "1"}), sdk.ErrInvalidArgument, "ohne Konto")
	expect(t, e.try(itemObject, map[string]any{"company_code": "1000", "invoice_id": id, "amount": "1", "account_number": "6300", "contract_id": "XX"}),
		sdk.ErrInvalidArgument, "unbekannter Mietvertrag")
	expect(t, e.try(itemObject, map[string]any{"company_code": "1000", "invoice_id": id, "amount": "1", "cost_category": "OHNEKONTO"}),
		sdk.ErrInvalidArgument, "Kostenart ohne Konto")
	expect(t, e.try(itemObject, map[string]any{"company_code": "1000", "invoice_id": id, "amount": "1", "cost_category": "GIBTSNICHT", "account_number": "6300"}),
		sdk.ErrInvalidArgument, "unbekannte Kostenart")
	if got := e.must(invoiceObject, "get", map[string]any{"id": "1000|" + id}); got["total"] != "4800.00" {
		t.Fatalf("Summe: %v", got["total"])
	}

	res := e.must(invoiceObject, "post", map[string]any{"id": "1000|" + id})
	if res["draft_id"] != "D1" || !strings.Contains(res["message"].(string), "vorerfasst") {
		t.Fatalf("Buchen: %v", res)
	}
	d := e.h.drafts["D1"]
	if d["document_type"] != "KR" || d["reference"] != "R-2026-118" || d["posting_date"] != "2026-10-05" {
		t.Fatalf("Kopf: %v", d)
	}
	lines := e.h.lines["D1"]
	if len(lines) != 3 {
		t.Fatalf("Positionen: %v", lines)
	}
	if l := lines[0]; l["account_number"] != "6300" || l["shkzg"] != "S" || l["amount"] != "4850.00" || l["dimension_custom_1"] != "LpzBrn1" ||
		l["rent_object_id"] != nil || l["supplier_id"] != nil {
		t.Fatalf("Aufwand (Gebäude als Dimension 1, Lieferant ausgeblendet): %v", l)
	}
	if l := lines[1]; l["shkzg"] != "H" || l["amount"] != "50.00" || l["rent_object_id"] != "LpzBrn1WG001" || l["cost_center"] != "HV" {
		t.Fatalf("Gutschriftposition: %v", l)
	}
	if l := lines[2]; l["account_number"] != "2900" || l["shkzg"] != "H" || l["amount"] != "4800.00" || l["supplier_id"] != "HW1" || l["dimension_custom_1"] != nil {
		t.Fatalf("Kreditor: %v", l)
	}
	if strings.Join(e.h.calls, ",") != "create D1,simulate D1" {
		t.Fatalf("Hauptbuch: %v", e.h.calls)
	}
	_, err = e.call(itemObject, "create", map[string]any{"data": map[string]any{"company_code": "1000", "invoice_id": id, "account_number": "6300", "amount": "1"}})
	expect(t, err, sdk.ErrInvalidArgument, "Position nach dem Vorerfassen")

	// Im Hauptbuch gebucht (SystemEvent)
	ev := events.Event{Object: "JournalDraft", Action: "post", EntityID: "D1", Data: map[string]any{"posted_document_id": "1000|2026|1000000099", "document_number": "1000000099"}}
	e.must(serviceObject, events.CallbackAction, map[string]any{"event": ev})
	if got := e.must(invoiceObject, "get", map[string]any{"id": "1000|" + id}); got["status"] != invoicePosted || got["document_number"] != "1000000099" {
		t.Fatalf("nach Buchung: %v", got)
	}
	// Referenz korrigieren: Rechnung und Buchungsbeleg (Referenz, Kopftext), nur gebucht
	e.h.calls = nil
	_, err = e.call(invoiceObject, correctAction, map[string]any{"id": "1000|" + id, "data": map[string]any{"new_supplier_reference": ""}})
	expect(t, err, sdk.ErrInvalidArgument, "Referenz leer")
	e.must(invoiceObject, correctAction, map[string]any{"id": "1000|" + id, "data": map[string]any{
		"new_supplier_reference": " R-2026-118a ", "new_invoice_text": "Steigleitung", "change_reason": "Tippfehler"}})
	if got := e.must(invoiceObject, "get", map[string]any{"id": "1000|" + id}); got["supplier_reference"] != "R-2026-118a" || got["header_text"] != "Steigleitung" {
		t.Fatalf("korrigiert: %v", got)
	}
	if strings.Join(e.h.calls, ",") != "changeHeader 1000|2026|1000000099 R-2026-118a ER-2026-00001 Steigleitung Rechnung ER-2026-00001: Tippfehler" {
		t.Fatalf("Hauptbuch: %v", e.h.calls)
	}
	e.must(invoiceObject, correctAction, map[string]any{"id": "1000|" + id, "data": map[string]any{"new_supplier_reference": "R-2026-118"}})
	// 0.22.0: Kunden-, Projekt- und Zahlungsnummer an der gebuchten Rechnung – ohne Hauptbuch
	e.h.calls = nil
	e.must(invoiceObject, correctAction, map[string]any{"id": "1000|" + id, "data": map[string]any{"new_supplier_reference": "R-2026-118",
		"new_customer_number": "K1", "new_project_number": "P2", "new_payment_reference": "Z3"}})
	if got := e.must(invoiceObject, "get", map[string]any{"id": "1000|" + id}); got["customer_number"] != "K1" || got["project_number"] != "P2" || got["payment_reference"] != "Z3" || len(e.h.calls) != 0 {
		t.Fatalf("Nummern: %v %v", got, e.h.calls)
	}
	// Storno: Datum Pflicht, dann Storno im Hauptbuch
	_, err = e.call(invoiceObject, "cancel", map[string]any{"id": "1000|" + id, "data": map[string]any{}})
	expect(t, err, sdk.ErrInvalidArgument, "Storno ohne Datum")
	e.must(invoiceObject, "cancel", map[string]any{"id": "1000|" + id, "data": map[string]any{"reversal_date": "2026-10-20"}})
	if got := e.must(invoiceObject, "get", map[string]any{"id": "1000|" + id}); got["status"] != invoiceCancelled || got["reversal_document_id"] != "1000|2026|1000000100" {
		t.Fatalf("storniert: %v", got)
	}
	// Nach dem Storno darf dieselbe Rechnungsnummer neu erfasst werden
	again := e.create(invoiceObject, inv)
	_, err = e.call(invoiceObject, correctAction, map[string]any{"id": "1000|" + again["invoice_id"].(string), "data": map[string]any{"new_supplier_reference": "X"}})
	expect(t, err, sdk.ErrInvalidArgument, "Referenz korrigieren an erfasster Rechnung")
}

// TestInvoiceRules: Gutschrift-Belegart, Lieferant ohne Konto oder gesperrt,
// Prüfung im Hauptbuch scheitert (nichts geändert), automatisch buchen,
// Vorerfassung verwerfen.
func TestInvoiceRules(t *testing.T) {
	e := setup(t)
	e.setupCompany()
	mk := func(supplier, ref string, amount string) string {
		r := e.create(invoiceObject, map[string]any{"company_code": "1000", "invoice_type": "ER", "supplier_id": supplier, "supplier_reference": ref,
			"invoice_date": "2026-10-05"})
		e.create(itemObject, map[string]any{"company_code": "1000", "invoice_id": r["invoice_id"], "account_number": "6300", "amount": amount})
		return "1000|" + r["invoice_id"].(string)
	}
	credit := mk("HW1", "G-1", "-100,00")
	e.must(invoiceObject, "post", map[string]any{"id": credit})
	if d := e.h.drafts["D1"]; d["document_type"] != "KG" {
		t.Fatalf("Gutschrift: %v", d)
	}
	if l := e.h.lines["D1"]; l[1]["shkzg"] != "S" {
		t.Fatalf("Gutschrift Kreditor im Soll: %v", l)
	}
	// verworfen im Hauptbuch → wieder erfasst
	e.must(serviceObject, events.CallbackAction, map[string]any{"event": events.Event{Object: "JournalDraft", Action: "deactivate", EntityID: "D1"}})
	if got := e.must(invoiceObject, "get", map[string]any{"id": credit}); got["status"] != invoiceOpen || got["draft_id"] != nil {
		t.Fatalf("verworfen: %v", got)
	}

	_, err := e.call(invoiceObject, "post", map[string]any{"id": mk("HW2", "R-9", "10")})
	if err == nil || !strings.Contains(err.Error(), "Buchungssperre") {
		t.Fatalf("Buchungssperre: %v", err)
	}
	e.h.partners["HW3"] = "Ohne Konto"
	_, err = e.call(invoiceObject, "post", map[string]any{"id": mk("HW3", "R-1", "10")})
	if err == nil || !strings.Contains(err.Error(), "Buchungskreisdaten") {
		t.Fatalf("ohne Konto: %v", err)
	}
	e.h.failSim = "Periode 10/2026 gesperrt"
	failed := mk("HW1", "R-2", "10")
	_, err = e.call(invoiceObject, "post", map[string]any{"id": failed})
	expect(t, err, sdk.ErrInvalidArgument, "Prüfung scheitert")
	if got := e.must(invoiceObject, "get", map[string]any{"id": failed}); got["status"] != invoiceOpen {
		t.Fatalf("nach gescheiterter Prüfung: %v", got)
	}
	e.h.failSim = ""

	// Automatisch buchen
	e.must("InvoiceType", "update", map[string]any{"id": "1000|ER", "data": map[string]any{"auto_post": true}})
	res := e.must(invoiceObject, "post", map[string]any{"id": failed})
	if res["document_number"] != "1000000099" {
		t.Fatalf("automatisch gebucht: %v", res)
	}
	// Vorerfasst: nicht stornieren, sondern verwerfen (mit der Vorerfassung)
	e.must("InvoiceType", "update", map[string]any{"id": "1000|ER", "data": map[string]any{"auto_post": false}})
	draft := mk("HW1", "R-3", "10")
	e.must(invoiceObject, "post", map[string]any{"id": draft})
	if _, err := e.call(invoiceObject, "cancel", map[string]any{"id": draft, "data": map[string]any{}}); err == nil {
		t.Fatal("nicht gebuchte Rechnung storniert")
	}
	e.must(invoiceObject, "discard", map[string]any{"id": draft})
	if c := e.h.calls[len(e.h.calls)-1]; !strings.HasPrefix(c, "deactivate ") {
		t.Fatalf("Vorerfassung verwerfen: %v", e.h.calls)
	}
	if got := e.must(invoiceObject, "get", map[string]any{"id": draft}); got["status"] != invoiceDiscarded {
		t.Fatalf("verworfen: %v", got)
	}
	if _, err := e.call(invoiceObject, "discard", map[string]any{"id": draft}); err == nil {
		t.Fatal("zweimal verworfen")
	}
}

// TestItemFormState: Kostenart schlägt Sachkonto und „umlagefähig“ vor.
func TestItemFormState(t *testing.T) {
	e := setup(t)
	e.setupCompany()
	st, err := e.m.itemFormState(e.ctx, metamodel.FormStateRequest{Mode: "create",
		Values: map[string]string{"company_code": "1000", "cost_category": "WASSER"}})
	if err != nil {
		t.Fatal(err)
	}
	if v := st.Fields["account_number"].Value; v == nil || *v != "6400" {
		t.Fatalf("Konto: %+v", st.Fields)
	}
	if v := st.Fields["allocable"].Value; v == nil || *v != "true" {
		t.Fatalf("umlagefähig: %+v", st.Fields)
	}
}

// TestServicePeriodRequired: Rechnungsart mit Pflicht zum Leistungszeitraum –
// nur für umlagefähige Kostenarten, beim Erfassen und beim Buchen geprüft.
func TestServicePeriodRequired(t *testing.T) {
	e := setup(t)
	e.setupCompany()
	r := e.create(invoiceObject, map[string]any{"company_code": "1000", "invoice_type": "ER", "supplier_id": "HW1", "supplier_reference": "W-1",
		"invoice_date": "2026-02-10"})
	id := r["invoice_id"].(string)
	item := func(cat string, period bool) map[string]any {
		d := map[string]any{"company_code": "1000", "invoice_id": id, "cost_category": cat, "amount": "100"}
		if period {
			d["service_from"], d["service_to"] = "2025-01-01", "2025-12-31"
		}
		return d
	}
	e.create(itemObject, item("WASSER", false)) // noch keine Pflicht
	e.must("InvoiceType", "update", map[string]any{"id": "1000|ER", "data": map[string]any{"service_period_required": true}})
	expect(t, e.try(itemObject, item("WASSER", false)), sdk.ErrInvalidArgument, "umlagefähig ohne Leistungszeitraum")
	e.create(itemObject, item("WASSER", true))
	e.create(itemObject, item("INSTAND", false)) // nicht umlagefähig: keine Pflicht
	_, err := e.call(invoiceObject, "post", map[string]any{"id": "1000|" + id})
	expect(t, err, sdk.ErrInvalidArgument, "Buchen mit alter Position ohne Leistungszeitraum")
	e.must(itemObject, "update", map[string]any{"id": "1000|" + id + "|1", "data": map[string]any{"service_from": "2025-01-01", "service_to": "2025-12-31"}})
	e.must(invoiceObject, "post", map[string]any{"id": "1000|" + id})
}

// TestBalanceTaxTemplate: Rechnung aus Vorlage eines Rahmenvertrags, Ausgleich
// Soll/Haben (Position → Rechnungsbetrag, Rechnungsbetrag → Differenzposition),
// abziehbare Vorsteuer geteilt, nicht abziehbare brutto.
func TestBalanceTaxTemplate(t *testing.T) {
	e := setup(t)
	e.setupCompany()
	r := e.must(invoiceObject, "fromTemplate", map[string]any{"company_code": "1000", "contract_id": "RV-1", "template": "RT",
		"supplier_reference": "R-77", "invoice_date": "2026-10-01"})
	id := r["invoice_id"].(string)
	inv := e.must(invoiceObject, "get", map[string]any{"id": "1000|" + id})
	// netto: Vorlage 150,00 und Umsatzsteuer (VN19, nicht abziehbar) als eigene Zeile
	if inv["supplier_id"] != "HW1" || inv["framework_contract"] != "RV-1" || inv["invoice_amount"] != "178.50" || inv["tax_code"] != "VN19" ||
		inv["object_id"] != "LpzBrn1" || inv["net_amounts"] != true || inv["dependent_types"] != "UST" {
		t.Fatalf("aus Vorlage: %v", inv)
	}
	// ältere Rechnung: brutto (Steuer aus dem Bruttobetrag geteilt)
	e.must(invoiceObject, "update", map[string]any{"id": "1000|" + id, "data": map[string]any{"dependent_types": "-"}})
	e.must(invoiceObject, "update", map[string]any{"id": "1000|" + id, "data": map[string]any{"net_amounts": false, "invoice_amount": "150,00"}})
	// Soll hinzu → Haben folgt.
	e.create(itemObject, map[string]any{"company_code": "1000", "invoice_id": id, "account_number": "6400", "amount": "119,00", "tax_code": "V19"})
	if inv = e.must(invoiceObject, "get", map[string]any{"id": "1000|" + id}); inv["invoice_amount"] != "269.00" || inv["total"] != "269.00" {
		t.Fatalf("Haben ergänzt: %v", inv)
	}
	// Tatsächlicher Betrag → Differenzposition.
	e.must(invoiceObject, "update", map[string]any{"id": "1000|" + id, "data": map[string]any{"invoice_amount": "300,00"}})
	l := e.must(itemObject, "list", map[string]any{"query": map[string]any{"company_code": "1000", "invoice_id": id}})["items"].([]any)
	var items []map[string]any
	for _, x := range l {
		items = append(items, x.(map[string]any))
	}
	if len(items) != 3 || items[2]["amount"] != "31.00" || items[2]["item_text"] != "Differenz zum Rechnungsbetrag" || items[2]["account_number"] != "6400" {
		t.Fatalf("Differenzposition: %v", items)
	}
	if inv = e.must(invoiceObject, "get", map[string]any{"id": "1000|" + id}); inv["total"] != "300.00" || inv["invoice_amount"] != "300.00" {
		t.Fatalf("ausgeglichen: %v", inv)
	}
	// Buchen: 150 (VN19 brutto) + 119 (V19: 100 netto + 19 Vorsteuer) + 31 (V19: 26.05 + 4.95), Haben 300.
	e.must(invoiceObject, "post", map[string]any{"id": "1000|" + id})
	var got []string
	for _, l := range e.h.lines["D1"] {
		got = append(got, fmt.Sprintf("%v %v %v", l["account_number"], l["shkzg"], l["amount"]))
	}
	want := "6300 S 150.00|6400 S 100.00|1406 S 19.00|6400 S 26.05|1406 S 4.95|2900 H 300.00"
	if strings.Join(got, "|") != want {
		t.Fatalf("Buchung:\n%s\nerwartet\n%s", strings.Join(got, "|"), want)
	}
	_, err := e.call(invoiceObject, "fromTemplate", map[string]any{"company_code": "1000", "contract_id": "MV-1", "template": "RT", "supplier_reference": "x"})
	expect(t, err, sdk.ErrInvalidArgument, "Vertragsart ohne Vorlagen")
	_, err = e.call(invoiceObject, "fromTemplate", map[string]any{"company_code": "1000", "contract_id": "RV-1", "template": "KM", "supplier_reference": "y"})
	expect(t, err, sdk.ErrInvalidArgument, "Kondition mit Sollstellung ist keine Vorlage")
}

// TestTemplateTaxRounding: mehrere Vorlagen in einer Rechnung (netto), Umsatzsteuer als
// eigene Zeile; der Rechnungsbetrag laut Beleg weicht um einen Cent ab – die Steuerzeile
// gleicht ihn aus (Toleranz der Rechnungsart), keine Differenzposition. Darüber hinaus
// entsteht wie bisher eine Differenzposition; die Steuerzeile lässt sich direkt korrigieren.
func TestTemplateTaxRounding(t *testing.T) {
	e := setup(t)
	e.setupCompany()
	r := e.must(invoiceObject, "fromTemplate", map[string]any{"company_code": "1000", "contract_id": "RV-1", "template": "EN,MA",
		"supplier_reference": "26/199", "invoice_date": "2026-07-15", "amount": "386,51"})
	id := r["invoice_id"].(string)
	// Positionen: Basis in Reihenfolge, die Steuerzeile zuletzt
	list := func() []map[string]any {
		var out []map[string]any
		var tax map[string]any
		for _, x := range e.must(itemObject, "list", map[string]any{"query": map[string]any{"company_code": "1000", "invoice_id": id}})["items"].([]any) {
			switch it := x.(map[string]any); {
			case it["is_active"] != true:
			case it["dependent_type"] != nil:
				tax = it
			default:
				out = append(out, it)
			}
		}
		return append(out, tax)
	}
	// 309,80 + 15,00 = 324,80 netto; 19 % = 61,71 (gerechnet 61,712) → 386,51 laut Beleg: Steuer 61,71 passt schon
	items := list()
	if len(items) != 3 || items[0]["amount"] != "309.80" || items[1]["amount"] != "15.00" || items[2]["amount"] != "61.71" || items[2]["dependent_type"] != "UST" {
		t.Fatalf("Positionen: %v", items)
	}
	inv := e.must(invoiceObject, "get", map[string]any{"id": "1000|" + id})
	if inv["invoice_amount"] != "386.51" || inv["total"] != "386.51" {
		t.Fatalf("Rechnung: %v", inv)
	}
	// Beleg sagt 386,52: Rundungsdifferenz → Steuerzeile 61,72, keine Differenzposition
	e.must(invoiceObject, "update", map[string]any{"id": "1000|" + id, "data": map[string]any{"invoice_amount": "386,52"}})
	items = list()
	if len(items) != 3 || items[2]["amount"] != "61.72" || items[2]["stated_amount"] != "61.72" {
		t.Fatalf("Steuerzeile ausgeglichen: %v", items)
	}
	if inv = e.must(invoiceObject, "get", map[string]any{"id": "1000|" + id}); inv["invoice_amount"] != "386.52" || inv["total"] != "386.52" {
		t.Fatalf("ausgeglichen: %v", inv)
	}
	// Steuerzeile direkt: 61,70 laut Rechnung (innerhalb der Toleranz) – übernommen
	line := fmt.Sprint(items[2]["line_no"])
	e.must(itemObject, "update", map[string]any{"id": "1000|" + id + "|" + line, "data": map[string]any{"stated_amount": "61,70", "amount": "99"}})
	if items = list(); items[2]["amount"] != "61.70" {
		t.Fatalf("Steuerzeile korrigiert: %v", items)
	}
	// außerhalb der Toleranz: Abweichung bleibt sichtbar, gerechnet wird 61,71
	e.must(itemObject, "update", map[string]any{"id": "1000|" + id + "|" + line, "data": map[string]any{"stated_amount": "70,00"}})
	if items = list(); items[2]["amount"] != "61.71" || items[2]["deviation"] != "8.29" {
		t.Fatalf("Abweichung: %v", items)
	}
	// Buchen: Aufwand netto, Vorsteuer aus der Steuerzeile
	e.must(itemObject, "update", map[string]any{"id": "1000|" + id + "|" + line, "data": map[string]any{"stated_amount": "61,72"}})
	e.must(invoiceObject, "post", map[string]any{"id": "1000|" + id})
	var got []string
	for _, l := range e.h.lines["D1"] {
		got = append(got, fmt.Sprintf("%v %v %v", l["account_number"], l["shkzg"], l["amount"]))
	}
	if want := "6350 S 309.80|6351 S 15.00|1406 S 61.72|2900 H 386.52"; strings.Join(got, "|") != want {
		t.Fatalf("Buchung:\n%s\nerwartet\n%s", strings.Join(got, "|"), want)
	}
}

// Entwurf zum Vertrag: Kopf mit Vertrag, Lieferant, Objekt, Steuerkennzeichen;
// je am Stichtag gültige Kondition eine Position. Der Vertrag ist an der Rechnung änderbar.
func TestContractDraft(t *testing.T) {
	e := setup(t)
	out := e.must(invoiceObject, "contractDraft", map[string]any{"company_code": "1000", "contract_id": "RV-1", "date": "2026-03-01"})
	res := out["result"].(map[string]any)
	head := res["invoice"].(map[string]any)
	if head["framework_contract"] != "RV-1" || head["supplier_id"] != "HW1" || head["tax_code"] != "VN19" || head["object_id"] != "LpzBrn1" {
		t.Fatalf("Kopf: %v", head)
	}
	items := res["items"].([]any)
	if len(items) != 2 {
		t.Fatalf("Positionen (nur gültige): %v", items)
	}
	i0, i1 := items[0].(map[string]any), items[1].(map[string]any)
	if i0["amount"] != "1234.50" || i0["account_number"] != "6350" || i0["tax_code"] != "VN19" || i1["item_text"] != "Material" {
		t.Errorf("Positionen: %v %v", i0, i1)
	}
	if _, err := e.call(invoiceObject, "contractDraft", map[string]any{"company_code": "1000", "contract_id": "XX"}); err == nil {
		t.Error("unbekannter Vertrag")
	}
	// Mietvertrag (Forderung): keine Vorbelegung einer Eingangsrechnung
	if out := e.must(invoiceObject, "contractDraft", map[string]any{"company_code": "1000", "contract_id": "MV-1"}); out["result"] != nil {
		t.Errorf("Mietvertrag: %v", out)
	}
}

// TestInvoiceContractPosting: der Vertrag der Rechnung (Rahmenvertrag) steht an
// Aufwands- und Kreditorenzeile, soweit die Position keinen eigenen hat.
func TestInvoiceContractPosting(t *testing.T) {
	e := setup(t)
	e.setupCompany()
	r := e.create(invoiceObject, map[string]any{"company_code": "1000", "invoice_type": "ER", "supplier_id": "HW1", "supplier_reference": "R-77",
		"invoice_date": "2026-07-14", "object_type": "Building", "object_id": "LpzBrn1", "framework_contract": "RV-1"})
	id := r["invoice_id"].(string)
	e.create(itemObject, map[string]any{"company_code": "1000", "invoice_id": id, "account_number": "6350", "amount": "282,52"})
	e.must(invoiceObject, "post", map[string]any{"id": "1000|" + id})
	lines := e.h.lines["D1"]
	if len(lines) != 2 || lines[0]["rent_contract_id"] != "RV-1" || lines[1]["account_number"] != "2900" || lines[1]["rent_contract_id"] != "RV-1" {
		t.Fatalf("Vertrag an den Zeilen: %v", lines)
	}
}

// TestTakeConditions: „Vertragskonditionen übernehmen …“ ersetzt die Positionen.
func TestTakeConditions(t *testing.T) {
	e := setup(t)
	e.setupCompany()
	r := e.create(invoiceObject, map[string]any{"company_code": "1000", "invoice_type": "ER", "supplier_id": "HW1", "supplier_reference": "K-1",
		"invoice_date": "2026-03-01"})
	id := "1000|" + r["invoice_id"].(string)
	e.create(itemObject, map[string]any{"company_code": "1000", "invoice_id": r["invoice_id"], "account_number": "6300", "amount": "10"})
	if _, err := e.call(invoiceObject, "takeConditions", map[string]any{"id": id, "data": map[string]any{}}); err == nil {
		t.Fatal("ohne Vertrag übernommen")
	}
	st, err := e.m.invoiceFormState(e.ctx, metamodel.FormStateRequest{Mode: "action", Action: "takeConditions", ID: id, Values: map[string]string{}})
	if err != nil || st.Fields["conditions_date"].Value == nil || *st.Fields["conditions_date"].Value != "2026-03-01" {
		t.Fatalf("Vorschlag Datum: %v %v", st, err)
	}
	e.must(invoiceObject, "takeConditions", map[string]any{"id": id, "data": map[string]any{"conditions_contract": "RV-1"}})
	got := e.must(invoiceObject, "get", map[string]any{"id": id})
	if got["framework_contract"] != "RV-1" || got["object_id"] != "LpzBrn1" {
		t.Fatalf("Kopf: %v", got)
	}
	res, _ := e.m.db.Query(e.ctx, `SELECT account_number, amount FROM procurement__invoice_item WHERE company_code = ? AND invoice_id = ? AND is_active = ? ORDER BY line_no`,
		"1000", r["invoice_id"], true)
	if len(res.Rows) != 2 || crud.Str(res.Rows[0][0]) != "6350" {
		t.Fatalf("Positionen: %v", res.Rows)
	}
}

// TestNetInvoice: Nettorechnung – Menge × Einzelpreis, nachgelagerte Positionen aus der
// eigenen Tabelle (ohne Vertragsmodul): Materialanteil 10 % (Anteil, eigenes Konto),
// Umsatzsteuer je Steuerkennzeichen (abziehbar → Vorsteuerkonto, nicht abziehbar →
// in den Aufwand verteilt), Ausgleich, Buchung; Arten aus dem Vertragsmodul.
func TestNetInvoice(t *testing.T) {
	e := setup(t)
	e.setupCompany()
	e.create(dependentObject, map[string]any{"company_code": "1000", "code": "MAT", "name": "Materialanteil", "method": "PERCENT", "percent": "10",
		"effect": "SHARE", "base_types": "instand", "account_number": "6351", "sort_order": 10})
	// UST (Umsatzsteuer, Standard) legt die Einrichtung des Buchungskreises an
	r := e.create(invoiceObject, map[string]any{"company_code": "1000", "invoice_type": "ER", "supplier_id": "HW1", "supplier_reference": "N-1",
		"invoice_date": "2026-03-01"})
	id := r["invoice_id"].(string)
	if r["dependent_types"] != "UST" || r["net_amounts"] != true {
		t.Fatalf("Standard: %v", r)
	}
	e.must(invoiceObject, "update", map[string]any{"id": "1000|" + id, "data": map[string]any{"dependent_types": "MAT,UST"}})
	it := e.create(itemObject, map[string]any{"company_code": "1000", "invoice_id": id, "cost_category": "INSTAND", "quantity": "3", "unit": "h",
		"unit_price": "33,34", "tax_code": "V19"})
	if it["amount"] != "100.02" || it["unit"] != "H" {
		t.Fatalf("Menge × Einzelpreis: %v", it)
	}
	e.create(itemObject, map[string]any{"company_code": "1000", "invoice_id": id, "account_number": "6400", "unit_price": "50", "tax_code": "VN19"})
	l := e.must(itemObject, "list", map[string]any{"query": map[string]any{"company_code": "1000", "invoice_id": id}})["items"].([]any)
	got := map[string]string{}
	for _, x := range l {
		m := x.(map[string]any)
		got[fmt.Sprint(m["dependent_type"], "/", m["tax_code"])] = fmt.Sprint(m["amount"], " ", m["cost_amount"], " ", m["account_number"])
	}
	// MAT 10 % von 100,02 = 10,00 (6351, aus der Basis); USt 19 % auf 100,02 = 19,00 (1406), auf 50 = 9,50 (verteilt auf 6400)
	want := map[string]string{"<nil>/V19": "100.02 90.02 6300", "<nil>/VN19": "50.00 59.50 6400", "MAT/V19": "10.00 <nil> 6351",
		"UST/V19": "19.00 <nil> 1406", "UST/VN19": "9.50 <nil> 6400"}
	for k, v := range want {
		if got[k] != v {
			t.Errorf("%s: %q, erwartet %q (%v)", k, got[k], v, got)
		}
	}
	texts := func() map[string]string {
		out := map[string]string{}
		for _, x := range e.must(itemObject, "list", map[string]any{"query": map[string]any{"company_code": "1000", "invoice_id": id}})["items"].([]any) {
			m := x.(map[string]any)
			out[fmt.Sprint(m["dependent_type"], "/", m["tax_code"])] = fmt.Sprint(m["item_text"])
		}
		return out
	}
	if tx := texts()["UST/V19"]; tx != "Umsatzsteuer 19 % auf 100,02" {
		t.Errorf("Text der Steuerzeile deutsch: %q", tx)
	}
	// Texte vor 0.12.1 mit Punkt stellt die Migration um
	if _, err := e.m.db.Exec(e.ctx, `UPDATE procurement__invoice_item SET item_text = ? WHERE dependent_type = ? AND tax_code = ?`,
		"Umsatzsteuer 19 % auf 1100.02", "UST", "V19"); err != nil {
		t.Fatal(err)
	}
	e.m.migrateDependentTexts(e.ctx)
	if tx := texts()["UST/V19"]; tx != "Umsatzsteuer 19 % auf 1.100,02" {
		t.Errorf("Migration: %q", tx)
	}
	if inv := e.must(invoiceObject, "get", map[string]any{"id": "1000|" + id}); inv["total"] != "178.52" || inv["invoice_amount"] != "178.52" {
		t.Fatalf("Summe ohne Anteil: %v", inv)
	}
	e.must(invoiceObject, "post", map[string]any{"id": "1000|" + id})
	var lines []string
	var soll, haben float64
	for _, x := range e.h.lines["D1"] {
		lines = append(lines, fmt.Sprintf("%v %v %v", x["account_number"], x["shkzg"], x["amount"]))
		var v float64
		fmt.Sscan(fmt.Sprint(x["amount"]), &v)
		if x["shkzg"] == "S" {
			soll += v
		} else {
			haben += v
		}
	}
	if w := "6300 S 90.02|6351 S 10.00|1406 S 19.00|6400 S 59.50|2900 H 178.52"; strings.Join(lines, "|") != w {
		t.Fatalf("Buchung:\n%s\nerwartet\n%s", strings.Join(lines, "|"), w)
	}
	if fmt.Sprintf("%.2f", soll) != fmt.Sprintf("%.2f", haben) {
		t.Fatalf("Soll %v ≠ Haben %v", soll, haben)
	}
	// mit Vertragsmodul: dessen Arten gelten (die eigene Tabelle nicht)
	e.h.contractDeps = []any{map[string]any{"company_code": "1000", "code": "VUST", "name": "USt (Vertrag)", "method": "TAX", "tax_code": "V19",
		"effect": "SURCHARGE", "is_active": true}}
	e.h.rvDeps = []any{map[string]any{"dependent_type": "VUST"}}
	out := e.must(invoiceObject, "contractDraft", map[string]any{"company_code": "1000", "contract_id": "RV-1", "date": "2026-03-01"})
	head := out["result"].(map[string]any)["invoice"].(map[string]any)
	items := out["result"].(map[string]any)["items"].([]any)
	if head["dependent_types"] != "VUST" || items[1].(map[string]any)["quantity"] != "4" || items[1].(map[string]any)["unit_price"] != "5" {
		t.Fatalf("Entwurf: %v %v", head, items)
	}
	if _, err := e.call(invoiceObject, "update", map[string]any{"id": "1000|" + id, "data": map[string]any{"dependent_types": "MAT"}}); err == nil {
		t.Fatal("gebuchte Rechnung geändert")
	}
}

// TestQuotePositions: Angebot mit Positionen (Summe mit Umsatzsteuer), Rechnung
// übernimmt die Positionen des angenommenen Angebots.
func TestQuotePositions(t *testing.T) {
	e := setup(t)
	e.setupCompany()
	q := e.create(quoteObject, map[string]any{"company_code": "1000", "supplier_id": "HW1", "description": "Treppenhaus streichen", "quote_date": "2026-02-01"})
	id := q["quote_id"].(string)
	e.create(quoteItemObject, map[string]any{"company_code": "1000", "quote_id": id, "item_text": "Malerarbeiten", "quantity": "10", "unit": "H",
		"unit_price": "45", "tax_code": "V19", "account_number": "6300"})
	e.create(quoteItemObject, map[string]any{"company_code": "1000", "quote_id": id, "item_text": "Farbe", "unit_price": "80", "tax_code": "V19", "account_number": "6300"})
	if got := e.must(quoteObject, "get", map[string]any{"id": "1000|" + id}); got["amount"] != "630.70" { // 530 + 19 %
		t.Fatalf("Angebot: %v", got)
	}
	e.must(quoteObject, "accept", map[string]any{"id": "1000|" + id})
	r := e.create(invoiceObject, map[string]any{"company_code": "1000", "invoice_type": "ER", "supplier_id": "HW1", "supplier_reference": "M-1",
		"invoice_date": "2026-03-01", "quote_id": id})
	e.must(invoiceObject, "takeQuote", map[string]any{"id": "1000|" + r["invoice_id"].(string)})
	if inv := e.must(invoiceObject, "get", map[string]any{"id": "1000|" + r["invoice_id"].(string)}); inv["total"] != "630.70" {
		t.Fatalf("Rechnung aus Angebot: %v", inv)
	}
}

// TestPricingScheme: Kalkulationsschema STROM am Arbeitspreis – Netzentgelt,
// Konzessionsabgabe, Stromsteuer je kWh (Satz nach Leistungszeitraum), Zuschlag in %
// vom Netzentgelt; Satz an der Zeile überschrieben, Betrag laut Rechnung mit
// Abweichung; Umsatzsteuer auf alles.
func TestPricingScheme(t *testing.T) {
	e := setup(t)
	e.setupCompany()
	e.create(schemeObject, map[string]any{"company_code": "1000", "code": "strom", "name": "Strom"})
	step := func(nr int, name, basis, rate string, ref int, from string) {
		e.create(schemeStepObject, map[string]any{"company_code": "1000", "scheme": "STROM", "step": nr, "name": name, "basis": basis,
			"rate": rate, "ref_step": ref, "valid_from": from, "rounding_rule": "KFM4"})
	}
	step(10, "Netzentgelt", "QUANTITY", "0,0912", 0, "2026-01-01")
	step(20, "Konzessionsabgabe", "QUANTITY", "0,0199", 0, "2026-01-01")
	step(30, "Stromsteuer", "QUANTITY", "0,0205", 0, "2025-01-01")
	step(40, "Zuschlag", "AMOUNT", "5", 10, "2026-01-01")
	if err := e.try(schemeStepObject, map[string]any{"company_code": "1000", "scheme": "STROM", "step": 50, "name": "x", "basis": "AMOUNT",
		"rate": "1", "ref_step": 60}); err == nil {
		t.Fatal("Bezug auf späteren Schritt")
	}
	r := e.create(invoiceObject, map[string]any{"company_code": "1000", "invoice_type": "ER", "supplier_id": "HW1", "supplier_reference": "S-1",
		"invoice_date": "2026-12-31"})
	id := r["invoice_id"].(string)
	e.create(itemObject, map[string]any{"company_code": "1000", "invoice_id": id, "item_text": "Arbeitspreis", "quantity": "3500", "unit": "KWH",
		"unit_price": "0,2850", "rounding_rule": "KFM4", "tax_code": "V19", "account_number": "6400", "scheme": "STROM",
		"service_from": "2026-01-01", "service_to": "2026-12-31"})
	items := func() map[string]map[string]any {
		out := map[string]map[string]any{}
		for _, x := range e.must(itemObject, "list", map[string]any{"query": map[string]any{"company_code": "1000", "invoice_id": id}})["items"].([]any) {
			m := x.(map[string]any)
			out[fmt.Sprint(m["item_text"])] = m
		}
		return out
	}
	got := items()
	// 3.500 × 0,2850 = 997,50; Netzentgelt 319,20; Konzession 69,65; Stromsteuer 71,75; Zuschlag 5 % von 319,20 = 15,96
	for name, want := range map[string]string{"Arbeitspreis": "997.50", "Netzentgelt": "319.20", "Konzessionsabgabe": "69.65", "Stromsteuer": "71.75", "Zuschlag": "15.96"} {
		if got[name] == nil || got[name]["amount"] != want {
			t.Errorf("%s: %v, erwartet %s", name, got[name], want)
		}
	}
	if got["Netzentgelt"]["parent_line"] != int64(1) && fmt.Sprint(got["Netzentgelt"]["parent_line"]) != "1" {
		t.Errorf("Bezug: %v", got["Netzentgelt"])
	}
	// Summe netto 1.474,06 + 19 % USt 280,07 = 1.754,13
	if inv := e.must(invoiceObject, "get", map[string]any{"id": "1000|" + id}); inv["total"] != "1754.13" {
		t.Fatalf("Summe: %v", inv["total"])
	}
	// Versorger rechnet die Stromsteuer mit 0,0206: Satz überschreiben, laut Rechnung eintragen
	st := got["Stromsteuer"]
	e.must(itemObject, "update", map[string]any{"id": fmt.Sprintf("1000|%s|%v", id, st["line_no"]), "data": map[string]any{"unit_price": "0,0206",
		"stated_amount": "72,10"}})
	got = items()
	if got["Stromsteuer"]["amount"] != "72.10" || got["Stromsteuer"]["deviation"] != "0.00" || got["Stromsteuer"]["price_override"] != true {
		t.Fatalf("überschrieben: %v", got["Stromsteuer"])
	}
	// Menge ändern: abhängige Zeilen folgen, der überschriebene Satz bleibt
	e.must(itemObject, "update", map[string]any{"id": "1000|" + id + "|1", "data": map[string]any{"quantity": "4000"}})
	if got = items(); got["Netzentgelt"]["amount"] != "364.80" || got["Stromsteuer"]["amount"] != "82.40" {
		t.Fatalf("Menge 4000: %v %v", got["Netzentgelt"]["amount"], got["Stromsteuer"]["amount"])
	}
	if inv := e.must(invoiceObject, "get", map[string]any{"id": "1000|" + id}); inv["deviation"] != "-10.30" {
		t.Fatalf("Abweichung: %v", inv["deviation"])
	}
	if _, err := e.call(itemObject, "deactivate", map[string]any{"id": fmt.Sprintf("1000|%s|%v", id, got["Zuschlag"]["line_no"])}); err == nil {
		t.Fatal("abhängige Zeile einzeln entfernt")
	}
	e.must(invoiceObject, "post", map[string]any{"id": "1000|" + id})
}

// TestSchemeMatchesReadLines: gelesene Zeilen (z. B. von der KI) werden den neuen
// abhängigen Zeilen als „Betrag laut Rechnung“ zugeordnet und entfallen.
func TestSchemeMatchesReadLines(t *testing.T) {
	e := setup(t)
	e.setupCompany()
	e.create(schemeObject, map[string]any{"company_code": "1000", "code": "STROM", "name": "Strom"})
	e.create(schemeStepObject, map[string]any{"company_code": "1000", "scheme": "STROM", "step": 10, "name": "Stromsteuer", "basis": "QUANTITY",
		"rate": "0,0205", "valid_from": "2026-01-01", "rounding_rule": "KFM4"})
	r := e.create(invoiceObject, map[string]any{"company_code": "1000", "invoice_type": "ER", "supplier_id": "HW1", "supplier_reference": "S-2",
		"invoice_date": "2026-12-31"})
	id := r["invoice_id"].(string)
	e.create(itemObject, map[string]any{"company_code": "1000", "invoice_id": id, "item_text": "Stromsteuer 2026", "unit_price": "72,00",
		"tax_code": "V19", "account_number": "6400"})
	e.create(itemObject, map[string]any{"company_code": "1000", "invoice_id": id, "item_text": "Arbeitspreis", "quantity": "3500", "unit": "KWH",
		"unit_price": "0,2850", "rounding_rule": "KFM4", "tax_code": "V19", "account_number": "6400", "scheme": "STROM"})
	var texts []string
	var dev any
	for _, x := range e.must(itemObject, "list", map[string]any{"query": map[string]any{"company_code": "1000", "invoice_id": id}})["items"].([]any) {
		m := x.(map[string]any)
		if m["dependent_type"] == nil {
			texts = append(texts, fmt.Sprint(m["item_text"]))
		}
		if m["item_text"] == "Stromsteuer" {
			dev = m["deviation"]
		}
	}
	if strings.Join(texts, "|") != "Arbeitspreis|Stromsteuer" || dev != "0.25" { // 72,00 laut Rechnung − 71,75 gerechnet
		t.Fatalf("zugeordnet: %v %v", texts, dev)
	}
	// andere Reihenfolge (die KI legt die Hauptposition zuerst an): nachträglich zugeordnet
	r2 := e.create(invoiceObject, map[string]any{"company_code": "1000", "invoice_type": "ER", "supplier_id": "HW1", "supplier_reference": "S-3",
		"invoice_date": "2026-12-31"})
	id2 := r2["invoice_id"].(string)
	e.create(itemObject, map[string]any{"company_code": "1000", "invoice_id": id2, "item_text": "Arbeitspreis", "quantity": "3500", "unit": "KWH",
		"unit_price": "0,2850", "rounding_rule": "KFM4", "tax_code": "V19", "account_number": "6400", "scheme": "STROM"})
	e.create(itemObject, map[string]any{"company_code": "1000", "invoice_id": id2, "item_text": "Stromsteuer", "unit_price": "71,75",
		"tax_code": "V19", "account_number": "6400"})
	n := 0
	for _, x := range e.must(itemObject, "list", map[string]any{"query": map[string]any{"company_code": "1000", "invoice_id": id2}})["items"].([]any) {
		if m := x.(map[string]any); m["item_text"] == "Stromsteuer" {
			n++
			if m["deviation"] != "0.00" {
				t.Fatalf("nachträglich: %v", m)
			}
		}
	}
	if n != 1 {
		t.Fatalf("Stromsteuer %d-mal", n)
	}
}

// TestJanitorNonDeductible: Hausmeister netto erfasst, Vorsteuer nicht abziehbar (VN19) – die
// Steuerzeile verteilt sich auf die Basis: Dienstleistung samt Steuer auf das Konto der
// haushaltsnahen Dienstleistung, Material samt Steuer auf das Materialkonto; der Rundungscent
// laut Beleg landet über die Steuerzeile ebenfalls anteilig dort.
func TestJanitorNonDeductible(t *testing.T) {
	e := setup(t)
	e.setupCompany()
	inv := e.create(invoiceObject, map[string]any{"company_code": "1000", "invoice_type": "ER", "supplier_id": "HW1", "supplier_reference": "26/199",
		"invoice_date": "2026-07-15", "net_amounts": true, "tax_code": "VN19", "dependent_types": "UST"})
	id := inv["invoice_id"].(string)
	for _, it := range [][2]string{{"6350", "309,80"}, {"6351", "15,00"}} {
		e.create(itemObject, map[string]any{"company_code": "1000", "invoice_id": id, "account_number": it[0], "amount": it[1], "tax_code": "VN19"})
	}
	e.must(invoiceObject, "update", map[string]any{"id": "1000|" + id, "data": map[string]any{"invoice_amount": "386,52"}})
	e.must(invoiceObject, "post", map[string]any{"id": "1000|" + id})
	var got []string
	for _, l := range e.h.lines["D1"] {
		got = append(got, fmt.Sprintf("%v %v %v", l["account_number"], l["shkzg"], l["amount"]))
	}
	// Steuer 61,72 (laut Beleg) verteilt: 58,87 / 2,85
	if want := "6350 S 368.67|6351 S 17.85|2900 H 386.52"; strings.Join(got, "|") != want {
		t.Fatalf("Buchung:\n%s\nerwartet\n%s", strings.Join(got, "|"), want)
	}
}

// Seit 0.11.0: nicht abziehbare Vorsteuer auf das Konto für nicht abziehbare Vorsteuer des Sachkontos.
func TestNonDeductibleSubAccount(t *testing.T) {
	e := setup(t)
	e.setupCompany()
	for _, a := range []string{"6352", "6353"} {
		e.h.accounts["1000|"+a] = "COST"
	}
	e.h.taxSub["6350"], e.h.taxSub["6351"] = "6352", "6353"
	inv := e.create(invoiceObject, map[string]any{"company_code": "1000", "invoice_type": "ER", "supplier_id": "HW1", "supplier_reference": "26/199",
		"invoice_date": "2026-07-15", "net_amounts": true, "tax_code": "VN19", "dependent_types": "UST"})
	id := inv["invoice_id"].(string)
	for _, it := range [][2]string{{"6350", "309,80"}, {"6351", "15,00"}} {
		e.create(itemObject, map[string]any{"company_code": "1000", "invoice_id": id, "account_number": it[0], "amount": it[1], "tax_code": "VN19"})
	}
	e.must(invoiceObject, "update", map[string]any{"id": "1000|" + id, "data": map[string]any{"invoice_amount": "386,52"}})
	e.must(invoiceObject, "post", map[string]any{"id": "1000|" + id})
	if got, want := e.posting("D1"), "6350 S 309.80|6352 S 58.87|6351 S 15.00|6353 S 2.85|2900 H 386.52"; got != want {
		t.Fatalf("Buchung:\n%s\nerwartet\n%s", got, want)
	}
	it := e.must(itemObject, "get", map[string]any{"id": "1000|" + id + "|1"})
	if it["nondeductible_tax"] != "58.87" || it["cost_amount"] != "368.67" {
		t.Fatalf("Position 1: nicht abziehbar %v, Kosten %v", it["nondeductible_tax"], it["cost_amount"])
	}
}

func (e *env) posting(draft string) string {
	var got []string
	for _, l := range e.h.lines[draft] {
		got = append(got, fmt.Sprintf("%v %v %v", l["account_number"], l["shkzg"], l["amount"]))
	}
	return strings.Join(got, "|")
}

// Seit 0.11.0: aufzuteilende Vorsteuer – Quote je Objekt der Position zum Leistungsdatum,
// abziehbarer Teil auf das Vorsteuerkonto, Rest in den Aufwand; Berichtigung am Jahresende.
func TestPartialInputTax(t *testing.T) {
	e := setup(t)
	e.setupCompany()
	e.h.objects["Building|1000|LpzBrn2"] = true
	e.h.quotas["LpzBrn1"], e.h.quotas["LpzBrn2"] = "0.4", "0"
	inv := e.create(invoiceObject, map[string]any{"company_code": "1000", "invoice_type": "ER", "supplier_id": "HW1", "supplier_reference": "26/300",
		"invoice_date": "2026-07-15", "net_amounts": true, "tax_code": "VA19", "dependent_types": "UST"})
	id := inv["invoice_id"].(string)
	e.create(itemObject, map[string]any{"company_code": "1000", "invoice_id": id, "account_number": "6350", "amount": "1.000,00", "tax_code": "VA19",
		"object_type": "Building", "object_id": "LpzBrn1", "service_from": "2026-06-01", "service_to": "2026-06-30"})
	e.create(itemObject, map[string]any{"company_code": "1000", "invoice_id": id, "account_number": "6351", "amount": "500,00", "tax_code": "VA19",
		"object_type": "Building", "object_id": "LpzBrn2"})
	e.must(invoiceObject, "post", map[string]any{"id": "1000|" + id})
	// Steuer 285,00 → 190,00 (40 % = 76,00 abziehbar) / 95,00 (nicht abziehbar)
	if got, want := e.posting("D1"), "6350 S 1114.00|1406 S 76.00|6351 S 595.00|2900 H 1785.00"; got != want {
		t.Fatalf("Buchung:\n%s\nerwartet\n%s", got, want)
	}
	if got := strings.Join(e.h.quotaCalls, "|"); !strings.Contains(got, "Building LpzBrn1 2026-06-30 WFL") || !strings.Contains(got, "Building LpzBrn2 2026-07-15 WFL") {
		t.Fatalf("Quote abgefragt: %s", got)
	}
	it := e.must(itemObject, "get", map[string]any{"id": "1000|" + id + "|1"})
	if it["deductible_tax"] != "76.00" || it["nondeductible_tax"] != "114.00" || !strings.HasPrefix(crud.Str(it["tax_quota_text"]), "40,00 %") {
		t.Fatalf("Position 1: %v / %v / %v", it["deductible_tax"], it["nondeductible_tax"], it["tax_quota_text"])
	}
	// gebucht; danach rückwirkend Option für ein weiteres Mietobjekt → 50 %
	e.exec(`UPDATE procurement__invoice SET status = ? WHERE invoice_id = ?`, invoicePosted, id)
	e.h.quotas["LpzBrn1"] = "0.5"
	res := e.must(correctionObject, "propose", map[string]any{"data": map[string]any{"company_code": "1000", "year": 2026}})
	if got, want := e.posting("D2"), "6350 H 19.00|1406 S 19.00"; got != want {
		t.Fatalf("Berichtigung:\n%s\nerwartet\n%s (%v)", got, want, res["message"])
	}
	if d := e.h.drafts["D2"]; d["posting_date"] != "2026-12-31" {
		t.Fatalf("Berichtigung zum %v", d["posting_date"])
	}
	if _, err := e.call(correctionObject, "propose", map[string]any{"data": map[string]any{"company_code": "1000", "year": 2026}}); err == nil ||
		!strings.Contains(err.Error(), "noch vorerfasst") {
		t.Fatalf("zweiter Vorschlag bei offener Vorerfassung: %v", err)
	}
	e.exec(`UPDATE procurement__tax_correction SET status = ? WHERE draft_id = ?`, correctionPosted, "D2")
	res = e.must(correctionObject, "propose", map[string]any{"data": map[string]any{"company_code": "1000", "year": 2026}})
	if !strings.Contains(fmt.Sprint(res["message"]), "keine Abweichung") {
		t.Fatalf("nach gebuchter Berichtigung: %v", res["message"])
	}
}

// Bruttorechnung: aufzuteilende Vorsteuer aus dem Bruttobetrag, Quote beim Buchen.
func TestPartialInputTaxGross(t *testing.T) {
	e := setup(t)
	e.setupCompany()
	e.h.quotas["LpzBrn1"] = "0.4"
	inv := e.create(invoiceObject, map[string]any{"company_code": "1000", "invoice_type": "ER", "supplier_id": "HW1", "supplier_reference": "26/301",
		"invoice_date": "2026-07-15", "net_amounts": false, "object_type": "Building", "object_id": "LpzBrn1"})
	id := inv["invoice_id"].(string)
	e.create(itemObject, map[string]any{"company_code": "1000", "invoice_id": id, "account_number": "6350", "amount": "1.190,00", "tax_code": "VA19"})
	e.must(invoiceObject, "post", map[string]any{"id": "1000|" + id})
	if got, want := e.posting("D1"), "6350 S 1114.00|1406 S 76.00|2900 H 1190.00"; got != want {
		t.Fatalf("Buchung:\n%s\nerwartet\n%s", got, want)
	}
	it := e.must(itemObject, "get", map[string]any{"id": "1000|" + id + "|1"})
	if it["deductible_tax"] != "76.00" || it["cost_amount"] != "1114.00" {
		t.Fatalf("Position 1: %v / %v", it["deductible_tax"], it["cost_amount"])
	}
}

// TestTemplateSecondPosition: zweimal derselbe Gegenstand (Entgelt, Position 1 und 2) als Vorlagen.
func TestTemplateSecondPosition(t *testing.T) {
	e := setup(t)
	e.setupCompany()
	r := e.must(invoiceObject, "fromTemplate", map[string]any{"company_code": "1000", "contract_id": "RV-1", "template": "EN,EN||2",
		"supplier_reference": "26/200", "invoice_date": "2026-07-15"})
	var amounts []string
	for _, x := range e.must(itemObject, "list", map[string]any{"query": map[string]any{"company_code": "1000", "invoice_id": r["invoice_id"]}})["items"].([]any) {
		if it := x.(map[string]any); it["dependent_type"] == nil && it["is_active"] == true {
			amounts = append(amounts, it["amount"].(string)+" "+it["account_number"].(string))
		}
	}
	if strings.Join(amounts, ", ") != "309.80 6350, 50.00 6351" {
		t.Fatalf("Positionen: %v", amounts)
	}
}

func TestStatusFilter(t *testing.T) {
	if w, a := statusFilter(" OPEN, POSTED ,"); w != "status IN (?, ?)" || len(a) != 2 || a[1] != "POSTED" {
		t.Fatalf("%s %v", w, a)
	}
	if w, a := statusFilter("POSTED"); w != "status IN (?)" || len(a) != 1 {
		t.Fatalf("%s %v", w, a)
	}
}

// TestInvoiceCharges (0.20.0): Belastung an – umlagefähig ohne Angabe an das Objekt
// (Haus), an einen Mietvertrag, an eine Person; Rechnung und Objekt an allen
// Positionen, auch am Kreditor; Weiterbelasten an die Person als Forderung, einmal.
func TestInvoiceCharges(t *testing.T) {
	e := setup(t)
	e.setupCompany()
	for _, g := range []string{"COST", "SUPPLIER", "CUSTOMER"} {
		if e.h.status[g] == nil {
			e.h.status[g] = map[string]string{}
		}
		for _, f := range []string{"invoice_id", "charge_type", "charge_id", "dimension_custom_1", "sd_customer_id"} {
			e.h.status[g][f] = "OPTIONAL"
		}
	}
	e.h.accounts["1000|1400"] = "CUSTOMER"
	e.h.partners["P1"] = "Besucher Wagner"
	e.h.supplier["P1|1000|DEBITOR"] = "1400"
	r := e.create(invoiceObject, map[string]any{"company_code": "1000", "invoice_type": "ER", "supplier_id": "HW1", "supplier_reference": "HG-2025",
		"invoice_date": "2026-07-14", "object_type": "Building", "object_id": "LpzBrn1"})
	id := r["invoice_id"].(string)
	item := map[string]any{"company_code": "1000", "invoice_id": id, "account_number": "6300", "amount": "10"}
	with := func(kv ...any) map[string]any {
		out := map[string]any{}
		for k, v := range item {
			out[k] = v
		}
		for i := 0; i < len(kv); i += 2 {
			out[kv[i].(string)] = kv[i+1]
		}
		return out
	}
	if _, err := e.call(itemObject, "create", map[string]any{"data": with("charge_type", "MIETER")}); err == nil {
		t.Fatal("Mietvertrag fehlt")
	}
	if _, err := e.call(itemObject, "create", map[string]any{"data": with("charge_type", "PERSON", "charge_id", "XX")}); err == nil {
		t.Fatal("unbekannte Person")
	}
	e.create(itemObject, with("allocable", true, "item_text", "Gartenpflege"))
	e.create(itemObject, with("charge_type", "mieter", "charge_id", "MV-1", "item_text", "Sondergebühr Messdienst"))
	e.create(itemObject, with("account_number", "6400", "charge_type", "PERSON", "charge_id", "P1", "amount", "25", "item_text", "Schaden Haustür"))
	e.create(itemObject, with("item_text", "Verwaltergebühr"))
	e.must(invoiceObject, "post", map[string]any{"id": "1000|" + id})
	lines := e.h.lines["D1"]
	if len(lines) != 5 {
		t.Fatalf("Zeilen: %v", lines)
	}
	check := func(i int, kv ...string) {
		t.Helper()
		for j := 0; j < len(kv); j += 2 {
			if fmt.Sprint(lines[i][kv[j]]) != kv[j+1] && !(kv[j+1] == "" && lines[i][kv[j]] == nil) {
				t.Fatalf("Zeile %d %s: %v", i+1, kv[j], lines[i])
			}
		}
	}
	check(0, "charge_type", "HAUS", "charge_id", "LpzBrn1", "invoice_id", id)
	check(1, "charge_type", "MIETER", "charge_id", "MV-1")
	check(2, "account_number", "6400", "charge_type", "PERSON", "charge_id", "P1")
	check(3, "charge_type", "", "invoice_id", id)
	check(4, "account_number", "2900", "invoice_id", id, "dimension_custom_1", "LpzBrn1", "charge_type", "")

	if _, err := e.call(invoiceObject, chargeAction, map[string]any{"id": "1000|" + id, "data": map[string]any{}}); err == nil {
		t.Fatal("nicht gebucht")
	}
	e.m.db.Exec(e.ctx, `UPDATE procurement__invoice SET status = ? WHERE invoice_id = ?`, invoicePosted, id)
	e.must(invoiceObject, chargeAction, map[string]any{"id": "1000|" + id, "data": map[string]any{"charge_date": "2026-07-20"}})
	lines = e.h.lines["D2"]
	if len(lines) != 2 || e.h.drafts["D2"]["document_type"] != "DR" || e.h.drafts["D2"]["posting_date"] != "2026-07-20" {
		t.Fatalf("Weiterbelastung: %v %v", e.h.drafts["D2"], lines)
	}
	check(0, "account_number", "6400", "shkzg", "H", "amount", "25.00", "charge_id", "P1", "invoice_id", id, "dimension_custom_1", "LpzBrn1")
	check(1, "account_number", "1400", "shkzg", "S", "sd_customer_id", "P1", "invoice_id", id)
	if doc := e.m.text(e.ctx, `SELECT charge_document FROM procurement__invoice_item WHERE invoice_id = ? AND line_no = 3`, id); doc != "1000|2026|1000000099" {
		t.Fatalf("Beleg an der Position: %q", doc)
	}
	if _, err := e.call(invoiceObject, chargeAction, map[string]any{"id": "1000|" + id, "data": map[string]any{}}); err == nil {
		t.Fatal("zweimal weiterbelastet")
	}
}

// TestOffsetAccount (0.29.0): Rechnungsart mit Gegenkonto (Kostennachweis, privat bezahlt) –
// Gegenseite auf das Sachkonto statt auf den Kreditor, keine Überweisung.
func TestOffsetAccount(t *testing.T) {
	e := setup(t)
	e.setupCompany()
	e.h.accounts["1000|2180"] = ""
	e.create("InvoiceType", map[string]any{"company_code": "1000", "code": "KN", "name": "Kostennachweis (privat bezahlt)", "document_type": "KR",
		"credit_document_type": "KG", "supplier_role": "CREDITOR", "range_key": "ER", "offset_account": "2180"})
	id := e.create(invoiceObject, map[string]any{"company_code": "1000", "invoice_type": "KN", "supplier_id": "HW1", "supplier_reference": "1363/2026",
		"invoice_date": "2026-12-14", "object_type": "Building", "object_id": "LpzBrn1"})["invoice_id"].(string)
	e.create(itemObject, map[string]any{"company_code": "1000", "invoice_id": id, "account_number": "6300", "amount": "51,40", "item_text": "Anlage V Brander Weg 1"})
	e.must(invoiceObject, "post", map[string]any{"id": "1000|" + id})
	lines := e.h.lines["D1"]
	if len(lines) != 2 {
		t.Fatalf("Zeilen: %v", lines)
	}
	if l := lines[1]; l["account_number"] != "2180" || l["shkzg"] != "H" || l["amount"] != "51.40" {
		t.Fatalf("Gegenkonto statt Kreditor: %v", l)
	}
	_, err := e.call(invoiceObject, transferAction, map[string]any{"id": "1000|" + id})
	expect(t, err, sdk.ErrInvalidArgument, "Kostennachweis nicht überweisen")
}

// TestTemplateTimeSlice: Vorlage mit Zeitscheibe (Beitragsrechnung im Dezember für das
// Folgejahr) – Betrag des Folgejahrs, Buchungsdatum, Zahlungsnummer und Leistungszeitraum.
func TestTemplateTimeSlice(t *testing.T) {
	e := setup(t)
	e.setupCompany()
	r := e.must(invoiceObject, "fromTemplate", map[string]any{"company_code": "1000", "contract_id": "RV-1", "template": "RT||1|2027-01-01",
		"supplier_reference": "1600003850341", "invoice_date": "2026-12-18", "posting_date": "2027-01-01", "payment_reference": " 79.921.213,5,00001 ",
		"service_from": "2027-01-01", "service_to": "2027-12-31"})
	id := r["invoice_id"].(string)
	inv := e.must(invoiceObject, "get", map[string]any{"id": "1000|" + id})
	if inv["posting_date"] != "2027-01-01" || inv["invoice_date"] != "2026-12-18" || inv["payment_reference"] != "79.921.213,5,00001" {
		t.Fatalf("Kopf: %v", inv)
	}
	l := e.must(itemObject, "list", map[string]any{"query": map[string]any{"company_code": "1000", "invoice_id": id}})["items"].([]any)
	it := l[0].(map[string]any)
	if it["amount"] != "160.00" || it["item_text"] != "Reparatur 2027" || it["service_from"] != "2027-01-01" || it["service_to"] != "2027-12-31" {
		t.Fatalf("Position: %v", it)
	}
}
