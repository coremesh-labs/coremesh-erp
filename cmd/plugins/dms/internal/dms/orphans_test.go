package dms

import (
	"strings"
	"testing"
	"time"

	"github.com/coremesh-labs/coremesh/pkg/sdk"
	"github.com/coremesh-labs/coremesh/pkg/sdk/events"
)

// TestOrphanRetention: Verweis im Abschnitt Dokumente entfernt → Bezug im DMS
// beendet, ohne Bezug gilt die kurze Frist der Dokumentart; danach aufräumen.
func TestOrphanRetention(t *testing.T) {
	e := setup(t)
	e.company()
	e.create(retentionObject, map[string]any{"code": "M1", "name": "1 Monat", "years": 0, "months": 1, "start": "DOC_DATE"})
	e.must(docTypeObject, "update", map[string]any{"id": "NOTICE", "data": map[string]any{"orphan_retention": "M1"}})
	id := e.fileDoc("3.0.1", "NOTICE", "2026-02-01", "JournalDraft", "D2")
	var refID string
	if err := e.h.db.QueryRow(`SELECT doc_ref_id FROM dms__document_ref WHERE document_id = ? AND is_active = 1`, id).Scan(&refID); err != nil || refID == "" {
		t.Fatalf("Verweis: %q %v", refID, err)
	}
	before := e.must(docObject, "get", map[string]any{"id": id})["retain_until"]

	ev := func(refID string) {
		t.Helper()
		if _, err := e.p.Handle(e.ctx, sdk.Request{Object: searchEventObject, Action: events.CallbackAction, Payload: map[string]any{
			"event": events.Event{Object: "Documents", Action: "detach", EntityID: refID}}}); err != nil {
			t.Fatal(err)
		}
	}
	ev("R-unbekannt")
	if d := e.must(docObject, "get", map[string]any{"id": id}); d["retain_until"] != before {
		t.Fatalf("fremder Verweis änderte die Frist: %v", d["retain_until"])
	}
	ev(refID)
	var n int
	if err := e.h.db.QueryRow(`SELECT COUNT(*) FROM dms__document_ref WHERE document_id = ? AND is_active = 1`, id).Scan(&n); err != nil || n != 0 {
		t.Fatalf("Bezug noch aktiv: %d %v", n, err)
	}
	want := time.Now().AddDate(0, 1, 0).Format(time.DateOnly)
	if d := e.must(docObject, "get", map[string]any{"id": id}); d["retain_until"] != want {
		t.Fatalf("Frist ohne Bezug: %v (vorher %v)", d["retain_until"], before)
	}
	// noch nicht abgelaufen: nichts gelöscht
	r := e.must(companyObject, "removeOrphans", map[string]any{"id": "2000"})
	if !strings.Contains(r["message"].(string), "0 Dokumente") {
		t.Fatalf("zu früh: %v", r)
	}
	if _, err := e.h.db.Exec(`UPDATE dms__document SET retain_until = ? WHERE id = ?`, "2020-01-01", id); err != nil {
		t.Fatal(err)
	}
	r = e.must(companyObject, "removeOrphans", map[string]any{"id": "2000"})
	if !strings.Contains(r["message"].(string), "1 Dokumente") {
		t.Fatalf("aufräumen: %v", r)
	}
	if d := e.must(docObject, "get", map[string]any{"id": id}); d["status"] != stRemoved {
		t.Fatalf("Status: %v", d["status"])
	}
}

// TestRenameKeepsRefs (0.41.2): Das Event des entfernten Verweises trifft schon
// während des Umlegens ein – die Bezüge bleiben trotzdem bestehen.
func TestRenameKeepsRefs(t *testing.T) {
	e := setup(t)
	e.company()
	id := e.fileDoc("3.0.1", "NOTICE", "2026-02-01", "JournalDraft", "D2")
	e.h.onDetach = func(refID string) {
		if _, err := e.p.Handle(e.ctx, sdk.Request{Object: searchEventObject, Action: events.CallbackAction, Payload: map[string]any{
			"event": events.Event{Object: "Documents", Action: "detach", EntityID: refID}}}); err != nil {
			t.Error(err)
		}
	}
	e.must(docObject, "rename", map[string]any{"id": id, "data": map[string]any{"rename_account": "4.2.0"}})
	if len(e.h.detached) == 0 {
		t.Fatal("alter Verweis nicht entfernt")
	}
	var n int
	if err := e.h.db.QueryRow(`SELECT COUNT(*) FROM dms__document_ref WHERE document_id = ? AND is_active = 1 AND doc_ref_id IS NOT NULL`, id).Scan(&n); err != nil || n != 1 {
		t.Fatalf("Bezug nach dem Umlegen: %d %v", n, err)
	}
}
