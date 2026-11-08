package export

import (
	"path/filepath"
	"testing"
)

// TestDocInfo (0.15.0): Zusatzangaben (Zahlung) im Index; eine später gebuchte Zahlung
// schreibt den Index neu (neue Fassung), ohne neue Lieferung; unverändert bleibt er.
func TestDocInfo(t *testing.T) {
	e := faust(t)
	dir := filepath.Join(t.TempDir(), "ablage")
	e.m.cfg.KeyFile = filepath.Join(t.TempDir(), "keys", "master.key")
	e.at("2026-01-10")
	e.h.refs["D1"]["SupplierInvoice|1000|ER-1"] = true
	e.create(targetObject, map[string]any{"company_code": "1000", "code": "APP", "name": "Ablage der App", "kind": targetStore, "path": dir,
		"public_url": "https://faust.local:8443/files/ablage", "pwa_url": "https://faust.local:8443/app/"})
	e.create(viewObject, map[string]any{"company_code": "1000", "view_id": "STB", "name": "Steuerbüro", "view_type": "STEUERBUERO", "target": "APP"})
	r := e.create(participantObject, map[string]any{"company_code": "1000", "name": "Wagner", "target": "APP"})
	e.create(partRoleObject, map[string]any{"company_code": "1000", "participant_id": r["participant_id"], "role_no": 1, "role": "STB"})
	wagner := newDevice(t, dir, e.must(participantObject, "setup", map[string]any{"id": "1000|TN-2026-0001"}))
	e.must(viewObject, "compose", map[string]any{"id": "1000|STB", "data": map[string]any{}})
	e.m.storeTick(e.ctx)
	read := func() dsIndex {
		st := wagner.start()
		var idx dsIndex
		if _, err := wagner.read("i/"+st.Datasets[0]["id"].(string), &idx); err != nil {
			t.Fatal(err)
		}
		return idx
	}
	idx := read()
	for _, el := range idx.Elemente {
		if len(el.Angaben) > 0 {
			t.Fatalf("ohne Zahlung keine Angaben: %+v", el)
		}
	}
	v := idx.Fassung
	e.h.payments = map[string][]any{"SupplierInvoice|1000|ER-1": {map[string]any{"art": "zahlung", "datum": "2026-01-09", "betrag": "-119.00", "betreff": "Rechnung 4711"}}}
	e.m.storeTick(e.ctx)
	idx = read()
	found := 0
	for _, el := range idx.Elemente {
		if len(el.Angaben) > 0 {
			found++
			if el.Titel != "Weinlieferung März" || el.Angaben[0].(map[string]any)["betreff"] != "Rechnung 4711" {
				t.Fatalf("Angabe: %+v", el)
			}
		}
	}
	if found != 1 || idx.Fassung != v+1 {
		t.Fatalf("Zahlung nachgeliefert: %d Elemente, Fassung %d (vorher %d)", found, idx.Fassung, v)
	}
	e.m.storeTick(e.ctx)
	if read().Fassung != idx.Fassung {
		t.Fatal("unverändert: kein neuer Index")
	}
}
