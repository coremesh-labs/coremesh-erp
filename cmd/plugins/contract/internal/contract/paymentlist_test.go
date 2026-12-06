package contract

import (
	"fmt"
	"strings"
	"testing"

	"github.com/coremesh-labs/coremesh/pkg/sdk"
)

// TestPaymentList (0.63.0): Zahlungsliste – offene Eingangsrechnung (Bank und Zweck wie an
// der Rechnung), offene Sollstellung (Zweck der Vertragsart plus Text), noch nicht gebuchter
// Jahresbeitrag mit dem Betrag des Fälligkeitstags; Lastschrift-Verträge fehlen.
func TestPaymentList(t *testing.T) {
	e := setup(t)
	e.basics()
	e.ctx = sdk.WithCall(e.ctx, sdk.CallContext{RequestID: "test", UserID: "tester", Metadata: map[string]string{sdk.MetaKeyDate: "2026-12-06"}})
	vs := e.create("Contract", map[string]any{"company_code": "1000", "contract_type": "VS", "designation": "Haftpflicht Studierzimmer",
		"partner_id": "INS", "external_number": "60492970/FK", "valid_from": "2026-01-01"})["contract_id"].(string)
	cond := func(id, amount, freq, from, to string) {
		e.create("ContractCondition", map[string]any{"company_code": "1000", "contract_id": id, "condition_type": "EN", "calc_method": "FIXED",
			"amount": amount, "frequency": freq, "payment_mode": "IN_ADVANCE", "valid_from": from, "valid_to": to, "due_day": 1})
	}
	cond(vs, "61,29", "YEARLY", "2026-01-01", "2026-12-31")
	cond(vs, "67,35", "YEARLY", "2027-01-01", "9999-12-31")
	ls := e.create("Contract", map[string]any{"company_code": "1000", "contract_type": "VS", "designation": "Gebäudeversicherung per Lastschrift",
		"partner_id": "INS", "external_number": "LS-1", "valid_from": "2026-01-01", "payment_method": "DIRECT_DEBIT"})["contract_id"].(string)
	cond(ls, "10,00", "MONTHLY", "2026-01-01", "9999-12-31")
	for _, id := range []string{vs, ls} {
		if _, err := e.call("Contract", "activate", map[string]any{"id": "1000|" + id}); err != nil {
			t.Fatal(err)
		}
	}

	// Rechnungsvorlage (Abrechnungsweg Eingangsrechnung): keine Fälligkeit in der Liste
	if _, err := e.call("ContractType", "update", map[string]any{"id": "1000|DL", "data": map[string]any{"billing_mode": "INVOICE"}}); err != nil {
		t.Fatal(err)
	}
	hw := e.create("Contract", map[string]any{"company_code": "1000", "contract_type": "DL", "designation": "Hauswart Studierzimmer",
		"partner_id": "INS", "external_number": "HW-1", "valid_from": "2026-01-01"})["contract_id"].(string)
	cond(hw, "201,73", "MONTHLY", "2026-01-01", "9999-12-31")
	if _, err := e.call("Contract", "activate", map[string]any{"id": "1000|" + hw}); err != nil {
		t.Fatal(err)
	}

	e.h.openItems = []any{
		map[string]any{"posting_date": "2026-11-16", "document_number": "1000001493", "partner_id": "AUER", "currency": "EUR", "amount_minor": -13864, "open_minor": 13864, "open": "138.64", "item_text": "ER-2026-00064 Balkontür"},
		map[string]any{"posting_date": "2026-12-01", "document_number": "1000001421", "partner_id": "INS", "contract_id": vs, "currency": "EUR", "amount_minor": -5000, "open_minor": 3998, "open": "39.98", "item_text": "Nachtrag 12/2026"},
		map[string]any{"posting_date": "2026-12-01", "document_number": "1000001422", "partner_id": "INS", "contract_id": ls, "currency": "EUR", "amount_minor": -1000, "open_minor": 1000, "open": "10.00", "item_text": "EN 12/2026"},
		map[string]any{"posting_date": "2026-01-26", "document_number": "1000000114", "partner_id": "INS", "currency": "EUR", "amount_minor": 24370, "open_minor": 11, "open": "0.11", "item_text": "Überzahlung"},
	}
	e.h.supplierInv = []map[string]any{{"invoice_id": "ER-2026-00064", "supplier_id": "AUER", "document_number": "1000001493", "reference": "R-77", "due_date": "2026-11-30"}}

	r := e.must(payListObject, "run", map[string]any{"data": map[string]any{"company_code": "1000", "pay_to": "2027-01-05"}})
	msg := r["message"].(string)
	if !strings.HasPrefix(msg, "3 Zahlungen bis 05.01.2027, zusammen 245,97 EUR") || !strings.Contains(msg, "1 Verträge mit Lastschrift") {
		t.Fatalf("Meldung: %s", msg)
	}
	blocks := r["blocks"].([]map[string]any)
	field := func(b map[string]any, label string) string {
		for _, f := range b["copy"].([]map[string]any) {
			if f["label"] == label {
				return fmt.Sprint(f["value"])
			}
		}
		return ""
	}
	// sortiert nach Fälligkeit: Rechnung (30.11.), Sollstellung (01.12.), Jahresbeitrag (01.01.2027)
	if field(blocks[0], "Verwendungszweck") != "Rechnung R-77" || field(blocks[0], "Betrag") != "138,64 EUR" || !strings.Contains(blocks[0]["note"].(string), "fällig seit 30.11.2026") {
		t.Fatalf("Rechnung: %+v", blocks[0])
	}
	if field(blocks[1], "Verwendungszweck") != "60492970/FK Nachtrag 12/2026" || field(blocks[1], "IBAN") != "DE89 3704 0044 0532 0130 00" {
		t.Fatalf("Sollstellung: %+v", blocks[1])
	}
	if field(blocks[2], "Betrag") != "67,35 EUR" || !strings.Contains(blocks[2]["note"].(string), "fällig 01.01.2027") ||
		!strings.Contains(blocks[2]["note"].(string), "noch nicht gebucht") || len(blocks[2]["qr"].([]map[string]any)) != 1 {
		t.Fatalf("Jahresbeitrag: %+v", blocks[2])
	}
	if !strings.Contains(blocks[2]["qr"].([]map[string]any)[0]["text"].(string), "EUR67.35") {
		t.Fatalf("GiroCode: %v", blocks[2]["qr"])
	}

	// gebuchte Fälligkeit erscheint nicht mehr als „noch nicht gebucht“
	if _, err := e.h.db.Exec(`INSERT INTO contract__posting (company_code, contract_id, condition_type, object_id, position, period_from, sequence, kind, billing_period, period_to, due_date, amount, currency, account_number, status, draft_id, recorded_at)
		VALUES ('1000', ?, 'EN', '', 1, '2027-01-01', 0, 'ORIGINAL', '2027-01-01', '2027-12-31', '2027-01-01', 6735, 'EUR', '6300', 'POSTED', 'D9', '2027-01-02T00:00:00Z')`, vs); err != nil {
		t.Fatal(err)
	}
	r = e.must(payListObject, "run", map[string]any{"data": map[string]any{"company_code": "1000", "pay_to": "2027-01-05"}})
	if n := len(r["blocks"].([]map[string]any)); n != 2 {
		t.Fatalf("nach dem Buchen: %d Blöcke", n)
	}
}
