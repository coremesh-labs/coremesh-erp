package inspection

import (
	"strings"
	"testing"

	"github.com/coremesh-labs/coremesh/pkg/sdk"
)

// TestMeterNumbers: abweichende Nummer und ergänzter Zähler aus der App bis zum Abschluss.
func TestMeterNumbers(t *testing.T) {
	e := setup(t)
	e.fixtures()
	e.create("InspectionProtocol", map[string]any{"company_code": "1000", "protocol_type": "MOVE_OUT", "object_id": "WE01", "protocol_date": "2027-01-29"})
	e.must("InspectionProtocol", "prepare", map[string]any{"id": "1000|UA-2027-0001"})
	send := func(stand string, data map[string]any) {
		t.Helper()
		data["stand"] = stand
		e.must("InspectionProtocol", "appProtocol", map[string]any{"company_code": "1000", "object_id": "UA-2027-0001", "author": "Wagner", "data": data})
	}
	final := func() (map[string]any, error) {
		return e.call("InspectionProtocol", "print", map[string]any{"id": "1000|UA-2027-0001", "data": map[string]any{"pr_mode": "FINAL"}})
	}
	meters := func() []map[string]any {
		return items(e.must("InspectionMeter", "list", map[string]any{"company_code": "1000", "protocol_id": "UA-2027-0001"}))
	}
	neu := func(id, number string, v any) map[string]any {
		return map[string]any{"punkt": id, "zaehlwerk": "1", "stand": v, "nummer_art": "NEW", "neue_nummer": number, "typ": "GT0001", "name": "Kaltwasser Bad", "ort": "Bad", "einheit": "m³"}
	}
	send("2027-01-29T10:00:00Z", map[string]any{"zaehler": []any{
		map[string]any{"punkt": "MP0001", "zaehlwerk": "1", "stand": 5, "nummer_art": "REPLACED", "neue_nummer": ""}, neu("N1", "8000", 7.5), neu("N2", "9000", nil)}})
	ms := meters()
	if len(ms) != 3 || ms[1]["new_number"] != "8000" || ms[1]["designation"] != "Kaltwasser Bad" || ms[0]["number_kind"] != "REPLACED" {
		t.Fatalf("Zähler: %v", ms)
	}
	if r := e.must("InspectionProtocol", "appRound", map[string]any{"company_code": "1000"})["stand"].(map[string]any); len(r["zaehlerarten"].([]any)) != 1 {
		t.Fatalf("Zählerarten: %v", r["zaehlerarten"])
	}
	// ältere App ohne die Felder lässt die Nummer stehen; entfernter Zähler ist weg
	send("2027-01-29T11:00:00Z", map[string]any{"zaehler": []any{map[string]any{"punkt": "MP0001", "zaehlwerk": "1", "stand": 6}}, "weg_zaehler": []any{"N2", "MP0001"}})
	if ms = meters(); len(ms) != 2 || ms[0]["number_kind"] != "REPLACED" || toFloat(ms[0]["value"]) != 6 {
		t.Fatalf("Zähler: %v", ms)
	}
	_, err := final()
	expect(t, err, sdk.ErrInvalidArgument, "Abschluss ohne neue Nummer")
	send("2027-01-29T12:00:00Z", map[string]any{"zaehler": []any{map[string]any{"punkt": "MP0001", "zaehlwerk": "1", "stand": nil, "bemerkung": "verdreckt", "nummer_art": "REPLACED", "neue_nummer": "5000"}}})
	_, err = final()
	expect(t, err, sdk.ErrInvalidArgument, "Tausch heute ohne Anfangsstand")
	send("2027-01-29T13:00:00Z", map[string]any{"zaehler": []any{map[string]any{"punkt": "MP0001", "zaehlwerk": "1", "stand": 6, "nummer_art": "REPLACED", "neue_nummer": "5000"}}})
	if _, err = final(); err != nil {
		t.Fatal(err)
	}
	if len(e.h.meters) != 2 || e.h.meters[0]["values"] != "1=6" || e.h.meters[0]["old_number"] != "4711" || e.h.meters[1]["kind"] != "NEW" || e.h.meters[1]["point_id"] != "" ||
		e.h.meters[1]["designation"] != "Kaltwasser Bad WE01" {
		t.Fatalf("Übernahme: %v", e.h.meters)
	}
	// der Tausch hat seinen Stand schon gebucht, der neue Zähler bekommt die Ablesung
	if len(e.h.readings) != 1 || e.h.readings[0]["point_id"] != "MP0002" || e.h.readings[0]["equipment_id"] != "ZA0002" || toFloat(e.h.readings[0]["value"]) != 7.5 {
		t.Fatalf("Ablesungen: %v", e.h.readings)
	}
	d := e.h.rendered[len(e.h.rendered)-1]["data"].(map[string]any)["meters"].([]any)
	if a, b := str(d[0].(map[string]any)["meter_number"]), str(d[1].(map[string]any)["meter_number"]); a != "5000 (getauscht, bisher 4711)" || b != "8000 (neu erfasst)" {
		t.Fatalf("Druck: %q %q", a, b)
	}
}

// TestMeterByHand: fehlenden Zähler im Programm ergänzen.
func TestMeterByHand(t *testing.T) {
	e := setup(t)
	e.fixtures()
	e.create("InspectionProtocol", map[string]any{"company_code": "1000", "protocol_type": "MOVE_OUT", "object_id": "WE01", "protocol_date": "2027-01-29"})
	r := e.create("InspectionMeter", map[string]any{"company_code": "1000", "protocol_id": "UA-2027-0001", "type_id": "GT0001", "location": "Bad", "new_number": "8000", "value": 3})
	if r["point_id"] != "NEU1" || r["register_code"] != "1" || r["designation"] != "Kaltwasser Bad" || r["unit"] != "m³" || r["number_kind"] != "NEW" {
		t.Fatalf("ergänzt: %v", r)
	}
	_, err := e.call("InspectionMeter", "create", map[string]any{"data": map[string]any{"company_code": "1000", "protocol_id": "UA-2027-0001", "new_number": "1"}})
	expect(t, err, sdk.ErrInvalidArgument, "ohne Zählerart")
	if got := numberText("4711", meterReplaced, "5", "2026-06-01"); !strings.Contains(got, "getauscht am 01.06.2026, bisher 4711") {
		t.Fatal(got)
	}
}
