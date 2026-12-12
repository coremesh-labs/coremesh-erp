package process

import (
	"strings"
	"testing"

	"github.com/coremesh-labs/coremesh/pkg/sdk"
)

// TestNotices: Aushang am Gebäude – Zeitraum, Abschluss zieht zurück, Wirtschaftseinheit.
func TestNotices(t *testing.T) {
	e := setup(t)
	e.at("2026-11-07")
	e.h.refs["Building|1000|AK"] = true
	e.h.refs["BusinessEntity|1000|WE-AK"] = true
	a := e.create(processObject, map[string]any{"company_code": "1000", "process_type": "AUSHANG", "subject": "Wasser abgestellt",
		"description": "Wegen Arbeiten am Steigstrang.", "building_id": "AK", "notice_from": "12.11.2026 08:00", "notice_to": "12.11.2026 12:00"})
	if a["process_id"] != "AH-2026-0001" {
		t.Fatalf("Aushang: %v", a)
	}
	if g := e.get("AH-2026-0001"); g["notice_from"] != "2026-11-12T08:00" || g["notice_to"] != "2026-11-12T12:00" {
		t.Fatalf("Zeitraum: %v / %v", g["notice_from"], g["notice_to"])
	}
	e.create(processObject, map[string]any{"company_code": "1000", "process_type": "AUSHANG", "subject": "Treppenhausreinigung",
		"entity_id": "WE-AK", "notice_to": "30.11.2026"})
	// kein Aushang: andere Vorgangsart am selben Gebäude
	e.create(processObject, map[string]any{"company_code": "1000", "process_type": "SCHADEN", "subject": "intern", "building_id": "AK"})
	_, err := e.call(processObject, "create", map[string]any{"data": map[string]any{"company_code": "1000", "process_type": "AUSHANG", "subject": "x",
		"building_id": "AK", "notice_from": "12.11.2026 08:00", "notice_to": "11.11.2026"}})
	expect(t, err, sdk.ErrInvalidArgument, "bis vor von")

	ns := func(day string, objs ...string) []map[string]any {
		return items(e.must(processObject, "notices", map[string]any{"company_code": "1000", "objects": objs, "date": day}))
	}
	if l := ns("2026-11-07", "AK", "WE-AK"); len(l) != 2 || l[0]["titel"] != "Treppenhausreinigung" || l[1]["titel"] != "Wasser abgestellt" ||
		l[1]["text"] != "Wegen Arbeiten am Steigstrang." || l[0]["bis"] != "2026-11-30T23:59" {
		t.Fatalf("Aushänge: %v", l)
	}
	if l := ns("2026-11-13", "AK"); len(l) != 0 {
		t.Fatalf("abgelaufen: %v", l)
	}
	if l := ns("2026-11-07"); len(l) != 0 {
		t.Fatalf("ohne Objekte: %v", l)
	}
	// Abschluss zieht den Aushang zurück
	e.must(processObject, "update", map[string]any{"id": "1000|AH-2026-0001", "data": map[string]any{"status": "CANCELLED", "resolution": "WITHDRAWN"}})
	if l := ns("2026-11-07", "AK"); len(l) != 0 {
		t.Fatalf("zurückgezogen: %v", l)
	}
}

// TestExportNotices: aushang.json je Haus mit den Dokumenten der Aushänge (Modul „Aushang“).
func TestExportNotices(t *testing.T) {
	e := setup(t)
	e.at("2026-11-07")
	call := sdk.CallFromContext(e.ctx) // der Export nimmt das Arbeitsdatum der Anfrage
	call.Metadata = map[string]string{sdk.MetaKeyDate: "2026-11-07"}
	e.ctx = sdk.WithCall(e.ctx, call)
	e.h.refs["Building|1000|AK"] = true
	e.h.refs["BusinessEntity|1000|WE-AK"] = true
	e.h.records = map[string]map[string]any{"Building|1000|AK": {"id": "1000|AK", "designation": "Auerbachs Keller", "street": "Grimmaische Str. 2",
		"zip": "04109", "city": "Leipzig", "entity_id": "WE-AK"}}
	e.create(processObject, map[string]any{"company_code": "1000", "process_type": "AUSHANG", "subject": "Wasser abgestellt",
		"building_id": "AK", "notice_from": "12.11.2026 08:00", "notice_to": "12.11.2026 12:00"})
	e.create(processObject, map[string]any{"company_code": "1000", "process_type": "AUSHANG", "subject": "Treppenhausreinigung", "entity_id": "WE-AK"})
	e.h.dmsByRef = map[string][]map[string]any{"Process|1000|AH-2026-0001": {
		{"id": "d2", "title": "Schreiben der Stadtwerke", "doc_date": "2026-11-05"}, {"id": "d1", "title": "Plan", "doc_date": "2026-11-01"}}}
	docs := items(e.must(processObject, "noticeDocuments", map[string]any{"company_code": "1000", "key": "AK"}))
	if len(docs) != 2 || docs[0]["id"] != "d1" {
		t.Fatalf("Dokumente: %v", docs)
	}
	out := e.must(processObject, "exportNotices", map[string]any{"id": "1000|AK", "dokumente": []any{map[string]any{"doc_id": "d2"}}})
	if out["content_type"] != noticesContentType || out["name"] != "aushang.json" || out["titel"] != "Aushänge Auerbachs Keller" {
		t.Fatalf("Kopf: %v", out)
	}
	d := out["data"].(map[string]any)
	g := d["gebaeude"].(map[string]any)
	if g["name"] != "Auerbachs Keller" || g["anschrift"].(map[string]any)["ort"] != "Leipzig" {
		t.Fatalf("Gebäude: %v", g)
	}
	l := d["aushaenge"].([]any)
	if len(l) != 2 {
		t.Fatalf("Aushänge: %v", l)
	}
	w := l[1].(map[string]any)
	ds, _ := w["dokumente"].([]any)
	if w["titel"] != "Wasser abgestellt" || len(ds) != 1 || ds[0].(map[string]any)["ref"] != "doc:d2" {
		t.Fatalf("Aushang mit Dokument (nur die des Datasets): %v", w)
	}
	if _, ok := l[0].(map[string]any)["dokumente"]; ok {
		t.Fatalf("ohne Dokumente: %v", l[0])
	}
	// Meldungen für Push: je Aushang eine, Kennung = Vorgang
	ms := out["meldungen"].([]any)
	m1 := ms[1].(map[string]any)
	if len(ms) != 2 || m1["id"] != w["id"] || m1["titel"] != "Neuer Aushang: Wasser abgestellt" || !strings.HasPrefix(m1["text"].(string), "Auerbachs Keller") {
		t.Fatalf("Meldungen: %v", ms)
	}
}
