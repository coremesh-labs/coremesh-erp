package realestate

import (
	"testing"
)

// TestExportProperty: objekt.json – Haus, Verwaltung, Ansprechpartner und Notdienst
// nach den Kennzeichen der Rollen (Mieter aus Verträgen nicht), Aushänge.
func TestExportProperty(t *testing.T) {
	e := setup(t)
	e.house()
	e.partner("ADM", "Verwaltung Faust")
	e.partner("P1", "Hausmeister Wagner", "JANITOR")
	e.partner("N1", "Heizung Mephisto", "EMERG_HEAT")
	e.create(partnerRoleObject, map[string]any{"company_code": "1000", "role_code": "EMERG_HEAT", "levels": "ENTITY,BUILDING", "inherits": true, "emergency": true})
	for _, a := range [][3]string{{"LpzBrn1", "JANITOR", "P1"}, {"LpzBrn", "EMERG_HEAT", "N1"}} {
		if _, err := e.assign(a[0], a[1], a[2], "2026-01-01", nil); err != nil {
			t.Fatal(err)
		}
	}
	r := e.must("Building", "exportProperty", map[string]any{"id": "1000|LpzBrn1", "umfang": map[string]any{"code": "MIETER_APP"}})
	if r["content_type"] != propertyContentType || r["name"] != "objekt.json" {
		t.Fatalf("Kopf: %v", r)
	}
	d := r["data"].(map[string]any)
	g := d["gebaeude"].(map[string]any)
	if g["id"] != "LpzBrn1" || g["name"] != "Vorderhaus" || g["anschrift"].(map[string]any)["ort"] != "Leipzig" {
		t.Fatalf("Gebäude: %v", g)
	}
	if v := d["verwaltung"].(map[string]any); v["name"] != "Verwaltung Faust" || v["telefon"] != "0341 000" {
		t.Fatalf("Verwaltung: %v", v)
	}
	ap := d["ansprechpartner"].([]any)
	if len(ap) != 1 || ap[0].(map[string]any)["name"] != "Hausmeister Wagner" || ap[0].(map[string]any)["telefon"] != "0341 111" {
		t.Fatalf("Ansprechpartner (Hausmeister nach Vorschlag, ohne Mieter): %v", ap)
	}
	nd := d["notdienst"].([]any)
	if len(nd) != 1 || nd[0].(map[string]any)["rolle"].(map[string]any)["name"] != "Notdienst Heizung" {
		t.Fatalf("Notdienst (geerbt von der Wirtschaftseinheit): %v", nd)
	}
	if hs := d["hinweise"].([]any); len(hs) != 1 {
		t.Fatalf("Aushänge: %v", hs)
	}
	if d["stand"] != "2026-11-05T00:00:00Z" {
		t.Fatalf("Stand: %v", d["stand"])
	}
	// Umfang nur Hinweise
	r = e.must("Building", "exportProperty", map[string]any{"id": "1000|LpzBrn1", "umfang": map[string]any{"teile": []string{"hinweise"}}})
	if d := r["data"].(map[string]any); d["ansprechpartner"] != nil || d["notdienst"] != nil || d["verwaltung"] != nil {
		t.Fatalf("Umfang: %v", d)
	}
}
