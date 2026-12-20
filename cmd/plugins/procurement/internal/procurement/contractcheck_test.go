package procurement

import (
	"strings"
	"testing"

	"github.com/coremesh-labs/coremesh/pkg/sdk"
	"github.com/coremesh-labs/coremesh/pkg/sdk/crud"
)

// TestContractCheck: Rechnung zum Vertrag gegen den Betrag laut Beleg – vergleichen,
// Vertrag anpassen (nur bei einer Kondition), Positionen neu, Betrag laut Beleg.
func TestContractCheck(t *testing.T) {
	e := setup(t)
	e.setupCompany()
	e.h.positions = []any{map[string]any{"condition_type": "EN", "name": "Prämie", "account_number": "6350", "quantity": "1", "unit": "STK",
		"unit_price": "2060.18", "amount": "2060.18"}}
	r := e.create(invoiceObject, map[string]any{"company_code": "1000", "invoice_type": "ER", "supplier_id": "HW1", "supplier_reference": "B-2027",
		"invoice_date": "2027-01-01"})
	id := "1000|" + r["invoice_id"].(string)
	e.must(invoiceObject, "takeConditions", map[string]any{"id": id, "data": map[string]any{"conditions_contract": "RV-1"}})

	// gleich / abweichend (Toleranz)
	if out := e.must(invoiceObject, "contractCompare", map[string]any{"invoice": id, "stated_amount": "2060.18"}); out["differs"] != "NO" {
		t.Fatalf("gleich: %v", out)
	}
	out := e.must(invoiceObject, "contractCompare", map[string]any{"invoice": id, "stated_amount": "2.157,44"})
	if out["differs"] != "YES" || !strings.Contains(crud.Str(out["text"]), "Differenz 97,26") {
		t.Fatalf("abweichend: %v", out)
	}
	if out := e.must(invoiceObject, "contractCompare", map[string]any{"invoice": id, "stated_amount": "2060.20", "tolerance": "0,05"}); out["differs"] != "NO" {
		t.Fatalf("Toleranz: %v", out)
	}

	// mehrere Konditionen: nicht selbsttätig
	_, err := e.call(invoiceObject, "contractAdjust", map[string]any{"invoice": id, "stated_amount": "2157.44", "valid_from": "2027-01-01"})
	expect(t, err, sdk.ErrInvalidArgument, "zwei Konditionen")

	// eine Kondition: Einzelpreis × Beleg / Summe ab dem Datum, Positionen neu, Betrag laut Beleg
	e.h.condList = []any{
		map[string]any{"contract_id": "RV-1", "condition_type": "EN", "position": 1, "calc_method": "FIXED", "unit_price": "2060.18", "valid_from": "2026-01-01", "valid_to": "9999-12-31"},
		map[string]any{"contract_id": "RV-1", "condition_type": "MA", "position": 1, "calc_method": "FIXED", "unit_price": "5", "valid_from": "2025-01-01", "valid_to": "2025-12-31"}}
	e.must(invoiceObject, "contractAdjust", map[string]any{"invoice": id, "stated_amount": "2157.44", "valid_from": "2027-01-01"})
	if strings.Join(e.h.adjusts, ";") != "1000|RV-1|EN||1 2027-01-01 2157.44" {
		t.Fatalf("adjust: %v", e.h.adjusts)
	}
	got := e.must(invoiceObject, "get", map[string]any{"id": id})
	if got["invoice_amount"] != "2157.44" || got["total"] != "2157.44" {
		t.Fatalf("Rechnung: %v", got)
	}
	if out := e.must(invoiceObject, "contractCompare", map[string]any{"invoice": id, "stated_amount": "2157.44"}); out["differs"] != "NO" {
		t.Fatalf("danach gleich: %v", out)
	}

	// Nein: nur Betrag laut Beleg – Differenzposition macht die Abweichung sichtbar
	e.h.positions[0].(map[string]any)["unit_price"], e.h.positions[0].(map[string]any)["amount"] = "2060.18", "2060.18"
	out = e.must(invoiceObject, "contractRefresh", map[string]any{"invoice": id, "stated_amount": "2157.44", "date": "2027-01-01"})
	if out["differs"] != "YES" {
		t.Fatalf("Refresh: %v", out)
	}
	e.must(invoiceObject, "statedAmount", map[string]any{"invoice": id, "stated_amount": "2157.44"})
	res, _ := e.m.db.Query(e.ctx, `SELECT item_text, amount FROM procurement__invoice_item WHERE company_code = ? AND invoice_id = ? AND is_active = ? ORDER BY line_no`,
		"1000", r["invoice_id"], true)
	if got := e.must(invoiceObject, "get", map[string]any{"id": id}); got["invoice_amount"] != "2157.44" || len(res.Rows) != 2 {
		t.Fatalf("Betrag laut Beleg: %v %v", got, res.Rows)
	}
}
