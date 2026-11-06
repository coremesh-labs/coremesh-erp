package export

import (
	"testing"
)

// Mieter-App (seit 0.8.0): Sichtart MIETER_VERTRAG mit Schlüsseln aus dem Fachmodul (je
// Fachobjekt) – ein Dataset je Mietverhältnis mit mieter.json; abgelaufene Verträge (Ende +
// Lebensdauer vorbei) bekommen keins; gleicher Inhalt ⇒ kein neuer Stand.
func TestTenantDataset(t *testing.T) {
	e := faust(t)
	e.at("2026-11-06")
	e.h.rent = "620.00"
	e.h.tenants = []map[string]any{
		{"key": "MV-2024-0016", "name": "Whg 16", "partner_id": "4712", "from": "2024-03-01"},
		{"key": "MV-2019-0003", "name": "Whg 3", "partner_id": "4711", "from": "2019-01-01", "to": "2025-12-31"},
	}
	e.create(viewObject, map[string]any{"company_code": "1000", "view_id": "MV", "name": "Mieter", "view_type": "MIETER_VERTRAG"})
	r := e.must(viewObject, "compose", map[string]any{"id": "1000|MV", "data": map[string]any{}})
	if r["created"].(int) != 1 || e.h.exports != 1 {
		t.Fatalf("ein Dataset (beendeter Vertrag ohne): %v, Abbilder %d", r, e.h.exports)
	}
	ds := e.dataset("DS-2026-0001")
	if ds["name"] != "Mietverhältnis Whg 16" || ds["partner_id"] != "4712" {
		t.Fatalf("Dataset: %v", ds)
	}
	got := e.runItems(ds["last_run"].(string))
	n := 0
	for id, it := range got {
		if isObject(id) {
			n++
			if it["file_name"] != "mieter.json" {
				t.Fatalf("Element: %v", it)
			}
		}
	}
	if n != 1 {
		t.Fatalf("Elemente: %v", got)
	}
	// täglich: gleicher Inhalt, kein neues Element; neue Miete ⇒ neues mieter.json ersetzt das alte
	e.must(viewObject, "compose", map[string]any{"id": "1000|MV", "data": map[string]any{}})
	if d := e.dataset("DS-2026-0001"); d["item_count"] != int64(1) || d["marked_count"] != int64(0) {
		t.Fatalf("ohne Änderung: %v", d)
	}
	e.h.rent = "650.00"
	e.must(viewObject, "compose", map[string]any{"id": "1000|MV", "data": map[string]any{}})
	if d := e.dataset("DS-2026-0001"); d["item_count"] != int64(2) || d["marked_count"] != int64(1) {
		t.Fatalf("Mieterhöhung: %v", d)
	}
}
