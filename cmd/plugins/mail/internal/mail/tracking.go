package mail

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"maps"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/coremesh-labs/coremesh/pkg/sdk"
	"github.com/coremesh-labs/coremesh/pkg/sdk/crud"
)

// Empfangsbestätigung gesendeter Mails (seit 0.5.0) – über eine Ablage des Moduls Sichten
// (Ziel „Objektspeicher“ mit Worker, z. B. CFVUV; Dienste ExportTarget.trackPut/trackEvents):
//
//   - Beim Senden legt der Server k/<Kennung> an (kleines JSON mit den Texten der Seite,
//     Absender, Betreff); die Mail enthält den Link <Ablage>/c/<Kennung>.
//   - Der Worker zeigt dort eine Seite mit Knopf; erst der Klick (POST) bestätigt, Linkprüfer
//     der Mailprogramme lösen nichts aus. Ereignis e/<ms>-<Kennung>-confirm.
//   - Der Server holt e/… regelmäßig ab (Zeitgeber, „Aktualisieren“, „Bestätigungen abholen“).
//   - Lesebestätigung: Kopfzeile Disposition-Notification-To (ohne „Keine Lesebestätigung
//     anfordern“ am Postfach); das Programm des Empfängers fragt ihn bzw. ignoriert sie.

// defaultConfirmText: Vorgabe für den Bestätigungslink ({link}), am Postfach änderbar.
const defaultConfirmText = "Bitte bestätigen Sie kurz den Empfang: [Empfang bestätigen]({link})"

// defaultTrackMinutes: Abstand für das Abholen der Bestätigungen (am Postfach änderbar).
const defaultTrackMinutes = 15

// confirmPage: Texte der Bestätigungsseite im Worker (dort Vorgaben für alles Fehlende).
var confirmPage = map[string]string{
	"title":  "Empfangsbestätigung",
	"text":   "Mit einem Klick bestätigen Sie dem Absender, dass Sie diese Mail erhalten haben.",
	"button": "Empfang bestätigen",
	"done":   "Vielen Dank – der Empfang ist bestätigt.",
	"again":  "Der Empfang wurde bereits bestätigt – vielen Dank.",
}

var trackEventRe = regexp.MustCompile(`^e/(\d+)-([A-Za-z0-9_-]{16,64})-confirm$`)

func newTrackID() string {
	b := make([]byte, 18)
	_, _ = rand.Read(b)
	return base64.RawURLEncoding.EncodeToString(b) // 24 Zeichen
}

// trackArm: Kennung mit den Texten der Seite in die Ablage; liefert deren Adresse.
func (m *Module) trackArm(ctx context.Context, b *box, id, from, subject string, sent time.Time) (string, error) {
	info := maps.Clone(confirmPage)
	info["from"], info["subject"], info["sent"] = from, subject, germanTime(sent)
	content, _ := json.Marshal(info)
	resp, err := m.services.Call(ctx, "ExportTarget", "trackPut", map[string]any{"company_code": b.CC, "code": b.TrackTarget, "path": "k/" + id,
		"content": base64.StdEncoding.EncodeToString(content), "content_type": "application/json"})
	if err != nil {
		return "", err
	}
	var out struct {
		Public string `json:"public_url"`
	}
	_ = sdk.Decode(resp.Payload, &out)
	if out.Public == "" {
		return "", crud.Invalid("Ablage %s: „Adresse der Ablage“ fehlt (Worker-Adresse)", b.TrackTarget)
	}
	return out.Public, nil
}

// confirmText: Text des Bestätigungslinks mit {link}.
func confirmText(tmpl, pub, id string) string {
	if strings.TrimSpace(tmpl) == "" {
		tmpl = defaultConfirmText
	}
	return strings.ReplaceAll(tmpl, "{link}", pub+"c/"+id)
}

// trackPoll: Bestätigungen der Ablagen abholen und an die gesendeten Mails schreiben.
// Verdächtige Bestätigungen (Linkprüfer o. Ä., Feld suspect vom Worker) stehen als Vermerk an der
// Mail; eine spätere unverdächtige ersetzt sie. In den Vorgang kommen nur unverdächtige.
func (m *Module) trackPoll(ctx context.Context, boxes [][2]string) (confirmed, suspect int, errs []string) {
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
				Body string `json:"body"`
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
			var ev struct {
				Suspect string `json:"suspect"`
				Net     string `json:"net"`
			}
			_ = json.Unmarshal([]byte(it.Body), &ev)
			if ev.Suspect != "" {
				res, err := m.db.Exec(ctx, "UPDATE mail__outgoing SET confirmed_at = ?, confirm_note = ? WHERE company_code = ? AND track_id = ? AND confirmed_at IS NULL",
					at, cut("automatisch? ("+ev.Suspect+")", 200), b.CC, p[2])
				if err != nil {
					errs = append(errs, err.Error())
				} else if res.RowsAffected > 0 {
					suspect++
				}
				continue
			}
			res, err := m.db.Exec(ctx, "UPDATE mail__outgoing SET confirmed_at = ?, confirm_note = NULL WHERE company_code = ? AND track_id = ? AND (confirmed_at IS NULL OR confirm_note IS NOT NULL)", at, b.CC, p[2])
			if err != nil {
				errs = append(errs, err.Error())
				continue
			}
			if res.RowsAffected > 0 {
				confirmed++
				m.confirmEntry(ctx, b, p[2], at)
			}
		}
	}
	return confirmed, suspect, errs
}

// confirmEntry: Empfangsbestätigung im Verlauf des Vorgangs der Mail (falls zugeordnet) und
// im Versandprotokoll (DMS-Notiz, seit 0.7.0).
func (m *Module) confirmEntry(ctx context.Context, b *box, id, at string) {
	r, err := m.one(ctx, "SELECT COALESCE(process_id, ''), out_id, COALESCE(subject, ''), COALESCE(recipients, '') FROM mail__outgoing WHERE company_code = ? AND track_id = ?", b.CC, id)
	if err != nil || r == nil {
		return
	}
	m.syncProtocol(ctx, b.CC, crud.Str(r[1]))
	if crud.Str(r[0]) == "" || !m.available(ctx, "Process") {
		return
	}
	t, _ := time.Parse(time.RFC3339, at)
	text := fmt.Sprintf("Empfang bestätigt: E-Mail an %s\nBetreff: %s", crud.Str(r[3]), crud.Str(r[2]))
	if _, err := m.services.Call(ctx, "Process", "mailEntry", map[string]any{"company_code": b.CC, "object_id": crud.Str(r[0]), "kind": b.EntryKind,
		"text": text, "author": crud.Str(r[3]), "ref": "mailconfirm:" + crud.Str(r[1]), "event_at": eventAt(t)}); err != nil {
		m.log.Debug("Empfangsbestätigung im Vorgang", "process", crud.Str(r[0]), "error", err)
	}
}

// trackBoxes: Postfächer mit Ablage für Empfangsbestätigungen.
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
	c, s, errs := m.trackPoll(ctx, boxes)
	msg := fmt.Sprintf("%d Empfang bestätigt", c)
	// seit 0.7.0: Lesebestätigungen per Mail aus dem Eingang zuordnen
	mdn, err := m.scanMDN(ctx)
	if err != nil {
		errs = append(errs, err.Error())
	}
	if s > 0 {
		msg += fmt.Sprintf(", %d automatisch? (vermutlich Linkprüfer)", s)
	}
	if mdn > 0 {
		msg += fmt.Sprintf(", %d Lesebestätigung(en) per Mail zugeordnet", mdn)
	}
	if len(errs) > 0 {
		msg += " – " + strings.Join(errs, "; ")
	}
	return sdk.Response{Payload: map[string]any{"message": msg}}, nil
}

// receiptStatus: Spalte „Empfang“ im Postausgang.
func receiptStatus(rec crud.Record) string {
	if d, err := time.Parse(time.RFC3339, crud.Str(rec["confirmed_at"])); err == nil {
		if note := crud.Str(rec["confirm_note"]); note != "" {
			return "automatisch? " + germanTime(d)
		}
		return "bestätigt " + germanTime(d)
	}
	if crud.Str(rec["track_id"]) != "" {
		return "offen"
	}
	return ""
}

// trackPublic: Adresse des Workers der Ablage (für den Bestätigungslink beim Nachbauen).
func (m *Module) trackPublic(ctx context.Context, b *box) (string, error) {
	resp, err := m.services.Call(ctx, "ExportTarget", "get", map[string]any{"id": b.CC + "|" + b.TrackTarget})
	if err != nil {
		return "", err
	}
	var out struct {
		Public string `json:"public_url"`
	}
	_ = sdk.Decode(resp.Payload, &out)
	if out.Public == "" {
		return "", crud.Invalid("Ablage %s: „Adresse der Ablage“ fehlt (Worker-Adresse)", b.TrackTarget)
	}
	if !strings.HasSuffix(out.Public, "/") {
		out.Public += "/"
	}
	return out.Public, nil
}
