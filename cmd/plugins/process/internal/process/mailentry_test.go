package process

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/coremesh-labs/coremesh/pkg/sdk"
)

// TestMailEntry: Mail aus dem Posteingang – Eintrag mit Datum der Mail, doppelt nur
// einmal, MAIL_INTERN nicht öffentlich (nicht in den Objektdaten für Mieter).
func TestMailEntry(t *testing.T) {
	e := setup(t)
	e.at("2026-11-07")
	e.create(processObject, map[string]any{"company_code": "1000", "process_type": "SCHADEN", "subject": "Heizung Studierzimmer"})
	in := map[string]any{"company_code": "1000", "object_id": "SM-2026-0001", "kind": "MAIL_INTERN", "text": "E-Mail von Wagner\n\nDie Heizung ist kalt.",
		"author": "Wagner", "ref": "mail:s1:", "event_at": "2026-11-03T13:05:00Z"}
	if r := e.must(processObject, "mailEntry", in); r["duplicate"] != false {
		t.Fatalf("erste Mail: %v", r)
	}
	if r := e.must(processObject, "mailEntry", in); r["duplicate"] != true {
		t.Fatalf("doppelt: %v", r)
	}
	if n := e.count("SELECT COUNT(*) FROM process__entry WHERE source_ref = ? AND kind = ? AND event_at = ?", "mail:s1:", "MAIL_INTERN", "2026-11-03T13:05:00Z"); n != 1 {
		t.Fatalf("Einträge: %d", n)
	}
	_, err := e.call(processObject, "mailEntry", map[string]any{"company_code": "1000", "object_id": "SM-2026-0001", "kind": "GIBTSNICHT", "text": "x", "ref": "mail:s2:"})
	expect(t, err, sdk.ErrInvalidArgument, "Eintragsart unbekannt")
	out := e.must(processObject, "exportData", map[string]any{"id": "1000|SM-2026-0001",
		"umfang": map[string]any{"code": "MIETER", "name": "Mieter", "verlauf": "OEFFENTLICH"}})
	raw, _ := json.Marshal(out["data"])
	if strings.Contains(string(raw), "Heizung ist kalt") {
		t.Fatalf("interne Mail in den öffentlichen Objektdaten: %s", raw)
	}
}
