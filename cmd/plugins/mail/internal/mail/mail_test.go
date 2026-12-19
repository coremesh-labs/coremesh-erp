package mail

import (
	"encoding/base64"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/coremesh-labs/coremesh/pkg/sdk"

	"github.com/coremesh-labs/coremesh-erp/pkg/mailbox/mailtest"
)

const pass = "walpurgis nacht" // App-Passwort mit Leerzeichen wie bei Google angezeigt

func mailText(from, to, subject, date, body string) []byte {
	return []byte("From: " + from + "\r\nTo: " + to + "\r\nSubject: " + subject + "\r\nDate: " + date +
		"\r\nMessage-ID: <" + strings.ReplaceAll(strings.ToLower(subject), " ", "-") + "@faust.example>\r\nContent-Type: text/plain; charset=utf-8\r\n\r\n" + body + "\r\n")
}

// marthe: Zählerstand mit kleinem eingebettetem Foto und PDF-Anhang.
func marthe() []byte {
	return []byte("From: Marthe Schwerdtlein <marthe@example.org>\r\nTo: Heinrich Faust <faust@faust.example>\r\n" +
		"Subject: Zählerstand Wohnung 3\r\nDate: Tue, 3 Nov 2026 08:15:00 +0100\r\nMessage-ID: <z3@example.org>\r\nMIME-Version: 1.0\r\n" +
		"Content-Type: multipart/mixed; boundary=\"aa\"\r\n\r\n" +
		"--aa\r\nContent-Type: multipart/related; boundary=\"bb\"\r\n\r\n" +
		"--bb\r\nContent-Type: text/html; charset=utf-8\r\n\r\n<p>Guten Tag Herr Faust,</p><p>anbei der Stand.<br>Marthe</p><img src=\"cid:z\">\r\n" +
		"--bb\r\nContent-Type: image/jpeg\r\nContent-ID: <z>\r\nContent-Transfer-Encoding: base64\r\n\r\n/9j/4AAQSkZJRg==\r\n--bb--\r\n" +
		"--aa\r\nContent-Type: application/pdf; name=\"Wartung Therme.pdf\"\r\nContent-Disposition: attachment; filename=\"Wartung Therme.pdf\"\r\n" +
		"Content-Transfer-Encoding: base64\r\n\r\nJVBERi0xLjQK\r\n--aa--\r\n")
}

func forwarded() []byte {
	return []byte("From: Heinrich Faust <faust@faust.example>\r\nTo: faust@faust.example\r\nSubject: Fwd: Heizung\r\n" +
		"Date: Wed, 4 Nov 2026 09:00:00 +0100\r\nMessage-ID: <fwd1@faust.example>\r\nContent-Type: text/plain; charset=utf-8\r\n\r\n" +
		"Zur Ablage.\r\n\r\n---------- Forwarded message ---------\r\nVon: Wagner <wagner@example.org>\r\n" +
		"Date: Di., 3. Nov. 2026 um 14:05 Uhr\r\nSubject: Heizung fällt aus\r\nTo: <faust@faust.example>\r\n\r\nDas Studierzimmer ist kalt.\r\n")
}

type world struct {
	*env
	srv  *mailtest.Server
	uids map[string]uint32
}

func newWorld(t *testing.T, window int) *world {
	e := setup(t)
	srv := mailtest.New("faust@faust.example", strings.ReplaceAll(pass, " ", ""), true)
	w := &world{env: e, srv: srv, uids: map[string]uint32{}}
	day := func(d int) time.Time { return time.Date(2026, 10, d, 9, 0, 0, 0, time.UTC) }
	w.uids["alt1"], _ = srv.Add("INBOX", mailText("Valentin <valentin@example.org>", "faust@faust.example", "Alte Sache eins", "Thu, 1 Oct 2026 09:00:00 +0200", "eins"), day(1))
	w.uids["alt2"], _ = srv.Add("INBOX", mailText("Valentin <valentin@example.org>", "faust@faust.example", "Alte Sache zwei", "Fri, 2 Oct 2026 09:00:00 +0200", "zwei"), day(2))
	w.uids["news"], _ = srv.Add("INBOX", append([]byte("List-Unsubscribe: <mailto:ab@auerbach.example>\r\n"),
		mailText("Auerbachs Keller <news@auerbach.example>", "faust@faust.example", "Weinprobe", "Sat, 31 Oct 2026 18:00:00 +0100", "Prost")...), day(31))
	var gm uint64
	w.uids["marthe"], gm = srv.Add("INBOX", marthe(), day(31).Add(48*time.Hour))
	_ = gm
	w.uids["fwd"], _ = srv.Add("INBOX", forwarded(), day(31).Add(72*time.Hour))
	sent := mailText("Heinrich Faust <faust@faust.example>", "Marthe Schwerdtlein <marthe@example.org>", "Re: Zählerstand Wohnung 3", "Tue, 3 Nov 2026 10:00:00 +0100", "Danke!")
	var sgm uint64
	w.uids["sent"], sgm = srv.Add("[Gmail]/Gesendet", sent, day(31).Add(50*time.Hour))
	srv.Label("INBOX", sgm) // an sich selbst in Kopie: dieselbe Mail auch im Posteingang
	host, port, err := srv.Start()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(srv.Close)
	e.must(mailboxObject, "create", map[string]any{"data": map[string]any{"company_code": "2000", "code": "FAUST", "name": "Faust (Gmail)",
		"protocol": "IMAP", "host": host, "port": port, "tls": false, "user_name": "faust@faust.example", "auth": "PASSWORD", "password": pass,
		"window_size": window, "mail_doc_type": "LETTER", "dms_inbox": "RECHNUNG", "entry_kind": "MAIL_INTERN", "diary_type": "MIETTAGEBUCH", "process_type": "SCHADEN"}})
	return w
}

func (w *world) msgID(subject string) string {
	w.t.Helper()
	return "2000|" + w.str("SELECT msg_id FROM mail__message WHERE subject = ?", subject)
}

func TestFillWindowAndRelevance(t *testing.T) {
	w := newWorld(t, 4)
	if s := w.str("SELECT value FROM mail__secret WHERE mailbox = 'FAUST'"); !strings.HasPrefix(s, "x1:") || strings.Contains(s, "walpurgis") {
		t.Fatalf("Passwort nicht verschlüsselt: %q", s)
	}
	if mb := w.must(mailboxObject, "get", map[string]any{"id": "2000|FAUST"}); mb["password"] != nil || mb["has_password"] != true {
		t.Fatalf("Passwort sichtbar: %v", mb)
	}
	r := w.must(mailboxObject, "fill", map[string]any{"id": "2000|FAUST"})
	t.Log(r["message"])
	// INBOX: Fenster 4 – die neuesten: fwd, Kopie der gesendeten (doppelt, zählt nicht), marthe, news, alt2; Gesendet: sent
	if n := w.count("SELECT COUNT(*) FROM mail__seen WHERE folder = 'INBOX' AND decision = 'OPEN'"); n != 4 {
		t.Fatalf("offen im Posteingang: %d", n)
	}
	if n := w.count("SELECT COUNT(*) FROM mail__seen WHERE decision = 'DUPLICATE'"); n != 1 {
		t.Fatalf("doppelt: %d", n)
	}
	if n := w.count("SELECT COUNT(*) FROM mail__seen WHERE subject = 'Alte Sache eins'"); n != 0 {
		t.Fatal("älteste Mail schon im Fenster")
	}
	if st := w.str("SELECT status || '|' || partner_id FROM mail__message WHERE subject = 'Zählerstand Wohnung 3'"); st != "RELEVANT|BP-MARTHE" {
		t.Fatalf("Marthe: %s", st)
	}
	if st := w.str("SELECT status || '|' || direction || '|' || partner_id FROM mail__message WHERE subject = 'Re: Zählerstand Wohnung 3'"); st != "RELEVANT|OUT|BP-MARTHE" {
		t.Fatalf("gesendet: %s", st)
	}
	if b := w.str("SELECT body FROM mail__message WHERE subject = 'Zählerstand Wohnung 3'"); b != "Guten Tag Herr Faust,\n\nanbei der Stand.\nMarthe" {
		t.Fatalf("Text: %q", b)
	}
	// Teile: kleines Bild nicht vorausgewählt, PDF über den Workflow
	if s := w.str("SELECT group_concat(x, ',') FROM (SELECT name || ':' || take || ':' || workflow AS x FROM mail__part p JOIN mail__message m ON m.msg_id = p.msg_id WHERE m.subject = 'Zählerstand Wohnung 3' ORDER BY part_no)"); s != "teil-1.jpg:0:0,Wartung Therme.pdf:1:1" {
		t.Fatalf("Teile: %s", s)
	}
	// weitergeleitet im Text: eigene Zeile mit Wagner als Partner
	if st := w.str("SELECT status || '|' || partner_id || '|' || forward_kind FROM mail__message WHERE subject = 'Heizung fällt aus'"); st != "RELEVANT|BP-WAGNER|INLINE" {
		t.Fatalf("weitergeleitet: %s", st)
	}
	// zweiter Abruf: nichts Neues, Fenster voll
	w.must(mailboxObject, "fill", map[string]any{"id": "2000|FAUST"})
	if n := w.count("SELECT COUNT(*) FROM mail__seen WHERE folder = 'INBOX'"); n != 5 {
		t.Fatalf("Gedächtnis nach zweitem Abruf: %d", n)
	}
	// eine entscheiden → Fenster füllt mit einer älteren auf
	w.must(messageObject, "irrelevant", map[string]any{"id": w.msgID("Weinprobe")})
	w.must(mailboxObject, "fill", map[string]any{"id": "2000|FAUST"})
	if n := w.count("SELECT COUNT(*) FROM mail__seen WHERE subject = 'Alte Sache eins' AND decision = 'OPEN'"); n != 1 {
		t.Fatal("ältere Mail nicht nachgeladen")
	}
	if n := w.count("SELECT COUNT(*) FROM mail__seen WHERE subject = 'Weinprobe' AND decision = 'IRRELEVANT' AND delete_status = 'NONE'"); n != 1 {
		t.Fatal("irrelevant nicht im Gedächtnis")
	}
	if len(w.srv.UIDs("INBOX")) != 6 {
		t.Fatal("irrelevant darf im Postfach nichts ändern")
	}
	// Fenster wieder voll (4 offen) – neue Mails kommen trotzdem dazu, ältere nicht
	if n := w.count("SELECT COUNT(*) FROM mail__seen WHERE folder = 'INBOX' AND decision = 'OPEN'"); n != 4 {
		t.Fatalf("offen vor neuen Mails: %d", n)
	}
	now := time.Date(2026, 11, 10, 9, 0, 0, 0, time.UTC)
	w.srv.Add("INBOX", mailText("Mephisto <mephisto@example.org>", "faust@faust.example", "Rechnung Pakt", "Tue, 10 Nov 2026 09:00:00 +0100", "fällig"), now)
	w.srv.Add("INBOX", mailText("Mephisto <mephisto@example.org>", "faust@faust.example", "Rechnung Hexenküche", "Tue, 10 Nov 2026 10:00:00 +0100", "fällig"), now.Add(time.Hour))
	w.must(mailboxObject, "fill", map[string]any{"id": "2000|FAUST"})
	if n := w.count("SELECT COUNT(*) FROM mail__seen WHERE subject LIKE 'Rechnung %' AND decision = 'OPEN'"); n != 2 {
		t.Fatalf("neue Mails bei vollem Fenster: %d", n)
	}
	if n := w.count("SELECT COUNT(*) FROM mail__seen WHERE folder = 'INBOX' AND decision = 'OPEN'"); n != 6 {
		t.Fatalf("offen nach neuen Mails: %d", n)
	}
	// über dem Fenster: entscheiden lädt nichts Älteres nach, solange mehr als 4 offen sind
	w.must(messageObject, "irrelevant", map[string]any{"id": w.msgID("Rechnung Pakt")})
	w.must(mailboxObject, "fill", map[string]any{"id": "2000|FAUST"})
	if n := w.count("SELECT COUNT(*) FROM mail__seen WHERE folder = 'INBOX' AND decision = 'OPEN'"); n != 5 {
		t.Fatalf("offen nach Entscheidung über dem Fenster: %d", n)
	}
	for _, c := range w.srv.Commands {
		if strings.Contains(c, "walpurgis") {
			t.Fatal("Passwort im Protokoll des Servers")
		}
	}
}

func TestAssignAndTrash(t *testing.T) {
	w := newWorld(t, 100)
	w.must(mailboxObject, "fill", map[string]any{"id": "2000|FAUST"})
	w.h.processes = append(w.h.processes, map[string]any{"process_id": "SM-2026-0001", "process_type": "SCHADEN"})
	marthe := w.msgID("Zählerstand Wohnung 3")
	// seit 0.3.1: vormerken geht auch ohne Erlaubnis; gelöscht wird erst mit Erlaubnis (cleanup_test.go)
	w.must(mailboxObject, "update", map[string]any{"id": "2000|FAUST", "data": map[string]any{"delete_allowed": true}})
	// das kleine Bild doch übernehmen – an den Zähler
	w.must(partObject, "update", map[string]any{"id": marthe + "|1", "data": map[string]any{"take": true, "point_id": "MP-0003-KW"}})
	r := w.mustPlan("assign", map[string]any{"id": marthe, "data": map[string]any{"sel_process": "SM-2026-0001", "sel_contract": "MV-0003", "sel_delete": true}})
	t.Log(r["message"])
	if len(w.h.stored) != 2 || len(w.h.uploaded) != 1 {
		t.Fatalf("DMS: %d abgelegt, %d in den Eingang", len(w.h.stored), len(w.h.uploaded))
	}
	eml := w.h.stored[0]
	if eml["content_type"] != "message/rfc822" || eml["doc_type"] != "LETTER" || eml["partner_id"] != "BP-MARTHE" || eml["doc_date"] != "2026-11-03" {
		t.Fatalf(".eml: %v", eml)
	}
	if refs := fmt.Sprint(eml["refs"]); !strings.Contains(refs, "key:2000|SM-2026-0001 object:Process") || !strings.Contains(refs, "key:2000|MV-0003 object:Contract") {
		t.Fatalf("Bezüge der Mail: %s", refs)
	}
	if img := fmt.Sprint(w.h.stored[1]["refs"]); !strings.Contains(img, "key:2000|MP-0003-KW object:MeterPoint") || !strings.Contains(img, "object:Process") {
		t.Fatalf("Bezüge des Fotos: %s", img)
	}
	if raw, _ := base64.StdEncoding.DecodeString(fmt.Sprint(w.h.uploaded[0]["data"].(map[string]any)["file"])); string(raw) != "%PDF-1.4\n" {
		t.Fatalf("PDF: %q", raw)
	}
	if len(w.h.refs) != 2 { // PDF im Workflow: Vorgang und Vertrag
		t.Fatalf("Bezüge am PDF: %v", w.h.refs)
	}
	if len(w.h.entries) != 1 || w.h.entries[0]["event_at"] != "2026-11-03T07:15:00Z" || w.h.entries[0]["kind"] != "MAIL_INTERN" ||
		!strings.Contains(fmt.Sprint(w.h.entries[0]["text"]), "anbei der Stand.") {
		t.Fatalf("Verlauf: %v", w.h.entries)
	}
	if st := w.str("SELECT decision || '|' || delete_status || '|' || refs FROM mail__seen WHERE subject = 'Zählerstand Wohnung 3'"); st != "DONE|MARKED|Process SM-2026-0001, Contract MV-0003" {
		t.Fatalf("Gedächtnis: %s", st)
	}
	if n := w.count("SELECT COUNT(*) FROM mail__message WHERE subject = 'Zählerstand Wohnung 3'"); n != 0 {
		t.Fatal("verarbeitete Mail noch in der Liste")
	}
	// weitergeleitet: äußere erst nach der inneren
	fwd := w.msgID("Fwd: Heizung")
	_, err := w.plan("dmsOnly", map[string]any{"id": fwd, "data": map[string]any{}})
	expect(t, err, sdk.ErrInvalidArgument, "innere offen")
	w.mustPlan("diary", map[string]any{"id": w.msgID("Heizung fällt aus"), "data": map[string]any{"sel_contract": "MV-0003"}})
	if len(w.h.created) != 1 || w.h.created[0]["process_type"] != "MIETTAGEBUCH" || w.h.created[0]["subject"] != "Tagebuch Wohnung 3 Schwerdtlein" {
		t.Fatalf("Tagebuch: %v", w.h.created)
	}
	if e := w.h.entries[1]; e["object_id"] != "TB-2026-0001" || e["author"] != "Wagner" || !strings.HasPrefix(fmt.Sprint(e["event_at"]), "2026-11-03T") {
		t.Fatalf("Eintrag Tagebuch: %v", e)
	}
	// zweite Mail ins selbe Tagebuch: kein neues
	w.mustPlan("diary", map[string]any{"id": w.msgID("Re: Zählerstand Wohnung 3"), "data": map[string]any{"sel_contract": "MV-0003"}})
	if len(w.h.created) != 1 {
		t.Fatal("Tagebuch doppelt angelegt")
	}
	w.must(messageObject, "irrelevantDelete", map[string]any{"id": fwd})
	w.must(messageObject, "irrelevantDelete", map[string]any{"id": w.msgID("Weinprobe")})
	if n := w.count("SELECT COUNT(*) FROM mail__seen WHERE delete_status = 'MARKED'"); n != 3 {
		t.Fatalf("vorgemerkt: %d", n)
	}
	// Vormerkung zurücknehmen
	sid := "2000|" + w.str("SELECT seen_id FROM mail__seen WHERE subject = 'Weinprobe'")
	w.must(seenObject, "unmark", map[string]any{"id": sid})
	r = w.must(mailboxObject, "trashMarked", map[string]any{"id": "2000|FAUST"})
	t.Log(r["message"])
	inbox := w.srv.UIDs("INBOX")
	for _, k := range []string{"marthe", "fwd"} {
		for _, u := range inbox {
			if u == w.uids[k] {
				t.Fatalf("%s noch im Posteingang", k)
			}
		}
	}
	if len(w.srv.UIDs("[Gmail]/Papierkorb")) != 2 || len(inbox) != 4 {
		t.Fatalf("Papierkorb %v, Posteingang %v", w.srv.UIDs("[Gmail]/Papierkorb"), inbox)
	}
	if n := w.count("SELECT COUNT(*) FROM mail__seen WHERE delete_status = 'DONE'"); n != 2 {
		t.Fatalf("gelöscht: %d", n)
	}
	// eine offene Mail kann man nicht vormerken
	open := "2000|" + w.str("SELECT seen_id FROM mail__seen WHERE subject = 'Alte Sache eins'")
	_, err = w.call(seenObject, "mark", map[string]any{"id": open})
	expect(t, err, sdk.ErrInvalidArgument, "offen vormerken")
	// irrelevante wieder in die Liste
	w.must(seenObject, "reopen", map[string]any{"id": sid})
	w.must(mailboxObject, "fill", map[string]any{"id": "2000|FAUST"})
	if n := w.count("SELECT COUNT(*) FROM mail__message WHERE subject = 'Weinprobe'"); n != 1 {
		t.Fatal("wieder in die Liste: fehlt")
	}
}

func TestWrongPasswordAndPrivateEdition(t *testing.T) {
	w := newWorld(t, 100)
	w.must(mailboxObject, "update", map[string]any{"id": "2000|FAUST", "data": map[string]any{"password": "falsch"}})
	_, err := w.call(mailboxObject, "fill", map[string]any{"id": "2000|FAUST"})
	expect(t, err, sdk.ErrInvalidArgument, "falsches Passwort")
	if s := w.str("SELECT last_result FROM mail__mailbox WHERE code = 'FAUST'"); !strings.Contains(s, "Anmeldung abgelehnt") || strings.Contains(s, "falsch") {
		t.Fatalf("Ergebnis: %s", s)
	}
	// ohne Partner, Vorgänge und Verträge: nur ins DMS
	w.must(mailboxObject, "update", map[string]any{"id": "2000|FAUST", "data": map[string]any{"password": pass}})
	for _, o := range []string{"PartnerCommType", "PartnerContact", "Process", "Contract", "BusinessPartner"} {
		w.h.missing[o] = true
	}
	w.must(mailboxObject, "fill", map[string]any{"id": "2000|FAUST"})
	if n := w.count("SELECT COUNT(*) FROM mail__message WHERE status = 'RELEVANT'"); n != 0 {
		t.Fatalf("ohne Partnermodul relevant: %d", n)
	}
	w.mustPlan("dmsOnly", map[string]any{"id": w.msgID("Zählerstand Wohnung 3"), "data": map[string]any{"sel_note": "Zähler Küche"}})
	if len(w.h.stored) != 1 || w.h.stored[0]["note"] != "Zähler Küche" || len(w.h.entries) != 0 {
		t.Fatalf("nur DMS: %v %v", w.h.stored, w.h.entries)
	}
	if mb := w.must(mailboxObject, "get", map[string]any{"id": "2000|FAUST"}); toInt(mb["open_count"]) == 0 {
		t.Fatalf("Zähler offen: %v", mb["open_count"])
	}
}

func TestTickOnlySystem(t *testing.T) {
	e := setup(t)
	_, err := e.call(setupObject, "tick", map[string]any{})
	expect(t, err, sdk.ErrPermissionDenied, "tick von Benutzer")
}

// Seit 0.24.1: „Irrelevant und löschen“ an einer weitergeleiteten Mail gilt der ganzen Mail.
func TestIrrelevantDeleteForwarded(t *testing.T) {
	w := newWorld(t, 10)
	w.must(mailboxObject, "fill", map[string]any{"id": "2000|FAUST"})
	r := w.must(messageObject, "irrelevantDelete", map[string]any{"id": w.msgID("Heizung fällt aus")})
	if !strings.Contains(fmt.Sprint(r["message"]), "ganze Mail") {
		t.Fatalf("Meldung: %v", r["message"])
	}
	if st := w.str("SELECT decision || '|' || delete_status FROM mail__seen WHERE subject = 'Fwd: Heizung'"); st != "IRRELEVANT|MARKED" {
		t.Fatalf("Gedächtnis: %s", st)
	}
	if n := w.count("SELECT COUNT(*) FROM mail__message WHERE subject IN ('Fwd: Heizung', 'Heizung fällt aus')"); n != 0 {
		t.Fatalf("noch in der Liste: %d", n)
	}
}
