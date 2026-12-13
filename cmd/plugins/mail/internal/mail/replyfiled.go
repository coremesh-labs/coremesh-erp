package mail

import (
	"context"
	"encoding/base64"
	"fmt"
	"strings"
	"time"

	"github.com/coremesh-labs/coremesh-erp/pkg/mailbox"
	"github.com/coremesh-labs/coremesh/pkg/sdk"
	"github.com/coremesh-labs/coremesh/pkg/sdk/crud"
	"github.com/coremesh-labs/coremesh/pkg/sdk/metamodel"
)

// Antworten auf eine abgelegte Mail (seit 0.22.0): Nach dem Ablegen steht die Mail nicht
// mehr im Posteingang. MailOutgoing.replyFiled nimmt die Kennung aus dem Verlauf des
// Vorgangs (mail:<seen>:<Pfad> bzw. mailout:<PA-…>), liest das Original (Posteingang,
// Postausgang oder DMS) und legt den Entwurf der Antwort an.

func replySubject(s string) string {
	if l := strings.ToLower(s); strings.HasPrefix(l, "re:") || strings.HasPrefix(l, "aw:") {
		return s
	}
	return "Re: " + s
}

// replyQuote: Text der beantworteten Mail als Zitat unter der Antwort.
func replyQuote(date time.Time, who, body string) string {
	var q strings.Builder
	q.WriteString("\n\n")
	if !date.IsZero() {
		q.WriteString("Am " + germanTime(date) + " schrieb " + who + ":\n\n")
	} else {
		q.WriteString(who + " schrieb:\n\n")
	}
	for _, l := range strings.Split(cut(body, entryTextMax), "\n") {
		q.WriteString("> " + strings.TrimRight(l, " ") + "  \n")
	}
	return strings.TrimRight(q.String(), " \n")
}

func (m *Module) replyFiledAction(ctx context.Context, req sdk.Request) (sdk.Response, error) {
	var in struct {
		CC      string `json:"company_code"`
		Ref     string `json:"ref"`
		EventAt string `json:"event_at"` // Datum der Mail – wählt bei weitergeleiteten Mails die richtige
		Process string `json:"process_id"`
	}
	if err := sdk.Decode(req.Payload, &in); err != nil {
		return sdk.Response{}, err
	}
	cc := strings.TrimSpace(in.CC)
	if cc == "" {
		return sdk.Response{}, crud.Invalid("Buchungskreis fehlt")
	}
	if ok, err := sdk.CheckAccess(ctx, mailboxObject, "read", cc); err != nil || !ok {
		return sdk.Response{}, fmt.Errorf("%w: Posteingang im Buchungskreis %s", sdk.ErrPermissionDenied, cc)
	}
	if err := requireWrite(ctx, outgoingObject, "create", cc); err != nil {
		return sdk.Response{}, err
	}
	o := &outRow{CC: cc, Process: strings.TrimPrefix(strings.TrimSpace(in.Process), cc+"|")}
	var pm *mailbox.Mail
	var err error
	if id, ok := strings.CutPrefix(in.Ref, "mailout:"); ok {
		pm, err = m.filedOutgoing(ctx, o, id)
	} else if ref, ok := strings.CutPrefix(in.Ref, "mail:"); ok {
		seen, path, _ := strings.Cut(ref, ":")
		at, _ := time.Parse(time.RFC3339, strings.TrimSpace(in.EventAt))
		pm, err = m.filedMail(ctx, o, seen, path, at)
	} else {
		err = crud.Invalid("Zu diesem Eintrag gehört keine Mail")
	}
	if err != nil {
		return sdk.Response{}, err
	}
	b, err := m.loadBox(ctx, cc, o.Mailbox, false)
	if err != nil {
		return sdk.Response{}, err
	}
	// eigene Mail: noch einmal an die Empfänger, sonst an den Absender
	own := func(a mailbox.Address) bool {
		return a.Email != "" && (strings.EqualFold(a.Email, b.Account.User) || strings.EqualFold(a.Email, b.SenderEmail))
	}
	to := []mailbox.Address{pm.From}
	if own(pm.From) {
		to = pm.To
	}
	if len(to) == 0 || to[0].Email == "" {
		return sdk.Response{}, crud.Invalid("Die Mail nennt keine Adresse für die Antwort")
	}
	o.To, o.Subject = joinAddresses(to), replySubject(pm.Subject)
	if o.Partner == "" {
		o.Partner = m.partnerIndex(ctx)[strings.ToLower(to[0].Email)]
	}
	o.InReplyTo = pm.MessageID
	o.Refs = strings.TrimSpace(strings.Join(append(append([]string{}, pm.References...), pm.MessageID), " "))
	o.Body = replyQuote(pm.Date, firstNonEmpty(pm.From.Name, pm.From.Email), pm.Text)
	id, err := m.insertDraft(ctx, o)
	if err != nil {
		return sdk.Response{}, err
	}
	return sdk.Response{Payload: map[string]any{"message": "Entwurf " + id + " im Postausgang angelegt", "out_id": id, "id": cc + "|" + id}}, nil
}

// filedOutgoing: gesendete Mail aus dem Postausgang.
func (m *Module) filedOutgoing(ctx context.Context, o *outRow, id string) (*mailbox.Mail, error) {
	r, err := m.one(ctx, `SELECT mailbox, COALESCE(partner_id, ''), COALESCE(contract_id, ''), COALESCE(raw_gz, ''), COALESCE(document_id, '')
		FROM mail__outgoing WHERE company_code = ? AND out_id = ?`, o.CC, id)
	if err != nil {
		return nil, err
	}
	if r == nil {
		return nil, crud.Invalid("Mail %s gibt es nicht mehr im Postausgang", id)
	}
	o.Mailbox, o.Partner, o.Contract = crud.Str(r[0]), crud.Str(r[1]), crud.Str(r[2])
	if gz := crud.Str(r[3]); gz != "" {
		raw, err := gunzipB64(gz)
		if err != nil {
			return nil, err
		}
		return parseFiled(raw)
	}
	if doc := crud.Str(r[4]); doc != "" {
		raw, err := m.docMail(ctx, doc)
		if err != nil {
			return nil, err
		}
		if raw != nil {
			return parseFiled(raw)
		}
	}
	return nil, crud.Invalid("Original der Mail %s fehlt", id)
}

// filedMail: entschiedene Mail – Original aus der Liste, solange es dort steht, sonst aus
// den Dokumenten im DMS. Weitergeleitete Mails (path) liegen dort einzeln oder in der
// äußeren Mail; das Datum des Eintrags wählt die richtige.
func (m *Module) filedMail(ctx context.Context, o *outRow, seen, path string, at time.Time) (*mailbox.Mail, error) {
	r, err := m.one(ctx, "SELECT mailbox, COALESCE(documents, ''), COALESCE(refs, '') FROM mail__seen WHERE company_code = ? AND seen_id = ?", o.CC, seen)
	if err != nil {
		return nil, err
	}
	if r == nil {
		return nil, crud.Invalid("Die Mail steht nicht mehr im Gedächtnis des Posteingangs")
	}
	o.Mailbox = crud.Str(r[0])
	for _, ref := range strings.Split(crud.Str(r[2]), ", ") {
		if c, ok := strings.CutPrefix(ref, "Contract "); ok && o.Contract == "" {
			o.Contract = c
		}
	}
	if pm, _, err := m.parsed(ctx, &msgRow{CC: o.CC, Seen: seen, Path: path}); err == nil {
		return pm, nil
	}
	var all []*mailbox.Mail
	var walk func(pm *mailbox.Mail)
	walk = func(pm *mailbox.Mail) {
		all = append(all, pm)
		for _, f := range pm.Forwarded {
			walk(f)
		}
	}
	for _, doc := range splitList(crud.Str(r[1])) {
		raw, err := m.docMail(ctx, doc)
		if err != nil {
			return nil, err
		}
		if raw == nil {
			continue
		}
		pm, err := parseFiled(raw)
		if err != nil {
			return nil, err
		}
		walk(pm)
	}
	for _, pm := range all {
		if !at.IsZero() && pm.Date.Truncate(time.Minute).Equal(at.Truncate(time.Minute)) {
			return pm, nil
		}
	}
	if path == "" && len(all) > 0 {
		return all[0], nil
	}
	return nil, crud.Invalid("Original der Mail nicht im DMS gefunden")
}

// docMail: Inhalt eines DMS-Dokuments, wenn es eine Mail ist (sonst nil).
func (m *Module) docMail(ctx context.Context, id string) ([]byte, error) {
	resp, err := m.services.Call(ctx, "DmsDocument", "content", map[string]any{"id": id})
	if err != nil {
		return nil, crud.Invalid("Original der Mail: %v", unavailableDMS(err))
	}
	var c metamodel.Content
	if err := sdk.Decode(resp.Payload, &c); err != nil {
		return nil, err
	}
	if !strings.HasPrefix(c.ContentType, "message/rfc822") && !strings.HasSuffix(strings.ToLower(c.FileName), ".eml") {
		return nil, nil
	}
	return base64.StdEncoding.DecodeString(c.Content)
}

func parseFiled(raw []byte) (*mailbox.Mail, error) {
	pm, err := mailbox.Parse(raw, mailbox.Options{})
	if err != nil {
		return nil, crud.Invalid("Mail nicht lesbar: %v", err)
	}
	return pm, nil
}
