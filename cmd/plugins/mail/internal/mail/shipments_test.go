package mail

import (
	"encoding/base64"
	"encoding/json"
	"strings"
	"testing"
	"time"
)

// Briefsendung: Einschreiben Einwurf an Marthe, Frist Ende Dezember; Erinnerung nach
// Katalog (Werktage Mo–Sa), Statusseite ablegen beendet sie.
func TestShipmentReminderAndStatusPage(t *testing.T) {
	e := setup(t)
	now := time.Date(2026, 12, 23, 10, 0, 0, 0, time.Local) // Mittwoch
	e.m.now = func() time.Time { return now }
	e.must(shipKindObject, "examples", map[string]any{})
	if n := e.count("SELECT COUNT(*) FROM mail__shipment_kind WHERE track = 1"); n != 3 {
		t.Fatalf("Versandarten mit Abfrage: %d", n)
	}
	if _, err := e.call(shipmentObject, "create", map[string]any{"data": map[string]any{"company_code": "2000", "kind": "EINWURF", "posted_on": "2026-12-23",
		"partner_id": "P-MARTHE", "subject": "Nebenkostenabrechnung 2025"}}); err == nil || !strings.Contains(err.Error(), "Sendungsnummer fehlt") {
		t.Fatalf("Einschreiben ohne Sendungsnummer: %v", err)
	}
	e.must(shipmentObject, "create", map[string]any{"data": map[string]any{"company_code": "2000", "kind": "einwurf", "tracking_no": "rz 05 035  120 3de",
		"posted_on": "2026-12-23", "partner_id": "P-MARTHE", "subject": "Nebenkostenabrechnung 2025", "contract_id": "2000|MV-0001",
		"deadline": "2026-12-31", "deadline_text": "Zugang der Abrechnung"}})
	id := "2000|BS-2026-0001"
	// erste Abfrage 2 Werktage nach Mittwoch = Freitag; Warnung 3 Werktage vor Do 31.12. = Mo 28.12.
	if s := e.str("SELECT tracking_no || '|' || next_check || '|' || risk_from || '|' || status FROM mail__shipment WHERE ship_id = 'BS-2026-0001'"); s != "RZ 05 035 120 3DE|2026-12-25|2026-12-28|POSTED" {
		t.Fatalf("Sendung: %s", s)
	}
	rec := e.must(shipmentObject, "get", map[string]any{"id": id})
	if l, _ := rec["_links"].(map[string]any)["tracking_no"].(string); !strings.HasSuffix(l, "piececode=RZ050351203DE") {
		t.Fatalf("Link: %v", rec["_links"])
	}
	due := func(q string) int {
		r := e.must(shipmentObject, "list", map[string]any{"query": map[string]any{"check_due": q}})
		items, _ := r["items"].([]any)
		return len(items)
	}
	if due("due") != 0 {
		t.Fatal("heute noch nicht fällig")
	}
	now = time.Date(2026, 12, 28, 9, 0, 0, 0, time.Local) // Montag
	if due("due") != 1 || due("risk") != 1 {
		t.Fatalf("fällig %d, Frist in Gefahr %d", due("due"), due("risk"))
	}
	d := e.must(dashboardObject, "status", map[string]any{})
	if !strings.Contains(toJSON(d), `"count":1,"label":"Status bei der Post abfragen"`) {
		t.Fatalf("Dashboard: %s", toJSON(d))
	}
	// abgefragt, noch unterwegs → nächster Werktag
	e.must(shipmentObject, "checked", map[string]any{"id": id})
	if s := e.str("SELECT next_check || '|' || last_check FROM mail__shipment WHERE ship_id = 'BS-2026-0001'"); s != "2026-12-29|2026-12-28" {
		t.Fatalf("nach Abfrage: %s", s)
	}
	pdf := base64.StdEncoding.EncodeToString([]byte("%PDF-1.4\n"))
	if _, err := e.call(shipmentObject, actShipStatus, map[string]any{"id": id, "data": map[string]any{"ship_file": pdf, "ship_file_name": "status.pdf",
		"ship_new_status": "DELIVERED"}}); err == nil {
		t.Fatal("zugestellt ohne Datum")
	}
	r := e.must(shipmentObject, actShipStatus, map[string]any{"id": id, "data": map[string]any{"ship_file": pdf, "ship_file_name": "status.pdf",
		"ship_new_status": "DELIVERED", "ship_delivered_on": "2026-12-28"}})
	if !strings.Contains(r["message"].(string), "zugestellt am 28.12.2026") {
		t.Fatalf("Meldung: %v", r["message"])
	}
	st := e.h.stored[len(e.h.stored)-1]
	if st["doc_type"] != "LETTER" || st["partner_id"] != "P-MARTHE" || !strings.Contains(toJSON(st["refs"]), "MV-0001") || !strings.Contains(st["title"].(string), "zugestellt") {
		t.Fatalf("DMS: %v", st)
	}
	if s := e.str("SELECT status || '|' || delivered_on || '|' || COALESCE(next_check, '-') || '|' || proof_docs FROM mail__shipment WHERE ship_id = 'BS-2026-0001'"); s != "DELIVERED|2026-12-28|-|D1" {
		t.Fatalf("nach Statusseite: %s", s)
	}
	if due("due") != 0 || due("risk") != 0 {
		t.Fatal("Erinnerung nicht beendet")
	}
	// Nachweis (Foto) hängt an, ohne Status
	e.must(shipmentObject, actShipProof, map[string]any{"id": id, "data": map[string]any{"ship_file": pdf, "ship_file_name": "umschlag.jpg"}})
	if s := e.str("SELECT proof_docs FROM mail__shipment WHERE ship_id = 'BS-2026-0001'"); s != "D1\nD2" {
		t.Fatalf("Nachweise: %q", s)
	}
}

func toJSON(v any) string { b, _ := json.Marshal(v); return string(b) }
