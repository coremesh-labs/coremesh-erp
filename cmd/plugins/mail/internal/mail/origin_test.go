package mail

import "testing"

// TestOriginDiscard (0.18.0): verworfener Entwurf meldet sich beim anlegenden Modul.
func TestOriginDiscard(t *testing.T) {
	w := newWorld(t, 10)
	mb := w.must(mailboxObject, "get", map[string]any{"id": "2000|FAUST"})
	mb["smtp_host"], mb["smtp_port"] = "127.0.0.1", 1
	delete(mb, "password")
	w.must(mailboxObject, "update", map[string]any{"id": "2000|FAUST", "data": mb})
	r := w.must(outgoingObject, "compose", map[string]any{"company_code": "2000", "recipients": "marthe@example.org", "subject": "Stände", "body": "x",
		"origin": map[string]any{"object": "MeterReading", "data": map[string]any{"reported_to": "Stadtwerke"}}})
	w.must(outgoingObject, "discard", map[string]any{"id": r["id"]})
	if len(w.h.results) != 1 || w.h.results[0]["result"] != originDiscarded || w.h.results[0]["out_id"] != r["out_id"] ||
		w.h.results[0]["data"].(map[string]any)["reported_to"] != "Stadtwerke" {
		t.Fatalf("Rückmeldung: %v", w.h.results)
	}
}
