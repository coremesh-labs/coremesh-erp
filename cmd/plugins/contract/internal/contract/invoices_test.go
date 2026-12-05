package contract

import (
	"fmt"
	"strings"
	"testing"
)

// TestContractInvoice (0.61.0): Rechnung am Vertrag ohne Beschaffung – kein Buchen
// ohne Beleg, Kreditorenrechnung mit Kontierung, Gutschrift, Bezüge im DMS, Storno.
func TestContractInvoice(t *testing.T) {
	e := setup(t)
	e.basics()
	e.h.docLinks = map[string]bool{}
	id := e.create("Contract", map[string]any{"company_code": "1000", "contract_type": "VS", "designation": "Gebäudeversicherung",
		"partner_id": "INS", "valid_from": "2026-01-01"})["contract_id"].(string)
	cid := "1000|" + id

	if err := e.try(invoiceObject, map[string]any{"company_code": "1000", "contract_id": id, "invoice_date": "2026-03-01", "amount": "10"}); err == nil ||
		!strings.Contains(err.Error(), "Sachkonto") {
		t.Fatalf("ohne Sachkonto und Konditionen: %v", err)
	}
	// erfasst ohne Beleg: Buchen abgelehnt
	inv := e.create(invoiceObject, map[string]any{"company_code": "1000", "contract_id": id, "invoice_date": "2026-03-01", "amount": "25,50",
		"account_number": "4999", "reference": "R-1"})
	if inv["amount"] != "25.50" || inv["status"] != invoiceOpen || inv["currency"] != "EUR" {
		t.Fatalf("erfasst: %v", inv)
	}
	if _, err := e.call(invoiceObject, "post", map[string]any{"id": inv["id"]}); err == nil || !strings.Contains(err.Error(), "ohne Beleg") {
		t.Fatalf("ohne Beleg gebucht: %v", err)
	}
	if err := e.try(invoiceObject, map[string]any{"company_code": "1000", "contract_id": id, "invoice_date": "2026-03-02", "amount": "1",
		"account_number": "4999", "reference": "R-1"}); err == nil || !strings.Contains(err.Error(), "schon erfasst") {
		t.Fatalf("doppelte Rechnungsnummer: %v", err)
	}
	// Dokument unter „Dokumente“ angehängt: Buchen geht
	e.h.docLinks[invoiceObject+"|"+fmt.Sprint(inv["id"])] = true
	e.must(invoiceObject, "post", map[string]any{"id": inv["id"]})

	// „Rechnung buchen …“ am Vertrag: in einem Schritt, mit DMS-Dokument
	e.h.ledger = nil
	if _, err := e.call("Contract", postInvoiceName, map[string]any{"id": cid, "data": map[string]any{"ci_date": "2026-04-01", "ci_amount": "119"}}); err == nil {
		t.Fatal("ohne DMS-Dokument gebucht")
	}
	out := e.must("Contract", postInvoiceName, map[string]any{"id": cid, "data": map[string]any{"ci_date": "2026-04-01", "ci_reference": "BR-77",
		"ci_amount": "119,00", "ci_account": "4999", "ci_document": "DOC9"}})
	if !strings.Contains(fmt.Sprint(out["message"]), "Rechnung gebucht: Beleg 1900000001 (KR 119.00 EUR, Konto 4999 an 1600)") {
		t.Fatalf("Meldung: %v", out["message"])
	}
	if len(e.h.ledger) != 4 {
		t.Fatalf("Hauptbuch: %v", e.h.ledger)
	}
	head := e.h.ledger[0].Payload.(map[string]any)["data"].(map[string]any)
	exp := e.h.ledger[1].Payload.(map[string]any)["data"].(map[string]any)
	ven := e.h.ledger[2].Payload.(map[string]any)["data"].(map[string]any)
	if head["document_type"] != "KR" || head["reference"] != "BR-77" || head["posting_date"] != "2026-04-01" {
		t.Fatalf("Kopf: %v", head)
	}
	if exp["account_number"] != "4999" || exp["shkzg"] != "S" || exp["amount"] != "119.00" || exp["rent_contract_id"] != id || exp["supplier_id"] != "INS" ||
		ven["account_number"] != "1600" || ven["shkzg"] != "H" || exp["item_text"] != "Gebäudeversicherung" {
		t.Fatalf("Positionen: %v / %v", exp, ven)
	}
	newID := fmt.Sprint(out["id"])
	refs := strings.Join(e.h.dmsRefs, " ")
	if !strings.Contains(refs, "DOC9|ContractInvoice|"+newID) || !strings.Contains(refs, "DOC9|JournalEntry|1000|2026|1900000001") {
		t.Fatalf("Bezüge im DMS: %v", e.h.dmsRefs)
	}
	got := e.must(invoiceObject, "get", map[string]any{"id": newID})
	if got["status"] != invoicePosted || got["posted_document_number"] != "1900000001" || got["document_type"] != "KR" {
		t.Fatalf("gebucht: %v", got)
	}
	if _, err := e.call(invoiceObject, "update", map[string]any{"id": newID, "data": map[string]any{"amount": "1"}}); err == nil {
		t.Fatal("gebuchte Rechnung geändert")
	}

	// Gutschrift: Belegart KG, Seiten gedreht
	e.h.ledger = nil
	e.must("Contract", postInvoiceName, map[string]any{"id": cid, "data": map[string]any{"ci_date": "2026-05-01", "ci_amount": "-20",
		"ci_account": "4999", "ci_document": "DOC10"}})
	head = e.h.ledger[0].Payload.(map[string]any)["data"].(map[string]any)
	exp = e.h.ledger[1].Payload.(map[string]any)["data"].(map[string]any)
	if head["document_type"] != "KG" || exp["shkzg"] != "H" || exp["amount"] != "20.00" {
		t.Fatalf("Gutschrift: %v / %v", head, exp)
	}

	// Storno
	if _, err := e.call(invoiceObject, "cancel", map[string]any{"id": newID, "data": map[string]any{}}); err == nil {
		t.Fatal("Storno ohne Datum")
	}
	e.h.ledger = nil
	e.must(invoiceObject, "cancel", map[string]any{"id": newID, "data": map[string]any{"reversal_date": "2026-04-30"}})
	if len(e.h.ledger) != 1 || e.h.ledger[0].Action != "reverse" || e.h.ledger[0].Payload.(map[string]any)["id"] != "1000|2026|1900000001" {
		t.Fatalf("Storno: %v", e.h.ledger)
	}
	if got := e.must(invoiceObject, "get", map[string]any{"id": newID}); got["status"] != invoiceCancelled {
		t.Fatalf("storniert: %v", got)
	}
}
