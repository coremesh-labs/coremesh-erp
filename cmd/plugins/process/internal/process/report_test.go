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
