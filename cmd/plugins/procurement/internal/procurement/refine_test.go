package procurement

import (
	"strings"
	"testing"
)

// Entwurf aus der KI: voll abziehbare Vorsteuer wird zur aufzuteilenden zum gleichen Satz,
// das Objekt kommt aus dem Dokument; andere Kennzeichen und ein eigenes Objekt bleiben.
func TestRefineDraft(t *testing.T) {
	e := setup(t)
	e.setupCompany()
	run := func(head map[string]any, objType string) (map[string]any, []any, string) {
		t.Helper()
		out := e.must(invoiceObject, "refineDraft", map[string]any{"company_code": "1000", "object_type": objType, "object_id": "LpzBrn1",
			"result": map[string]any{"invoice": head, "items": []any{map[string]any{"tax_code": "V19"}, map[string]any{"tax_code": "VN19"},
				map[string]any{"tax_code": "V7"}, map[string]any{"item_text": "ohne"}}}})
		res := out["result"].(map[string]any)
		msg, _ := out["message"].(string)
		return res["invoice"].(map[string]any), res["items"].([]any), msg
	}
	code := func(items []any, i int) any { return items[i].(map[string]any)["tax_code"] }

	h, items, msg := run(map[string]any{"invoice_type": "ER", "tax_code": "V19"}, "Building")
	if h["tax_code"] != "VA19" || h["object_type"] != "Building" || h["object_id"] != "LpzBrn1" || !strings.Contains(msg, "V19 → VA19") {
		t.Fatalf("Kopf: %v %q", h, msg)
	}
	// 7 %: aufzuteilendes Kennzeichen inaktiv → bleibt
	if code(items, 0) != "VA19" || code(items, 1) != "VN19" || code(items, 2) != "V7" || code(items, 3) != nil {
		t.Fatalf("Positionen: %v", items)
	}
	if h, _, _ = run(map[string]any{"object_type": "RentObject", "object_id": "WG1", "tax_code": "V19"}, "Building"); h["object_id"] != "WG1" || h["tax_code"] != "VA19" {
		t.Fatalf("eigenes Objekt, ohne Rechnungsart: %v", h)
	}
	if h, _, _ = run(map[string]any{}, ""); h["object_id"] != nil {
		t.Fatalf("unbekannte Objektart: %v", h)
	}
	e.must("InvoiceType", "update", map[string]any{"id": "1000|ER", "data": map[string]any{"tax_by_object": false}})
	if h, items, msg = run(map[string]any{"invoice_type": "ER", "tax_code": "V19"}, ""); h["tax_code"] != "V19" || code(items, 0) != "V19" || msg != "" {
		t.Fatalf("abgeschaltet: %v %v %q", h, items, msg)
	}
}
