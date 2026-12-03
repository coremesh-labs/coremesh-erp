package techobj

import (
	"errors"
	"strings"
	"testing"

	"github.com/coremesh-labs/coremesh/pkg/sdk"
)

// TestAppReading: Rundgang der App (nur selbst abgelesene Zähler, nach Gebäude und Lage),
// Empfang der Stände mit Foto, Wiederholung, Berichtigung und was nicht geht.
func TestAppReading(t *testing.T) {
	e := setup(t)
	e.fixtures()
	cc := "1000"
	mk := func(object string, d map[string]any) map[string]any {
		d["company_code"] = cc
		return e.create(object, d)
	}
	mk("TechLocation", map[string]any{"designation": "Auerbachs Keller", "valid_from": "2020-01-01"})
	mk("TechLocation", map[string]any{"designation": "Hexenküche", "parent_id": "LG0001", "directions": "am Pudel vorbei", "access_info": "Schlüssel Nr. 7", "valid_from": "2020-01-01"})
	mk("TechObjectType", map[string]any{"object_class": "ZAEHLER", "designation": "Stromzähler", "medium": "STROM"})
	for i, own := range []string{"VERSORGER", "MESSDIENST", "EIGEN"} {
		mk("TechObject", map[string]any{"type_id": "GT0001", "designation": []string{"Hausstrom", "Fremd", "Unterzähler"}[i], "ownership": own, "valid_from": "2020-01-01"})
		mk("MeterPoint", map[string]any{"designation": []string{"Hausstrom", "Fremd", "Strom Heizung"}[i], "medium": "STROM", "valid_from": "2020-01-01"})
		id := []string{"1", "2", "3"}[i]
		mk("MeterInstallation", map[string]any{"point_id": "MP000" + id, "equipment_id": "ZA000" + id, "valid_from": "2020-01-01"})
	}
	mk("TechObjectNumber", map[string]any{"equipment_id": "ZA0001", "number_type": "METER", "number": "1FAUST0815"})
	mk("MeterPointLocation", map[string]any{"point_id": "MP0001", "location_id": "LG0002", "position": "Platz 1", "valid_from": "2020-01-01"})
	mk("MeterPointLocation", map[string]any{"point_id": "MP0003", "location_id": "LG0001", "valid_from": "2020-01-01"})
	for _, r := range [][2]any{{"2023-12-31", 1000.0}, {"2024-12-31", 1366.0}} {
		mk(readingObject, map[string]any{"equipment_id": "ZA0001", "register_code": "1", "read_on": r[0], "reading_type": "PERIODIC", "value": r[1]})
	}
	// ohne Zuordnung keine Zähler
	if g := e.must(readingObject, "appRound", map[string]any{"company_code": cc, "participant_id": "TN-1"})["stand"].(map[string]any)["gebaeude"].([]any); len(g) != 0 {
		t.Fatalf("ohne Zuordnung: %v", g)
	}
	mk(readerObject, map[string]any{"participant_id": "TN-1", "all_locations": true, "valid_from": "2020-01-01"})
	round := func() map[string]any {
		t.Helper()
		return e.must(readingObject, "appRound", map[string]any{"company_code": cc, "participant_id": "TN-1"})["stand"].(map[string]any)
	}
	st := round()
	arten := st["arten"].([]any)
	if len(arten) != 4 || arten[0].(map[string]any)["code"] != "PERIODIC" || arten[0].(map[string]any)["foto"] != false {
		t.Fatalf("Ablesearten: %v", arten)
	}
	b := st["gebaeude"].([]any)
	if len(b) != 1 || b[0].(map[string]any)["name"] != "Auerbachs Keller" {
		t.Fatalf("Gebäude: %v", b)
	}
	pts := b[0].(map[string]any)["punkte"].([]any)
	if len(pts) != 2 || pts[0].(map[string]any)["id"] != "MP0003" {
		t.Fatalf("Messpunkte (ohne Messdienst, oberste Lage zuerst): %v", pts)
	}
	p := pts[1].(map[string]any)
	if p["ort"] != "Hexenküche, Platz 1" || !strings.Contains(str(p["weg"]), "Pudel") || p["zugang"] != "Schlüssel Nr. 7" || !strings.Contains(str(p["nummern"]), "1FAUST0815") {
		t.Fatalf("Messpunkt: %v", p)
	}
	reg := p["zaehlwerke"].([]any)[0].(map[string]any)
	if reg["je_tag"] != 1.0 || reg["einheit"] != "kWh" || len(reg["staende"].([]any)) != 2 {
		t.Fatalf("Zählwerk: %v", reg)
	}

	foto := []any{map[string]any{"name": "z.jpg", "typ": "image/jpeg", "inhalt": "QUJD", "aufgenommen": "2025-12-31T10:14"}}
	send := func(eq, day, art string, v float64, fotos []any) (map[string]any, error) {
		return e.call(readingObject, "appReading", map[string]any{"company_code": cc, "object_id": eq, "author": "Wagner", "ref": "m1", "participant_id": "TN-1",
			"data": map[string]any{"datum": day, "zeit": "10:15", "art": art, "staende": []any{map[string]any{"zaehlwerk": "1", "stand": v}}, "fotos": fotos}})
	}
	// Foto ohne Dokumentart: bleibt im Eingang (kein ungültiger Aufruf), kein Stand übernommen
	if _, err := send("ZA0001", "2025-12-31", "PERIODIC", 1700, foto); err == nil || errors.Is(err, sdk.ErrInvalidArgument) {
		t.Fatalf("Foto ohne Dokumentart: %v", err)
	}
	_, err := e.call("TechReadingType", "update", map[string]any{"id": cc + "|PERIODIC", "data": map[string]any{"photo_doc_type": "GIBTSNICHT"}})
	expect(t, err, sdk.ErrInvalidArgument, "unbekannte Dokumentart")
	e.must("TechReadingType", "update", map[string]any{"id": cc + "|PERIODIC", "data": map[string]any{"photo_doc_type": "meter_photo"}})
	if len(e.h.dmsObjects) != 2 || e.h.dmsObjects[1]["object"] != readingObject {
		t.Fatalf("im DMS angemeldet: %v", e.h.dmsObjects)
	}
	// Ablage schlägt fehl: Stand ist da, Nachricht kommt wieder; die Wiederholung legt das Foto ab
	e.h.dmsDown = true
	if _, err := send("ZA0001", "2025-12-31", "PERIODIC", 1700, foto); err == nil || errors.Is(err, sdk.ErrInvalidArgument) {
		t.Fatalf("DMS nicht da: %v", err)
	}
	e.h.dmsDown = false
	r, err := send("ZA0001", "2025-12-31", "PERIODIC", 1700, foto)
	if err != nil || !strings.Contains(str(r["message"]), "schon erfasst") || len(e.h.stored) != 1 {
		t.Fatalf("Wiederholung: %v %v", r, err)
	}
	if n := e.h.stored[0]["note"]; n != "Foto aus der App von Wagner, aufgenommen am 31.12.2025 10:14 (laut Gerät)" {
		t.Fatalf("Nachweis: %v", n)
	}
	refs := e.h.stored[0]["refs"].([]any)
	if len(refs) != 2 || refs[0].(map[string]any)["key"] != cc+"|ZA0001|1|2025-12-31|PERIODIC" || refs[1].(map[string]any)["key"] != cc+"|MP0001" {
		t.Fatalf("Bezüge: %v", refs)
	}
	got := e.must(readingObject, "get", map[string]any{"id": cc + "|ZA0001|1|2025-12-31|PERIODIC"})
	if toFloat(got["value"]) != 1700 || got["reader"] != "Wagner" || got["source"] != appSource || got["read_time"] != "10:15" || got["point_id"] != "MP0001" {
		t.Fatalf("Ablesung: %v", got)
	}
	// Berichtigung aus der App, solange nicht geprüft
	if r, err = send("ZA0001", "2025-12-31", "PERIODIC", 1710, nil); err != nil || !strings.Contains(str(r["message"]), "berichtigt, vorher 1700") {
		t.Fatalf("Berichtigung: %v %v", r, err)
	}
	f := e.must(readingObject, "appFollowUp", map[string]any{"company_code": cc, "object_id": "ZA0001"})
	if !strings.Contains(str(f["text"]), "31.12.2025 (erfasst)") {
		t.Fatalf("Verbleib: %v", f)
	}
	e.must(readingObject, "update", map[string]any{"id": cc + "|ZA0001|1|2025-12-31|PERIODIC", "data": map[string]any{"status": "CHECKED"}})
	_, err = send("ZA0001", "2025-12-31", "PERIODIC", 1720, nil)
	expect(t, err, sdk.ErrInvalidArgument, "geprüfter Stand")
	_, err = send("ZA0001", "2024-12-31", "PERIODIC", 1400, nil)
	expect(t, err, sdk.ErrInvalidArgument, "nicht aus der App")
	_, err = send("ZA0001", "2026-01-15", "INTERIM", 1600, nil)
	expect(t, err, sdk.ErrInvalidArgument, "fallender Stand")
	_, err = send("ZA0002", "2026-01-15", "INTERIM", 10, nil)
	expect(t, err, sdk.ErrInvalidArgument, "Zähler des Messdienstes")
	_, err = send("ZA0001", "2026-01-15", "ESTIMATE", 1800, nil)
	expect(t, err, sdk.ErrInvalidArgument, "Schätzung")
	// der neue Stand steht in der App
	reg = round()["gebaeude"].([]any)[0].(map[string]any)["punkte"].([]any)[1].(map[string]any)["zaehlwerke"].([]any)[0].(map[string]any)
	if s := reg["staende"].([]any)[0].(map[string]any); s["am"] != "2025-12-31" || s["stand"] != 1710.0 {
		t.Fatalf("neuester Stand: %v", reg)
	}

	// Zähler vom Versorger getauscht: neues Gerät wie das alte, Endstand unbekannt, Foto am neuen Stand
	swap := func(eq, day, number, on string, v float64, ende, anfang, fotos []any) (map[string]any, error) {
		return e.call(readingObject, "appReading", map[string]any{"company_code": cc, "object_id": eq, "author": "Wagner", "ref": "m9", "participant_id": "TN-1",
			"data": map[string]any{"datum": day, "zeit": "10:15", "art": "PERIODIC", "staende": []any{map[string]any{"zaehlwerk": "1", "stand": v}}, "fotos": fotos,
				"tausch": map[string]any{"nummer": number, "datum": on, "ende": ende, "anfang": anfang}}})
	}
	st1 := func(v float64) []any { return []any{map[string]any{"zaehlwerk": "1", "stand": v}} }
	_, err = swap("ZA0001", "2026-03-10", "1 faust-0815", "2026-03-01", 5, nil, nil, nil)
	expect(t, err, sdk.ErrInvalidArgument, "Nummer des alten Geräts")
	_, err = swap("ZA0001", "2026-03-10", "2MEPHISTO", "2025-06-01", 5, nil, nil, nil)
	expect(t, err, sdk.ErrInvalidArgument, "Tausch vor der letzten Ablesung")
	_, err = swap("ZA0001", "2026-03-10", "2MEPHISTO", "2026-03-11", 5, nil, nil, nil)
	expect(t, err, sdk.ErrInvalidArgument, "Tausch nach der Ablesung")
	_, err = swap("ZA0001", "2026-03-10", "2MEPHISTO", "2026-03-01", 5, st1(1600), nil, nil)
	expect(t, err, sdk.ErrInvalidArgument, "Endstand fällt")
	e.h.dmsDown = true
	if _, err = swap("ZA0001", "2026-03-10", "2MEPHISTO", "2026-03-01", 12.5, nil, st1(1), foto); err == nil || errors.Is(err, sdk.ErrInvalidArgument) {
		t.Fatalf("DMS nicht da: %v", err)
	}
	e.h.dmsDown = false
	e.h.stored = nil
	if r, err = swap("ZA0001", "2026-03-10", "2MEPHISTO", "2026-03-01", 12.5, nil, st1(1), foto); err != nil || !strings.Contains(str(r["message"]), "schon getauscht") {
		t.Fatalf("Wiederholung des Tauschs: %v %v", r, err)
	}
	if refs = e.h.stored[0]["refs"].([]any); refs[0].(map[string]any)["key"] != cc+"|ZA0004|1|2026-03-10|PERIODIC" || refs[1].(map[string]any)["key"] != cc+"|MP0001" {
		t.Fatalf("Bezüge nach dem Tausch: %v", refs)
	}
	neu := e.must("TechObject", "get", map[string]any{"id": cc + "|ZA0004"})
	if neu["type_id"] != "GT0001" || neu["ownership"] != "VERSORGER" || !strings.Contains(str(neu["numbers"]), "2MEPHISTO") {
		t.Fatalf("neues Gerät: %v", neu)
	}
	if got = e.must(readingObject, "get", map[string]any{"id": cc + "|ZA0004|1|2026-03-01|INSTALL"}); toFloat(got["value"]) != 1 || got["reader"] != "Wagner" {
		t.Fatalf("Anfangsstand: %v", got)
	}
	_, err = e.call(readingObject, "get", map[string]any{"id": cc + "|ZA0001|1|2026-03-01|REMOVE"})
	expect(t, err, sdk.ErrNotFound, "Endstand unbekannt")
	_, err = send("ZA0001", "2026-03-11", "INTERIM", 1800, nil)
	expect(t, err, sdk.ErrInvalidArgument, "Ablesung am ausgebauten Zähler")
	_, err = swap("ZA0001", "2026-03-10", "3HELENA", "2026-03-01", 5, nil, nil, nil)
	expect(t, err, sdk.ErrInvalidArgument, "schon gegen einen anderen getauscht")
	if f = e.must(readingObject, "appFollowUp", map[string]any{"company_code": cc, "object_id": "ZA0001"}); !strings.Contains(str(f["text"]), "getauscht gegen ZA0004") {
		t.Fatalf("Verbleib: %v", f)
	}
	p = round()["gebaeude"].([]any)[0].(map[string]any)["punkte"].([]any)[1].(map[string]any)
	if p["geraet"] != "ZA0004" || !strings.Contains(str(p["nummern"]), "2MEPHISTO") {
		t.Fatalf("Rundgang nach dem Tausch: %v", p)
	}
	// in der Verwaltung: nur mit der Nummer, mit Endstand
	_, err = e.call("MeterPoint", "replace", map[string]any{"id": cc + "|MP0001", "data": map[string]any{"rp_date": "2026-04-01", "rp_number": "3HELENA"}})
	expect(t, err, sdk.ErrInvalidArgument, "Endstand fehlt")
	e.must("MeterPoint", "replace", map[string]any{"id": cc + "|MP0001", "data": map[string]any{"rp_date": "2026-04-01", "rp_number": "3HELENA", "rp_old": "20"}})
	if got = e.must("TechObject", "get", map[string]any{"id": cc + "|ZA0005"}); !strings.Contains(str(got["numbers"]), "3HELENA") {
		t.Fatalf("Tausch mit Nummer: %v", got)
	}

	e.h.rules["TechObject.read"] = []sdk.GrantRule{}
	_, err = e.call(readingObject, "appRound", map[string]any{"company_code": cc})
	expect(t, err, sdk.ErrPermissionDenied, "ohne Recht")
}

// TestReaders: ein Teilnehmer sieht und liest nur die Zähler seiner Häuser ab.
func TestReaders(t *testing.T) {
	e := setup(t)
	e.fixtures()
	cc := "1000"
	mk := func(object string, d map[string]any) map[string]any {
		d["company_code"] = cc
		return e.create(object, d)
	}
	mk("TechLocation", map[string]any{"designation": "Auerbachs Keller", "valid_from": "2020-01-01"})
	mk("TechLocation", map[string]any{"designation": "Hexenküche", "parent_id": "LG0001", "valid_from": "2020-01-01"})
	mk("TechLocation", map[string]any{"designation": "Studierzimmer", "valid_from": "2020-01-01"})
	mk("TechObjectType", map[string]any{"object_class": "ZAEHLER", "designation": "Stromzähler", "medium": "STROM"})
	for i, loc := range []string{"LG0002", "LG0003", ""} {
		id := []string{"1", "2", "3"}[i]
		mk("TechObject", map[string]any{"type_id": "GT0001", "designation": "Zähler " + id, "ownership": "EIGEN", "valid_from": "2020-01-01"})
		mk("MeterPoint", map[string]any{"designation": "Strom " + id, "medium": "STROM", "valid_from": "2020-01-01"})
		mk("MeterInstallation", map[string]any{"point_id": "MP000" + id, "equipment_id": "ZA000" + id, "valid_from": "2020-01-01"})
		if loc != "" {
			mk("MeterPointLocation", map[string]any{"point_id": "MP000" + id, "location_id": loc, "valid_from": "2020-01-01"})
		}
	}
	bad := func(what string, d map[string]any) {
		t.Helper()
		d["company_code"] = cc
		_, err := e.call(readerObject, "create", map[string]any{"data": d})
		expect(t, err, sdk.ErrInvalidArgument, what)
	}
	bad("weder Haus noch alle", map[string]any{"participant_id": "TN-1"})
	bad("Haus und alle", map[string]any{"participant_id": "TN-1", "location_id": "LG0001", "all_locations": true})
	bad("unbekannte Lage", map[string]any{"participant_id": "TN-1", "location_id": "LG0099"})
	bad("unbekannter Teilnehmer", map[string]any{"participant_id": "MEPHISTO", "location_id": "LG0001"})
	mk(readerObject, map[string]any{"participant_id": "TN-1", "location_id": "LG0001"})
	if r := mk(readerObject, map[string]any{"participant_id": "TN-1", "location_id": "LG0003", "valid_from": "2020-01-01", "valid_to": "2020-12-31"}); toInt(r["reader_no"]) != 2 {
		t.Fatalf("Nummer: %v", r)
	}
	mk(readerObject, map[string]any{"participant_id": "TN-2", "all_locations": true})
	sees := func(pid string) string {
		t.Helper()
		var out []string
		for _, g := range e.must(readingObject, "appRound", map[string]any{"company_code": cc, "participant_id": pid})["stand"].(map[string]any)["gebaeude"].([]any) {
			for _, p := range g.(map[string]any)["punkte"].([]any) {
				out = append(out, str(p.(map[string]any)["id"]))
			}
		}
		return strings.Join(out, " ")
	}
	if a, b, c, d := sees("TN-1"), sees("TN-2"), sees("TN-3"), sees(""); a != "MP0001" || len(strings.Fields(b)) != 3 || c != "" || d != "" {
		t.Fatalf("sieht: %q %q %q %q", a, b, c, d)
	}
	send := func(pid, eq, day string) error {
		_, err := e.call(readingObject, "appReading", map[string]any{"company_code": cc, "object_id": eq, "author": "Wagner", "participant_id": pid,
			"data": map[string]any{"datum": day, "art": "INTERIM", "staende": []any{map[string]any{"zaehlwerk": "1", "stand": 10}}}})
		return err
	}
	// Ablesung von gestern, obwohl erst heute zugeordnet
	if err := send("TN-1", "ZA0001", "2026-01-15"); err != nil {
		t.Fatal(err)
	}
	expect(t, send("TN-1", "ZA0002", "2026-01-15"), sdk.ErrInvalidArgument, "fremdes Haus, Zuordnung beendet")
	expect(t, send("TN-1", "ZA0003", "2026-01-15"), sdk.ErrInvalidArgument, "Zähler ohne Lage")
	expect(t, send("", "ZA0001", "2026-01-15"), sdk.ErrInvalidArgument, "ohne Teilnehmer")
	if err := send("TN-2", "ZA0003", "2026-01-15"); err != nil {
		t.Fatal(err)
	}
}

func TestUsualPerDay(t *testing.T) {
	rows := [][]any{{"2026-01-31", "P", 400.0}, {"2025-12-31", "P", 338.0}, {"2025-01-31", "P", 35.0}, {"2024-01-31", "P", 0.0}}
	if v := usualPerDay(rows, true); v != 1 {
		t.Fatalf("über ein Jahr: %v", v)
	}
	if v := usualPerDay(rows[:2], false); v != 2 {
		t.Fatalf("kurz: %v", v)
	}
	if v := usualPerDay(rows[:2], true); v != 0 {
		t.Fatalf("jahreszeitabhängig nur über ein Jahr: %v", v)
	}
}
