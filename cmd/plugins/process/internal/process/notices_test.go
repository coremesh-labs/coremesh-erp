package process

import (
	"testing"

	"github.com/coremesh-labs/coremesh/pkg/sdk"
)

// TestNotices: Aushang am Gebäude – Zeitraum, Abschluss zieht zurück, Wirtschaftseinheit.
func TestNotices(t *testing.T) {
	e := setup(t)
	e.at("2026-11-07")
	e.h.refs["Building|1000|AK"] = true
	e.h.refs["BusinessEntity|1000|WE-AK"] = true
	a := e.create(processObject, map[string]any{"company_code": "1000", "process_type": "AUSHANG", "subject": "Wasser abgestellt",
		"description": "Wegen Arbeiten am Steigstrang.", "building_id": "AK", "notice_from": "12.11.2026 08:00", "notice_to": "12.11.2026 12:00"})
	if a["process_id"] != "AH-2026-0001" {
		t.Fatalf("Aushang: %v", a)
	}
	if g := e.get("AH-2026-0001"); g["notice_from"] != "2026-11-12T08:00" || g["notice_to"] != "2026-11-12T12:00" {
		t.Fatalf("Zeitraum: %v / %v", g["notice_from"], g["notice_to"])
	}
	e.create(processObject, map[string]any{"company_code": "1000", "process_type": "AUSHANG", "subject": "Treppenhausreinigung",
		"entity_id": "WE-AK", "notice_to": "30.11.2026"})
	// kein Aushang: andere Vorgangsart am selben Gebäude
	e.create(processObject, map[string]any{"company_code": "1000", "process_type": "SCHADEN", "subject": "intern", "building_id": "AK"})
	_, err := e.call(processObject, "create", map[string]any{"data": map[string]any{"company_code": "1000", "process_type": "AUSHANG", "subject": "x",
		"building_id": "AK", "notice_from": "12.11.2026 08:00", "notice_to": "11.11.2026"}})
	expect(t, err, sdk.ErrInvalidArgument, "bis vor von")

	ns := func(day string, objs ...string) []map[string]any {
		return items(e.must(processObject, "notices", map[string]any{"company_code": "1000", "objects": objs, "date": day}))
	}
	if l := ns("2026-11-07", "AK", "WE-AK"); len(l) != 2 || l[0]["titel"] != "Treppenhausreinigung" || l[1]["titel"] != "Wasser abgestellt" ||
		l[1]["text"] != "Wegen Arbeiten am Steigstrang." || l[0]["bis"] != "2026-11-30T23:59" {
		t.Fatalf("Aushänge: %v", l)
	}
	if l := ns("2026-11-13", "AK"); len(l) != 0 {
		t.Fatalf("abgelaufen: %v", l)
	}
	if l := ns("2026-11-07"); len(l) != 0 {
		t.Fatalf("ohne Objekte: %v", l)
	}
	// Abschluss zieht den Aushang zurück
	e.must(processObject, "update", map[string]any{"id": "1000|AH-2026-0001", "data": map[string]any{"status": "CANCELLED", "resolution": "WITHDRAWN"}})
	if l := ns("2026-11-07", "AK"); len(l) != 0 {
		t.Fatalf("zurückgezogen: %v", l)
	}
}
