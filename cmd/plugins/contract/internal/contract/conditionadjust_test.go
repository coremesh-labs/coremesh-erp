package contract

import (
	"testing"

	"github.com/coremesh-labs/coremesh/pkg/sdk"
)

// TestAdjustCondition: „Anpassen ab …“ – alte Zeitscheibe endet am Vortag, neue mit
// neuem Einzelpreis; am ersten Tag einer Zeitscheibe nur der Preis; Schlüssel ohne
// „Gültig ab“ meint die am Tag gültige Zeitscheibe.
func TestAdjustCondition(t *testing.T) {
	e := setup(t)
	e.basics()
	id := e.rentContract() // KM 850,00 ab 2026-01-01
	key := "1000|" + id + "|KM||1"
	r := e.must("ContractCondition", adjustAction, map[string]any{"id": key, "data": map[string]any{"adjust_from": "2027-01-01", "adjust_price": "2.157,44"}})
	if r["id"] != key+"|2027-01-01" {
		t.Fatalf("Antwort: %v", r)
	}
	conds := items(e.must("ContractCondition", "list", map[string]any{"query": map[string]any{"contract_id": id, "includeHistory": "true"}}))
	if len(conds) != 2 || conds[0]["valid_to"] != "2026-12-31" || conds[0]["amount"] != "850.00" ||
		conds[1]["valid_from"] != "2027-01-01" || conds[1]["valid_to"] != "9999-12-31" || conds[1]["amount"] != "2157.44" || conds[1]["frequency"] != conds[0]["frequency"] {
		t.Fatalf("Zeitscheiben: %v", conds)
	}
	// am ersten Tag der Zeitscheibe: nur der Preis
	e.must("ContractCondition", adjustAction, map[string]any{"id": key + "|2027-01-01", "data": map[string]any{"adjust_from": "2027-01-01", "adjust_price": "900"}})
	conds = items(e.must("ContractCondition", "list", map[string]any{"query": map[string]any{"contract_id": id, "includeHistory": "true"}}))
	if len(conds) != 2 || conds[1]["amount"] != "900.00" {
		t.Fatalf("nur Preis: %v", conds)
	}
	_, err := e.call("ContractCondition", adjustAction, map[string]any{"id": key, "data": map[string]any{"adjust_from": "2025-01-01", "adjust_price": "1"}})
	expect(t, err, sdk.ErrInvalidArgument, "vor Vertragsbeginn keine Kondition")
	_, err = e.call("ContractCondition", adjustAction, map[string]any{"id": key, "data": map[string]any{"adjust_from": "2027-02-01", "adjust_price": "-1"}})
	expect(t, err, sdk.ErrInvalidArgument, "negativ")
}
