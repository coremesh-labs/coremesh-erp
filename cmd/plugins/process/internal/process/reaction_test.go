package process

import (
	"testing"
)

// TestReaction: selbst abgelegte Mail markiert „neue Reaktion“ mit Hinweis, Sicht
// NEU_REAKTION findet ihn, „Zur Kenntnis genommen“ bzw. eigener Eintrag nimmt die Marke weg.
func TestReaction(t *testing.T) {
	e := setup(t)
	e.at("2026-11-08")
	e.create(processObject, map[string]any{"company_code": "1000", "process_type": "SCHADEN", "subject": "Dach Studierzimmer"})
	e.create(processObject, map[string]any{"company_code": "1000", "process_type": "SCHADEN", "subject": "Keller"})
	e.must(processObject, "mailEntry", map[string]any{"company_code": "1000", "object_id": "SM-2026-0001", "kind": "MAIL_INTERN",
		"text": "E-Mail von Valentin\n\nAngebot folgt.", "author": "Valentin", "ref": "mail:r1:", "reaction": "Antwort per Mail von Valentin: AW: Dach"})
	p := e.get("SM-2026-0001")
	if p["reaction_new"] != true || p["reaction_note"] != "Antwort per Mail von Valentin: AW: Dach" {
		t.Fatalf("Reaktion: %v / %v", p["reaction_new"], p["reaction_note"])
	}
	if n := e.count("SELECT COUNT(*) FROM process__notice WHERE process_id = 'SM-2026-0001' AND kind = ? AND is_open = ?", noticeReaction, true); n != 1 {
		t.Fatalf("Hinweis: %d", n)
	}
	list := items(e.must(processObject, "list", map[string]any{"query": map[string]any{"company_code": "1000", "view": "NEU_REAKTION"}}))
	if len(list) != 1 || list[0]["process_id"] != "SM-2026-0001" {
		t.Fatalf("Sicht: %v", list)
	}
	e.must(processObject, actSeen, map[string]any{"id": "1000|SM-2026-0001"})
	if p := e.get("SM-2026-0001"); p["reaction_new"] == true {
		t.Fatal("nach „Zur Kenntnis genommen“ noch neu")
	}
	if n := e.count("SELECT COUNT(*) FROM process__notice WHERE process_id = 'SM-2026-0001' AND kind = ? AND is_open = ?", noticeReaction, true); n != 0 {
		t.Fatalf("Hinweis offen: %d", n)
	}
	// eigener Eintrag nimmt die Marke ebenfalls weg
	e.must(processObject, "mailEntry", map[string]any{"company_code": "1000", "object_id": "SM-2026-0001", "kind": "MAIL_INTERN",
		"text": "E-Mail von Valentin\n\nAngebot anbei.", "author": "Valentin", "ref": "mail:r2:", "reaction": "Antwort per Mail von Valentin"})
	e.must(processObject, "note", map[string]any{"id": "1000|SM-2026-0001", "data": map[string]any{"entry_kind": "NOTE", "entry_text": "Angebot geprüft"}})
	if p := e.get("SM-2026-0001"); p["reaction_new"] == true {
		t.Fatal("nach eigenem Eintrag noch neu")
	}
}
