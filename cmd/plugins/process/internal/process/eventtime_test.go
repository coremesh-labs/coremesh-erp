package process

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/coremesh-labs/coremesh/pkg/sdk"
)

// TestEventTime: Der Verlauf ordnet nach dem Zeitpunkt des Ereignisses – ein Nachtrag von
// Hand und eine Anmerkung, die offline auf dem Gerät geschrieben und erst später verarbeitet
// wurde, stehen an ihrer zeitlichen Stelle; die Nummer bleibt die der Erfassung.
func TestEventTime(t *testing.T) {
	e := setup(t)
	e.at("2026-11-07")
	e.create(processObject, map[string]any{"company_code": "1000", "process_type": "SCHADEN", "subject": "Wasserschaden Küche Whg 16"})
	id := "1000|SM-2026-0001"
	e.must(processObject, "note", map[string]any{"id": id, "data": map[string]any{"entry_text": "heute: Handwerker bestellt"}})
	e.must(processObject, "appNote", map[string]any{"company_code": "1000", "object_id": "SM-2026-0001", "data": map[string]any{"text": "gestern offline geschrieben"},
		"author": "Gretchen", "ref": "1762452000000-aaaaaaaaaaaaaaaa", "erstellt": "2026-11-06T18:00:00Z"})
	e.must(processObject, "note", map[string]any{"id": id, "data": map[string]any{"entry_text": "Nachtrag: Anruf Frau Marthe", "entry_when": "05.11.2026 10:15"}})
	e.must(processObject, "appNote", map[string]any{"company_code": "1000", "object_id": "SM-2026-0001", "data": map[string]any{"text": "Uhr des Geräts falsch"},
		"author": "Gretchen", "ref": "1862452000000-bbbbbbbbbbbbbbbb", "erstellt": "2029-01-01T00:00:00Z"})
	_, err := e.call(processObject, "note", map[string]any{"id": id, "data": map[string]any{"entry_text": "x", "entry_when": "01.01.2027"}})
	expect(t, err, sdk.ErrInvalidArgument, "in der Zukunft")
	_, err = e.call(processObject, "note", map[string]any{"id": id, "data": map[string]any{"entry_text": "x", "entry_when": "gestern"}})
	expect(t, err, sdk.ErrInvalidArgument, "TT.MM.JJJJ")

	res, err := e.m.db.Query(e.ctx, "SELECT text FROM process__entry WHERE process_id = ? AND kind <> ? ORDER BY "+entryOrder, "SM-2026-0001", "SYSTEM")
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, r := range res.Rows {
		got = append(got, r[0].(string))
	}
	want := "Nachtrag: Anruf Frau Marthe|gestern offline geschrieben|heute: Handwerker bestellt|Uhr des Geräts falsch"
	if strings.Join(got, "|") != want {
		t.Fatalf("Reihenfolge:\n got %s\nwant %s", strings.Join(got, "|"), want)
	}
	// seit 0.25.0: Liste bzw. Abschnitt Verlauf am Vorgang – neueste zuerst
	lst := e.must(entryObject, "list", map[string]any{"query": map[string]any{"company_code": "1000", "process_id": "SM-2026-0001"}})
	var desc []string
	for _, it := range lst["items"].([]any) {
		if r := it.(map[string]any); r["kind"] != "SYSTEM" {
			if r["event_at"] == nil || r["event_at"] == "" {
				t.Fatalf("ohne Zeitpunkt: %v", r)
			}
			desc = append(desc, r["text"].(string))
		}
	}
	if w := "Uhr des Geräts falsch|heute: Handwerker bestellt|gestern offline geschrieben|Nachtrag: Anruf Frau Marthe"; strings.Join(desc, "|") != w {
		t.Fatalf("Liste neueste zuerst:\n got %s\nwant %s", strings.Join(desc, "|"), w)
	}
	// Objektdaten für die App: gleiche Reihenfolge, Zeitpunkt des Ereignisses, Nachtrag mit „erfasst“
	out := e.must(processObject, "exportData", map[string]any{"id": id,
		"umfang": map[string]any{"code": "MIETER", "name": "Mieter", "verlauf": "OEFFENTLICH"}})
	raw, _ := json.Marshal(out["data"])
	s := string(raw)
	i, j := strings.Index(s, "gestern offline geschrieben"), strings.Index(s, "Uhr des Geräts falsch")
	if i < 0 || j < 0 || i > j || !strings.Contains(s, `"zeit":"2026-11-06T18:00:00Z"`) || !strings.Contains(s, `"erfasst":"2026-11-07T09:00:00Z"`) {
		t.Fatalf("Verlauf der Objektdaten: %s", s)
	}
}
