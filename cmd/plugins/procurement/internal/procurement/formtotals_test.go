package procurement

import (
	"strings"
	"testing"

	"github.com/coremesh-labs/coremesh/pkg/sdk"
	"github.com/coremesh-labs/coremesh/pkg/sdk/metamodel"
)

// TestFormTotals: Summenzeile der Maske – Positionen netto, Steuer je Steuerkennzeichen
// (Position, sonst Kopf), Rechnungsbetrag laut Beleg, Differenz; „-“ = ohne Steuer.
func TestFormTotals(t *testing.T) {
	e := setup(t)
	e.setupCompany()
	totals := func(head map[string]any, items []any) (string, string) {
		t.Helper()
		resp, err := e.p.Handle(e.ctx, sdk.Request{Object: invoiceObject, Action: metamodel.TotalsAction,
			Payload: map[string]any{"record": head, "children": map[string]any{"positionen": items}}})
		if err != nil {
			t.Fatal(err)
		}
		var res metamodel.TotalsResult
		if err := sdk.Decode(resp.Payload, &res); err != nil {
			t.Fatal(err)
		}
		var b []string
		for _, l := range res.Lines {
			s := l.Label + "=" + l.Value
			if l.State != "" {
				s += "(" + l.State + ")"
			}
			b = append(b, s)
		}
		return strings.Join(b, "; "), res.Message
	}
	head := map[string]any{"company_code": "1000", "invoice_type": "ER", "currency": "EUR", "tax_code": "V19", "invoice_amount": "1.190,00"}
	items := []any{map[string]any{"amount": 600.0}, map[string]any{"quantity": "2", "unit_price": "200"}}
	if got, _ := totals(head, items); got != "Summe der Positionen=1.000,00; Umsatzsteuer 19 % auf 1.000,00=190,00; Zusammen=1.190,00(sum); Rechnungsbetrag laut Beleg=1.190,00; Differenz=0,00(ok)" {
		t.Fatalf("gleich: %s", got)
	}
	// Versicherung: brutto ohne Steuer, Kopf mit Steuerkennzeichen → Differenz sichtbar
	head = map[string]any{"company_code": "1000", "invoice_type": "ER", "tax_code": "VN19", "invoice_amount": "2157.44"}
	if got, msg := totals(head, []any{map[string]any{"amount": "2157.44"}}); !strings.Contains(got, "Differenz=-409,91(warn)") || !strings.Contains(msg, "weitere Position") {
		t.Fatalf("VN19: %s %v", got, msg)
	}
	head["dependent_types"], head["tax_code"] = "-", ""
	if got, _ := totals(head, []any{map[string]any{"amount": "2157.44"}}); got != "Summe der Positionen=2.157,44(sum); Rechnungsbetrag laut Beleg=2.157,44; Differenz=0,00(ok)" {
		t.Fatalf("ohne Steuer: %s", got)
	}
	// Rundung in der Toleranz; Betrag fehlt
	head = map[string]any{"company_code": "1000", "invoice_type": "ER", "tax_code": "V19", "invoice_amount": "119.01"}
	if got, _ := totals(head, []any{map[string]any{"amount": "100"}}); !strings.Contains(got, "Differenz (Rundung)=0,01(ok)") {
		t.Fatalf("Rundung: %s", got)
	}
	delete(head, "invoice_amount")
	if got, msg := totals(head, nil); got != "Summe der Positionen=0,00(sum)" || msg != "Rechnungsbetrag laut Beleg fehlt" {
		t.Fatalf("leer: %s %v", got, msg)
	}
}
