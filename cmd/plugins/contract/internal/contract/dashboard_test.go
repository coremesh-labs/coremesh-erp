package contract

import (
	"encoding/json"
	"testing"

	"github.com/coremesh-labs/coremesh/pkg/sdk"
	"github.com/coremesh-labs/coremesh/pkg/sdk/metamodel"
)

// TestDashboard: der Status des Moduls ist abrufbar; jede Zahl hat Text und Schlüssel.
func TestDashboard(t *testing.T) {
	e := setup(t)
	resp, err := e.p.Handle(e.ctx, sdk.Request{Object: dashboardObject, Action: "status"})
	if err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(resp.Payload)
	if err != nil {
		t.Fatal(err)
	}
	var d metamodel.DashboardResponse
	if err := json.Unmarshal(raw, &d); err != nil {
		t.Fatal(err)
	}
	if len(d.Summary) < 3 || len(d.Tiles) < 3 {
		t.Fatalf("Status: %+v", d)
	}
	for _, f := range d.Summary {
		if f.Label == "" || f.LabelKey == "" {
			t.Fatalf("Zahl unvollständig: %+v", f)
		}
	}
}
