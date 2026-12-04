package inspection

import (
	"strings"
	"testing"

	"github.com/coremesh-labs/coremesh/pkg/sdk"
)

// TestDefects: Textbaustein füllt Text, Verantwortung und Frist; eigene Angaben bleiben;
// beim Abschluss je verfolgtem Mangel ein Schritt mit Frist.
func TestDefects(t *testing.T) {
	e := setup(t)
	e.fixtures()
	e.create("InspectionProtocol", map[string]any{"company_code": "1000", "protocol_type": "MOVE_OUT", "object_id": "WE01", "protocol_date": "2027-01-29"})
	id := map[string]any{"id": "1000|UA-2027-0001"}
	e.must("InspectionProtocol", "prepare", id)
	add := func(d map[string]any) (map[string]any, error) {
		d["company_code"], d["protocol_id"] = "1000", "UA-2027-0001"
		return e.call("InspectionDefect", "create", map[string]any{"data": d})
	}
	ok := func(d map[string]any) map[string]any {
		t.Helper()
		r, err := add(d)
		if err != nil {
			t.Fatal(err)
		}
		return r
	}

	a := ok(map[string]any{"item_line": 2, "text_code": "wand_loch"})
	if a["room_name"] != "Flur" || a["component_name"] != "Türen" || a["category"] != "WAND" || a["text"] != "… Dübellöcher nicht verschlossen." ||
		a["responsible"] != "TENANT" || date(a["due_on"]) != "2027-02-12" {
		t.Fatalf("Baustein: %v", a)
	}
	// Frist des Bausteins (3 Tage) statt der Verantwortung (30); bei anderer Verantwortung gilt deren Frist
	if r := ok(map[string]any{"room_name": "Küche", "text_code": "EL_KABEL"}); date(r["due_on"]) != "2027-02-01" {
		t.Fatalf("Frist Baustein: %v", r)
	}
	if r := ok(map[string]any{"room_name": "Küche", "text_code": "EL_KABEL", "responsible": "TENANT", "text": "Lampe abgeschnitten", "due_on": "2027-01-31"}); r["text"] != "Lampe abgeschnitten" || date(r["due_on"]) != "2027-01-31" || r["category"] != "ELEKTRO" {
		t.Fatalf("eigene Angaben: %v", r)
	}
	if r := ok(map[string]any{"room_name": "Küche", "text": "Einbauküche bleibt", "responsible": "SUCCESSOR"}); r["due_on"] != nil {
		t.Fatalf("ohne Frist: %v", r)
	}
	for what, d := range map[string]map[string]any{
		"Raum fehlt":                    {"text": "x"},
		"Text fehlt":                    {"room_name": "Flur"},
		"Zeile unbekannt":               {"item_line": 99, "text": "x"},
		"Baustein unbekannt":            {"room_name": "Flur", "text_code": "NIX"},
		"Verantwortung unbekannt":       {"room_name": "Flur", "text": "x", "responsible": "NIX"},
		"Frist vor dem Protokoll":       {"room_name": "Flur", "text": "x", "due_on": "2027-01-01"},
		"Mängelkategorie gibt es nicht": {"room_name": "Flur", "text": "x", "category": "NIX"},
	} {
		_, err := add(d)
		expect(t, err, sdk.ErrInvalidArgument, what)
	}
	// Baustein wechseln: unveränderte Vorschläge weichen, eigener Text bleibt
	u := e.must("InspectionDefect", "update", map[string]any{"id": "1000|UA-2027-0001|2", "data": map[string]any{"text_code": "EL_DOSE"}})
	if !strings.HasPrefix(str(u["text"]), "Steckdose") || date(u["due_on"]) != "2027-02-28" {
		t.Fatalf("Wechsel: %v", u)
	}
	u = e.must("InspectionDefect", "update", map[string]any{"id": "1000|UA-2027-0001|3", "data": map[string]any{"text_code": "EL_DOSE"}})
	if u["text"] != "Lampe abgeschnitten" || u["responsible"] != "TENANT" {
		t.Fatalf("Wechsel mit eigenem Text: %v", u)
	}
	// Frist lässt sich leeren und kommt nicht von selbst zurück
	if u = e.must("InspectionDefect", "update", map[string]any{"id": "1000|UA-2027-0001|3", "data": map[string]any{"due_on": nil}}); u["due_on"] != nil {
		t.Fatalf("Frist leeren: %v", u)
	}

	// Zustand „Mangel“ ohne eigenen Mangel geht mit; mit Mangel nicht doppelt
	e.must("InspectionItem", "update", map[string]any{"id": "1000|UA-2027-0001|1", "data": map[string]any{"condition": "DIRTY"}})
	e.must("InspectionItem", "update", map[string]any{"id": "1000|UA-2027-0001|2", "data": map[string]any{"condition": "DEFECT"}})
	e.must("InspectionMeter", "update", map[string]any{"id": "1000|UA-2027-0001|MP0001|1", "data": map[string]any{"value": 140}})
	final := map[string]any{"id": "1000|UA-2027-0001", "data": map[string]any{"pr_mode": "FINAL"}}
	_, err := e.call("InspectionProtocol", "print", final)
	expect(t, err, sdk.ErrInvalidArgument, "Lücke")
	if !strings.Contains(err.Error(), "Mangel 1 (Flur, Türen)") || len(e.h.readings) != 0 {
		t.Fatalf("Lücke: %v", err)
	}
	e.must("InspectionDefect", "update", map[string]any{"id": "1000|UA-2027-0001|1", "data": map[string]any{"text": "8 Dübellöcher nicht verschlossen."}})
	r := e.must("InspectionProtocol", "print", final)
	// 4 erfasste + 1 aus dem Zustand, „Nachmieter übernimmt“ nur im Protokoll
	if !strings.Contains(str(r["message"]), "4 Mängel als Vorgang SM-2026-0001") || len(e.h.steps) != 4 {
		t.Fatalf("Abschluss: %v, %d Schritte", r["message"], len(e.h.steps))
	}
	if s := e.h.steps[0]; s["name"] != "Mangel 1: Flur, Türen – 8 Dübellöcher nicht verschlossen." || s["due_date"] != "2027-02-12" || s["role_hint"] != "Mieter" || toInt(s["step_no"]) != 1010 {
		t.Fatalf("Schritt: %v", s)
	}
	desc := str(e.h.processes[0]["description"])
	if !strings.Contains(desc, "1. Flur, Türen: 8 Dübellöcher nicht verschlossen. (Mieter, bis 12.02.2027)") || strings.Contains(desc, "Einbauküche") || !strings.Contains(desc, "5. Flur, Boden: verschmutzt") {
		t.Fatalf("Beschreibung: %s", desc)
	}
	d := e.h.rendered[len(e.h.rendered)-1]["data"].(map[string]any)["defects"].([]any)
	if len(d) != 5 || d[0].(map[string]any)["responsible"] != "Mieter" || d[0].(map[string]any)["due"] != "2027-02-12" {
		t.Fatalf("Druckdaten: %v", d)
	}
	_, err = add(map[string]any{"room_name": "Flur", "text": "nachträglich"})
	expect(t, err, sdk.ErrInvalidArgument, "abgeschlossen")
}

// TestDefectTexts: eigene Bausteine ohne Schlüssel bekommen eine Nummer.
func TestDefectTexts(t *testing.T) {
	e := setup(t)
	e.must("InspectionSetup", "setupCompany", map[string]any{"company": "1000"})
	a := e.create("InspectionDefectText", map[string]any{"company_code": "1000", "name": "Kleberreste", "category": "boden", "text": "Kleberreste auf dem Boden."})
	b := e.create("InspectionDefectText", map[string]any{"company_code": "1000", "name": "Teppich", "category": "BODEN", "text": "Teppich verklebt.", "responsible": "tenant", "due_days": 10})
	if a["code"] != "T001" || b["code"] != "T002" || b["responsible"] != "TENANT" {
		t.Fatalf("Nummern: %v %v", a, b)
	}
	for _, d := range []map[string]any{
		{"name": "x", "category": "NIX", "text": "x"}, {"name": "x", "category": "BODEN"}, {"name": "x", "category": "BODEN", "text": "x", "due_days": -1},
		{"name": "x", "category": "BODEN", "text": "x", "responsible": "NIX"}, {"name": "x", "category": "BODEN", "text": "x", "protocol_types": "NIX"},
	} {
		d["company_code"] = "1000"
		_, err := e.call("InspectionDefectText", "create", map[string]any{"data": d})
		expect(t, err, sdk.ErrInvalidArgument, str(d))
	}
	for _, c := range catalogDefaults["defect_text"] {
		if !codeRe.MatchString(str(c["code"])) {
			t.Errorf("Schlüssel %s", c["code"])
		}
		for k, table := range map[string]string{"category": "defect_category", "responsible": "responsible"} {
			if ok, err := e.m.exists(e.ctx, table, "1000", str(c[k])); err != nil || !ok {
				t.Errorf("%s: %s %v fehlt", c["code"], k, c[k])
			}
		}
	}
}
