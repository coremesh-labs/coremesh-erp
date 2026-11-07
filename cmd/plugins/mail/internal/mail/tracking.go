package mail

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	_ "embed"
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/coremesh-labs/coremesh/pkg/sdk"
	"github.com/coremesh-labs/coremesh/pkg/sdk/crud"
)

// Nachverfolgung gesendeter Mails (seit 0.5.0) – über eine Ablage des Moduls Sichten
// (Ziel „Objektspeicher“ mit Worker, z. B. CFVUV; Dienste ExportTarget.trackPut/trackEvents):
//
//   - Signaturbild: Die HTML-Fassung lädt <Ablage>/t/<Kennung>.png; der Worker liefert das
//     Signaturbild des Postfachs (bzw. ein unsichtbares Pixel) und vermerkt „geöffnet“.
//     Viele Programme laden Bilder erst auf Wunsch, Apple Mail lädt sie vorab – ein Hinweis,
//     kein Beweis.
//   - Empfangsbestätigung: Link auf <Ablage>/app/receipt.html?id=<Kennung>; der Empfänger
//     bestätigt mit einem Klick (POST, Linkprüfer lösen nichts aus).
//   - Lesebestätigung: Kopfzeile Disposition-Notification-To (ohne „Keine Lesebestätigung
//     anfordern“ am Postfach); das Programm des Empfängers fragt ihn bzw. ignoriert sie.
//
// Der Server legt beim Senden k/<Kennung> an (nur damit nimmt der Worker Ereignisse an) und
// holt e/… regelmäßig ab (Zeitgeber, „Aktualisieren“, „Bestätigungen abholen“).

// defaultConfirmText: Vorgabe für den Bestätigungslink ({link}), am Postfach änderbar.
const defaultConfirmText = "Bitte bestätigen Sie kurz den Empfang: [Empfang bestätigen]({link})"

// defaultTrackMinutes: Abstand für das Abholen der Ereignisse (am Postfach änderbar).
const defaultTrackMinutes = 15

//go:embed receipt.html
var receiptPage []byte

var trackEventRe = regexp.MustCompile(`^e/(\d+)-([A-Za-z0-9_-]{16,64})-(open|confirm)$`)

func newTrackID() string {
	b := make([]byte, 18)
	_, _ = rand.Read(b)
	return base64.RawURLEncoding.EncodeToString(b) // 24 Zeichen
}

// trackArm: Kennung, Signaturbild und Bestätigungsseite in die Ablage; liefert deren Adresse.
func (m *Module) trackArm(ctx context.Context, b *box, id string) (string, error) {
	put := func(path string, content []byte, ct string) (string, error) {
		resp, err := m.services.Call(ctx, "ExportTarget", "trackPut", map[string]any{"company_code": b.CC, "code": b.TrackTarget, "path": path,
			"content": base64.StdEncoding.EncodeToString(content), "content_type": ct})
		if err != nil {
			return "", err
		}
		var out struct {
			Public string `json:"public_url"`
		}
		_ = sdk.Decode(resp.Payload, &out)
		return out.Public, nil
	}
	img := ""
	if b.SigImage != "" {
		data, err := base64.StdEncoding.DecodeString(b.SigImage)
		if err == nil && len(data) > 0 {
			sum := sha256.Sum256(data)
			img = "s/" + hex.EncodeToString(sum[:]) + "." + imageExt(b.SigImageType)
			if _, err := put(img, data, b.SigImageType); err != nil {
				return "", err
			}
		}
	}
	if _, err := put("app/receipt.html", receiptPage, "text/html; charset=utf-8"); err != nil {
		return "", err
	}
	pub, err := put("k/"+id, []byte(`{"img":"`+img+`"}`), "application/json")
	if err != nil {
		return "", err
	}
	if pub == "" {
		return "", crud.Invalid("Ablage %s: „Adresse der Ablage“ fehlt (Worker-Adresse)", b.TrackTarget)
	}
	return pub, nil
}

func imageExt(ct string) string {
	switch {
	case strings.Contains(ct, "jpeg"), strings.Contains(ct, "jpg"):
		return "jpg"
	case strings.Contains(ct, "gif"):
		return "gif"
	}
	return "png"
}

// trackHTML: Signaturbild ans Ende der HTML-Fassung.
func trackHTML(doc, pub, id string) string {
	img := `<p style="margin-top:12px"><img src="` + pub + "t/" + id + `.png" alt="" style="max-width:480px;height:auto;border:0"></p>`
	if i := strings.LastIndex(doc, "</body>"); i >= 0 {
		return doc[:i] + img + doc[i:]
	}
	return doc + img
}

// confirmText: Text des Bestätigungslinks mit {link}.
func confirmText(tmpl, pub, id string) string {
	if strings.TrimSpace(tmpl) == "" {
		tmpl = defaultConfirmText
	}
	return strings.ReplaceAll(tmpl, "{link}", pub+"app/receipt.html?id="+id)
}

// trackPoll: Ereignisse der Ablagen abholen und an die gesendeten Mails schreiben.
func (m *Module) trackPoll(ctx context.Context, boxes [][2]string) (opened, confirmed int, errs []string) {
	seen := map[string]bool{}
	for _, bx := range boxes {
		b, err := m.loadBox(ctx, bx[0], bx[1], false)
		if err != nil || b.TrackTarget == "" || seen[b.CC+"|"+b.TrackTarget] {
			continue
		}
		seen[b.CC+"|"+b.TrackTarget] = true
		resp, err := m.services.Call(ctx, "ExportTarget", "trackEvents", map[string]any{"company_code": b.CC, "code": b.TrackTarget})
		if err != nil {
			errs = append(errs, b.TrackTarget+": "+err.Error())
			continue
		}
		var out struct {
			Items []struct {
				Path string `json:"path"`
			} `json:"items"`
		}
		if err := sdk.Decode(resp.Payload, &out); err != nil {
			errs = append(errs, err.Error())
			continue
		}
		for _, it := range out.Items {
			p := trackEventRe.FindStringSubmatch(it.Path)
			if p == nil {
				continue
			}
			ms, _ := strconv.ParseInt(p[1], 10, 64)
			at := time.UnixMilli(ms).UTC().Format(time.RFC3339)
			var q string
			if p[3] == "open" {
				q = "UPDATE mail__outgoing SET opened_at = COALESCE(opened_at, ?), open_count = COALESCE(open_count, 0) + 1 WHERE company_code = ? AND track_id = ?"
			} else {
				q = "UPDATE mail__outgoing SET confirmed_at = COALESCE(confirmed_at, ?) WHERE company_code = ? AND track_id = ?"
			}
			res, err := m.db.Exec(ctx, q, at, b.CC, p[2])
			if err != nil {
				errs = append(errs, err.Error())
				continue
			}
			if res.RowsAffected > 0 {
				if p[3] == "open" {
					opened++
				} else {
					confirmed++
					m.confirmEntry(ctx, b, p[2], at)
				}
			}
		}
	}
	return opened, confirmed, errs
}

// confirmEntry: Empfangsbestätigung im Verlauf des Vorgangs der Mail (falls zugeordnet).
func (m *Module) confirmEntry(ctx context.Context, b *box, id, at string) {
	r, err := m.one(ctx, "SELECT COALESCE(process_id, ''), out_id, COALESCE(subject, ''), COALESCE(recipients, '') FROM mail__outgoing WHERE company_code = ? AND track_id = ?", b.CC, id)
	if err != nil || r == nil || crud.Str(r[0]) == "" || !m.available(ctx, "Process") {
		return
	}
	t, _ := time.Parse(time.RFC3339, at)
	text := fmt.Sprintf("Empfang bestätigt: E-Mail an %s\nBetreff: %s", crud.Str(r[3]), crud.Str(r[2]))
	if _, err := m.services.Call(ctx, "Process", "mailEntry", map[string]any{"company_code": b.CC, "object_id": crud.Str(r[0]), "kind": b.EntryKind,
		"text": text, "author": crud.Str(r[3]), "ref": "mailconfirm:" + crud.Str(r[1]), "event_at": eventAt(t)}); err != nil {
		m.log.Debug("Empfangsbestätigung im Vorgang", "process", crud.Str(r[0]), "error", err)
	}
}

// trackBoxes: Postfächer mit Nachverfolgung.
func (m *Module) trackBoxes(ctx context.Context) [][2]string {
	res, err := m.db.Query(ctx, "SELECT company_code, code FROM mail__mailbox WHERE is_active = ? AND track_target IS NOT NULL AND track_target <> ''", true)
	if err != nil {
		return nil
	}
	var out [][2]string
	for _, r := range res.Rows {
		out = append(out, [2]string{crud.Str(r[0]), crud.Str(r[1])})
	}
	return out
}

// trackPollAction: „Bestätigungen abholen“ am Postausgang.
func (m *Module) trackPollAction(ctx context.Context, _ sdk.Request) (sdk.Response, error) {
	boxes, err := m.boxesFor(ctx, outgoingObject, "send")
	if err != nil {
		return sdk.Response{}, err
	}
	o, c, errs := m.trackPoll(ctx, boxes)
	msg := fmt.Sprintf("%d Mail(s) geöffnet, %d Empfang bestätigt", o, c)
	if len(errs) > 0 {
		msg += " – " + strings.Join(errs, "; ")
	}
	return sdk.Response{Payload: map[string]any{"message": msg}}, nil
}

// sigImageAction: Signaturbild hochladen (PNG, JPG, GIF bis 200 KB) bzw. entfernen.
func (m *Module) sigImageAction(ctx context.Context, req sdk.Request) (sdk.Response, error) {
	var in struct {
		ID   string         `json:"id"`
		Data map[string]any `json:"data"`
	}
	if err := sdk.Decode(req.Payload, &in); err != nil {
		return sdk.Response{}, err
	}
	cc, code, err := splitKey(in.ID, "Postfach")
	if err != nil {
		return sdk.Response{}, err
	}
	if err := requireWrite(ctx, mailboxObject, "update", cc); err != nil {
		return sdk.Response{}, err
	}
	content := crud.Str(in.Data["sig_file"])
	if content == "" {
		if _, err := m.db.Exec(ctx, "UPDATE mail__mailbox SET sig_image = NULL, sig_image_type = NULL WHERE company_code = ? AND code = ?", cc, code); err != nil {
			return sdk.Response{}, err
		}
		return sdk.Response{Payload: map[string]any{"message": "Signaturbild entfernt – die Mails tragen ein unsichtbares Pixel"}}, nil
	}
	data, err := base64.StdEncoding.DecodeString(content)
	if err != nil || len(data) == 0 {
		return sdk.Response{}, crud.Invalid("Bild nicht lesbar")
	}
	if len(data) > 200*1024 {
		return sdk.Response{}, crud.Invalid("Bild zu groß (%d KB, höchstens 200 KB)", len(data)/1024)
	}
	ct := imageType(data)
	if ct == "" {
		return sdk.Response{}, crud.Invalid("Nur PNG, JPG oder GIF")
	}
	if _, err := m.db.Exec(ctx, "UPDATE mail__mailbox SET sig_image = ?, sig_image_type = ? WHERE company_code = ? AND code = ?", content, ct, cc, code); err != nil {
		return sdk.Response{}, err
	}
	return sdk.Response{Payload: map[string]any{"message": fmt.Sprintf("Signaturbild gespeichert (%s, %d KB)", ct, (len(data)+1023)/1024)}}, nil
}

func imageType(b []byte) string {
	switch {
	case len(b) > 8 && string(b[:8]) == "\x89PNG\r\n\x1a\n":
		return "image/png"
	case len(b) > 3 && b[0] == 0xff && b[1] == 0xd8 && b[2] == 0xff:
		return "image/jpeg"
	case len(b) > 6 && (string(b[:6]) == "GIF87a" || string(b[:6]) == "GIF89a"):
		return "image/gif"
	}
	return ""
}

// receiptStatus: Spalte „Empfang“ im Postausgang.
func receiptStatus(rec crud.Record) string {
	if d, err := time.Parse(time.RFC3339, crud.Str(rec["confirmed_at"])); err == nil {
		return "bestätigt " + germanTime(d)
	}
	if n := toInt(rec["open_count"]); n > 0 {
		return fmt.Sprintf("geöffnet (%d×)", n)
	}
	if crud.Str(rec["track_id"]) != "" {
		return "offen"
	}
	return ""
}
