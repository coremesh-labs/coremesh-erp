package inspection

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/coremesh-labs/coremesh/pkg/sdk"
)

// TestApp: Stand für die App, Erfassung zurück (nur Berührtes), Mängel mit Kennung, Fotos.
func TestApp(t *testing.T) {
	e := setup(t)
	e.fixtures()
	e.create("InspectionProtocol", map[string]any{"company_code": "1000", "protocol_type": "MOVE_OUT", "object_id": "WE01", "protocol_date": "2027-01-29", "note": "Küche offen"})
	e.must("InspectionProtocol", "prepare", map[string]any{"id": "1000|UA-2027-0001"})
	e.create("InspectionDefect", map[string]any{"company_code": "1000", "protocol_id": "UA-2027-0001", "item_line": 1, "text": "vorab erfasst"})

	round := func() (map[string]any, map[string]any) {
		t.Helper()
		b, err := json.Marshal(e.must("InspectionProtocol", "appRound", map[string]any{"company_code": "1000"})["stand"])
		if err != nil {
			t.Fatal(err)
		}
		var s map[string]any
		_ = json.Unmarshal(b, &s)
		if l := s["protokolle"].([]any); len(l) == 1 {
			return s, l[0].(map[string]any)
		}
		return s, nil
	}
	s, p := round()
	if len(s["texte"].([]any)) != len(catalogDefaults["defect_text"]) || len(s["kategorien"].([]any)) != 12 || s["zustaende"].([]any)[0].(map[string]any)["rest"] != true {
		t.Fatalf("Kataloge: %v", s)
	}
	if p["mieter"] != "Margarete Gretchen" || p["foto"] != false || len(p["zeilen"].([]any)) != 4 || len(p["zaehler"].([]any)) != 1 || len(p["teilnehmer"].([]any)) != 2 {
		t.Fatalf("Protokoll: %v", p)
	}
	if k := p["kopf"].([]any); len(k) != 2 || k[1].([]any)[0] != "Vertrag" || p["schluss"] == nil || p["teilnehmer"].([]any)[0].(map[string]any)["unterschreibt"] != true {
		t.Fatalf("Angaben für den Druck: %v", p)
	}
	if d := p["maengel"].([]any)[0].(map[string]any); d["id"] != "z1" || d["raum"] != "Flur" || d["nr"] != nil {
		t.Fatalf("Mangel: %v", d)
	}

	send := func(action string, data map[string]any) (map[string]any, error) {
		return e.call("InspectionProtocol", action, map[string]any{"company_code": "1000", "object_id": "UA-2027-0001", "author": "Wagner", "data": data})
	}
	first := map[string]any{"stand": "2027-01-29T10:00:00Z",
		"zeilen":      []any{map[string]any{"zeile": 2, "zustand": "DEFECT", "bemerkung": "Schloss klemmt", "fotos": []any{2, 1, 1}}},
		"zaehler":     []any{map[string]any{"punkt": "MP0001", "zaehlwerk": "1", "bemerkung": "nicht zugänglich"}},
		"pruefpunkte": []any{map[string]any{"code": "KEY_FLAT", "wert": "3"}},
		"teilnehmer":  []any{map[string]any{"zeile": 2, "anwesend": false}},
		"maengel": []any{
			map[string]any{"id": "z1", "zeile": 1, "raum": "Flur", "bauteil": "Boden", "text": "geändert", "fotos": []any{3}},
			// Baustein geändert, Verantwortung und Frist bewusst leer
			map[string]any{"id": "g-1", "zeile": 2, "raum": "Flur", "bauteil": "Türen", "kategorie": "TUER", "baustein": "TUER_SCHLOSS", "text": "Schloss klemmt stark."},
			map[string]any{"id": "g-2", "raum": "Keller", "text": "Regal steht noch", "verantwortung": "TENANT", "frist": "2027-02-05", "intern": "Pohl fragen"},
		},
		"bemerkungen": "Küche bleibt."}
	if r, err := send("appProtocol", first); err != nil || !strings.Contains(str(r["message"]), "3 Mängel") {
		t.Fatal(r, err)
	}
	if r, err := send("appProtocol", first); err != nil || !strings.Contains(str(r["message"]), "schon übernommen") {
		t.Fatal(r, err)
	}
	list := func() []map[string]any {
		return items(e.must("InspectionDefect", "list", map[string]any{"company_code": "1000", "protocol_id": "UA-2027-0001"}))
	}
	ds := list()
	if len(ds) != 3 || ds[0]["text"] != "geändert" || ds[0]["photos"] != "3" || ds[1]["responsible"] != nil || ds[1]["due_on"] != nil || ds[1]["text"] != "Schloss klemmt stark." ||
		ds[2]["room_name"] != "Keller" || date(ds[2]["due_on"]) != "2027-02-05" || ds[2]["note"] != "Pohl fragen" {
		t.Fatalf("Mängel: %v", ds)
	}
	_, p = round()
	if p["uebernommen"] != "2027-01-29T10:00:00Z" || p["bemerkungen"] != "Küche bleibt." {
		t.Fatalf("Stand danach: %v", p)
	}
	if z := p["zeilen"].([]any)[1].(map[string]any); z["zustand"] != "DEFECT" || len(z["fotos"].([]any)) != 2 {
		t.Fatalf("Zeile: %v", z)
	}
	if z := p["zeilen"].([]any)[0].(map[string]any); z["zustand"] != nil {
		t.Fatalf("unberührte Zeile: %v", z)
	}

	// zweite Fassung: Mangel gelöscht, einer geändert; eine ältere danach zählt nicht mehr
	if _, err := send("appProtocol", map[string]any{"stand": "2027-01-29T11:00:00Z", "weg": []any{"z1", "g-9"},
		"maengel": []any{map[string]any{"id": "g-2", "raum": "Keller", "text": "Regal und Kisten"}}}); err != nil {
		t.Fatal(err)
	}
	if ds = list(); len(ds) != 2 || ds[1]["text"] != "Regal und Kisten" || ds[1]["responsible"] != nil {
		t.Fatalf("zweite Fassung: %v", ds)
	}
	if r, err := send("appProtocol", map[string]any{"stand": "2027-01-29T10:30:00Z", "bemerkungen": "alt"}); err != nil || !strings.Contains(str(r["message"]), "überholt") {
		t.Fatal(r, err)
	}
	// ein Fehler übernimmt nichts
	_, err := send("appProtocol", map[string]any{"stand": "2027-01-29T12:00:00Z", "zeilen": []any{map[string]any{"zeile": 1, "zustand": "KAPUTT"}}})
	expect(t, err, sdk.ErrInvalidArgument, "unbekannter Zustand")

	// Fotos: erst mit Dokumentart (die Nachricht wartet so lange), dann auch nach dem Abschluss
	foto := map[string]any{"nr": 3, "ort": "Flur, Boden", "typ": "image/jpeg", "inhalt": "/9j/", "aufgenommen": "2027-01-29T10:02"}
	if _, err := send("appPhoto", foto); err == nil || strings.Contains(err.Error(), sdk.ErrInvalidArgument.Error()) {
		t.Fatalf("ohne Dokumentart: %v", err)
	}
	e.must("InspectionType", "update", map[string]any{"id": "1000|MOVE_OUT", "data": map[string]any{"photo_doc_type": "PROTOCOL_PHOTO", "file_account": "7.1.0"}})
	// nicht abgelesen mit Grund: Abschluss geht
	r := e.must("InspectionProtocol", "print", map[string]any{"id": "1000|UA-2027-0001", "data": map[string]any{"pr_mode": "FINAL"}})
	if len(e.h.readings) != 0 || !strings.Contains(str(r["message"]), "abgeschlossen") || len(e.h.dmsObjects) != 1 {
		t.Fatalf("Abschluss: %v", r)
	}
	if _, err := send("appPhoto", foto); err != nil {
		t.Fatal(err)
	}
	st := e.h.stored[len(e.h.stored)-1]
	if st["doc_type"] != "PROTOCOL_PHOTO" || st["file_account"] != "7.1.0" || !strings.HasPrefix(str(st["title"]), "Foto 3 – Flur, Boden – ") || !strings.Contains(str(st["note"]), "29.01.2027 10:02") {
		t.Fatalf("Foto: %v", st)
	}
	_, err = send("appPhoto", map[string]any{"nr": 4, "typ": "text/html", "inhalt": "/9j/"})
	expect(t, err, sdk.ErrInvalidArgument, "kein Bild")
	_, err = send("appProtocol", map[string]any{"stand": "2027-01-30T10:00:00Z", "bemerkungen": "zu spät"})
	expect(t, err, sdk.ErrInvalidArgument, "abgeschlossen")
	if _, p = round(); p != nil {
		t.Fatal("abgeschlossenes Protokoll steht noch in der App")
	}
	e.h.rules["InspectionProtocol.read"] = []sdk.GrantRule{}
	_, err = e.call("InspectionProtocol", "appRound", map[string]any{"company_code": "1000"})
	expect(t, err, sdk.ErrPermissionDenied, "ohne Recht")
}
