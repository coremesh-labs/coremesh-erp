package ledger

import "testing"

// TestDocumentPostings (0.40.0): Buchungssätze zu Dokumenten – über die Rechnung (Rechnung und
// Zahlung) bzw. über den Beleg selbst; Kontobezeichnung aus dem Kontenplan.
func TestDocumentPostings(t *testing.T) {
	e := setup(t)
	e.rentCompany()
	db := e.h.db
	head := func(no, typ, date, text string) {
		if _, err := db.Exec(`INSERT INTO ledger__journal_header (document_number, company_code_id, fiscal_year, posting_period, document_type,
			document_date, posting_date, currency, local_currency, exchange_rate, header_text, source_module, created_at)
			VALUES (?, '1000', 2026, 1, ?, ?, ?, 'EUR', 'EUR', '1', ?, 'MANUAL', '2026-01-01T00:00:00Z')`, no, typ, date, date, text); err != nil {
			t.Fatal(err)
		}
	}
	item := func(no string, line int, account, kind, sh string, amount float64, inv string) {
		var iv any
		if inv != "" {
			iv = inv
		}
		if _, err := db.Exec(`INSERT INTO ledger__journal_item (document_number, line_item_number, ledger, company_code_id, fiscal_year, posting_period,
			posting_date, chart_of_accounts_id, account_kind, account_number, shkzg, amount_document_curr, amount_local_curr, currency, local_currency, invoice_id)
			VALUES (?, ?, '0L', '1000', 2026, 1, '2026-01-01', 'SKR25', ?, ?, ?, ?, ?, 'EUR', 'EUR', ?)`, no, line, kind, account, sh, amount, amount, iv); err != nil {
			t.Fatal(err)
		}
	}
	head("1", "KR", "2026-01-05", "Rechnung Auerbach")
	item("1", 1, "7000", "S", "S", 119, "ER-1")
	item("1", 2, "2900", "K", "H", -119, "ER-1")
	head("2", "KZ", "2026-01-20", "Zahlung Auerbach")
	item("2", 1, "1700", "S", "H", -119, "")
	item("2", 2, "2900", "K", "S", 119, "ER-1")
	head("3", "SA", "2026-01-31", "Umbuchung")
	item("3", 1, "7000", "S", "S", 5, "")
	item("3", 2, "1700", "S", "H", -5, "")
	r := e.must(refObject, "documents", map[string]any{"company_code": "1000", "dokumente": []any{
		map[string]any{"id": "D1", "refs": []any{"SupplierInvoice|1000|ER-1", "Building|1000|AK"}},
		map[string]any{"id": "D2", "refs": []any{"JournalEntry|1000|2026|3"}},
		map[string]any{"id": "D3", "refs": []any{"SupplierInvoice|1000|ER-9", "SupplierInvoice|2000|ER-1"}}}})
	items := r["items"].(map[string]any)
	d1, _ := items["D1"].([]any)
	if len(d1) != 2 {
		t.Fatalf("Rechnung: Rechnungsbuchung und Zahlung erwartet: %v", items["D1"])
	}
	b := d1[1].(map[string]any)
	z := b["zeilen"].([]any)
	z1 := z[0].(map[string]any)
	if b["beleg"] != "2" || b["belegart"] != "KZ" || b["datum"] != "2026-01-20" || len(z) != 2 || z1["sh"] != "H" || z1["konto"] != "1700" || z1["betrag"] != "1.19" || z1["name"] == "" {
		t.Fatalf("Zahlung: %v", b)
	}
	if d2, _ := items["D2"].([]any); len(d2) != 1 || d2[0].(map[string]any)["text"] != "Umbuchung" {
		t.Fatalf("Beleg über JournalEntry: %v", items["D2"])
	}
	if _, ok := items["D3"]; ok {
		t.Fatalf("ohne Buchung bzw. anderer Buchungskreis: %v", items["D3"])
	}
}
