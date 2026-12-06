package mail

import (
	"context"
	"encoding/base64"
	"fmt"
	"html"
	"strings"
	"time"

	"github.com/coremesh-labs/coremesh/pkg/sdk"
	"github.com/coremesh-labs/coremesh/pkg/sdk/crud"
	"github.com/coremesh-labs/coremesh/pkg/sdk/metamodel"

	"github.com/coremesh-labs/coremesh-erp/pkg/mailbox"
)

// Ansicht einer Mail im Postausgang, wie sie beim Empfänger ankommt:
//
//   - im Editor (PreviewAction) mit den Eingaben,
//   - in der Detailansicht und mit „Ansehen“ in der Liste (ContentAction, seit 0.15.0) –
//     Entwürfe aus dem gespeicherten Stand, gesendete Mails aus der gesendeten Nachricht.
//
// Der Bestätigungslink ist in der Ansicht nie echt: Ein Klick darf den Empfang nicht bestätigen.

// previewLinkBase, previewLinkID: Platzhalter für den Bestätigungslink.
const (
	previewLinkBase = "https://vorschau.invalid/"
	previewLinkID   = "vorschau"
)

// previewHead: eine Zeile im Kopf der Ansicht.
type previewHead struct{ Label, Value string }

// previewPage setzt Hinweise und Kopf vor den Text der Mail.
func previewPage(doc string, warnings []string, head []previewHead) string {
	var b strings.Builder
	for _, w := range warnings {
		b.WriteString(`<p style="background:#fff3cd;border:1px solid #e0c36c;padding:.4em .6em;font-family:Arial,sans-serif;font-size:13px">` + html.EscapeString(w) + `</p>`)
	}
	if len(head) > 0 {
		b.WriteString(`<table style="font-family:Arial,Helvetica,sans-serif;font-size:13px;border-bottom:1px solid #ddd;margin-bottom:12px;padding-bottom:8px;width:100%">`)
	}
	for _, h := range head {
		if strings.TrimSpace(h.Value) != "" {
			b.WriteString(`<tr><td style="color:#666;padding:2px 12px 2px 0;vertical-align:top">` + h.Label + `</td><td>` + html.EscapeString(h.Value) + `</td></tr>`)
		}
	}
	if len(head) > 0 {
		b.WriteString(`</table>`)
	}
	i := 0
	if p := strings.Index(doc, "<body"); p >= 0 {
		i = p + strings.Index(doc[p:], ">") + 1
	}
	return doc[:i] + b.String() + doc[i:]
}

func errText(err error) string { return strings.TrimPrefix(err.Error(), "invalid argument: ") }

// previewOutgoing: Ansicht aus Entwurf und Postfach; was beim Senden fehlt, steht als Hinweis oben.
func (m *Module) previewOutgoing(ctx context.Context, o *outRow, sent string) string {
	var warnings []string
	from, replyTo, sig := "", "", ""
	body := withQR(o.Body, o.QR)
	if o.CC != "" && o.Mailbox != "" {
		if b, err := m.loadBox(ctx, o.CC, o.Mailbox, false); err != nil {
			warnings = append(warnings, errText(err))
		} else {
			from = mailbox.Address{Name: b.SenderName, Email: strings.ToLower(firstNonEmpty(b.SenderEmail, b.Account.User))}.String()
			replyTo, sig = b.ReplyTo, b.Signature
			if b.TrackTarget != "" && !b.NoConfirmLink { // wie composeOutgoing
				body = strings.TrimRight(body, "\n") + "\n\n" + confirmText(b.ConfirmText, previewLinkBase, previewLinkID)
			}
		}
	}
	text, err := m.resolveRefs(ctx, withSignature(body, sig), o.Partner)
	if err != nil {
		warnings = append(warnings, errText(err))
	}
	doc, _, err := qrHTML(composeHTML(text), o.QR, false)
	if err != nil {
		warnings = append(warnings, errText(err))
		doc = composeHTML(text)
	}
	var att []string // seit 0.19.0: Anhänge aus dem DMS
	for _, id := range o.Attach {
		att = append(att, m.docLabel(ctx, id))
	}
	return previewPage(doc, warnings, []previewHead{{"Von", from}, {"An", o.To}, {"Kopie", o.Cc}, {"Blindkopie", o.Bcc}, {"Antwort an", replyTo},
		{"Gesendet", sent}, {"Betreff", o.Subject}, {"Anhänge", strings.Join(att, "; ")}})
}

// outgoingPreviewAction (metamodel.PreviewAction): Vorschau im Editor mit den Eingaben.
func (m *Module) outgoingPreviewAction(ctx context.Context, req sdk.Request) (sdk.Response, error) {
	var in struct {
		Values map[string]string `json:"values"`
	}
	if err := sdk.Decode(req.Payload, &in); err != nil {
		return sdk.Response{}, err
	}
	v := in.Values
	o := &outRow{CC: v["company_code"], ID: v["out_id"], Mailbox: v["mailbox"], Partner: v["partner_id"], To: v["recipients"], Cc: v["cc"], Bcc: v["bcc"],
		Subject: v["subject"], Body: v["body"]}
	if o.CC == "" && o.ID != "" { // Bearbeiten: Schlüssel nicht im Formular
		if r, _ := m.one(ctx, "SELECT company_code FROM mail__outgoing WHERE out_id = ?", o.ID); r != nil {
			o.CC = crud.Str(r[0])
		}
	}
	if o.ID != "" { // seit 0.9.0: QR-Codes des gespeicherten Entwurfs
		if r, _ := m.one(ctx, "SELECT COALESCE(qr_codes, ''), COALESCE(attachments, '') FROM mail__outgoing WHERE out_id = ?", o.ID); r != nil {
			o.QR = parseQR(crud.Str(r[0]))
			o.Attach = attachIDs(crud.Str(r[1])) // seit 0.19.0
		}
	}
	return sdk.Response{Payload: map[string]any{"html": m.previewOutgoing(ctx, o, "")}}, nil
}

// outgoingContentAction (metamodel.ContentAction): Ansicht der gespeicherten Mail.
func (m *Module) outgoingContentAction(ctx context.Context, req sdk.Request) (sdk.Response, error) {
	var in recordInput
	if err := sdk.Decode(req.Payload, &in); err != nil {
		return sdk.Response{}, err
	}
	o, err := m.loadOutgoing(ctx, in.ID)
	if err != nil {
		return sdk.Response{}, err
	}
	if ok, err := sdk.CheckAccess(ctx, mailboxObject, "read", o.CC); err != nil || !ok {
		return sdk.Response{}, fmt.Errorf("%w: Postausgang im Buchungskreis %s", sdk.ErrPermissionDenied, o.CC)
	}
	doc := ""
	if o.Status == outSent {
		if doc, err = m.sentPage(ctx, o); err != nil {
			return sdk.Response{}, err
		}
	} else {
		doc = m.previewOutgoing(ctx, o, "")
	}
	return sdk.Response{Payload: metamodel.Content{Content: base64.StdEncoding.EncodeToString([]byte(doc)), ContentType: "text/html", FileName: o.ID + ".html", Page: true}}, nil
}

// sentPage: gesendete Mail aus der aufbewahrten Nachricht (seit 0.7.0); ältere werden mit
// den heutigen Einstellungen des Postfachs nachgebaut – mit Hinweis.
func (m *Module) sentPage(ctx context.Context, o *outRow) (string, error) {
	r, err := m.one(ctx, "SELECT COALESCE(raw_gz, ''), COALESCE(sent_at, ''), COALESCE(track_id, '') FROM mail__outgoing WHERE company_code = ? AND out_id = ?", o.CC, o.ID)
	if err != nil {
		return "", err
	}
	if r == nil {
		return "", crud.Invalid("Mail %s gibt es im Postausgang nicht", o.ID)
	}
	sent := ""
	if d, err := time.Parse(time.RFC3339, crud.Str(r[1])); err == nil {
		sent = germanTime(d)
	}
	if gz := crud.Str(r[0]); gz != "" {
		raw, err := gunzipB64(gz)
		if err != nil {
			return "", err
		}
		pm, err := mailbox.Parse(raw, mailbox.Options{})
		if err != nil {
			return "", err
		}
		if doc := mailbox.HTMLView(raw); doc != "" {
			if id := crud.Str(r[2]); id != "" {
				doc = strings.ReplaceAll(doc, id, previewLinkID)
			}
			return previewPage(doc, nil, []previewHead{{"Von", pm.From.String()}, {"An", joinAddresses(pm.To)}, {"Kopie", joinAddresses(pm.Cc)}, {"Blindkopie", o.Bcc},
				{"Gesendet", sent}, {"Betreff", pm.Subject}}), nil
		}
	}
	return previewPage(m.previewOutgoing(ctx, o, sent), []string{"Die gesendete Fassung ist nicht aufbewahrt – nachgebaut mit den heutigen Einstellungen des Postfachs."}, nil), nil
}
