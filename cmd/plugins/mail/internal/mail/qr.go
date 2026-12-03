package mail

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"html"
	"slices"
	"strings"

	"github.com/coremesh-labs/coremesh-erp/pkg/mailbox"
	"github.com/coremesh-labs/coremesh-erp/pkg/reportapi"
	"github.com/coremesh-labs/coremesh/pkg/sdk"
	"github.com/coremesh-labs/coremesh/pkg/sdk/crud"
	"github.com/coremesh-labs/coremesh/pkg/sdk/qrcode"
)

// QR-Codes in der Mail (seit 0.9.0): Andere Module (z. B. die Einladung der Sichten)
// geben beim Anlegen über MailOutgoing.compose Texte mit, die als QR-Code unter dem
// Text stehen – im HTML als eingebettetes Bild (cid, multipart/related), im Klartext
// als Beschriftung und Text. Gespeichert als JSON in mail__outgoing.qr_codes.

type qrItem struct {
	Text    string `json:"text"`
	Caption string `json:"caption,omitempty"`
}

func parseQR(s string) []qrItem {
	var l []qrItem
	if strings.TrimSpace(s) == "" || json.Unmarshal([]byte(s), &l) != nil {
		return nil
	}
	var out []qrItem
	for _, q := range l {
		if q.Text = strings.TrimSpace(q.Text); q.Text != "" {
			out = append(out, q)
		}
	}
	return out
}

func qrMarker(i int) string { return fmt.Sprintf("CMQRMARK%dX", i+1) }

// withQR: Platzhalter für die QR-Codes ans Ende des Texts (vor Bestätigungslink und Signatur).
func withQR(body string, qrs []qrItem) string {
	if len(qrs) == 0 {
		return body
	}
	body = strings.TrimRight(body, "\n")
	for i := range qrs {
		body += "\n\n" + qrMarker(i)
	}
	return body
}

// qrText: Platzhalter im Klartext → Beschriftung und Text.
func qrText(text string, qrs []qrItem) string {
	for i, q := range qrs {
		t := q.Text
		if q.Caption != "" {
			t = q.Caption + ":\n" + q.Text
		}
		text = strings.Replace(text, qrMarker(i), t, 1)
	}
	return text
}

// qrHTML: Platzhalter im HTML → Bild; inline = true: cid-Verweise und Teile für die Mail,
// sonst data:-Adressen (Vorschau im Editor).
func qrHTML(doc string, qrs []qrItem, inline bool) (string, []mailbox.File, error) {
	var files []mailbox.File
	for i, q := range qrs {
		c, err := qrcode.Encode(q.Text, qrcode.M)
		if err != nil {
			return "", nil, fmt.Errorf("QR-Code %d: %v", i+1, err)
		}
		png, err := c.PNG(6, 4)
		if err != nil {
			return "", nil, err
		}
		src := "data:image/png;base64," + base64.StdEncoding.EncodeToString(png)
		if inline {
			cid := fmt.Sprintf("qr%d@coremesh", i+1)
			files = append(files, mailbox.File{Name: fmt.Sprintf("QR-Code-%d.png", i+1), ContentType: "image/png", Data: png, ContentID: cid})
			src = "cid:" + cid
		}
		img := `<img src="` + src + `" alt="QR-Code" width="180" height="180" style="display:block;width:180px;height:180px">`
		if q.Caption != "" {
			img = `<span style="display:block;font-size:13px;color:#444;margin-bottom:4px">` + html.EscapeString(q.Caption) + `</span>` + img
		}
		m := qrMarker(i)
		if strings.Contains(doc, "<p>"+m+"</p>") {
			doc = strings.Replace(doc, "<p>"+m+"</p>", `<div style="margin:16px 0">`+img+`</div>`, 1)
		} else {
			doc = strings.Replace(doc, m, img, 1)
		}
	}
	return doc, files, nil
}

// composeAction: MailOutgoing.compose (seit 0.9.0) – Mail für ein anderes Modul anlegen
// und wahlweise gleich senden:
//
//	{company_code, mailbox (leer = erstes Postfach mit Versand), partner_id, recipients (leer =
//	 Mailadresse des Partners), subject, body (Markdown, Verweise wie {{ANREDE}}), process_id,
//	 contract_id, qr: [{text, caption}], origin: {object, data}, send} → {id, out_id, status, message}
func (m *Module) composeAction(ctx context.Context, req sdk.Request) (sdk.Response, error) {
	var in struct {
		CC         string   `json:"company_code"`
		Mailbox    string   `json:"mailbox"`
		Partner    string   `json:"partner_id"`
		Partners   any      `json:"partner_ids"` // seit 0.13.0: mehrere Geschäftspartner (Liste oder Komma)
		Bcc        bool     `json:"bcc"`         // seit 0.13.0: Empfänger als Blindkopie, „An“ = eigenes Postfach
		Recipients string   `json:"recipients"`
		Subject    string   `json:"subject"`
		Body       string   `json:"body"`
		Process    string   `json:"process_id"`
		Contract   string   `json:"contract_id"`
		QR         []qrItem `json:"qr"`
		Origin     *origin  `json:"origin"` // seit 0.18.0: Rückmeldung beim Senden bzw. Verwerfen
		Send       bool     `json:"send"`
	}
	if err := sdk.Decode(req.Payload, &in); err != nil {
		return sdk.Response{}, err
	}
	cc := strings.TrimSpace(in.CC)
	if cc == "" {
		return sdk.Response{}, crud.Invalid("Buchungskreis fehlt")
	}
	if err := requireWrite(ctx, outgoingObject, "create", cc); err != nil {
		return sdk.Response{}, err
	}
	box := strings.ToUpper(strings.TrimSpace(in.Mailbox))
	if box == "" {
		r, err := m.one(ctx, "SELECT code FROM mail__mailbox WHERE company_code = ? AND is_active = ? AND smtp_host IS NOT NULL ORDER BY sort_order, code", cc, true)
		if err != nil {
			return sdk.Response{}, err
		}
		if r == nil {
			return sdk.Response{}, crud.Invalid("Kein Postfach mit Versand im Buchungskreis %s", cc)
		}
		box = crud.Str(r[0])
	}
	partners := splitList(in.Partners)
	if p := strings.TrimSpace(in.Partner); p != "" && !slices.Contains(partners, p) {
		partners = append([]string{p}, partners...)
	}
	// Adressen der Partner und die eingegebenen Adressen
	var addrs, missing []string
	for _, p := range partners {
		email := m.partnerEmail(ctx, p)
		name := reportapi.DisplayName(ctx, m.services, p)
		if email == "" {
			missing = append(missing, firstNonEmpty(name, p))
			continue
		}
		a := email
		if name != "" {
			a = mailbox.Address{Name: name, Email: email}.String()
		}
		if !slices.Contains(addrs, a) {
			addrs = append(addrs, a)
		}
	}
	// seit 0.13.1: bei mehreren Empfängern ohne die Partner ohne Adresse (stehen in missing)
	if len(missing) > 0 && (len(addrs) == 0 || len(partners) == 1) {
		return sdk.Response{}, crud.Invalid("Keine Mailadresse bei %s – am Geschäftspartner fehlt die Kommunikation der Kategorie E-Mail", strings.Join(missing, ", "))
	}
	if t := strings.TrimSpace(in.Recipients); t != "" {
		addrs = append(addrs, t)
	}
	if len(addrs) == 0 {
		return sdk.Response{}, crud.Invalid("Empfänger fehlt – Geschäftspartner oder Adresse angeben")
	}
	to, bcc := strings.Join(addrs, ", "), ""
	if in.Bcc {
		// Blindkopie: jeder sieht nur sich; „An“ ist das eigene Postfach
		r, err := m.one(ctx, "SELECT COALESCE(sender_email, ''), COALESCE(user_name, ''), COALESCE(sender_name, '') FROM mail__mailbox WHERE company_code = ? AND code = ?", cc, box)
		if err != nil {
			return sdk.Response{}, err
		}
		if r == nil {
			return sdk.Response{}, crud.Invalid("Postfach %s gibt es nicht", box)
		}
		own := strings.ToLower(firstNonEmpty(crud.Str(r[0]), crud.Str(r[1])))
		if !strings.Contains(own, "@") {
			return sdk.Response{}, crud.Invalid("Blindkopie: am Postfach %s fehlt die eigene Mailadresse (Absender bzw. Benutzer)", box)
		}
		to, bcc = mailbox.Address{Name: crud.Str(r[2]), Email: own}.String(), strings.Join(addrs, ", ")
	}
	partner := ""
	if len(partners) == 1 {
		partner = partners[0] // Verweise wie {{ANREDE}} und Ablage nach der Rolle nur bei einem Empfänger
	}
	data := map[string]any{"company_code": cc, "mailbox": box, "partner_id": nilIfEmpty(partner), "recipients": to, "bcc": nilIfEmpty(bcc), "subject": in.Subject, "body": in.Body,
		"process_id": nilIfEmpty(in.Process), "contract_id": nilIfEmpty(in.Contract)}
	resp, err := m.set.Entity(outgoingObject).Create(ctx, map[string]any{"data": data})
	if err != nil {
		return sdk.Response{}, err
	}
	var rec struct {
		OutID string `json:"out_id"`
	}
	if err := sdk.Decode(resp.Payload, &rec); err != nil {
		return sdk.Response{}, err
	}
	var qrs []qrItem
	for _, q := range in.QR {
		if q.Text = strings.TrimSpace(q.Text); q.Text != "" {
			qrs = append(qrs, q)
		}
	}
	if len(qrs) > 0 {
		b, _ := json.Marshal(qrs)
		if _, err := m.db.Exec(ctx, "UPDATE mail__outgoing SET qr_codes = ? WHERE company_code = ? AND out_id = ?", string(b), cc, rec.OutID); err != nil {
			return sdk.Response{}, err
		}
	}
	if in.Origin != nil && in.Origin.Object != "" {
		b, _ := json.Marshal(in.Origin.Data)
		if _, err := m.db.Exec(ctx, "UPDATE mail__outgoing SET origin_object = ?, origin_data = ? WHERE company_code = ? AND out_id = ?", in.Origin.Object, string(b), cc, rec.OutID); err != nil {
			return sdk.Response{}, err
		}
	}
	id := cc + "|" + rec.OutID
	out := map[string]any{"id": id, "out_id": rec.OutID, "status": outDraft, "message": "Entwurf " + rec.OutID + " im Postausgang"}
	if len(missing) > 0 {
		out["missing"] = missing
		out["message"] = fmt.Sprintf("%s – ohne Mailadresse, nicht dabei: %s", out["message"], strings.Join(missing, ", "))
	}
	if in.Send {
		r, err := m.sendAction(ctx, sdk.Request{Payload: map[string]any{"id": id}})
		if err != nil {
			out["message"] = fmt.Sprintf("Entwurf %s im Postausgang, nicht gesendet: %v", rec.OutID, err)
			return sdk.Response{Payload: out}, nil
		}
		var sr struct {
			Message string `json:"message"`
		}
		_ = sdk.Decode(r.Payload, &sr)
		st, _ := m.one(ctx, "SELECT status FROM mail__outgoing WHERE company_code = ? AND out_id = ?", cc, rec.OutID)
		if st != nil {
			out["status"] = crud.Str(st[0])
		}
		out["message"] = rec.OutID + ": " + sr.Message
	}
	return sdk.Response{Payload: out}, nil
}

// splitList: Werte als Liste oder Text mit Komma (seit 0.13.0).
func splitList(v any) []string {
	var parts []string
	switch x := v.(type) {
	case []any:
		for _, e := range x {
			parts = append(parts, crud.Str(e))
		}
	case []string:
		parts = x
	case string:
		parts = strings.Split(x, ",")
	}
	var out []string
	for _, p := range parts {
		if p = strings.TrimSpace(p); p != "" && !slices.Contains(out, p) {
			out = append(out, p)
		}
	}
	return out
}
