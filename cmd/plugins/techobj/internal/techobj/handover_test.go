package techobj

import (
	"strings"
	"testing"

	"github.com/coremesh-labs/coremesh/pkg/sdk"
)

// TestTakeMeter: vor Ort erfasste Zähler – Nummer berichtigen, Tausch, fehlender Zähler.
func TestTakeMeter(t *testing.T) {
	e := setup(t)
	e.fixtures()
	mk := func(object string, d map[string]any) map[string]any {
		d["company_code"] = "1000"
		return e.create(object, d)
	}
	mk("TechLocation", map[string]any{"designation": "Auerbachs Keller", "valid_from": "2020-01-01"})
	mk("TechObjectType", map[string]any{"object_class": "ZAEHLER", "designation": "Kaltwasserzähler", "medium": "KW"})
	mk("TechObjectType", map[string]any{"object_class": "ZAEHLER", "designation": "alter Typ", "medium": "KW", "status": "RETIRED"})
	mk("TechObjectType", map[string]any{"object_class": "HEIZUNG", "designation": "Therme"})
	mk("TechObject", map[string]any{"type_id": "GT0001", "designation": "KW Küche", "valid_from": "2020-01-01"})
	mk("TechObjectNumber", map[string]any{"equipment_id": "ZA0001", "number_type": "METER", "number": "4711"})
	mk("MeterPoint", map[string]any{"designation": "KW Küche", "medium": "KW", "valid_from": "2020-01-01", "measures_type": "RENTOBJ", "measures_id": "WE01"})
	mk("MeterPointLocation", map[string]any{"point_id": "MP0001", "location_id": "LG0001", "valid_from": "2020-01-01"})
	mk("MeterInstallation", map[string]any{"point_id": "MP0001", "equipment_id": "ZA0001", "valid_from": "2020-01-01"})
	mk("MeterReading", map[string]any{"equipment_id": "ZA0001", "register_code": "1", "read_on": "2025-12-31", "reading_type": "PERIODIC", "value": 100})

	types := items(e.must(setupObject, "meterTypes", map[string]any{"company_code": "1000"}))
	if len(types) != 1 || types[0]["type_id"] != "GT0001" || len(types[0]["registers"].([]any)) != 1 {
		t.Fatalf("Zählerarten: %v", types)
	}
	take := func(d map[string]any) (map[string]any, error) {
		d["company_code"], d["object"], d["id"], d["source"] = "1000", "RentObject", "WE01", "Protokoll UA-1"
		if d["date"] == nil {
			d["date"] = "2026-12-01"
		}
		return e.call(setupObject, "takeMeter", d)
	}
	// Nummer war falsch eingetragen: Gerät, Einbau und Ablesungen bleiben
	r, err := take(map[string]any{"kind": "CORRECTED", "point_id": "MP0001", "old_number": "4711", "number": "4712"})
	if err != nil || r["equipment_id"] != "ZA0001" || r["recorded"] != false {
		t.Fatal(r, err)
	}
	nums := items(e.must("TechObjectNumber", "list", map[string]any{"company_code": "1000", "equipment_id": "ZA0001"}))
	if len(nums) != 1 || nums[0]["number"] != "4712" || !strings.Contains(str(nums[0]["note"]), "vorher 4711") {
		t.Fatalf("Nummern: %v", nums)
	}
	// noch einmal dasselbe schadet nicht
	if r, err = take(map[string]any{"kind": "CORRECTED", "point_id": "MP0001", "old_number": "4711", "number": "47 12"}); err != nil {
		t.Fatal(r, err)
	}

	// Tausch an einem früheren Tag: Anfangsstand 0, die Ablesung folgt gesondert
	r, err = take(map[string]any{"kind": "REPLACED", "point_id": "MP0001", "old_number": "4712", "number": "5000", "swapped_on": "2026-06-01", "values": "14", "reading_type": "HANDOVER"})
	if err != nil || r["equipment_id"] != "ZA0002" || r["recorded"] != false {
		t.Fatal(r, err)
	}
	rd := items(e.must("MeterReading", "list", map[string]any{"company_code": "1000", "equipment_id": "ZA0002"}))
	if len(rd) != 1 || date(rd[0]["read_on"]) != "2026-06-01" || toFloat(rd[0]["value"]) != 0 || rd[0]["reading_type"] != "INSTALL" {
		t.Fatalf("Anfangsstand: %v", rd)
	}
	// Tausch am Tag selbst: der Stand ist zugleich die Ablesung
	_, err = take(map[string]any{"kind": "REPLACED", "point_id": "MP0001", "number": "6000"})
	expect(t, err, sdk.ErrInvalidArgument, "ohne Stand")
	r, err = take(map[string]any{"kind": "REPLACED", "point_id": "MP0001", "number": "6000", "values": "1=3.5", "reading_type": "HANDOVER", "reader": "Wagner"})
	if err != nil || r["equipment_id"] != "ZA0003" || r["recorded"] != true {
		t.Fatal(r, err)
	}
	rd = items(e.must("MeterReading", "list", map[string]any{"company_code": "1000", "equipment_id": "ZA0003"}))
	if len(rd) != 1 || toFloat(rd[0]["value"]) != 3.5 || rd[0]["reading_type"] != "HANDOVER" || rd[0]["reader"] != "Wagner" {
		t.Fatalf("Ablesung: %v", rd)
	}
	_, err = take(map[string]any{"kind": "REPLACED", "point_id": "MP0001", "number": "7", "values": "1", "swapped_on": "2027-01-01"})
	expect(t, err, sdk.ErrInvalidArgument, "Tausch in der Zukunft")
	_, err = take(map[string]any{"kind": "CORRECTED", "point_id": "MP0001", "number": "5000"})
	expect(t, err, sdk.ErrInvalidArgument, "Nummer eines anderen Geräts")

	// fehlender Zähler: Messpunkt am Mietobjekt, Lage wie die übrigen, Gerät, Einbau
	r, err = take(map[string]any{"kind": "NEW", "number": "8000", "type_id": "GT0001", "designation": "Kaltwasser Bad", "position": "Bad"})
	if err != nil || r["point_id"] != "MP0002" || r["equipment_id"] != "ZA0004" {
		t.Fatal(r, err)
	}
	pts := items(e.must(setupObject, "pointsFor", map[string]any{"company_code": "1000", "object": "RentObject", "id": "WE01", "date": "2026-12-01"}))
	if len(pts) != 2 || pts[1]["designation"] != "Kaltwasser Bad" || pts[1]["meter_number"] != "8000" || !strings.Contains(str(pts[1]["location"]), "Auerbachs Keller") || len(pts[1]["registers"].([]any)) != 1 {
		t.Fatalf("Messpunkte: %v", pts)
	}
	_, err = take(map[string]any{"kind": "NEW", "number": "8000", "type_id": "GT0001"})
	expect(t, err, sdk.ErrInvalidArgument, "schon eingebaut")
	_, err = take(map[string]any{"kind": "NEW", "number": "9", "type_id": "GT0003"})
	expect(t, err, sdk.ErrInvalidArgument, "kein Zähler")
	_, err = take(map[string]any{"kind": "", "number": "9", "point_id": "MP0001"})
	expect(t, err, sdk.ErrInvalidArgument, "ohne Angabe")
}
