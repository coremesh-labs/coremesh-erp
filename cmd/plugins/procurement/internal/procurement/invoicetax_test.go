package procurement

import "testing"

// Netto, Umsatzsteuer und Brutto der Rechnung: netto erfasst aus der Steuerposition (auch
// nicht abziehbar), brutto erfasst herausgerechnet, ohne Steuerkennzeichen unbekannt.
func TestInvoiceNetTaxGross(t *testing.T) {
	e := setup(t)
	e.setupCompany()
	for _, c := range []struct {
		ref, code, amount string
		netto             bool
		net, tax, total   any
	}{
		{"N1", "VN19", "116,50", true, "116.50", "22.14", "138.64"},
		{"N2", "V19", "100,00", true, "100.00", "19.00", "119.00"},
		{"N3", "", "50,00", true, "50.00", "0.00", "50.00"},
		{"B1", "VN19", "138,64", false, "116.50", "22.14", "138.64"},
		{"B2", "", "80,00", false, nil, nil, "80.00"},
	} {
		id := e.create(invoiceObject, map[string]any{"company_code": "1000", "invoice_type": "ER", "supplier_id": "HW1", "supplier_reference": c.ref,
			"invoice_date": "2026-11-16", "net_amounts": c.netto, "object_type": "Building", "object_id": "LpzBrn1"})["invoice_id"].(string)
		e.create(itemObject, map[string]any{"company_code": "1000", "invoice_id": id, "cost_category": "INSTAND", "amount": c.amount, "tax_code": c.code})
		got := e.must(invoiceObject, "get", map[string]any{"id": "1000|" + id})
		if got["net_total"] != c.net || got["tax_total"] != c.tax || got["total"] != c.total {
			t.Errorf("%s: netto %v, Steuer %v, brutto %v", c.ref, got["net_total"], got["tax_total"], got["total"])
		}
	}
}
