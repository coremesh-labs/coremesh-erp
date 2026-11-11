package procurement

import (
	"encoding/json"
	"testing"

	"github.com/coremesh-labs/coremesh/pkg/sdk"
	"github.com/coremesh-labs/coremesh/pkg/sdk/metamodel"
)

// TestDashboard: Rechnungen zu buchen, zu begleichen und fällig; Aufträge; Filter der Listen.
func TestDashboard(t *testing.T) {
	e := setup(t)
	e.setupCompany()
	e.must("InvoiceType", "update", map[string]any{"id": "1000|ER", "data": map[string]any{"auto_post": true}})
	id := e.create(invoiceObject, map[string]any{"company_code": "1000", "invoice_type": "ER", "supplier_id": "HW1", "supplier_reference": "766/2026",
		"invoice_date": "2026-10-30", "due_date": "2026-11-08", "object_type": "Building", "object_id": "LpzBrn1"})["invoice_id"].(string)
	e.create(itemObject, map[string]any{"company_code": "1000", "invoice_id": id, "cost_category": "INSTAND", "amount": "666,40"})
	e.must(invoiceObject, "post", map[string]any{"id": "1000|" + id})
	e.create(invoiceObject, map[string]any{"company_code": "1000", "invoice_type": "ER", "supplier_id": "HW1", "supplier_reference": "767/2026",
		"invoice_date": "2026-10-31", "object_type": "Building", "object_id": "LpzBrn1"})
	e.create(orderObject, map[string]any{"company_code": "1000", "order_type": "AU", "supplier_id": "HW1", "description": "Rohrbruch beheben",
		"object_type": "RentObject", "object_id": "LpzBrn1WG001"})
	e.h.openItems = []any{map[string]any{"fiscal_year": 2026, "document_number": "1000000099", "open_minor": -66640}}

	status := func() metamodel.DashboardResponse {
		t.Helper()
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
		return d
	}
	figure := func(d metamodel.DashboardResponse, tile, key string) metamodel.DashboardFigure {
		t.Helper()
		for _, tl := range d.Tiles {
			for _, f := range tl.Figures {
				if tl.Key == tile && f.LabelKey == Name+".dashboard."+key {
					return f
				}
			}
		}
		t.Fatalf("Zahl %s/%s fehlt: %+v", tile, key, d.Tiles)
		return metamodel.DashboardFigure{}
	}
	d := status()
	if len(d.Tiles) != 3 || d.Tiles[0].Key != "invoices" || d.Tiles[1].Key != "orders" {
		t.Fatalf("Kacheln: %+v", d.Tiles)
	}
	if f := figure(d, "invoices", "to_post"); f.Count != 1 {
		t.Fatalf("zu buchen: %+v", f)
	}
	if f := figure(d, "invoices", "unpaid"); f.Count != 1 || f.Text != "666,40 EUR" || f.Query["payment"] != payUnpaid {
		t.Fatalf("zu begleichen: %+v", f)
	}
	if f := figure(d, "invoices", "due"); f.Count != 1 || f.Tone != metamodel.ToneDanger {
		t.Fatalf("fällig: %+v", f)
	}
	if f := figure(d, "orders", "order_drafts"); f.Count != 1 {
		t.Fatalf("Entwürfe: %+v", f)
	}
	if len(d.Summary) < 4 || d.Summary[0].Count != 1 || d.Summary[0].LabelKey != Name+".dashboard.sum_unpaid" {
		t.Fatalf("Startseite: %+v", d.Summary)
	}
	list := func(object string, q map[string]any) int {
		return len(e.must(object, "list", map[string]any{"query": q})["items"].([]any))
	}
	if n := list(invoiceObject, map[string]any{"payment": payDue}); n != 1 {
		t.Fatalf("Filter fällig: %d", n)
	}
	if n := list(orderObject, map[string]any{"open": ordOpen}); n != 0 { // Entwurf ist nicht erteilt
		t.Fatalf("Filter offen: %d", n)
	}
	// bezahlt: nichts mehr zu begleichen
	e.h.openItems = nil
	if f := figure(status(), "invoices", "unpaid"); f.Count != 0 {
		t.Fatalf("bezahlt: %+v", f)
	}
	if n := list(invoiceObject, map[string]any{"payment": payUnpaid}); n != 0 {
		t.Fatalf("Filter bezahlt: %d", n)
	}
}
