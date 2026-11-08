package bank

import "testing"

// TestDocumentPayments (0.11.0): gebuchte Umsätze zu Dokumenten über Rechnung bzw. Beleg.
func TestDocumentPayments(t *testing.T) {
	e := setup(t)
	e.must(setupObject, "setupCompany", map[string]any{"company": 1000})
	e.create(accountObject, map[string]any{"company_code": "1000", "account_id": "giro", "designation": "Girokonto", "iban": testIBAN,
		"currency": "EUR", "gl_account": "1800", "format": "coba"})
	e.must(accountObject, "importFile", map[string]any{"id": "1000|GIRO", "data": map[string]any{"file": february, "file_name": "feb.csv"}})
	db := e.h.db
	if _, err := db.Exec(`UPDATE bank__transaction SET status = ?, invoice_id = 'ER-1', document_number = '100' WHERE purpose = 'Rechnung RE-4711'`, stPosted); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`UPDATE bank__transaction SET status = ?, document_number = '101' WHERE purpose = 'Entgelt Februar'`, stPosted); err != nil {
		t.Fatal(err)
	}
	r := e.must(txnObject, "documentPayments", map[string]any{"company_code": "1000", "dokumente": []any{
		map[string]any{"id": "D1", "refs": []any{"SupplierInvoice|1000|ER-1"}},
		map[string]any{"id": "D2", "refs": []any{"JournalEntry|1000|2026|101", "JournalEntry|1000|2025|100"}},
		map[string]any{"id": "D3", "refs": []any{"SupplierInvoice|1000|ER-2"}}}})
	items := r["items"].(map[string]any)
	d1, _ := items["D1"].([]any)
	if len(d1) != 1 {
		t.Fatalf("Zahlung zur Rechnung: %v", items)
	}
	z := d1[0].(map[string]any)
	if z["betrag"] != "-80.00" || z["betreff"] != "Rechnung RE-4711" || z["datum"] != "2026-02-05" || z["gegenpartei"] != "Stadtwerke Musterstadt" || z["beleg"] != "100" {
		t.Fatalf("Zahlung: %v", z)
	}
	if d2, _ := items["D2"].([]any); len(d2) != 1 || d2[0].(map[string]any)["betrag"] != "-9.90" {
		t.Fatalf("über den Beleg (nur Jahr 2026): %v", items["D2"])
	}
	if _, ok := items["D3"]; ok {
		t.Fatalf("ohne Zahlung: %v", items["D3"])
	}
}
