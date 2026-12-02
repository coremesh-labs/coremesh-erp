package process

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/coremesh-labs/coremesh/pkg/sdk/metamodel"
)

// TestDashboard: Zahlen je Vorgangsart und die Filter der Liste dazu.
func TestDashboard(t *testing.T) {
	e := setup(t)
	e.at("2026-03-02")
	e.create(processObject, map[string]any{"company_code": "1000", "process_type": "ANFRAGE", "subject": "Frage zum Hexenkessel", "follow_up": "2026-03-01"})
	e.create(processObject, map[string]any{"company_code": "1000", "process_type": "ANFRAGE", "subject": "Frage zur Walpurgisnacht", "follow_up": "2026-04-01"})

	raw, err := json.Marshal(e.must(dashboardObject, "status", map[string]any{}))
	if err != nil {
		t.Fatal(err)
	}
	var d metamodel.DashboardResponse
	if err := json.Unmarshal(raw, &d); err != nil {
		t.Fatal(err)
	}
	if len(d.Tiles) != 2 || d.Tiles[1].Key != "_reports" || d.Tiles[0].Key != "ANFRAGE" || d.Tiles[0].Query["process_type"] != "ANFRAGE" {
		t.Fatalf("Kacheln: %+v", d.Tiles)
	}
	f := d.Tiles[0].Figures
	if len(f) != 4 || f[1].Count != 2 || f[2].Count != 0 || f[3].Count != 1 || f[3].Tone != metamodel.ToneDanger || f[3].Query["due"] != dueNow {
		t.Fatalf("Zahlen: %+v", f)
	}
	if len(d.Summary) != 5 || !d.Summary[0].First || d.Summary[1].Count != 2 || d.Summary[3].Count != 1 {
		t.Fatalf("Startseite: %+v", d.Summary)
	}
	for query, want := range map[string]int{"due": 1, "status_kind": 2} {
		q := map[string]any{"company_code": "1000", "process_type": "ANFRAGE"}
		if query == "due" {
			q["due"] = dueNow
		} else {
			q["status_kind"] = kindOpen + "," + kindWaiting
		}
		if got := len(items(e.must(processObject, "list", map[string]any{"query": q}))); got != want {
			t.Fatalf("Filter %s: %d statt %d", query, got, want)
		}
	}
	if got := len(items(e.must(processObject, "list", map[string]any{"query": map[string]any{"status_kind": kindClosed}}))); got != 0 {
		t.Fatalf("abgeschlossene: %d", got)
	}
}

// TestAppFollowUp: Verbleib einer Anmerkung aus der App – Vorgang mit Betreff und Status.
func TestAppFollowUp(t *testing.T) {
	e := setup(t)
	e.at("2026-03-02")
	p := e.create(processObject, map[string]any{"company_code": "1000", "process_type": "ANFRAGE", "subject": "Frage zum Hexenkessel"})
	id := p["process_id"].(string)
	out := e.must(processObject, "appFollowUp", map[string]any{"company_code": "1000", "object_id": id, "ref": "m1"})
	if text, _ := out["text"].(string); !strings.HasPrefix(text, "Vorgang "+id+" Frage zum Hexenkessel (") || out["process_id"] != id {
		t.Fatalf("Verbleib: %v", out)
	}
	out = e.must(reportObject, "appFollowUp", map[string]any{"company_code": "1000", "object_id": "gibt-es-nicht"})
	if out["text"] != "Meldung gibt es nicht mehr" {
		t.Fatalf("unbekannte Meldung: %v", out)
	}
}
