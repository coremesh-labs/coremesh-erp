package process

import "testing"

// TestRemovePartner (0.17.0): Partner in einer Rolle wieder aus dem Vorgang nehmen, mit Vermerk im Verlauf.
func TestRemovePartner(t *testing.T) {
	e := setup(t)
	e.h.partners["BP-WAGNER"] = "Wagner"
	e.create(processObject, map[string]any{"company_code": "1000", "process_type": "SCHADEN", "subject": "Dach Studierzimmer"})
	e.create(partnerObject, map[string]any{"company_code": "1000", "process_id": "SM-2026-0001", "role_code": "ADMIN", "partner_id": "BP-WAGNER"})
	e.must(partnerObject, actRemovePartner, map[string]any{"id": "1000|SM-2026-0001|ADMIN|BP-WAGNER"})
	if n := e.count("SELECT COUNT(*) FROM process__partner WHERE process_id = 'SM-2026-0001'"); n != 0 {
		t.Fatalf("Partner noch da: %d", n)
	}
	if n := e.count("SELECT COUNT(*) FROM process__entry WHERE process_id = 'SM-2026-0001' AND text LIKE '% entfernt: BP-WAGNER%'"); n != 1 {
		t.Fatalf("Verlauf: %d", n)
	}
	if _, err := e.call(partnerObject, actRemovePartner, map[string]any{"id": "1000|SM-2026-0001|ADMIN|BP-WAGNER"}); err == nil {
		t.Fatal("zweites Entfernen ohne Fehler")
	}
}
