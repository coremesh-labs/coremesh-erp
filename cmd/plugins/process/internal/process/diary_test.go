package process

import (
	"testing"

	"github.com/coremesh-labs/coremesh/pkg/sdk"
)

// TestDiary: Tagebuch zum Mietverhältnis Marthe Schwerdtlein – Vertrag Pflicht, ein offenes
// Tagebuch je Vertrag, keine Wiedervorlage, kein Hinweis ohne Bewegung, Einträge im Verlauf.
func TestDiary(t *testing.T) {
	e := setup(t)
	e.at("2026-03-02")
	e.h.refs["Contract|1000|MV-0001"] = true
	_, err := e.call(processObject, "create", map[string]any{"data": map[string]any{"company_code": "1000", "process_type": "MIETTAGEBUCH", "subject": "ohne Vertrag"}})
	expect(t, err, sdk.ErrInvalidArgument, "Vertrag ist bei der Vorgangsart Tagebuch Mietverhältnis Pflicht")
	p := e.create(processObject, map[string]any{"company_code": "1000", "process_type": "MIETTAGEBUCH", "subject": "Tagebuch Marthe Schwerdtlein",
		"contract_id": "MV-0001"})
	if p["process_id"] != "TB-2026-0001" {
		t.Fatalf("Nummer: %v", p["process_id"])
	}
	got := e.get("TB-2026-0001")
	if got["follow_up"] != nil || got["next_due"] != nil || len(e.steps("TB-2026-0001")) != 0 {
		t.Fatalf("ohne Wiedervorlage: %v %v", got["follow_up"], got["next_due"])
	}
	_, err = e.call(processObject, "create", map[string]any{"data": map[string]any{"company_code": "1000", "process_type": "MIETTAGEBUCH", "subject": "zweites",
		"contract_id": "MV-0001"}})
	expect(t, err, sdk.ErrInvalidArgument, "TB-2026-0001")
	// Einträge; ändern bleibt ohne Wiedervorlage möglich
	e.must(processObject, "note", map[string]any{"id": "1000|TB-2026-0001", "data": map[string]any{"entry_text": "Anruf: Fahrrad im Treppenhaus, wird entfernt."}})
	e.must(processObject, "update", map[string]any{"id": "1000|TB-2026-0001", "data": map[string]any{"description": "laufende Notizen"}})
	if n := e.count("SELECT COUNT(*) FROM process__entry WHERE process_id = ? AND text LIKE ?", "TB-2026-0001", "Anruf:%"); n != 1 {
		t.Fatalf("Eintrag: %d", n)
	}
	// auch mit „ohne Bewegung“ an der Art: kein Hinweis, keine Frist
	if _, err := e.m.db.Exec(e.ctx, "UPDATE process__type SET idle_days = 1 WHERE company_code = ? AND code = ?", "1000", "MIETTAGEBUCH"); err != nil {
		t.Fatal(err)
	}
	e.at("2026-06-01")
	if r, err := e.m.checkDue(e.ctx); err != nil || r.Due+r.Overdue+r.Escalated+r.Idle != 0 {
		t.Fatalf("Zeitgeber: %+v %v", r, err)
	}
	// Schalter der Art: „einer je Bezug“ braucht „Bezug Pflicht“
	_, err = e.call("ProcessType", "update", map[string]any{"id": "1000|MIETTAGEBUCH", "data": map[string]any{"ref_required": ""}})
	expect(t, err, sdk.ErrInvalidArgument, "braucht „Bezug Pflicht“")
}
