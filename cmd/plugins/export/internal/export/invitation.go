package export

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"filippo.io/age"
	"github.com/coremesh-labs/coremesh-erp/pkg/cm1"
	"github.com/coremesh-labs/coremesh-erp/pkg/reportapi"
	"github.com/coremesh-labs/coremesh/pkg/sdk"
	"github.com/coremesh-labs/coremesh/pkg/sdk/crud"
	"github.com/coremesh-labs/coremesh/pkg/sdk/metamodel"
	"github.com/coremesh-labs/coremesh/pkg/sdk/module"
	"github.com/coremesh-labs/coremesh/pkg/sdk/qrcode"
)

// Einladung der Teilnehmer (seit 0.16.0, Konzept Einladung_Teilnehmer_Konzept.txt): zusätzlich
// zu „Gerät hinzufügen …“ (QR-Code am Bildschirm) richtet sich der Teilnehmer die App selbst ein.
//
//   - Einladungslink (Mail bzw. Brief, Text und QR-Code): <App>#inv:<base64url JSON {v, a, i, n}>
//     – Ablage, Einladungsdatei i/<i>, Name; ohne Schlüssel.
//   - Einladungscode (Brief, Text und QR-Code <App>#code:<Code>): 12 Zeichen; die
//     Einladungsdatei enthält die Einrichtungsdaten (cm1.SetupLink, JSON), mit dem Code
//     verschlüsselt (age, Passphrase/scrypt). Der Code wird nicht gespeichert.
//   - Versandweg an der Rolle: Link per Mail und Code per Brief (MAIL_LETTER); ohne
//     Mailadresse zwei getrennte Briefe (LETTER_LETTER). Die Einladung gilt für ein Gerät.
//   - Die App meldet die Einrichtung (Nachrichtenart EINLADUNG, ExportInvitation.redeem):
//     eingelöst, Einladungsdatei gelöscht. Nach Ablauf (Zeitgeber) bzw. Widerruf ebenso gelöscht.
//   - Briefe: Vorlage mit der Verwendung APP_INVITATION; die Aktenfassung (ohne Code) kommt
//     ins DMS (Dokumentart und Ablage an der Rolle).

const (
	invitationObject = "ExportInvitation"
	elPrefix         = "EL" // EL-JJJJ-NNNN

	invOpen     = "OPEN"
	invRedeemed = "REDEEMED"
	invExpired  = "EXPIRED"
	invRevoked  = "REVOKED"

	chMailLetter   = "MAIL_LETTER"
	chLetterLetter = "LETTER_LETTER"

	fileInvitation = "invitation"
	usageInvite    = "APP_INVITATION"
	inviteFormat   = "export.invitation/1"

	defaultInviteDays = 21
	inviteWorkFactor  = 15 // scrypt: 2^15 – in der App (WASM) wenige Sekunden

	// Zeichen des Codes: ohne 0/O, 1/I/L (verwechselbar)
	codeAlphabet = "ABCDEFGHJKMNPQRSTUVWXYZ23456789"
	codeLen      = 12
)

var lookupTemplate = &metamodel.Lookup{Object: "TemplateDefinition", ValueField: "code", LabelFields: []string{"name"},
	Filters: map[string]string{"usage": "=" + usageInvite}}

var invStatus = []metamodel.Option{
	{Value: invOpen, Label: "offen", Tone: metamodel.ToneInfo},
	{Value: invRedeemed, Label: "eingelöst", Tone: metamodel.ToneSuccess},
	{Value: invExpired, Label: "abgelaufen", Tone: metamodel.ToneMuted},
	{Value: invRevoked, Label: "widerrufen", Tone: metamodel.ToneMuted},
}

// Meldung nach dem Einrichten (seit 0.17.0)
const (
	notifyMailLetter = "MAIL_LETTER"
	notifyLetter     = "LETTER"
	notifyNone       = "NONE"
)

var notifyOptions = []metamodel.Option{
	{Value: notifyMailLetter, Label: "per Mail, ohne Mailadresse per Brief"},
	{Value: notifyLetter, Label: "per Brief"},
	{Value: notifyNone, Label: "keine Meldung"},
}

var inviteChannels = []metamodel.Option{
	{Value: chMailLetter, Label: "Link per Mail, Code per Brief (ohne Mailadresse: zwei Briefe)"},
	{Value: chLetterLetter, Label: "Link und Code in zwei getrennten Briefen"},
}

// Vorgaben der Mail (Katalog an der Rolle; leer = diese). Platzhalter: {link}, {gueltig_bis}, {name};
// {{ANREDE}} füllt der Postausgang.
const (
	defaultInviteSubject = "Ihre Einladung zur App"
	defaultInviteBody    = "{{ANREDE}},\n\nwir laden Sie ein, unsere App zu nutzen. Dort finden Sie Ihre Unterlagen, Aushänge und Nachrichten von uns – auch unterwegs.\n\n" +
		"Hier ist Ihr **Einladungslink**. Öffnen Sie ihn bitte auf Ihrem Handy (antippen oder den QR-Code unten scannen):\n\n[App einrichten]({link})\n\n" +
		"Den **Einladungscode** erhalten Sie per Brief. Die App fragt danach: Sie können ihn eintippen oder den QR-Code im Brief scannen – " +
		"die Reihenfolge ist gleich.\n\n**Wichtig:** Die Einladung gilt für ein Gerät. Möchten Sie die App auf einem weiteren Gerät nutzen, wenden Sie sich bitte an uns.\n\n" +
		"Die Einladung ist gültig bis {gueltig_bis}.\n\nMit freundlichen Grüßen"

	// Meldung nach dem Einrichten; Platzhalter {datum}, {geraet}, {name}
	defaultDoneSubject = "Ihre App wurde eingerichtet"
	defaultDoneBody    = "{{ANREDE}},\n\nam {datum} wurde unsere App mit Ihrer Einladung eingerichtet (Gerät: {geraet}).\n\n" +
		"Waren Sie das? Dann ist nichts weiter zu tun.\n\n**Waren Sie es nicht**, melden Sie sich bitte sofort bei uns. Wir sperren das Gerät dann, " +
		"und Sie erhalten eine neue Einladung.\n\nMit freundlichen Grüßen"
)

// inviteLink: Inhalt des Einladungslinks (#inv:).
type inviteLink struct {
	V    int    `json:"v"`
	A    string `json:"a"`
	I    string `json:"i"`
	N    string `json:"n,omitempty"`
	Code string `json:"-"`
}

func (l inviteLink) url(pwa string) string {
	l.V = 1
	b, _ := json.Marshal(l)
	return strings.TrimRight(pwa, "#") + "#inv:" + cm1.B64(b)
}

func codeURL(pwa, code string) string {
	return strings.TrimRight(pwa, "#") + "#code:" + strings.ReplaceAll(code, "-", "")
}

// newInviteCode: 12 Zeichen, angezeigt in Gruppen zu vier (7KQ4-M9TX-2HPA).
func newInviteCode() (string, error) {
	b := make([]byte, codeLen)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	var s strings.Builder
	for i, x := range b {
		if i > 0 && i%4 == 0 {
			s.WriteByte('-')
		}
		s.WriteByte(codeAlphabet[int(x)%len(codeAlphabet)])
	}
	return s.String(), nil
}

// normCode: Großbuchstaben, ohne Trenner – so verschlüsselt der Server, so entschlüsselt die App.
func normCode(c string) string {
	var s strings.Builder
	for _, r := range strings.ToUpper(c) {
		if (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') {
			s.WriteRune(r)
		}
	}
	return s.String()
}

// sealInvite: Einrichtungsdaten mit dem Code verschlüsseln (age scrypt).
func sealInvite(link cm1.SetupLink, code string) ([]byte, error) {
	link.V = 1
	plain, err := json.Marshal(link)
	if err != nil {
		return nil, err
	}
	r, err := age.NewScryptRecipient(normCode(code))
	if err != nil {
		return nil, err
	}
	r.SetWorkFactor(inviteWorkFactor)
	var b bytes.Buffer
	w, err := age.Encrypt(&b, r)
	if err != nil {
		return nil, err
	}
	if _, err := w.Write(plain); err != nil {
		return nil, err
	}
	if err := w.Close(); err != nil {
		return nil, err
	}
	return b.Bytes(), nil
}

// linkLines: langen Link für den Brief in Stücke teilen (LaTeX bricht ihn nicht um).
func linkLines(s string, n int) []any {
	var out []any
	for len(s) > n {
		out = append(out, s[:n])
		s = s[n:]
	}
	return append(out, s)
}

func qrPNG(text string) (string, error) {
	c, err := qrcode.Encode(text, qrcode.M)
	if err != nil {
		return "", err
	}
	b, err := c.PNG(8, 4)
	if err != nil {
		return "", err
	}
	return base64.StdEncoding.EncodeToString(b), nil
}

// --- Katalog: Einladungen ------------------------------------------------------------

func (m *Module) invitation() *crud.Entity {
	return &crud.Entity{
		Object: invitationObject, Title: "Einladungen (App)", Icon: "icon-mail", Table: "export__invitation", Section: "Sichten",
		Keys: []string{"company_code", "invitation_id"}, Order: "company_code, invitation_id DESC", TitleField: "invitation_id",
		Filters: []string{"company_code", "participant_id", "status", "channel"}, Search: []string{"invitation_id", "participant_id", "note"}, NoCreate: true,
		Fields: []crud.Field{
			{Key: "company_code", Label: "Buchungskreis", Short: "BuKr", Type: tText, Required: true, Listable: true, Immutable: true, Lookup: lookupCC},
			{Key: "invitation_id", Label: "Einladung", Short: "Nr.", Type: tText, Listable: true, ReadOnly: true},
			{Key: "participant_id", Label: "Teilnehmer", Type: tText, Listable: true, ReadOnly: true, Lookup: lookupParticipant},
			{Key: "device_no", Label: "Gerät", Help: "Nummer unter „Geräte“ am Teilnehmer", Type: tNum, Listable: true, ReadOnly: true},
			{Key: "channel", Label: "Versandweg", Short: "Weg", Type: tSel, Listable: true, ReadOnly: true, Options: inviteChannels},
			{Key: "status", Label: "Status", Type: tSel, Listable: true, ReadOnly: true, Options: invStatus},
			{Key: "valid_until", Label: "Gültig bis", Short: "Gültig bis", Type: tText, Listable: true, ReadOnly: true},
			{Key: "mail_out", Label: "Mail im Postausgang", Help: "Mail mit dem Einladungslink", Short: "Mail", Type: tText, Listable: true, ReadOnly: true},
			{Key: "letter_job", Label: "Brief (Auftrag)", Help: "Druckauftrag unter Vorlagen → Aufträge: der Brief mit dem Code (bei zwei Briefen auch der mit dem Link) zum Drucken und Verschicken",
				Short: "Brief", Type: tText, Listable: true, ReadOnly: true},
			{Key: "letter_doc", Label: "Aktenfassung im DMS", Help: "Brief ohne Code", Type: tText, ReadOnly: true},
			{Key: "process_id", Label: "Vorgang", Type: tText, ReadOnly: true, Lookup: lookupProcess},
			{Key: "notified", Label: "Meldung an den Teilnehmer", Help: "Nach dem Einlösen: Mail im Postausgang bzw. Druckauftrag des Briefs „Ihre App wurde eingerichtet“", Short: "Meldung", Type: tText, ReadOnly: true},
			{Key: "redeemed_at", Label: "Eingelöst am", Help: "Die App hat die Einrichtung gemeldet (Rückkanal, Nachricht EINLADUNG)", Short: "Eingelöst", Type: tText, Listable: true, ReadOnly: true},
			{Key: "closed_at", Label: "Erledigt am", Help: "Eingelöst, abgelaufen oder widerrufen – die Einladungsdatei ist gelöscht", Type: tText, ReadOnly: true},
			{Key: "created_at", Label: "Angelegt am", Type: tText, ReadOnly: true},
			{Key: "created_by", Label: "Angelegt von", Type: tText, ReadOnly: true, Lookup: crud.LookupUser},
			{Key: "note", Label: "Bemerkung", Type: tArea, ReadOnly: true, Wide: true},
		},
		Actions: []crud.Action{
			{ActionConfig: metamodel.ActionConfig{Name: "revoke", Label: "Widerrufen", Icon: "icon-x", Record: true,
				Confirm: "Einladung widerrufen? Link und Code werden ungültig, das Gerät der Einladung wird gesperrt."}, Handle: m.invitationRevokeAction},
		},
		// seit 0.16.0: Nachricht EINLADUNG aus der App (Rückkanal)
		Routes: map[string]module.HandlerFunc{"redeem": m.invitationRedeemAction},
		Decorate: func(ctx context.Context, rec crud.Record) error {
			if crud.Str(rec["status"]) != invOpen {
				rec["_hidden_actions"] = []any{"revoke"}
			}
			return nil
		},
		Access: &crud.Access{Object: participantObject, Records: true, CompanyCode: "company_code"},
		CheckRecord: func(ctx context.Context, action string, rec crud.Record) error {
			if action == "delete" || action == "update" {
				return crud.Invalid("Einladungen werden widerrufen, nicht geändert oder gelöscht")
			}
			return requireWrite(ctx, participantObject, action, crud.Str(rec["company_code"]))
		},
	}
}

// inviteRole: Einstellungen der Einladung an der (ersten) Rolle des Teilnehmers.
type inviteRole struct {
	code, channel, template, docType, account, subject, body string
	notify, doneSubject, doneBody                            string
	days                                                     int
	draft                                                    bool
}

func (m *Module) inviteRoleOf(ctx context.Context, cc, pid string) (*inviteRole, error) {
	r, err := m.one(ctx, `SELECT r.code, COALESCE(r.invite_channel, ''), COALESCE(r.invite_template, ''), COALESCE(r.invite_doc_type, ''), COALESCE(r.invite_file_account, ''),
		COALESCE(r.invite_mail_subject, ''), COALESCE(r.invite_mail_body, ''), COALESCE(r.invite_days, 0), COALESCE(r.invite_mail_draft, false),
		COALESCE(r.invite_notify, ''), COALESCE(r.invite_done_subject, ''), COALESCE(r.invite_done_body, '')
		FROM export__participant_role pr JOIN export__role r ON r.company_code = pr.company_code AND r.code = pr.role
		WHERE pr.company_code = ? AND pr.participant_id = ? AND (pr.valid_to IS NULL OR pr.valid_to >= ?) ORDER BY pr.role_no`, cc, pid, m.today())
	if err != nil {
		return nil, err
	}
	ir := &inviteRole{channel: chMailLetter, days: defaultInviteDays, subject: defaultInviteSubject, body: defaultInviteBody,
		notify: notifyMailLetter, doneSubject: defaultDoneSubject, doneBody: defaultDoneBody}
	if r == nil {
		return ir, nil
	}
	ir.code = crud.Str(r[0])
	if c := crud.Str(r[1]); c != "" {
		ir.channel = c
	}
	ir.template, ir.docType, ir.account = crud.Str(r[2]), crud.Str(r[3]), crud.Str(r[4])
	if s := strings.TrimSpace(crud.Str(r[5])); s != "" {
		ir.subject = s
	}
	if s := strings.TrimSpace(crud.Str(r[6])); s != "" {
		ir.body = s
	}
	if d := toInt(r[7]); d > 0 {
		ir.days = d
	}
	ir.draft = crud.AsBool(r[8])
	if c := crud.Str(r[9]); c != "" {
		ir.notify = c
	}
	if s := strings.TrimSpace(crud.Str(r[10])); s != "" {
		ir.doneSubject = s
	}
	if s := strings.TrimSpace(crud.Str(r[11])); s != "" {
		ir.doneBody = s
	}
	return ir, nil
}

// --- Einladen ------------------------------------------------------------------------

// participantInviteAction: ExportParticipant.invite {id, data: {invite_device, invite_process}}.
func (m *Module) participantInviteAction(ctx context.Context, req sdk.Request) (sdk.Response, error) {
	var in recordInput
	if err := sdk.Decode(req.Payload, &in); err != nil {
		return sdk.Response{}, err
	}
	cc, pid, err := splitKey(in.ID, "Teilnehmer")
	if err != nil {
		return sdk.Response{}, err
	}
	if err := requireWrite(ctx, participantObject, "setup", cc); err != nil {
		return sdk.Response{}, err
	}
	devName := firstNonEmpty(strings.TrimSpace(crud.Str(in.Data["invite_device"])), "Handy")
	process := strings.TrimSpace(crud.Str(in.Data["invite_process"]))
	return m.invite(ctx, cc, pid, devName, process, 0)
}

// deviceInviteAction: ExportDevice.invite (seit 0.17.0) – Schlüssel des Geräts erneuern, die
// Einrichtung kommt als Einladung (Link per Mail, Code per Brief) statt als QR-Code am Bildschirm.
func (m *Module) deviceInviteAction(ctx context.Context, req sdk.Request) (sdk.Response, error) {
	cc, pid, no, err := deviceKey(req)
	if err != nil {
		return sdk.Response{}, err
	}
	if err := requireWrite(ctx, participantObject, "setup", cc); err != nil {
		return sdk.Response{}, err
	}
	return m.invite(ctx, cc, pid, "", "", no)
}

// invite: no = 0 legt ein neues Gerät an, sonst bekommt Gerät no einen neuen Schlüssel;
// offene Einladungen dieses Geräts werden dann widerrufen.
func (m *Module) invite(ctx context.Context, cc, pid, devName, process string, no int) (sdk.Response, error) {
	p, err := m.one(ctx, `SELECT name, COALESCE(partner_id, ''), COALESCE(email, ''), status FROM export__participant WHERE company_code = ? AND participant_id = ?`, cc, pid)
	if err != nil {
		return sdk.Response{}, err
	}
	if p == nil {
		return sdk.Response{}, fmt.Errorf("%w: Teilnehmer %s", sdk.ErrNotFound, cc+"|"+pid)
	}
	name, partner, email := crud.Str(p[0]), crud.Str(p[1]), strings.TrimSpace(crud.Str(p[2]))
	if crud.Str(p[3]) == tnLocked {
		return sdk.Response{}, crud.Invalid("%s ist gesperrt", name)
	}
	if partner == "" {
		return sdk.Response{}, crud.Invalid("%s: Geschäftspartner fehlt – er liefert die Anschrift für den Brief", name)
	}
	ir, err := m.inviteRoleOf(ctx, cc, pid)
	if err != nil {
		return sdk.Response{}, err
	}
	pd := reportapi.Partner(ctx, m.services, partner)
	if pd == nil || crud.Str(pd["street"]) == "" || crud.Str(pd["city"]) == "" {
		return sdk.Response{}, crud.Invalid("%s: am Geschäftspartner %s fehlt die Anschrift für den Brief", name, partner)
	}
	if email == "" {
		if c, ok := pd["contact"].(map[string]any); ok {
			email = strings.TrimSpace(crud.Str(c["EMAIL"]))
		}
	}
	channel, notes := ir.channel, []string{}
	if channel == chMailLetter && email == "" {
		channel = chLetterLetter
		notes = append(notes, "keine Mailadresse – zwei Briefe")
	}
	tmpl := ir.template
	if tmpl == "" {
		if opts := reportapi.Templates(ctx, m.services, usageInvite); len(opts) > 0 {
			tmpl = opts[0].Value
		}
	}
	if tmpl == "" {
		return sdk.Response{}, crud.Invalid("Keine Vorlage mit der Verwendung %s (Vorlagen → „Beispiele anlegen …“ legt APP_INVITATION an)", usageInvite)
	}
	if !strings.Contains(tmpl, "|") {
		tmpl += "|de"
	}
	code, err := newInviteCode()
	if err != nil {
		return sdk.Response{}, err
	}

	if no > 0 {
		res, err := m.db.Query(ctx, "SELECT invitation_id FROM export__invitation WHERE company_code = ? AND participant_id = ? AND device_no = ? AND status = ?", cc, pid, no, invOpen)
		if err != nil {
			return sdk.Response{}, err
		}
		for _, r := range res.Rows {
			if _, err := m.closeInvitation(ctx, cc, crud.Str(r[0]), invRevoked, "ersetzt durch eine neue Einladung", false); err != nil {
				return sdk.Response{}, err
			}
		}
	}

	// Gerät und Einladungsdatei
	m.mu.Lock()
	ds, err := m.setupDeviceLink(ctx, cc, pid, no, devName)
	if err != nil {
		m.mu.Unlock()
		return sdk.Response{}, err
	}
	sealed, err := sealInvite(ds.link, code)
	if err != nil {
		m.mu.Unlock()
		return sdk.Response{}, err
	}
	fileID := cm1.NewID()
	path := "i/" + fileID
	w, err := ds.tgt.writer()
	if err == nil {
		err = w.put(path, sealed)
	}
	if err == nil {
		err = m.recordFile(ctx, ds.tgt, path, fileInvitation, "", "", "", "", "application/octet-stream", "", int64(len(sealed)))
	}
	m.mu.Unlock()
	if err != nil {
		return sdk.Response{}, err
	}
	invID, err := m.nextNumber(ctx, "export__invitation", "invitation_id", cc, elPrefix, m.today()[:4])
	if err != nil {
		return sdk.Response{}, err
	}
	validUntil := m.now().AddDate(0, 0, ir.days).Format(time.DateOnly)
	if _, err := m.db.Exec(ctx, `INSERT INTO export__invitation (company_code, invitation_id, participant_id, device_no, channel, status, target, file_path, valid_until,
		process_id, created_at, created_by) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`, cc, invID, pid, ds.devNo, channel, invOpen, ds.tgt.code, path, validUntil,
		nilIfEmpty(process), m.stamp(), nilIfEmpty(userOf(ctx))); err != nil {
		return sdk.Response{}, err
	}
	link := inviteLink{A: ds.tgt.publicURL, I: fileID, N: name}.url(ds.tgt.pwaURL)
	cURL := codeURL(ds.tgt.pwaURL, code)

	mailOut := ""
	// Mail mit dem Link
	if channel == chMailLetter {
		repl := strings.NewReplacer("{link}", link, "{gueltig_bis}", germanDate(validUntil), "{name}", name)
		r, err := m.services.Call(ctx, "MailOutgoing", "compose", map[string]any{"company_code": cc, "partner_id": partner, "recipients": email,
			"subject": repl.Replace(ir.subject), "body": repl.Replace(ir.body), "process_id": process,
			"qr": []any{map[string]any{"text": link, "caption": "Einladungslink"}}, "send": !ir.draft})
		var mr struct {
			OutID   string `json:"out_id"`
			Status  string `json:"status"`
			Message string `json:"message"`
		}
		if err != nil || sdk.Decode(r.Payload, &mr) != nil || mr.OutID == "" {
			channel = chLetterLetter // ohne Mail: der Link kommt per Brief
			notes = append(notes, "Mail nicht angelegt ("+errText(err)+") – zwei Briefe")
		} else {
			mailOut = mr.OutID
			if mr.Status != "SENT" {
				notes = append(notes, mr.Message)
			}
		}
	}
	// Briefe: zum Drucken (mit Code) und Aktenfassung (ohne Code) fürs DMS
	company := reportapi.Company(ctx, m.services, cc)
	sender := map[string]any{"name": crud.Str(company["name"])}
	if cp, ok := company["partner"].(map[string]any); ok {
		if s := reportapi.Partner(ctx, m.services, crud.Str(cp["id"])); s != nil {
			sender = s
		}
	}
	linkQR, err := qrPNG(link)
	if err != nil {
		return sdk.Response{}, err
	}
	codeQR, err := qrPNG(cURL)
	if err != nil {
		return sdk.Response{}, err
	}
	linkBy := "letter"
	if channel == chMailLetter {
		linkBy = "mail"
	}
	letter := func(kind string, masked bool) map[string]any {
		l := map[string]any{"sender": sender, "recipient": letterRecipient(pd), "participant": name, "kind": kind, "valid_until": validUntil,
			"link_by": linkBy, "masked": masked, "invitation": invID}
		if kind == "code" {
			l["subject"] = "Ihre Einladung zur App – Einladungscode"
			l["code_qr"] = "code-" + invID + ".png"
			if !masked {
				l["code"] = code
			}
			if linkBy == "mail" {
				l["link_to"] = email
			}
		} else {
			l["subject"] = "Ihre Einladung zur App – Einladungslink"
			l["link_lines"], l["link_qr"] = linkLines(link, 64), "link-"+invID+".png"
		}
		return l
	}
	files := []any{map[string]any{"name": "link-" + invID + ".png", "content": linkQR}}
	letters := []any{letter("code", false)}
	if channel == chLetterLetter {
		letters = append([]any{letter("link", false)}, letters...)
	}
	data := map[string]any{"format": inviteFormat, "title": "Einladung zur App – " + name, "company": company, "letters": letters,
		"files": append(files, map[string]any{"name": "code-" + invID + ".png", "content": codeQR})}
	out, err := reportapi.Render(ctx, m.services, cc, tmpl, "Einladung "+invID+" für "+name, data)
	if err != nil {
		return sdk.Response{}, m.failInvite(ctx, cc, invID, err)
	}
	upd := map[string]any{"letter_job": crud.Str(out["job_number"]), "channel": channel}
	if mailOut != "" {
		upd["mail_out"] = mailOut
	}

	// Aktenfassung ohne Code
	if ir.docType != "" {
		fileLetters := []any{letter("code", true)}
		if channel == chLetterLetter {
			fileLetters = append([]any{letter("link", false)}, fileLetters...)
		}
		fdata := map[string]any{"format": inviteFormat, "title": "Einladung zur App – " + name + " (Aktenfassung)", "company": company, "letters": fileLetters, "files": files}
		fo, err := reportapi.Render(ctx, m.services, cc, tmpl, "Einladung "+invID+" (Aktenfassung)", fdata)
		var f metamodel.Content
		if err == nil {
			if d, ok := fo["download"]; ok {
				err = sdk.Decode(d, &f)
			}
		}
		if err != nil || f.Content == "" {
			notes = append(notes, fmt.Sprintf("Aktenfassung nicht erzeugt (%v)", firstNonEmpty(errText(err), crud.Str(fo["message"]))))
		} else {
			refs := []any{map[string]any{"object": "BusinessPartner", "key": partner}}
			if process != "" {
				refs = append(refs, map[string]any{"object": "Process", "key": cc + "|" + process})
			}
			r, err := m.services.Call(ctx, "DmsDocument", "store", map[string]any{"company_code": cc, "content": f.Content, "file_name": "Einladung-" + invID + ".pdf",
				"content_type": "application/pdf", "doc_type": ir.docType, "doc_date": m.today(), "title": "Einladung zur App " + invID + " – " + name,
				"partner_id": partner, "file_account": ir.account, "refs": refs, "note": "Aktenfassung ohne Einladungscode"})
			var sr struct {
				Name string `json:"name"`
			}
			if err == nil && sdk.Decode(r.Payload, &sr) == nil {
				upd["letter_doc"] = sr.Name
			} else if !errors.Is(err, sdk.ErrUnimplemented) {
				notes = append(notes, "Aktenfassung nicht im DMS: "+errText(err))
			}
		}
	}

	set, args := []string{}, []any{}
	for k, v := range upd {
		set = append(set, k+" = ?")
		args = append(args, v)
	}
	note := strings.Join(notes, "; ")
	set = append(set, "note = ?")
	args = append(args, nilIfEmpty(note), cc, invID)
	if _, err := m.db.Exec(ctx, "UPDATE export__invitation SET "+strings.Join(set, ", ")+" WHERE company_code = ? AND invitation_id = ?", args...); err != nil {
		return sdk.Response{}, err
	}
	m.participantLog(ctx, cc, pid, fmt.Sprintf("Einladung %s (%s, Gerät %d, gültig bis %s) von %s", invID, optionLabel(inviteChannels, channel), ds.devNo,
		germanDate(validUntil), firstNonEmpty(userOf(ctx), "System")))

	msg := fmt.Sprintf("%s: Einladung %s, gültig bis %s – ", name, invID, germanDate(validUntil))
	if channel == chMailLetter {
		if upd["mail_out"] != nil {
			msg += "Link per Mail " + crud.Str(upd["mail_out"]) + ", "
		}
		msg += "Brief mit dem Code drucken und verschicken"
	} else {
		msg += "zwei Briefe (Link, Code) drucken und getrennt verschicken"
	}
	msg += " (Auftrag " + crud.Str(upd["letter_job"]) + ")"
	if note != "" {
		msg += " – " + note
	}
	resp := map[string]any{"message": msg}
	if d, ok := out["download"]; ok {
		resp["download"] = d
	}
	return sdk.Response{Payload: resp}, nil
}

func errText(err error) string {
	if err == nil {
		return ""
	}
	return strings.TrimPrefix(err.Error(), "invalid argument: ")
}

// failInvite: Brief nicht erzeugt – Einladung widerrufen (Datei weg, Gerät gesperrt).
func (m *Module) failInvite(ctx context.Context, cc, invID string, cause error) error {
	if _, err := m.closeInvitation(ctx, cc, invID, invRevoked, "Brief nicht erzeugt: "+errText(cause), true); err != nil {
		return fmt.Errorf("%v (Widerruf: %v)", cause, err)
	}
	return cause
}

func letterRecipient(p map[string]any) map[string]any {
	r := map[string]any{"street": p["street"], "zip": p["zip"], "city": p["city"]}
	if crud.Str(p["last_name"]) != "" {
		r["persons"] = []any{map[string]any{"title": p["title"], "first_name": p["first_name"], "last_name": p["last_name"], "letter_salutation": p["letter_salutation"]}}
	} else {
		r["name"] = p["name"]
		if s := crud.Str(p["letter_salutation"]); s != "" {
			r["salutation"] = s
		}
	}
	return r
}

func (m *Module) participantLog(ctx context.Context, cc, pid, line string) {
	_, _ = m.db.Exec(ctx, `UPDATE export__participant SET log = CASE WHEN COALESCE(log, '') = '' THEN '' ELSE log || ? END || ? WHERE company_code = ? AND participant_id = ?`,
		"\n", m.stamp()+" "+line, cc, pid)
}

// closeInvitation: Einladungsdatei löschen, Status setzen; lock = Gerät der Einladung sperren.
func (m *Module) closeInvitation(ctx context.Context, cc, invID, status, note string, lock bool) (string, error) {
	r, err := m.one(ctx, `SELECT participant_id, device_no, status, target, COALESCE(file_path, '') FROM export__invitation WHERE company_code = ? AND invitation_id = ?`, cc, invID)
	if err != nil {
		return "", err
	}
	if r == nil {
		return "", fmt.Errorf("%w: Einladung %s", sdk.ErrNotFound, invID)
	}
	if crud.Str(r[2]) != invOpen {
		return "", crud.Invalid("Einladung %s ist nicht mehr offen", invID)
	}
	pid, devNo, target, path := crud.Str(r[0]), toInt(r[1]), crud.Str(r[3]), crud.Str(r[4])
	if path != "" {
		if t, err := m.storeTarget(ctx, cc, target); err == nil {
			if w, err := t.writer(); err == nil {
				if err := w.remove(path); err != nil {
					return "", fmt.Errorf("Einladungsdatei nicht gelöscht: %w", err)
				}
			}
			_, _ = m.db.Exec(ctx, "UPDATE export__store_file SET unused_since = ?, deleted_at = ? WHERE company_code = ? AND target = ? AND path = ?", m.stamp(), m.stamp(), cc, target, path)
		}
	}
	now := m.stamp()
	col := ""
	if status == invRedeemed {
		col = ", redeemed_at = '" + now + "'"
	}
	if _, err := m.db.Exec(ctx, `UPDATE export__invitation SET status = ?, closed_at = ?`+col+`,
		note = CASE WHEN COALESCE(note, '') = '' THEN ? ELSE note || '; ' || ? END WHERE company_code = ? AND invitation_id = ?`,
		status, now, nilIfEmpty(note), note, cc, invID); err != nil {
		return "", err
	}
	m.participantLog(ctx, cc, pid, fmt.Sprintf("Einladung %s %s", invID, optionLabel(invStatus, status)))
	if lock {
		d, err := m.one(ctx, "SELECT status FROM export__device WHERE company_code = ? AND participant_id = ? AND device_no = ?", cc, pid, devNo)
		if err == nil && d != nil && crud.Str(d[0]) == devActive {
			if _, err := m.deviceLockAction(ctx, sdk.Request{Payload: map[string]any{"id": fmt.Sprintf("%s|%s|%d", cc, pid, devNo)}}); err != nil {
				return "", err
			}
		}
	}
	return pid, nil
}

// invitationRevokeAction: ExportInvitation.revoke.
func (m *Module) invitationRevokeAction(ctx context.Context, req sdk.Request) (sdk.Response, error) {
	var in recordInput
	if err := sdk.Decode(req.Payload, &in); err != nil {
		return sdk.Response{}, err
	}
	cc, id, err := splitKey(in.ID, "Einladung")
	if err != nil {
		return sdk.Response{}, err
	}
	if err := requireWrite(ctx, participantObject, "lock", cc); err != nil {
		return sdk.Response{}, err
	}
	if _, err := m.closeInvitation(ctx, cc, id, invRevoked, "widerrufen von "+firstNonEmpty(userOf(ctx), "System"), true); err != nil {
		return sdk.Response{}, err
	}
	return sdk.Response{Payload: map[string]any{"message": "Einladung " + id + " widerrufen – Link und Code sind ungültig, das Gerät ist gesperrt"}}, nil
}

// invitationRedeemAction: ExportInvitation.redeem – Nachricht EINLADUNG aus der App
// {company_code, participant_id, device_no, data: {einladung}}: die offene Einladung des Geräts
// ist eingelöst, ihre Datei wird gelöscht.
func (m *Module) invitationRedeemAction(ctx context.Context, req sdk.Request) (sdk.Response, error) {
	var in struct {
		CompanyCode   string         `json:"company_code"`
		ParticipantID string         `json:"participant_id"`
		DeviceNo      int            `json:"device_no"`
		Data          map[string]any `json:"data"`
	}
	if err := sdk.Decode(req.Payload, &in); err != nil {
		return sdk.Response{}, err
	}
	r, err := m.one(ctx, "SELECT invitation_id FROM export__invitation WHERE company_code = ? AND participant_id = ? AND device_no = ? AND status = ?",
		in.CompanyCode, in.ParticipantID, in.DeviceNo, invOpen)
	if err != nil {
		return sdk.Response{}, err
	}
	if r == nil {
		return sdk.Response{Payload: map[string]any{"message": "keine offene Einladung für dieses Gerät"}}, nil
	}
	id := crud.Str(r[0])
	if _, err := m.closeInvitation(ctx, in.CompanyCode, id, invRedeemed, "", false); err != nil {
		return sdk.Response{}, err
	}
	msg := "Einladung " + id + " eingelöst"
	if n := m.notifyRedeemed(ctx, in.CompanyCode, id); n != "" {
		msg += " – " + n
	}
	return sdk.Response{Payload: map[string]any{"message": msg}}, nil
}

// notifyRedeemed (seit 0.17.0): dem Teilnehmer melden, dass die App mit seiner Einladung
// eingerichtet wurde – war er es nicht, meldet er sich, und die Verwaltung sperrt das Gerät.
// Per Mail (ohne Mailadresse per Brief) bzw. per Brief nach der Rolle; Fehler stehen nur in
// der Bemerkung der Einladung (das Einlösen gilt trotzdem).
func (m *Module) notifyRedeemed(ctx context.Context, cc, invID string) string {
	note, ref := m.sendRedeemedNotice(ctx, cc, invID)
	if note == "" {
		return ""
	}
	_, _ = m.db.Exec(ctx, `UPDATE export__invitation SET notified = ?, note = CASE WHEN COALESCE(note, '') = '' THEN ? ELSE note || '; ' || ? END
		WHERE company_code = ? AND invitation_id = ?`, nilIfEmpty(ref), note, note, cc, invID)
	return note
}

func (m *Module) sendRedeemedNotice(ctx context.Context, cc, invID string) (note, ref string) {
	r, err := m.one(ctx, `SELECT i.participant_id, i.device_no, COALESCE(i.process_id, ''), p.name, COALESCE(p.partner_id, ''), COALESCE(p.email, ''), COALESCE(d.name, '')
		FROM export__invitation i JOIN export__participant p ON p.company_code = i.company_code AND p.participant_id = i.participant_id
		LEFT JOIN export__device d ON d.company_code = i.company_code AND d.participant_id = i.participant_id AND d.device_no = i.device_no
		WHERE i.company_code = ? AND i.invitation_id = ?`, cc, invID)
	if err != nil || r == nil {
		return "Meldung nicht gesendet: " + firstNonEmpty(errText(err), "Einladung fehlt"), ""
	}
	pid, devNo, process, name, partner, email, devName := crud.Str(r[0]), toInt(r[1]), crud.Str(r[2]), crud.Str(r[3]), crud.Str(r[4]), strings.TrimSpace(crud.Str(r[5])), crud.Str(r[6])
	ir, err := m.inviteRoleOf(ctx, cc, pid)
	if err != nil {
		return "Meldung nicht gesendet: " + errText(err), ""
	}
	if ir.notify == notifyNone || partner == "" {
		return "", ""
	}
	pd := reportapi.Partner(ctx, m.services, partner)
	if email == "" && pd != nil {
		if c, ok := pd["contact"].(map[string]any); ok {
			email = strings.TrimSpace(crud.Str(c["EMAIL"]))
		}
	}
	when := m.now().Format("02.01.2006 um 15:04 Uhr")
	dev := firstNonEmpty(devName, fmt.Sprintf("Gerät %d", devNo))
	if ir.notify == notifyMailLetter && email != "" {
		repl := strings.NewReplacer("{datum}", when, "{geraet}", dev, "{name}", name)
		res, err := m.services.Call(ctx, "MailOutgoing", "compose", map[string]any{"company_code": cc, "partner_id": partner, "recipients": email,
			"subject": repl.Replace(ir.doneSubject), "body": repl.Replace(ir.doneBody), "process_id": process, "send": !ir.draft})
		var mr struct {
			OutID string `json:"out_id"`
		}
		if err == nil && sdk.Decode(res.Payload, &mr) == nil && mr.OutID != "" {
			m.participantLog(ctx, cc, pid, "Meldung „App eingerichtet“ per Mail "+mr.OutID)
			return "Meldung per Mail " + mr.OutID, mr.OutID
		}
		note = "Meldung per Mail nicht angelegt (" + errText(err) + "), "
	}
	if pd == nil || crud.Str(pd["street"]) == "" {
		return note + "Meldung per Brief nicht möglich: Anschrift fehlt", ""
	}
	tmpl := ir.template
	if tmpl == "" {
		if opts := reportapi.Templates(ctx, m.services, usageInvite); len(opts) > 0 {
			tmpl = opts[0].Value
		}
	}
	if tmpl == "" {
		return note + "Meldung per Brief nicht möglich: keine Vorlage " + usageInvite, ""
	}
	if !strings.Contains(tmpl, "|") {
		tmpl += "|de"
	}
	company := reportapi.Company(ctx, m.services, cc)
	sender := map[string]any{"name": crud.Str(company["name"])}
	if cp, ok := company["partner"].(map[string]any); ok {
		if s := reportapi.Partner(ctx, m.services, crud.Str(cp["id"])); s != nil {
			sender = s
		}
	}
	letter := map[string]any{"sender": sender, "recipient": letterRecipient(pd), "participant": name, "kind": "done", "invitation": invID,
		"subject": "Ihre App wurde eingerichtet", "redeemed_at": m.now().Format(time.DateOnly), "redeemed_time": m.now().Format("15:04"), "device": dev}
	data := map[string]any{"format": inviteFormat, "title": "App eingerichtet – " + name, "company": company, "letters": []any{letter}}
	out, err := reportapi.Render(ctx, m.services, cc, tmpl, "Einladung "+invID+" eingelöst – "+name, data)
	if err != nil {
		return note + "Meldung per Brief nicht erzeugt: " + errText(err), ""
	}
	job := crud.Str(out["job_number"])
	if ir.docType != "" {
		var f metamodel.Content
		if d, ok := out["download"]; ok && sdk.Decode(d, &f) == nil && f.Content != "" {
			refs := []any{map[string]any{"object": "BusinessPartner", "key": partner}}
			if process != "" {
				refs = append(refs, map[string]any{"object": "Process", "key": cc + "|" + process})
			}
			_, _ = m.services.Call(ctx, "DmsDocument", "store", map[string]any{"company_code": cc, "content": f.Content, "file_name": "Einladung-" + invID + "-eingerichtet.pdf",
				"content_type": "application/pdf", "doc_type": ir.docType, "doc_date": m.today(), "title": "App eingerichtet " + invID + " – " + name,
				"partner_id": partner, "file_account": ir.account, "refs": refs})
		}
	}
	m.participantLog(ctx, cc, pid, "Meldung „App eingerichtet“ per Brief (Auftrag "+job+")")
	return note + "Meldung per Brief: Auftrag " + job + " drucken und verschicken", job
}

// expireInvitations: abgelaufene offene Einladungen schließen (Zeitgeber). Das Gerät bleibt –
// ohne Rückkanal weiß der Server nicht, ob es eingerichtet wurde; die Datei ist weg.
func (m *Module) expireInvitations(ctx context.Context) (int, error) {
	res, err := m.db.Query(ctx, "SELECT company_code, invitation_id FROM export__invitation WHERE status = ? AND valid_until < ?", invOpen, m.today())
	if err != nil {
		return 0, err
	}
	n := 0
	for _, r := range res.Rows {
		if _, err := m.closeInvitation(ctx, crud.Str(r[0]), crud.Str(r[1]), invExpired, "abgelaufen (Einrichtung nicht gemeldet)", false); err != nil {
			return n, err
		}
		n++
	}
	return n, nil
}

// --- PIN in der App (seit 0.17.0) ------------------------------------------------------

// Vorgaben, wenn die Rolle nichts angibt.
const (
	defaultPinLength   = 6
	defaultPinAttempts = 5
	defaultPinLockMin  = 5
)

// pinRules: Regeln für die App (Startdatei, teilnehmer.pin): Mindestlänge, Fehlversuche bis
// zum Löschen der Schlüssel, Minuten im Hintergrund bis zur erneuten Abfrage.
func pinRules(length, attempts, lockMin int) map[string]any {
	if length <= 0 {
		length = defaultPinLength
	}
	if attempts <= 0 {
		attempts = defaultPinAttempts
	}
	if lockMin <= 0 {
		lockMin = defaultPinLockMin
	}
	return map[string]any{"laenge": length, "versuche": attempts, "sperre_min": lockMin}
}

func minPositive(a, b int) int {
	switch {
	case b <= 0:
		return a
	case a <= 0:
		return b
	default:
		return min(a, b)
	}
}
