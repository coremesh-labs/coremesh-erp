package contract

import (
	"encoding/json"
	"strings"
	"testing"
)

// TestTenantApp: Abrufe der Mieter-App – Mietverhältnisse, Gebäude, mieter.json
// mit Konditionen, Anpassung, Zahlweg und Kaution, Beteiligte.
func TestTenantApp(t *testing.T) {
	e := setup(t)
	e.basics()
	e.h.objects["RentObject|1000|LpzBrn1WG001"]["building_id"] = "LpzBrn1"
	e.h.objects["Building|1000|LpzBrn1"] = map[string]any{"building_id": "LpzBrn1", "designation": "Brühl 1", "street": "Brühl 1", "zip": "04109", "city": "Leipzig"}
	mv := e.rentContract()
	// Mieterhöhung ab 01.07.2026 (neue Zeitscheibe)
	if _, err := e.h.db.Exec(`UPDATE contract__condition SET valid_to = '2026-06-30' WHERE company_code = '1000' AND contract_id = ?`, mv); err != nil {
		t.Fatal(err)
	}
	e.create("ContractCondition", map[string]any{"company_code": "1000", "contract_id": mv, "condition_type": "KM",
		"calc_method": "FIXED", "amount": "900,00", "frequency": "MONTHLY", "payment_mode": "IN_ADVANCE", "valid_from": "2026-07-01"})
	kt := e.create("Contract", map[string]any{"company_code": "1000", "contract_type": "KT", "designation": "Kaution Müller",
		"partner_id": "BP1", "valid_from": "2026-01-01", "parent_contract_id": mv})["contract_id"].(string)
	e.create("ContractCondition", map[string]any{"company_code": "1000", "contract_id": kt, "condition_type": "KA",
		"calc_method": "FIXED", "amount": "2550,00", "frequency": "ONCE", "payment_mode": "IN_ADVANCE", "valid_from": "2026-01-01"})
	for _, id := range []string{mv, kt} {
		e.must("Contract", "activate", map[string]any{"id": "1000|" + id})
	}

	keys := items(e.must("Contract", "tenantKeys", map[string]any{"company_code": "1000", "params": map[string]any{}}))
	if len(keys) != 1 || keys[0]["key"] != mv || keys[0]["name"] != "Wohnung 1. OG links" || keys[0]["partner_id"] != "BP1" {
		t.Fatalf("Mietverhältnisse (Kaution nicht als eigene Karte): %v", keys)
	}
	bs := items(e.must("Contract", "tenantBuildings", map[string]any{"company_code": "1000"}))
	if len(bs) != 1 || bs[0]["key"] != "LpzBrn1" || bs[0]["name"] != "Brühl 1" {
		t.Fatalf("Gebäude: %v", bs)
	}
	// seit 0.55.0: Sicht auf ein Gebäude beschränkt
	only := map[string]any{"building_id": "LpzBrn1"}
	other := map[string]any{"building_id": "AK"}
	if k := items(e.must("Contract", "tenantKeys", map[string]any{"company_code": "1000", "params": only})); len(k) != 1 {
		t.Fatalf("nur Brühl 1: %v", k)
	}
	if k := items(e.must("Contract", "tenantKeys", map[string]any{"company_code": "1000", "params": other})); len(k) != 0 {
		t.Fatalf("anderes Gebäude: %v", k)
	}
	if b := items(e.must("Contract", "tenantBuildings", map[string]any{"company_code": "1000", "params": other})); len(b) != 0 {
		t.Fatalf("Gebäude, andere Sicht: %v", b)
	}
	if b := items(e.must("Contract", "tenantBuildings", map[string]any{"company_code": "1000", "params": only})); len(b) != 1 {
		t.Fatalf("Gebäude, Sicht Brühl 1: %v", b)
	}
	ten := items(e.must("Contract", "buildingTenants", map[string]any{"id": "1000|LpzBrn1"}))
	if len(ten) != 1 || ten[0]["partner_id"] != "BP1" || ten[0]["rolle"] != "TENANT" {
		t.Fatalf("Mieter im Gebäude: %v", ten)
	}
	if p := e.must("Contract", "participants", map[string]any{"id": "1000|" + mv}); p["partner_id"] != "BP1" || len(items(p)) != 1 {
		t.Fatalf("Beteiligte: %v", p)
	}

	exp := func(teile ...string) map[string]any {
		r := e.must("Contract", "exportTenant", map[string]any{"id": "1000|" + mv, "umfang": map[string]any{"code": "MIETER_APP", "teile": teile, "jahre": 3}})
		if r["content_type"] != tenantContentType || r["name"] != "mieter.json" {
			t.Fatalf("Kopf: %v", r)
		}
		b, _ := json.Marshal(r["data"])
		var d map[string]any
		_ = json.Unmarshal(b, &d)
		return d
	}
	d := exp("konditionen", "anpassungen", "zahlung", "kaution")
	if d["schema"] != "tenant/1" || d["mietobjekt"].(map[string]any)["bezeichnung"] != "Wohnung 1. OG links" {
		t.Fatalf("mieter.json: %v", d)
	}
	g := d["objekt"].(map[string]any)["gebaeude"].(map[string]any)
	if g["id"] != "LpzBrn1" || g["name"] != "Brühl 1" {
		t.Fatalf("Haus: %v", g)
	}
	k := d["konditionen"].(map[string]any)
	pos := k["positionen"].([]any)
	if len(pos) != 1 || pos[0].(map[string]any)["betrag"] != "900.00" || pos[0].(map[string]any)["ab"] != "2026-07-01" {
		t.Fatalf("Konditionen: %v", k)
	}
	an := d["anpassungen"].([]any)
	if len(an) != 1 {
		t.Fatalf("Anpassungen: %v", an)
	}
	a := an[0].(map[string]any)
	if a["ab"] != "2026-07-01" || a["summe_alt"] != "850.00" || a["summe_neu"] != "900.00" {
		t.Fatalf("Anpassung: %v", a)
	}
	z := d["zahlung"].(map[string]any)
	if z["betrag"] != "900.00" || z["verwendungszweck"] == "" {
		t.Fatalf("Zahlung: %v", z)
	}
	ka := d["kaution"].([]any)
	if len(ka) != 1 || ka[0].(map[string]any)["betrag"] != "2550.00" || ka[0].(map[string]any)["nummer"] != kt {
		t.Fatalf("Kaution: %v", ka)
	}
	if d["stand"] != "2026-07-01T00:00:00Z" && !strings.HasPrefix(d["stand"].(string), "2026-") {
		t.Fatalf("Stand: %v", d["stand"])
	}
	// Umfang nur Konditionen: keine Zahlung, keine Kaution
	d = exp("konditionen")
	if d["zahlung"] != nil || d["kaution"] != nil || d["anpassungen"] != nil {
		t.Fatalf("Umfang: %v", d)
	}
	// gleiche Eingabe, gleiche Bytes
	b1, _ := json.Marshal(exp("konditionen", "anpassungen", "zahlung", "kaution"))
	b2, _ := json.Marshal(exp("konditionen", "anpassungen", "zahlung", "kaution"))
	if string(b1) != string(b2) {
		t.Fatal("nicht deterministisch")
	}
}
