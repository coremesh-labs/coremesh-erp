package process

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/coremesh-labs/coremesh/pkg/sdk"
)

// TestAppNote: Anmerkung aus der App – Eintrag mit Verfasser, doppelte Nachricht nur
// einmal, Hinweis an den Verantwortlichen, im Verlauf der Objektdaten mit Nachrichten-ID.
func TestAppNote(t *testing.T) {
	e := setup(t)
	e.at("2026-11-07")
	e.create(processObject, map[string]any{"company_code": "1000", "process_type": "SCHADEN", "subject": "Wasserschaden Küche Whg 16"})
	in := map[string]any{"company_code": "1000", "object_id": "SM-2026-0001", "data": map[string]any{"text": "Es tropft wieder."}, "author": "Margarete (Gretchen)", "ref": "msg1"}
	if r := e.must(processObject, "appNote", in); r["duplicate"] != false {
		t.Fatalf("erste Anmerkung: %v", r)
	}
	if r := e.must(processObject, "appNote", in); r["duplicate"] != true {
		t.Fatalf("doppelt: %v", r)
	}
	if n := e.count("SELECT COUNT(*) FROM process__entry WHERE source_ref = ? AND kind = ? AND author = ?", "msg1", "APP", "Margarete (Gretchen)"); n != 1 {
		t.Fatalf("Einträge: %d", n)
	}
	if n := e.count("SELECT COUNT(*) FROM process__notice WHERE kind = ? AND user_id = ?", noticeAppNote, "mephisto"); n != 1 {
		t.Fatalf("Hinweis: %d", n)
	}
	_, err := e.call(processObject, "appNote", map[string]any{"company_code": "1000", "object_id": "SM-2026-0099", "data": map[string]any{"text": "x"}, "ref": "msg2"})
	expect(t, err, sdk.ErrInvalidArgument, "gibt es nicht")

	out := e.must(processObject, "exportData", map[string]any{"id": "1000|SM-2026-0001",
		"umfang": map[string]any{"code": "MIETER", "name": "Mieter", "verlauf": "OEFFENTLICH"}})
	raw, _ := json.Marshal(out["data"])
	if !strings.Contains(string(raw), `"nachricht":"msg1"`) || !strings.Contains(string(raw), `"von":{"name":"Margarete (Gretchen)"}`) {
		t.Fatalf("Verlauf: %s", raw)
	}
}
