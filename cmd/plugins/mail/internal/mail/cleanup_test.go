package mail

import (
	"github.com/coremesh-labs/coremesh/pkg/sdk/crud"
	"strings"
	"testing"
)

// Irrelevant und löschen ohne Erlaubnis am Postfach: vorgemerkt, Löschen erst mit Erlaubnis.
func TestDeleteMarkWithoutPermission(t *testing.T) {
	w := newWorld(t, 10)
	w.must(mailboxObject, "fill", map[string]any{"id": "2000|FAUST"})
	r := w.must(messageObject, "irrelevantDelete", map[string]any{"id": w.msgID("Weinprobe")})
	if !strings.Contains(r["message"].(string), "vorgemerkt") || !strings.Contains(r["message"].(string), "Löschen im Postfach erlaubt") {
		t.Fatalf("Meldung: %v", r["message"])
	}
	r = w.must(messageObject, "trashAll", map[string]any{})
	if !strings.Contains(r["message"].(string), "FAUST: 1 vorgemerkt – Postfach FAUST: Löschen im Postfach ist nicht erlaubt") {
		t.Fatalf("ohne Erlaubnis: %v", r["message"])
	}
	w.must(mailboxObject, "update", map[string]any{"id": "2000|FAUST", "data": map[string]any{"delete_allowed": true}})
	r = w.must(messageObject, "trashAll", map[string]any{})
	if r["message"] != "FAUST: 1 in den Papierkorb" {
		t.Fatalf("mit Erlaubnis: %v", r["message"])
	}
	if n := len(w.srv.UIDs("[Gmail]/Papierkorb")); n != 1 {
		t.Fatalf("Papierkorb: %d", n)
	}
}

// Aktualisieren: in Gmail gelöschte Mail verlässt die Liste, das Fenster füllt nach.
func TestRefreshDropsGone(t *testing.T) {
	w := newWorld(t, 3)
	w.must(mailboxObject, "fill", map[string]any{"id": "2000|FAUST"})
	if n := w.count("SELECT COUNT(*) FROM mail__message WHERE subject = 'Alte Sache zwei'"); n != 0 {
		t.Fatal("Fenster zu groß")
	}
	w.srv.Remove("INBOX", w.uids["news"])
	r := w.must(messageObject, "refresh", map[string]any{})
	if !strings.Contains(r["message"].(string), "1 aus der Liste (im Postfach nicht mehr vorhanden)") {
		t.Fatalf("Aktualisieren: %v", r["message"])
	}
	if s := w.str("SELECT decision FROM mail__seen WHERE subject = 'Weinprobe'"); s != "GONE" {
		t.Fatalf("Gedächtnis: %s", s)
	}
	if n := w.count("SELECT COUNT(*) FROM mail__message WHERE subject = 'Alte Sache zwei'"); n != 1 {
		t.Fatal("Fenster nicht nachgefüllt")
	}
}

// Regeln vorschlagen: Absender mit irrelevanten und offenen Mails; übernehmen wirkt auf die Liste.
func TestSuggestRules(t *testing.T) {
	w := newWorld(t, 10)
	w.must(mailboxObject, "fill", map[string]any{"id": "2000|FAUST"})
	w.must(messageObject, "irrelevant", map[string]any{"id": w.msgID("Alte Sache eins")})
	r := w.must(ruleObject, "suggest", map[string]any{"data": map[string]any{"sg_company": "2000", "sg_min": 2}})
	if !strings.Contains(r["message"].(string), "Vorschläge") {
		t.Fatalf("Vorschläge: %v", r)
	}
	code := w.str("SELECT code FROM mail__rule WHERE value = 'valentin@example.org' AND proposal = 'OPEN'")
	if code == "" {
		t.Fatal("kein Vorschlag für Valentin")
	}
	// Vorschlag gilt noch nicht
	if n := w.count("SELECT COUNT(*) FROM mail__message WHERE subject = 'Alte Sache zwei'"); n != 1 {
		t.Fatal("Vorschlag schon angewandt")
	}
	r = w.must(ruleObject, "accept", map[string]any{"id": "2000|" + code})
	if !strings.Contains(r["message"].(string), "1 Mail(s) der Liste") {
		t.Fatalf("übernehmen: %v", r["message"])
	}
	// wiederholt: kein doppelter Vorschlag; verworfen kommt nicht wieder
	w.must(ruleObject, "suggest", map[string]any{"data": map[string]any{"sg_company": "2000", "sg_min": 2}})
	if n := w.count("SELECT COUNT(*) FROM mail__rule WHERE value = 'valentin@example.org'"); n != 1 {
		t.Fatalf("doppelt: %d", n)
	}
	if _, err := w.call(ruleObject, "accept", map[string]any{"id": "2000|" + code}); err == nil {
		t.Fatal("zweimal übernommen")
	}
}

// TestPartType: allgemein deklarierte Anhänge bekommen die Art nach Endung bzw. Inhalt (Viewer).
func TestPartType(t *testing.T) {
	png := []byte("\x89PNG\r\n\x1a\n0000")
	for _, c := range []struct{ ct, name, want string }{
		{"image/jpeg", "foto.jpg", "image/jpeg"},
		{"application/octet-stream", "Zählerstand.JPG", "image/jpeg"},
		{"", "scan", "image/png"},
		{"application/pdf; name=a.pdf", "a.pdf", "application/pdf; name=a.pdf"},
	} {
		if got := partType(c.ct, c.name, png); got != c.want {
			t.Errorf("partType(%q, %q) = %q, erwartet %q", c.ct, c.name, got, c.want)
		}
	}
}

// TestFromLabel: Spalte „Von / an“ auch ohne Namen bzw. bei gesendeten Mails.
func TestFromLabel(t *testing.T) {
	for _, c := range []struct {
		rec  crud.Record
		want string
	}{
		{crud.Record{"direction": dirIn, "sender_name": "Margarete Schwerdtlein", "sender_email": "gretchen@example.org"}, "Margarete Schwerdtlein <gretchen@example.org>"},
		{crud.Record{"direction": dirIn, "sender_email": "marthe@example.org"}, "marthe@example.org"},
		{crud.Record{"direction": dirIn, "sender_name": "Faust@example.org", "sender_email": "faust@example.org"}, "faust@example.org"},
		{crud.Record{"direction": dirOut, "sender_name": "x@example.org", "sender_email": "x@example.org", "recipients": "Wagner <wagner@example.org>"}, "an Wagner <wagner@example.org>"},
	} {
		if got := fromLabel(c.rec); got != c.want {
			t.Errorf("fromLabel(%v) = %q, erwartet %q", c.rec, got, c.want)
		}
	}
}
