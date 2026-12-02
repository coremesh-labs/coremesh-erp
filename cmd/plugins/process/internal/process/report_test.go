package process

import (
	"encoding/base64"
	"fmt"
	"strings"
	"testing"

	"github.com/coremesh-labs/coremesh/pkg/sdk"
	"github.com/coremesh-labs/coremesh/pkg/sdk/metamodel"
)

// TestAppReport: Meldung aus der App – Text, Bild ins DMS, „entfernen“ als weiterer Eintrag,
// doppelte Nachricht nur einmal, fremder Teilnehmer abgewiesen, Vorgang anlegen übernimmt alles
// in den Verlauf, spätere Einträge gehen direkt in den Vorgang.
func TestAppReport(t *testing.T) {
	e := setup(t)
	e.at("2026-11-08")
	e.h.partners["P-GRETCHEN"] = "Margarete"
	guid := "f3a1c2d4e5b6a7980011"
	msg := func(ref string, data map[string]any) map[string]any {
		return map[string]any{"company_code": "1000", "object_id": guid, "data": data, "author": "Margarete (Gretchen)",
			"partner_id": "P-GRETCHEN", "participant_id": "TN-2026-0002", "device_no": 1, "ref": ref, "erstellt": "2026-11-08T08:00:00Z"}
	}
	// ohne Einstellungen: Datei geht nicht (Dokumentart fehlt)
	img := map[string]any{"schritt": "DATEI", "datei": map[string]any{"name": "kueche.jpg", "typ": "image/jpeg", "inhalt": base64.StdEncoding.EncodeToString([]byte("JPEG"))}}
	if _, err := e.call(reportObject, "appReport", msg("m2", img)); err == nil {
		t.Fatal("Datei ohne Dokumentart angenommen")
	}
	e.create(reportSettingObject, map[string]any{"company_code": "1000", "doc_type": "FOTO", "notify_user": "mephisto", "process_type": "SCHADEN", "reporter_role": "MIETER"})
	if len(e.h.catObjects) != 1 || e.h.catObjects[0]["object"] != reportObject || e.h.catObjects[0]["category"] != "OTHER" {
		t.Fatalf("im DMS angemeldet: %v", e.h.catObjects)
	}

	if r := e.must(reportObject, "appReport", msg("m1", map[string]any{"schritt": "TEXT", "betreff": "Wasserfleck Küche", "text": "Seit gestern ein Fleck an der Decke."})); r["duplicate"] != false {
		t.Fatalf("Text: %v", r)
	}
	if r := e.must(reportObject, "appReport", msg("m1", map[string]any{"schritt": "TEXT", "text": "x"})); r["duplicate"] != true {
		t.Fatalf("doppelt: %v", r)
	}
	e.must(reportObject, "appReport", msg("m2", img))
	if len(e.h.stored) != 1 || e.h.stored[0]["doc_type"] != "FOTO" || e.h.stored[0]["file_name"] != "kueche.jpg" {
		t.Fatalf("DMS: %v", e.h.stored)
	}
	e.must(reportObject, "appReport", msg("m3", map[string]any{"schritt": "ENTFERNEN", "ziel": "m2", "text": "falsches Bild"}))
	if n := e.count("SELECT COUNT(*) FROM process__report_entry WHERE report_id = ?", guid); n != 3 {
		t.Fatalf("Einträge: %d", n)
	}
	if f := e.str("SELECT file_name FROM process__report_entry WHERE source_ref = ?", "m3"); f != "kueche.jpg" {
		t.Fatalf("entfernt: %q", f)
	}
	// lesbarer Verlauf und Vorschau der Einträge
	rep := e.must(reportObject, "get", map[string]any{"id": "1000|" + guid})
	story := fmt.Sprint(rep["story"])
	for _, want := range []string{"Eintrag 1", "> Seit gestern ein Fleck an der Decke.", "Foto „kueche.jpg“", "später entfernt", "Datei entfernt „kueche.jpg“", "> falsches Bild"} {
		if !strings.Contains(story, want) {
			t.Fatalf("Verlauf ohne %q:\n%s", want, story)
		}
	}
	c := e.must(reportEntryObject, metamodel.ContentAction, map[string]any{"id": "1000|" + guid + "|2"})
	if c["content_type"] != "image/jpeg" || c["file_name"] != "kueche.jpg" {
		t.Fatalf("Vorschau Datei: %v", c)
	}
	c = e.must(reportEntryObject, metamodel.ContentAction, map[string]any{"id": "1000|" + guid + "|1"})
	if b, _ := base64.StdEncoding.DecodeString(fmt.Sprint(c["content"])); c["content_type"] != "text/plain" || !strings.Contains(string(b), "Fleck") {
		t.Fatalf("Vorschau Text: %v", c)
	}
	if n := e.count("SELECT COUNT(*) FROM process__notice WHERE kind = ? AND user_id = ?", noticeAppReport, "mephisto"); n != 1 {
		t.Fatalf("Hinweis: %d", n)
	}
	// fremder Teilnehmer mit derselben Kennung
	other := msg("m9", map[string]any{"schritt": "TEXT", "text": "x"})
	other["participant_id"] = "TN-2026-0009"
	_, err := e.call(reportObject, "appReport", other)
	expect(t, err, sdk.ErrInvalidArgument, "anderen Teilnehmer")

	// Vorgang anlegen: Partner, Beschreibung, Verlauf, Bezug der Dokumente
	r := e.must(reportObject, "createProcess", map[string]any{"id": "1000|" + guid, "data": map[string]any{}})
	pid := e.str("SELECT process_id FROM process__report WHERE report_id = ?", guid)
	if pid == "" || e.str("SELECT status FROM process__report WHERE report_id = ?", guid) != reportAssigned {
		t.Fatalf("Vorgang: %v", r)
	}
	if p := e.str("SELECT partner_id FROM process__process WHERE process_id = ?", pid); p != "P-GRETCHEN" {
		t.Fatalf("Partner: %q", p)
	}
	if n := e.count("SELECT COUNT(*) FROM process__partner WHERE process_id = ? AND role_code = ?", pid, "MIETER"); n != 1 {
		t.Fatalf("Rolle: %d", n)
	}
	if n := e.count("SELECT COUNT(*) FROM process__entry WHERE process_id = ? AND kind = ?", pid, "APP"); n != 3 {
		t.Fatalf("Verlauf: %d", n)
	}
	if len(e.h.addRefs) != 1 {
		t.Fatalf("Bezug Dokument: %v", e.h.addRefs)
	}
	// später: direkt in den Vorgang, Datei mit Bezug auf Meldung und Vorgang
	e.must(reportObject, "appReport", msg("m4", map[string]any{"schritt": "TEXT", "text": "Es wird größer."}))
	if n := e.count("SELECT COUNT(*) FROM process__entry WHERE process_id = ? AND kind = ?", pid, "APP"); n != 4 {
		t.Fatalf("Verlauf danach: %d", n)
	}
	e.must(reportObject, "appReport", msg("m5", img))
	if refs, _ := e.h.stored[1]["refs"].([]any); len(refs) != 2 {
		t.Fatalf("Bezüge der zweiten Datei: %v", e.h.stored[1]["refs"])
	}
	// anlegen von Hand nicht möglich
	if _, err := e.call(reportObject, "create", map[string]any{"data": map[string]any{"company_code": "1000", "report_id": "x"}}); err == nil {
		t.Fatal("Meldung von Hand angelegt")
	}
}

// TestAppReportStatus (0.24.0): Stand für die App – neu, in Bearbeitung (Vorgang nur, wenn
// sichtbar), erledigt mit Antwort, verworfen, selbst erledigt; nach der Frist nicht mehr dabei;
// Neues zu einer abgeschlossenen Meldung macht sie wieder neu.
func TestAppReportStatus(t *testing.T) {
	e := setup(t)
	e.at("2026-11-08")
	e.h.partners["P-GRETCHEN"] = "Margarete"
	e.create(reportSettingObject, map[string]any{"company_code": "1000", "doc_type": "FOTO", "notify_user": "mephisto", "process_type": "SCHADEN", "archive_days": 10})
	n := 0
	send := func(guid, step, text string) {
		t.Helper()
		n++
		e.must(reportObject, "appReport", map[string]any{"company_code": "1000", "object_id": guid, "data": map[string]any{"schritt": step, "text": text},
			"author": "Gretchen", "partner_id": "P-GRETCHEN", "participant_id": "TN-2026-0002", "ref": fmt.Sprintf("m%d", n), "erstellt": "2026-11-08T08:00:00Z"})
	}
	stand := func(objects ...any) (map[string]map[string]any, []any) {
		t.Helper()
		r := e.must(reportObject, "appStatus", map[string]any{"company_code": "1000", "participant_id": "TN-2026-0002", "objects": objects})
		st := r["stand"].(map[string]any)
		if fmt.Sprint(st["archiv_tage"]) != "10" {
			t.Fatalf("Frist: %v", st)
		}
		out := map[string]map[string]any{}
		for _, x := range st["meldungen"].([]any) {
			it := x.(map[string]any)
			out[it["id"].(string)] = it
		}
		return out, r["meldungen"].([]any)
	}
	for _, g := range []string{"guid-neu-1", "guid-vorgang", "guid-fertig", "guid-weg-1", "guid-selbst"} {
		send(g, "TEXT", "Anliegen "+g)
	}
	if s, p := stand(); len(s) != 5 || len(p) != 0 || s["guid-neu-1"]["status"] != appNew {
		t.Fatalf("alles neu: %v %v", s, p)
	}
	e.must(reportObject, "createProcess", map[string]any{"id": "1000|guid-vorgang", "data": map[string]any{}})
	pid := e.str("SELECT process_id FROM process__report WHERE report_id = 'guid-vorgang'")
	e.must(reportObject, "done", map[string]any{"id": "1000|guid-fertig", "data": map[string]any{"reply_text": "Schlüssel liegt bereit."}})
	e.must(reportObject, "discard", map[string]any{"id": "1000|guid-weg-1"})
	send("guid-selbst", "ERLEDIGT", "geht wieder")
	s, p := stand()
	if s["guid-vorgang"]["status"] != appProcess || s["guid-vorgang"]["vorgang"] != nil {
		t.Fatalf("Vorgang nicht sichtbar: %v", s["guid-vorgang"])
	}
	if s["guid-fertig"]["status"] != appDone || s["guid-fertig"]["text"] != "Schlüssel liegt bereit." || s["guid-fertig"]["am"] != "2026-11-08" {
		t.Fatalf("erledigt: %v", s["guid-fertig"])
	}
	if s["guid-weg-1"]["status"] != appDiscarded || s["guid-selbst"]["status"] != appDone || s["guid-selbst"]["selbst"] != true {
		t.Fatalf("verworfen, selbst: %v %v", s["guid-weg-1"], s["guid-selbst"])
	}
	if len(p) != 3 { // nicht für „neu“ und nicht für den eigenen Abschluss
		t.Fatalf("Push: %v", p)
	}
	if s, _ = stand(pid); s["guid-vorgang"]["vorgang"] != pid {
		t.Fatalf("Vorgang sichtbar: %v", s["guid-vorgang"])
	}
	// im Vorgang: „Hat sich erledigt“ steht im Verlauf, die Meldung bleibt beim Vorgang
	send("guid-vorgang", "ERLEDIGT", "")
	if txt := e.str("SELECT text FROM process__entry WHERE process_id = ? ORDER BY entry_no DESC", pid); !strings.Contains(txt, "Hat sich erledigt") {
		t.Fatalf("Verlauf: %q", txt)
	}
	// Neues zu einer erledigten Meldung: wieder neu, ohne alte Antwort
	send("guid-fertig", "TEXT", "Schlüssel passt nicht")
	if s, _ = stand(); s["guid-fertig"]["status"] != appNew || s["guid-fertig"]["text"] != nil {
		t.Fatalf("wieder neu: %v", s["guid-fertig"])
	}
	// nach der Frist nicht mehr dabei; Offenes bleibt
	e.at("2026-11-19")
	if s, _ = stand(); len(s) != 3 || s["guid-neu-1"] == nil || s["guid-vorgang"] == nil || s["guid-fertig"] == nil {
		t.Fatalf("nach der Frist: %v", s)
	}
	if s, _ := e.must(reportObject, "appStatus", map[string]any{"company_code": "1000", "participant_id": "TN-X"})["stand"].(map[string]any); len(s["meldungen"].([]any)) != 0 {
		t.Fatalf("fremder Teilnehmer: %v", s)
	}
}

func (e *env) str(q string, args ...any) string {
	e.t.Helper()
	var v any
	if err := e.h.db.QueryRow(q, args...).Scan(&v); err != nil {
		return ""
	}
	if b, ok := v.([]byte); ok {
		return string(b)
	}
	if v == nil {
		return ""
	}
	return fmt.Sprint(v)
}
