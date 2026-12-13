package process

import (
	"fmt"
	"testing"

	"github.com/coremesh-labs/coremesh/pkg/sdk"
)

// TestReplyEntry (0.27.0): „Antworten …“ nur an Mails des Verlaufs; Kennung, Datum und
// Vorgang gehen an den Posteingang, danach öffnet sich der Entwurf.
func TestReplyEntry(t *testing.T) {
	e := setup(t)
	e.at("2026-11-07")
	e.create(processObject, map[string]any{"company_code": "1000", "process_type": "SCHADEN", "subject": "Heizung Studierzimmer"})
	r := e.must(processObject, "mailEntry", map[string]any{"company_code": "1000", "object_id": "SM-2026-0001", "kind": "MAIL_INTERN", "text": "E-Mail von Wagner",
		"author": "Wagner", "ref": "mail:s1:0", "event_at": "2026-11-03T13:05:00Z"})
	no := fmt.Sprint(r["entry_no"])
	lst := e.must(entryObject, "list", map[string]any{"query": map[string]any{"company_code": "1000", "process_id": "SM-2026-0001"}})
	for _, it := range lst["items"].([]any) {
		row := it.(map[string]any)
		_, hidden := row["_hidden_actions"]
		if mail := fmt.Sprint(row["entry_no"]) == no; mail == hidden {
			t.Fatalf("Aktion am Eintrag: %v", row)
		}
	}
	out := e.must(entryObject, actReply, map[string]any{"id": "1000|SM-2026-0001|" + no})
	if o, _ := out["open"].(map[string]any); o["object"] != "MailOutgoing" || o["id"] != "1000|OUT-2" {
		t.Fatalf("Ergebnis: %v", out)
	}
	c := e.h.composed[len(e.h.composed)-1]
	if c["ref"] != "mail:s1:0" || c["process_id"] != "SM-2026-0001" || c["event_at"] != "2026-11-03T13:05:00Z" {
		t.Fatalf("Aufruf: %v", c)
	}
	_, err := e.call(entryObject, actReply, map[string]any{"id": "1000|SM-2026-0001|1"})
	expect(t, err, sdk.ErrInvalidArgument, "Systemeintrag")
}
