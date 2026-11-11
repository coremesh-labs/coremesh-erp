package process

import (
	"encoding/json"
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
	if len(d.Tiles) != 1 || d.Tiles[0].Key != "ANFRAGE" || d.Tiles[0].Query["process_type"] != "ANFRAGE" {
		t.Fatalf("Kacheln: %+v", d.Tiles)
	}
	f := d.Tiles[0].Figures
	if len(f) != 4 || f[0].Count != 2 || f[1].Count != 0 || f[2].Count != 1 || f[2].Tone != metamodel.ToneDanger || f[2].Query["due"] != dueNow {
		t.Fatalf("Zahlen: %+v", f)
	}
	if len(d.Summary) != 4 || d.Summary[0].Count != 2 || d.Summary[2].Count != 1 {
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
