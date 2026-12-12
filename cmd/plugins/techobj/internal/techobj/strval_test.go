package techobj

import "testing"

// TestReadingTextValue: Werte als Text (Vorschlag des Agenten, Formulare) – Stand "15.35" wird zur Zahl.
func TestReadingTextValue(t *testing.T) {
	e := setup(t)
	e.fixtures()
	e.create("TechObjectType", map[string]any{"company_code": "1000", "object_class": "ZAEHLER", "designation": "Stromzähler", "medium": "STROM"})
	e.create("TechObject", map[string]any{"company_code": "1000", "type_id": "GT0001", "designation": "Unterzähler", "valid_from": "2020-01-01"})
	e.create(readingObject, map[string]any{"company_code": "1000", "equipment_id": "ZA0001", "register_code": "1", "read_on": "2025-12-06", "reading_type": "INTERIM", "value": "15.35"})
	got := e.must(readingObject, "get", map[string]any{"id": "1000|ZA0001|1|2025-12-06|INTERIM"})
	if v, ok := got["value"].(float64); !ok || v != 15.35 {
		t.Fatalf("Stand: %T %v", got["value"], got["value"])
	}
}
