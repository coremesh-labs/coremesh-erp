package mail

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/coremesh-labs/coremesh/pkg/sdk"
	"github.com/coremesh-labs/coremesh/pkg/sdk/crud"
	"github.com/coremesh-labs/coremesh/pkg/sdk/markdown"
	"github.com/coremesh-labs/coremesh/pkg/sdk/metamodel"
	"github.com/coremesh-labs/coremesh/pkg/sdk/module"

	"github.com/coremesh-labs/coremesh-erp/pkg/mailbox"
	"github.com/coremesh-labs/coremesh-erp/pkg/reportapi"
)

// Postausgang (seit 0.3.0, MailOutgoing): Mails schreiben und senden.
//
//   - Der Anwender schreibt in Markdown; gesendet wird als Text (der Markdown-Text) und
//     HTML (pkg/sdk/markdown), mit der Signatur des Postfachs.
//   - Empfänger über den Geschäftspartner (seine Mailadresse aus der Kommunikation) bzw.
//     von Hand; Kopie und Blindkopie.
//   - Bezug zu einem Vertrag bzw. Vorgang: Die gesendete Mail kommt als .eml ins DMS mit
//     diesen Bezügen und dem Partner, im Vorgang entsteht ein Verlaufseintrag.
//   - Antworten aus dem Posteingang („Antworten …“) legen einen Entwurf an: Empfänger,
//     Re: Betreff, In-Reply-To/References, Vorgang aus der Zuordnung, zitierter Text.
//   - Die Kopie im Ordner Gesendet erkennt der Abruf über die Message-ID: Sie kommt nicht
//     in die Liste, sondern steht gleich als verarbeitet im Gedächtnis.

const outgoingObject = "MailOutgoing"

const (
	outDraft  = "DRAFT"
	outSent   = "SENT"
	outFailed = "FAILED"
)

var outStatus = []metamodel.Option{
	{Value: outDraft, Label: "Entwurf", Tone: metamodel.ToneInfo},
	{Value: outSent, Label: "gesendet", Tone: metamodel.ToneSuccess},
	{Value: outFailed, Label: "nicht gesendet", Tone: metamodel.ToneDanger},
}

func (m *Module) outgoing() *crud.Entity {
	return &crud.Entity{
		Object: outgoingObject, Title: "Postausgang", Icon: "icon-send", Table: "mail__outgoing", Section: "Posteingang",
		Keys: []string{"company_code", "out_id"}, Order: "company_code, created_at DESC, out_id", TitleField: "subject",
		Filters: []string{"company_code", "mailbox", "status", "partner_id", "contract_id", "process_id"},
		// seit 0.21.0: mehrzeilig wie der Posteingang
		ListLayout: &metamodel.ListLayout{Lead: []string{"status", "datum"},
			Lines:  [][]string{{"recipients"}, {"subject", "attach_count"}, {"process_id"}, {"partner_id", "empfang", "mdn_at"}, {"error"}},
			Labels: []string{"attach_count", "process_id", "partner_id", "empfang", "mdn_at", "error"}},
		Search: []string{"subject", "recipients", "body"},
		Fields: []crud.Field{
			{Key: "company_code", Label: "Buchungskreis", Short: "BuKr", Type: tText, Required: true, Immutable: true, Lookup: lookupCC, Trigger: true},
			{Key: "out_id", Label: "Nummer", Type: tText, ReadOnly: true},
			{Key: "datum", Label: "Datum", Type: tText, ReadOnly: true, Virtual: true, Listable: true},
			{Key: "status", Label: "Status", Type: tSel, ReadOnly: true, Listable: true, Options: outStatus},
			{Key: "mailbox", Label: "Postfach (Absender)", Short: "Postfach", Type: tText, Required: true, Lookup: lookupMailbox},
			{Key: "partner_id", Label: "Empfänger", Help: "Geschäftspartner – seine Mailadresse kommt nach „An“", Short: "Partner", Type: tText, Listable: true,
				Lookup: lookupPartner, Trigger: true},
			{Key: "recipients", Label: "An", Help: "Mailadressen, durch Komma", Short: "An", Type: tText, Required: true, Listable: true, Wide: true, Trigger: true},
			{Key: "cc", Label: "Kopie an", Type: tText, Wide: true},
			{Key: "bcc", Label: "Blindkopie an", Type: tText, Wide: true},
			{Key: "subject", Label: "Betreff", Type: tText, Required: true, Listable: true, Wide: true},
			{Key: "body", Label: "Text", Type: metamodel.TypeMarkdown, Required: true, Snippets: snippetObject, Preview: true},
			{Key: "qr_info", Label: "QR-Codes", Help: "Stehen unter dem Text (von einem anderen Modul mitgegeben, z. B. der Einladungslink der App); im Klartext als Link",
				Type: tArea, ReadOnly: true, Virtual: true, Wide: true},
			attachFields[0], attachFields[1], attachFields[2], attachFields[3],
			{Key: "attach_count", Label: "Zahl der Anhänge", Short: "Anhänge", Type: tNum, ReadOnly: true, Virtual: true, Listable: true},
			{Key: "process_id", Label: "Bezug: Vorgang", Help: "Verlaufseintrag, im DMS am Vorgang", Short: "Vorgang", Type: tText, Listable: true, Lookup: lookupProcess, Group: "Bezug"},
			{Key: "contract_id", Label: "Bezug: Vertrag", Help: "Im DMS am Vertrag", Short: "Vertrag", Type: tText, Lookup: lookupContract, Group: "Bezug"},
			{Key: "empfang", Label: "Empfang", Type: tText, ReadOnly: true, Virtual: true, Listable: true},
			{Key: "sent_at", Label: "Gesendet am", Type: tText, ReadOnly: true, Group: "Stand"},
			// Nachverfolgung (seit 0.5.0)
			{Key: "confirmed_at", Label: "Empfang bestätigt am", Help: "Über den Link in der Mail", Short: "Bestätigt", Type: tText, ReadOnly: true, Group: "Empfangsbestätigung"},
			{Key: "confirm_note", Label: "Vermerk", Help: "„automatisch?“ = vermutlich der Linkprüfer eines Mailprogramms, keine echte Bestätigung", Short: "Vermerk", Type: tText, ReadOnly: true, Wide: true, Group: "Empfangsbestätigung"},
			{Key: "track_id", Label: "Kennung der Empfangsbestätigung", Short: "Kennung", Type: tText, ReadOnly: true, Group: "Empfangsbestätigung"},
			// Lesebestätigung per Mail (seit 0.7.0, mdn.go)
			{Key: "mdn_at", Label: "Gelesen am", Help: "Lesebestätigung, die das Mailprogramm des Empfängers geschickt hat (auf Anforderung in der Mail)", Short: "Gelesen", Type: tText, ReadOnly: true, Listable: true, Group: "Lesebestätigung per Mail"},
			{Key: "mdn_by", Label: "Bestätigt von", Type: tText, ReadOnly: true, Group: "Lesebestätigung per Mail"},
			{Key: "mdn_note", Label: "Art", Help: "gelesen; „ungelesen gelöscht“ bzw. „verarbeitet“, wenn das Programm das meldet", Type: tText, ReadOnly: true, Group: "Lesebestätigung per Mail"},
			{Key: "protokoll", Label: "Versandprotokoll", Help: "Versand, Ablage im DMS, Lesebestätigung per Mail und Bestätigung über den Link. Steht auch in der Notiz des Dokuments im DMS.",
				Type: tArea, ReadOnly: true, Virtual: true, Wide: true, Group: "Protokoll"},
			{Key: "file_account_pick", Label: "Ablage", Help: "Leer = nach der Rolle des Empfängers (Regeln „Ablage gesendeter Mails“), sonst Ablagefindung des DMS bzw. Ablage gesendeter Mails am Postfach", Type: tText, ActionOnly: true, Lookup: lookupFileAccount},
			{Key: "sent_by", Label: "Gesendet von", Type: tText, ReadOnly: true, Group: "Stand"},
			{Key: "document_name", Label: "Im DMS", Type: tText, ReadOnly: true, Group: "Stand"},
			{Key: "error", Label: "Fehler", Type: tText, ReadOnly: true, Listable: true, Wide: true, Group: "Stand"},
			{Key: "in_reply_to", Label: "Antwort auf (Message-ID)", Type: tText, ReadOnly: true, Group: "Stand"},
			{Key: "message_ident", Label: "Message-ID", Type: tText, ReadOnly: true, Group: "Stand"},
			{Key: "created_at", Label: "Angelegt", Type: tText, ReadOnly: true, Group: "Stand"},
		},
		// seit 0.15.0: zuerst die Mail, wie sie hinausgeht (preview.go)
		Sections: []metamodel.SectionDefinition{
			{Key: "ansicht", Title: "Ansicht", Viewer: true, ListPreview: true},
			{Key: "mail", Title: "Mail", Fields: []string{"company_code", "out_id", "datum", "status", "error", "mailbox", "partner_id", "recipients", "cc", "bcc", "subject",
				"anhaenge", "process_id", "contract_id"}},
			{Key: "text", Title: "Eingegebener Text", Collapsed: true, Fields: []string{"body", "qr_info"}},
			{Key: "versand", Title: "Versand und Empfang", Fields: []string{"sent_at", "sent_by", "document_name", "empfang", "confirmed_at", "confirm_note", "mdn_at", "mdn_by", "mdn_note",
				"protokoll"}},
			{Key: "technik", Title: "Technische Angaben", Collapsed: true, Fields: []string{"created_at", "message_ident", "in_reply_to", "track_id"}},
		},
		Actions: append([]crud.Action{
			{ActionConfig: metamodel.ActionConfig{Name: "send", Label: "Senden", Icon: "icon-send", Record: true,
				Confirm: "Mail jetzt senden? Danach lässt sie sich nicht mehr ändern."}, Handle: m.sendAction},
			{ActionConfig: metamodel.ActionConfig{Name: "copy", Label: "Als neuen Entwurf kopieren", Icon: "icon-copy", Record: true}, Handle: m.copyOutgoingAction},
			{ActionConfig: metamodel.ActionConfig{Name: "discard", Label: "Verwerfen", Icon: "icon-trash", Record: true,
				Confirm: "Entwurf verwerfen? Er wird gelöscht."}, Handle: m.discardOutgoingAction},
			{ActionConfig: metamodel.ActionConfig{Name: "trackPoll", Label: "Bestätigungen abholen", Icon: "icon-refresh"}, Handle: m.trackPollAction},
			{ActionConfig: metamodel.ActionConfig{Name: "fileDoc", Label: "Im DMS ablegen …", Icon: "icon-archive", Record: true, Fields: []string{"file_account_pick"}},
				Handle: m.fileOutgoingAction},
		}, m.attachActions()...),
		// Vorschau der ganzen Mail im Editor (seit 0.4.3, ohne Schaltfläche)
		Routes: map[string]module.HandlerFunc{metamodel.PreviewAction: m.outgoingPreviewAction, metamodel.ContentAction: m.outgoingContentAction, "compose": m.composeAction},
		Decorate: func(ctx context.Context, rec crud.Record) error {
			t := firstNonEmpty(crud.Str(rec["sent_at"]), crud.Str(rec["created_at"]))
			if d, err := time.Parse(time.RFC3339, t); err == nil {
				rec["datum"] = germanTime(d)
			}
			rec["empfang"] = receiptStatus(rec)
			rec["protokoll"] = protocol(rec)
			var qi []string
			qr := ""
			if r, _ := m.one(ctx, "SELECT COALESCE(qr_codes, '') FROM mail__outgoing WHERE company_code = ? AND out_id = ?", rec["company_code"], rec["out_id"]); r != nil {
				qr = crud.Str(r[0])
			}
			for _, q := range parseQR(qr) {
				qi = append(qi, strings.TrimSpace(q.Caption+" "+q.Text))
			}
			rec["qr_info"] = strings.Join(qi, "\n")
			var att []string // seit 0.19.0
			if r, _ := m.one(ctx, "SELECT COALESCE(attachments, '') FROM mail__outgoing WHERE company_code = ? AND out_id = ?", rec["company_code"], rec["out_id"]); r != nil {
				for _, id := range attachIDs(crud.Str(r[0])) {
					att = append(att, m.docLabel(ctx, id))
				}
			}
			rec["anhaenge"], rec["attach_count"] = strings.Join(att, "\n"), len(att)
			for _, k := range []string{"confirmed_at", "mdn_at"} {
				if d, err := time.Parse(time.RFC3339, crud.Str(rec[k])); err == nil {
					rec[k] = germanTime(d)
				}
			}
			hidden := []any{}
			if crud.Str(rec["status"]) == outSent {
				rec["_locked"] = true
				hidden = append(hidden, "send", "discard", actAttach, actDetach)
			} else if len(att) == 0 {
				hidden = append(hidden, actDetach)
			}
			if crud.Str(rec["status"]) != outSent || crud.Str(rec["document_id"]) != "" {
				hidden = append(hidden, "fileDoc")
			}
			rec["_hidden_actions"] = hidden
			return nil
		},
		FormState: m.outgoingFormState,
		Access:    access(),
		CheckRecord: func(ctx context.Context, action string, rec crud.Record) error {
			if action == "update" && crud.Str(rec["status"]) == outSent {
				return crud.Invalid("Gesendete Mails lassen sich nicht ändern – „Als neuen Entwurf kopieren“")
			}
			return requireWrite(ctx, outgoingObject, action, crud.Str(rec["company_code"]))
		},
		Validate: func(ctx context.Context, rec, old crud.Record) error {
			if old == nil {
				rec["out_id"] = m.newOutID(ctx, crud.Str(rec["company_code"]))
				rec["status"], rec["created_at"], rec["created_by"] = outDraft, m.stamp(), nilIfEmpty(userOf(ctx))
			} else if crud.Str(old["status"]) == outSent {
				return crud.Invalid("Gesendete Mails lassen sich nicht ändern")
			} else {
				rec["status"] = outDraft
			}
			for _, k := range []string{"recipients", "cc", "bcc"} {
				v := strings.TrimSpace(crud.Str(rec[k]))
				if v == "" {
					rec[k] = nil
					continue
				}
				l, err := mailbox.ParseAddresses(v)
				if err != nil {
					return crud.Invalid("%s: %v", map[string]string{"recipients": "An", "cc": "Kopie an", "bcc": "Blindkopie an"}[k], err)
				}
				rec[k] = joinAddresses(l)
			}
			cc := crud.Str(rec["company_code"])
			for _, k := range []string{"process_id", "contract_id"} {
				rec[k] = nilIfEmpty(strings.TrimPrefix(strings.TrimSpace(crud.Str(rec[k])), cc+"|"))
			}
			rec["mailbox"] = trimUpper(rec["mailbox"])
			rec["changed_at"], rec["changed_by"] = m.stamp(), nilIfEmpty(userOf(ctx))
			return nil
		},
	}
}

func joinAddresses(l []mailbox.Address) string {
	var out []string
	for _, a := range l {
		out = append(out, a.String())
	}
	return strings.Join(out, ", ")
}

// newOutID: PA-JJJJ-NNNN je Buchungskreis.
func (m *Module) newOutID(ctx context.Context, cc string) string {
	prefix := fmt.Sprintf("PA-%d-", m.now().Year())
	n := 0
	if r, err := m.one(ctx, "SELECT MAX(out_id) FROM mail__outgoing WHERE company_code = ? AND out_id LIKE ?", cc, prefix+"%"); err == nil && r != nil {
		fmt.Sscanf(strings.TrimPrefix(crud.Str(r[0]), prefix), "%d", &n)
	}
	return fmt.Sprintf("%s%04d", prefix, n+1)
}

// outgoingFormState: Postfach vorschlagen; Partner gewählt → seine Mailadresse nach „An“.
func (m *Module) outgoingFormState(ctx context.Context, req metamodel.FormStateRequest) (metamodel.FormState, error) {
	st := metamodel.FormState{Fields: map[string]metamodel.FieldState{}}
	if req.Mode == "action" && (req.Action == actAttach || req.Action == actDetach) {
		m.attachFormState(ctx, req, &st)
		return st, nil
	}
	cc := req.Values["company_code"]
	if req.Mode == "create" && req.Values["mailbox"] == "" && cc != "" {
		if r, err := m.one(ctx, "SELECT code FROM mail__mailbox WHERE company_code = ? AND is_active = ? AND smtp_host IS NOT NULL ORDER BY sort_order, code", cc, true); err == nil && r != nil {
			st.Fields["mailbox"] = metamodel.FieldState{Value: ptr(crud.Str(r[0]))}
		}
	}
	// seit 0.3.4: bekannte Adresse bei „An“ → Geschäftspartner vorausgewählt
	found := false
	if strings.TrimSpace(req.Values["partner_id"]) == "" && strings.TrimSpace(req.Values["recipients"]) != "" && req.Mode != "action" {
		var b *box
		if code := req.Values["mailbox"]; code != "" && cc != "" {
			b, _ = m.loadBox(ctx, cc, code, false)
		}
		to, _ := mailbox.ParseAddresses(req.Values["recipients"])
		if p, _ := relevance(b, dirOut, mailbox.Address{}, to, m.partnerIdx(ctx)); p != "" {
			st.Fields["partner_id"] = metamodel.FieldState{Value: ptr(p)}
			found = true // „An“ bleibt, wie es ist
		}
	}
	if p := strings.TrimSpace(req.Values["partner_id"]); p != "" && req.Mode != "action" && !found {
		if email := m.partnerEmail(ctx, p); email != "" {
			if !strings.Contains(strings.ToLower(req.Values["recipients"]), strings.ToLower(email)) {
				to := email
				if name := reportapi.DisplayName(ctx, m.services, p); name != "" {
					to = mailbox.Address{Name: name, Email: email}.String()
				}
				if cur := strings.TrimSpace(req.Values["recipients"]); cur != "" {
					to = cur + ", " + to
				}
				st.Fields["recipients"] = metamodel.FieldState{Value: ptr(to)}
			}
		} else {
			st.Message = "Am Geschäftspartner ist keine Mailadresse hinterlegt (Kommunikation, Kategorie E-Mail)"
		}
	}
	for k, obj := range map[string]string{"process_id": "Process", "contract_id": "Contract", "partner_id": "BusinessPartner"} {
		if !m.available(ctx, obj) {
			st.Fields[k] = metamodel.FieldState{Visible: ptr(false)}
		}
	}
	return st, nil
}

// partnerEmail: Mailadresse des Partners (Kommunikation der Kategorie EMAIL, die
// Standardadresse zuerst).
func (m *Module) partnerEmail(ctx context.Context, partner string) string {
	p := reportapi.Partner(ctx, m.services, partner)
	if p == nil {
		return ""
	}
	if c, ok := p["contact"].(map[string]any); ok {
		return strings.TrimSpace(crud.Str(c["EMAIL"]))
	}
	return ""
}

type outRow struct {
	CC, ID, Mailbox, Status, Partner, To, Cc, Bcc, Subject, Body string
	Contract, Process, InReplyTo, Refs, ReplyMsg                 string
	QR                                                           []qrItem // seit 0.9.0
	Attach                                                       []string // seit 0.19.0: Dokument-IDs im DMS
}

func (m *Module) loadOutgoing(ctx context.Context, id string) (*outRow, error) {
	cc, oid, err := splitKey(id, "Mail im Postausgang")
	if err != nil {
		return nil, err
	}
	r, err := m.one(ctx, `SELECT mailbox, status, COALESCE(partner_id, ''), COALESCE(recipients, ''), COALESCE(cc, ''), COALESCE(bcc, ''), COALESCE(subject, ''),
		COALESCE(body, ''), COALESCE(contract_id, ''), COALESCE(process_id, ''), COALESCE(in_reply_to, ''), COALESCE(refs_ident, ''), COALESCE(reply_msg, ''),
		COALESCE(qr_codes, ''), COALESCE(attachments, '') FROM mail__outgoing WHERE company_code = ? AND out_id = ?`, cc, oid)
	if err != nil {
		return nil, err
	}
	if r == nil {
		return nil, crud.Invalid("Mail %s gibt es im Postausgang nicht", oid)
	}
	o := &outRow{CC: cc, ID: oid}
	for i, p := range []*string{&o.Mailbox, &o.Status, &o.Partner, &o.To, &o.Cc, &o.Bcc, &o.Subject, &o.Body, &o.Contract, &o.Process, &o.InReplyTo, &o.Refs, &o.ReplyMsg} {
		*p = crud.Str(r[i])
	}
	o.QR = parseQR(crud.Str(r[13]))
	o.Attach = attachIDs(crud.Str(r[14]))
	return o, nil
}

// composeHTML: Markdown als HTML-Mail (schlichte Schrift, ohne externe Inhalte).
func composeHTML(md string) string {
	return `<!DOCTYPE html><html><head><meta charset="utf-8"></head><body style="font-family:Arial,Helvetica,sans-serif;font-size:14px;line-height:1.4">` +
		markdown.HTML(md, markdown.Options{Breaks: true}) + `</body></html>`
}

func withSignature(body, sig string) string {
	body = strings.TrimRight(body, " \n\r\t")
	if strings.TrimSpace(sig) == "" {
		return body
	}
	return body + "\n\n-- \n" + strings.TrimSpace(sig)
}

// composeOutgoing: Mail aus Entwurf und Postfach (Text mit Signatur und Bestätigungslink,
// HTML, Lesebestätigung); msgID/date nur beim Nachbauen einer gesendeten Mail.
func (m *Module) composeOutgoing(ctx context.Context, o *outRow, b *box, trackID, trackPub, msgID string, date time.Time) (*mailbox.Outgoing, string, []byte, error) {
	out := &mailbox.Outgoing{Subject: o.Subject, InReplyTo: o.InReplyTo, MessageID: msgID, Date: date}
	out.From = mailbox.Address{Name: b.SenderName, Email: strings.ToLower(firstNonEmpty(b.SenderEmail, b.Account.User))}
	parse := func(s string) []mailbox.Address {
		l, _ := mailbox.ParseAddresses(s)
		return l
	}
	out.To, out.Cc, out.Bcc = parse(o.To), parse(o.Cc), parse(o.Bcc)
	if b.ReplyTo != "" {
		out.ReplyTo = parse(b.ReplyTo)
	}
	if o.Refs != "" {
		out.References = strings.Fields(o.Refs)
	}
	if !b.NoMDN { // Lesebestätigung anfordern (seit 0.5.0)
		out.NotifyTo = out.ReplyTo
		if len(out.NotifyTo) == 0 {
			out.NotifyTo = []mailbox.Address{out.From}
		}
	}
	body := withQR(o.Body, o.QR)
	if trackID != "" && !b.NoConfirmLink {
		body = strings.TrimRight(body, "\n") + "\n\n" + confirmText(b.ConfirmText, trackPub, trackID)
	}
	text, err := m.resolveRefs(ctx, withSignature(body, b.Signature), o.Partner)
	if err != nil {
		return nil, "", nil, crud.Invalid("Nicht gesendet – %v", err)
	}
	out.Text = qrText(text, o.QR)
	if out.HTML, out.Inline, err = qrHTML(composeHTML(text), o.QR, true); err != nil {
		return nil, "", nil, crud.Invalid("Mail %s: %v", o.ID, err)
	}
	text = out.Text
	if out.Files, _, err = m.attachFiles(ctx, o); err != nil {
		return nil, "", nil, err
	}
	raw, err := out.Build()
	if err != nil {
		return nil, "", nil, crud.Invalid("Mail %s: %v", o.ID, err)
	}
	return out, text, raw, nil
}

// fileSent: gesendete Mail im DMS ablegen – Bezüge Vorgang und Vertrag; Ablage: fileAccount,
// sonst Ablagefindung des DMS, und wenn die keine findet, die Ablage gesendeter Mails am
// Postfach (seit 0.7.0). Ohne Dokumentart bzw. ohne DMS: nichts.
func (m *Module) fileSent(ctx context.Context, o *outRow, b *box, raw []byte, sent time.Time, fileAccount string) (string, string, error) {
	docType := firstNonEmpty(b.OutDocType, b.DocType)
	if docType == "" {
		return "", "", nil
	}
	var refs []ref
	if o.Process != "" {
		refs = append(refs, ref{"Process", o.CC + "|" + o.Process, "Process " + o.Process})
	}
	if o.Contract != "" {
		refs = append(refs, ref{"Contract", o.CC + "|" + o.Contract, "Contract " + o.Contract})
	}
	store := func(account string) (string, string, error) {
		return m.storeDocWith(ctx, o.CC, raw, emlName(o.Subject, sent), "message/rfc822", docType, sent, firstNonEmpty(o.Subject, "E-Mail"), o.Partner, "", refs,
			storeOpt{FileAccount: account})
	}
	if fileAccount == "" { // seit 0.8.0: Ablage nach der Rolle des Empfängers
		acc, _, err := m.recipientAccount(ctx, o)
		if err != nil {
			return "", "", err
		}
		fileAccount = acc
	}
	id, name, err := store(fileAccount)
	if err != nil && fileAccount == "" && b.OutFileAccount != "" && !errors.Is(err, sdk.ErrUnimplemented) {
		id, name, err = store(b.OutFileAccount)
	}
	if errors.Is(err, sdk.ErrUnimplemented) {
		return "", "", nil // ohne DMS
	}
	return id, name, err
}

func (m *Module) sendAction(ctx context.Context, req sdk.Request) (sdk.Response, error) {
	var in recordInput
	if err := sdk.Decode(req.Payload, &in); err != nil {
		return sdk.Response{}, err
	}
	o, err := m.loadOutgoing(ctx, in.ID)
	if err != nil {
		return sdk.Response{}, err
	}
	if err := requireWrite(ctx, outgoingObject, "send", o.CC); err != nil {
		return sdk.Response{}, err
	}
	if o.Status == outSent {
		return sdk.Response{}, crud.Invalid("Mail %s ist schon gesendet", o.ID)
	}
	b, err := m.loadBox(ctx, o.CC, o.Mailbox, true)
	if err != nil {
		return sdk.Response{}, err
	}
	if b.SMTPHost == "" {
		return sdk.Response{}, crud.Invalid("Postfach %s: Server für den Versand (SMTP) fehlt (Einstellung am Postfach, Gruppe Versand)", b.Code)
	}
	fromEmail := strings.ToLower(firstNonEmpty(b.SenderEmail, b.Account.User))
	// Nachverfolgung (seit 0.5.0): Fehler verhindern den Versand nicht.
	var trackProblem string
	trackID, trackPub := "", ""
	if b.TrackTarget != "" {
		id := newTrackID()
		if pub, err := m.trackArm(ctx, b, id, firstNonEmpty(b.SenderName, fromEmail), o.Subject, m.now()); err != nil {
			trackProblem = "ohne Nachverfolgung (" + err.Error() + ")"
		} else {
			trackID, trackPub = id, pub
		}
	}
	out, text, raw, err := m.composeOutgoing(ctx, o, b, trackID, trackPub, "", time.Time{})
	if err != nil {
		return sdk.Response{}, err
	}
	snd := mailbox.Sender{Host: b.SMTPHost, Port: b.SMTPPort, TLS: b.Account.TLS, User: b.Account.User, Auth: b.Account.Auth, Secret: b.Account.Secret,
		Timeout: b.Account.Timeout}
	if err := m.smtp(ctx, snd, out.From.Email, out.Recipients(), raw); err != nil {
		_, _ = m.db.Exec(ctx, "UPDATE mail__outgoing SET status = ?, error = ?, changed_at = ? WHERE company_code = ? AND out_id = ?", outFailed, err.Error(), m.stamp(), o.CC, o.ID)
		if strings.Contains(err.Error(), mailbox.ErrAuth.Error()) {
			return sdk.Response{}, crud.Invalid("Postfach %s: Anmeldung beim Versand abgelehnt – App-Passwort bzw. OAuth prüfen (%v)", b.Code, err)
		}
		return sdk.Response{}, crud.Invalid("Nicht gesendet: %v", err)
	}
	now := m.now()
	done := []string{"Gesendet an " + strings.Join(out.Recipients(), ", ")}
	if n := len(out.Files); n > 0 {
		done[0] += fmt.Sprintf(" mit %d Anhang/Anhängen", n)
	}
	upd := map[string]any{"status": outSent, "sent_at": now.UTC().Format(time.RFC3339), "sent_by": nilIfEmpty(userOf(ctx)), "message_ident": out.MessageID,
		"error": nil, "changed_at": m.stamp()}
	// DMS und Vorgang – die Mail ist schon unterwegs; Fehler hier nur melden.
	var problems []string
	if trackProblem != "" {
		problems = append(problems, trackProblem)
	}
	if trackID != "" {
		upd["track_id"] = trackID
		done = append(done, "Nachverfolgung über "+b.TrackTarget)
	}
	// seit 0.7.0: die gesendete Mail aufheben (später ablegen, Protokoll)
	if gz, err := gzipB64(raw); err == nil {
		upd["raw_gz"] = gz
	}
	docID, docName, err := m.fileSent(ctx, o, b, raw, now, "")
	if err != nil {
		problems = append(problems, "DMS: "+err.Error()+" – „Im DMS ablegen …“ am Postausgang")
	} else if docID != "" {
		upd["document_id"], upd["document_name"] = docID, docName
		done = append(done, "im DMS ("+docName+")")
	}
	if o.Process != "" {
		entry := "E-Mail an " + strings.Join(out.Recipients(), ", ") + "\nBetreff: " + o.Subject + "\n\n" + cut(text, entryTextMax)
		if docName != "" {
			entry += "\n\nIm DMS: " + docName
		}
		if len(out.Files) > 0 { // seit 0.19.0
			var names []string
			for _, f := range out.Files {
				names = append(names, f.Name)
			}
			entry += "\nAnhänge: " + strings.Join(names, ", ")
		}
		if _, err := m.services.Call(ctx, "Process", "mailEntry", map[string]any{"company_code": o.CC, "object_id": o.Process, "kind": b.EntryKind,
			"text": entry, "author": firstNonEmpty(b.SenderName, out.From.Email), "ref": "mailout:" + o.ID, "event_at": eventAt(now), "document_id": docID, "own": true}); err != nil {
			problems = append(problems, "Vorgang "+o.Process+": "+err.Error())
		} else {
			done = append(done, "Verlauf im Vorgang "+o.Process)
			if err := m.ackProcess(ctx, o.CC, o.Process); err != nil { // beantwortet
				m.log.Warn("Zur Kenntnis", "process", o.Process, "error", err)
			}
		}
	}
	if err := m.notifyOrigin(ctx, o.CC, o.ID, originSent, docName); err != nil {
		problems = append(problems, "Rückmeldung: "+err.Error())
	}
	if len(problems) > 0 {
		upd["error"] = "gesendet; " + strings.Join(problems, "; ")
	}
	if err := m.updateRow(ctx, "mail__outgoing", upd, "company_code = ? AND out_id = ?", o.CC, o.ID); err != nil {
		return sdk.Response{}, err
	}
	m.syncProtocol(ctx, o.CC, o.ID)
	msg := strings.Join(done, "; ")
	if len(problems) > 0 {
		msg += " – aber: " + strings.Join(problems, "; ")
	}
	return sdk.Response{Payload: map[string]any{"message": msg}}, nil
}

func cut(s string, n int) string {
	if r := []rune(s); len(r) > n {
		return string(r[:n]) + " …"
	}
	return s
}

func (m *Module) updateRow(ctx context.Context, table string, upd map[string]any, where string, args ...any) error {
	var sets []string
	var vals []any
	for _, k := range sortedKeys(upd) {
		sets = append(sets, k+" = ?")
		vals = append(vals, upd[k])
	}
	_, err := m.db.Exec(ctx, "UPDATE "+table+" SET "+strings.Join(sets, ", ")+" WHERE "+where, append(vals, args...)...)
	return err
}

func (m *Module) copyOutgoingAction(ctx context.Context, req sdk.Request) (sdk.Response, error) {
	var in recordInput
	if err := sdk.Decode(req.Payload, &in); err != nil {
		return sdk.Response{}, err
	}
	o, err := m.loadOutgoing(ctx, in.ID)
	if err != nil {
		return sdk.Response{}, err
	}
	if err := requireWrite(ctx, outgoingObject, "create", o.CC); err != nil {
		return sdk.Response{}, err
	}
	id, err := m.insertDraft(ctx, o)
	if err != nil {
		return sdk.Response{}, err
	}
	return sdk.Response{Payload: map[string]any{"message": "Entwurf " + id + " angelegt", "open": map[string]any{"object": outgoingObject, "id": o.CC + "|" + id}}}, nil
}

// discardOutgoingAction: noch nicht gesendete Mail (Entwurf, nicht gesendet) löschen (seit 0.6.3).
func (m *Module) discardOutgoingAction(ctx context.Context, req sdk.Request) (sdk.Response, error) {
	var in recordInput
	if err := sdk.Decode(req.Payload, &in); err != nil {
		return sdk.Response{}, err
	}
	o, err := m.loadOutgoing(ctx, in.ID)
	if err != nil {
		return sdk.Response{}, err
	}
	if err := requireWrite(ctx, outgoingObject, "discard", o.CC); err != nil {
		return sdk.Response{}, err
	}
	if o.Status == outSent {
		return sdk.Response{}, crud.Invalid("Mail %s ist gesendet und bleibt erhalten", o.ID)
	}
	if err := m.notifyOrigin(ctx, o.CC, o.ID, originDiscarded, ""); err != nil {
		m.log.Warn("Rückmeldung zum verworfenen Entwurf", "out", o.ID, "error", err)
	}
	if _, err := m.db.Exec(ctx, "DELETE FROM mail__outgoing WHERE company_code = ? AND out_id = ? AND status <> ?", o.CC, o.ID, outSent); err != nil {
		return sdk.Response{}, err
	}
	return sdk.Response{Payload: map[string]any{"message": "Entwurf " + o.ID + " verworfen"}}, nil
}

func (m *Module) insertDraft(ctx context.Context, o *outRow) (string, error) {
	id := m.newOutID(ctx, o.CC)
	err := m.insertRow(ctx, "mail__outgoing", map[string]any{"company_code": o.CC, "out_id": id, "mailbox": o.Mailbox, "status": outDraft,
		"partner_id": nilIfEmpty(o.Partner), "recipients": nilIfEmpty(o.To), "cc": nilIfEmpty(o.Cc), "bcc": nilIfEmpty(o.Bcc), "subject": nilIfEmpty(o.Subject),
		"body": nilIfEmpty(o.Body), "contract_id": nilIfEmpty(o.Contract), "process_id": nilIfEmpty(o.Process), "in_reply_to": nilIfEmpty(o.InReplyTo),
		"refs_ident": nilIfEmpty(o.Refs), "reply_msg": nilIfEmpty(o.ReplyMsg), "attachments": nilIfEmpty(strings.Join(o.Attach, "\n")), "created_at": m.stamp(), "created_by": nilIfEmpty(userOf(ctx)), "changed_at": m.stamp()})
	return id, err
}

// replyAction (MailMessage): Entwurf einer Antwort im Postausgang.
func (m *Module) replyAction(ctx context.Context, req sdk.Request) (sdk.Response, error) {
	var in recordInput
	if err := sdk.Decode(req.Payload, &in); err != nil {
		return sdk.Response{}, err
	}
	row, err := m.loadMessage(ctx, in.ID)
	if err != nil {
		return sdk.Response{}, err
	}
	if err := requireWrite(ctx, outgoingObject, "create", row.CC); err != nil {
		return sdk.Response{}, err
	}
	o := &outRow{CC: row.CC, Mailbox: row.Mailbox, Partner: row.Partner, ReplyMsg: row.ID}
	if row.Dir == dirOut {
		o.To = row.Recipients
	} else {
		o.To = mailbox.Address{Name: row.SenderName, Email: row.SenderEmail}.String()
	}
	o.Subject = row.Subject
	if l := strings.ToLower(o.Subject); !strings.HasPrefix(l, "re:") && !strings.HasPrefix(l, "aw:") {
		o.Subject = "Re: " + o.Subject
	}
	ident, refs := "", ""
	if r, err := m.one(ctx, "SELECT COALESCE(message_ident, '') FROM mail__message WHERE company_code = ? AND msg_id = ?", row.CC, row.ID); err == nil && r != nil {
		ident = crud.Str(r[0])
	}
	if pm, _, err := m.parsed(ctx, row); err == nil && pm != nil {
		refs = strings.Join(append(append([]string{}, pm.References...), ident), " ")
	}
	o.InReplyTo, o.Refs = ident, strings.TrimSpace(refs)
	if id, _ := m.suggestProcess(ctx, row); id != "" {
		o.Process = id
	}
	who := firstNonEmpty(row.SenderName, row.SenderEmail)
	var quote strings.Builder
	quote.WriteString("\n\n")
	if !row.Date.IsZero() {
		quote.WriteString("Am " + germanTime(row.Date) + " schrieb " + who + ":\n\n")
	} else {
		quote.WriteString(who + " schrieb:\n\n")
	}
	for _, l := range strings.Split(cut(row.Body, entryTextMax), "\n") {
		quote.WriteString("> " + strings.TrimRight(l, " ") + "  \n")
	}
	o.Body = strings.TrimRight(quote.String(), " \n")
	id, err := m.insertDraft(ctx, o)
	if err != nil {
		return sdk.Response{}, err
	}
	return sdk.Response{Payload: map[string]any{"message": "Entwurf " + id + " im Postausgang angelegt", "open": map[string]any{"object": outgoingObject, "id": row.CC + "|" + id}}}, nil
}

// fileOutgoingAction: „Im DMS ablegen …“ – gesendete Mail nachträglich ablegen (seit 0.7.0).
// Aufgehoben ist sie seit 0.7.0; ältere baut die Aktion mit Message-ID und Sendezeitpunkt nach.
func (m *Module) fileOutgoingAction(ctx context.Context, req sdk.Request) (sdk.Response, error) {
	var in struct {
		ID   string         `json:"id"`
		Data map[string]any `json:"data"`
	}
	if err := sdk.Decode(req.Payload, &in); err != nil {
		return sdk.Response{}, err
	}
	o, err := m.loadOutgoing(ctx, in.ID)
	if err != nil {
		return sdk.Response{}, err
	}
	if err := requireWrite(ctx, outgoingObject, "send", o.CC); err != nil {
		return sdk.Response{}, err
	}
	r, err := m.one(ctx, "SELECT COALESCE(raw_gz, ''), COALESCE(document_id, ''), COALESCE(sent_at, ''), COALESCE(message_ident, ''), COALESCE(track_id, ''), COALESCE(error, '') FROM mail__outgoing WHERE company_code = ? AND out_id = ?", o.CC, o.ID)
	if err != nil {
		return sdk.Response{}, err
	}
	if o.Status != outSent {
		return sdk.Response{}, crud.Invalid("Mail %s ist nicht gesendet", o.ID)
	}
	if crud.Str(r[1]) != "" {
		return sdk.Response{}, crud.Invalid("Mail %s liegt schon im DMS", o.ID)
	}
	b, err := m.loadBox(ctx, o.CC, o.Mailbox, false)
	if err != nil {
		return sdk.Response{}, err
	}
	sent, _ := time.Parse(time.RFC3339, crud.Str(r[2]))
	var raw []byte
	rebuilt := false
	if gz := crud.Str(r[0]); gz != "" {
		if raw, err = gunzipB64(gz); err != nil {
			return sdk.Response{}, err
		}
	} else {
		pub := ""
		if id := crud.Str(r[4]); id != "" && b.TrackTarget != "" {
			if pub, err = m.trackPublic(ctx, b); err != nil {
				return sdk.Response{}, err
			}
		}
		if _, _, raw, err = m.composeOutgoing(ctx, o, b, crud.Str(r[4]), pub, crud.Str(r[3]), sent); err != nil {
			return sdk.Response{}, err
		}
		rebuilt = true
	}
	id, name, err := m.fileSent(ctx, o, b, raw, sent, strings.TrimSpace(crud.Str(in.Data["file_account_pick"])))
	if err != nil {
		return sdk.Response{}, crud.Invalid("Nicht abgelegt: %v", err)
	}
	if id == "" {
		return sdk.Response{}, crud.Invalid("Postfach %s: keine Dokumentart für Mails bzw. kein DMS", b.Code)
	}
	upd := map[string]any{"document_id": id, "document_name": name, "changed_at": m.stamp(), "changed_by": nilIfEmpty(userOf(ctx))}
	if e := crud.Str(r[5]); strings.HasPrefix(e, "gesendet; DMS:") {
		upd["error"] = nil
	}
	if rebuilt {
		if gz, err := gzipB64(raw); err == nil {
			upd["raw_gz"] = gz
		}
	}
	if err := m.updateRow(ctx, "mail__outgoing", upd, "company_code = ? AND out_id = ?", o.CC, o.ID); err != nil {
		return sdk.Response{}, err
	}
	m.syncProtocol(ctx, o.CC, o.ID)
	msg := "Im DMS: " + name
	if rebuilt {
		msg += " (aus Entwurf, Message-ID und Sendezeitpunkt nachgebaut)"
	}
	return sdk.Response{Payload: map[string]any{"message": msg}}, nil
}
