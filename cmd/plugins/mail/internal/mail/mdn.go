package mail

import (
	"bufio"
	"bytes"
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/coremesh-labs/coremesh-erp/pkg/mailbox"
	"github.com/coremesh-labs/coremesh/pkg/sdk"
	"github.com/coremesh-labs/coremesh/pkg/sdk/crud"
)

// Lesebestätigung per Mail (seit 0.7.0): Das Programm des Empfängers schickt auf
// Disposition-Notification-To eine Mail mit einem Teil message/disposition-notification
// (RFC 8098). Sie nennt die Message-ID der gesendeten Mail (Original-Message-ID). Der Abruf
// ordnet sie zu: an der gesendeten Mail „Gelesen am“ (Zeitpunkt der Bestätigung), von wem,
// Vermerk; im Verlauf des Vorgangs; in der Notiz des Dokuments im DMS (Protokoll).

const (
	ctMDN   = "message/disposition-notification"
	mdnDays = 120 // so weit zurück sucht der Abruf unzugeordnete Lesebestätigungen
)

type mdnInfo struct {
	Original, Disposition, Recipient string
}

// parseMDN: Felder des Teils message/disposition-notification.
func parseMDN(data []byte) mdnInfo {
	var i mdnInfo
	sc := bufio.NewScanner(bytes.NewReader(data))
	for sc.Scan() {
		k, v, ok := strings.Cut(sc.Text(), ":")
		if !ok {
			continue
		}
		v = strings.TrimSpace(v)
		switch strings.ToLower(strings.TrimSpace(k)) {
		case "original-message-id":
			i.Original = strings.Trim(v, "<> ")
		case "disposition":
			i.Disposition = v
		case "final-recipient", "original-recipient":
			if i.Recipient == "" {
				_, addr, _ := strings.Cut(v, ";")
				i.Recipient = strings.TrimSpace(addr)
			}
		}
	}
	return i
}

// mdnText: Disposition als Text, z. B. „manual-action/MDN-sent-manually; displayed“ → „gelesen“.
func mdnText(disp string) string {
	_, typ, _ := strings.Cut(disp, ";")
	typ = strings.ToLower(strings.TrimSpace(typ))
	if i := strings.IndexAny(typ, "/ "); i >= 0 {
		typ = typ[:i]
	}
	switch typ {
	case "displayed":
		return "gelesen"
	case "deleted":
		return "ungelesen gelöscht"
	case "dispatched", "processed":
		return "verarbeitet, nicht unbedingt gelesen"
	case "":
		return "bestätigt"
	}
	return typ
}

// scanMDN: unzugeordnete Lesebestätigungen im Eingang den gesendeten Mails zuordnen.
func (m *Module) scanMDN(ctx context.Context) (int, error) {
	since := m.now().AddDate(0, 0, -mdnDays).UTC().Format(time.RFC3339)
	res, err := m.db.Query(ctx, `SELECT DISTINCT g.company_code, g.msg_id, g.seen_id, COALESCE(g.mail_date, ''), COALESCE(g.sender_email, '') FROM mail__message g
		JOIN mail__part p ON p.company_code = g.company_code AND p.msg_id = g.msg_id
		WHERE p.content_type = ? AND g.parent_id IS NULL AND g.direction = ? AND COALESCE(g.fetched_at, '') >= ?
		AND NOT EXISTS (SELECT 1 FROM mail__outgoing o WHERE o.company_code = g.company_code AND o.mdn_msg = g.msg_id)`, ctMDN, dirIn, since)
	if err != nil {
		return 0, err
	}
	n := 0
	for _, r := range res.Rows {
		cc, msgID, seen, date, from := crud.Str(r[0]), crud.Str(r[1]), crud.Str(r[2]), crud.Str(r[3]), crud.Str(r[4])
		_, raw, err := m.parsed(ctx, &msgRow{CC: cc, Seen: seen})
		if err != nil {
			continue
		}
		pm, err := mailbox.Parse(raw, mailbox.Options{})
		if err != nil {
			continue
		}
		var info mdnInfo
		for _, p := range pm.Parts {
			if strings.EqualFold(p.ContentType, ctMDN) {
				info = parseMDN(p.Data)
			}
		}
		orig := firstNonEmpty(info.Original, pm.InReplyTo)
		if orig == "" {
			continue
		}
		if date == "" {
			date = m.stamp()
		}
		note := mdnText(info.Disposition)
		by := firstNonEmpty(info.Recipient, from)
		up, err := m.db.Exec(ctx, `UPDATE mail__outgoing SET mdn_at = ?, mdn_by = ?, mdn_note = ?, mdn_msg = ? WHERE company_code = ? AND message_ident = ? AND mdn_msg IS NULL`,
			date, nilIfEmpty(by), note, msgID, cc, orig)
		if err != nil {
			return n, err
		}
		if up.RowsAffected == 0 {
			continue
		}
		n++
		o, err := m.one(ctx, "SELECT out_id, COALESCE(process_id, ''), COALESCE(subject, ''), COALESCE(recipients, ''), mailbox FROM mail__outgoing WHERE company_code = ? AND message_ident = ?", cc, orig)
		if err != nil || o == nil {
			continue
		}
		_, _ = m.db.Exec(ctx, "UPDATE mail__message SET reason = ? WHERE company_code = ? AND msg_id = ?", "Lesebestätigung zu "+crud.Str(o[0]), cc, msgID)
		m.syncProtocol(ctx, cc, crud.Str(o[0]))
		if filed, err := m.fileMDN(ctx, cc, msgID, crud.Str(o[0])); err != nil {
			m.log.Warn("Lesebestätigung ablegen", "message", cc+"|"+msgID, "error", err)
		} else if filed {
			continue // Verlauf im Vorgang schreibt das Ablegen (mit dem Dokument)
		}
		if proc := crud.Str(o[1]); proc != "" && m.available(ctx, "Process") {
			if b, err := m.loadBox(ctx, cc, crud.Str(o[4]), false); err == nil {
				t, _ := time.Parse(time.RFC3339, date)
				text := fmt.Sprintf("Lesebestätigung (%s): E-Mail an %s\nBetreff: %s", note, crud.Str(o[3]), crud.Str(o[2]))
				if _, err := m.services.Call(ctx, "Process", "mailEntry", map[string]any{"company_code": cc, "object_id": proc, "kind": b.EntryKind,
					"text": text, "author": by, "ref": "mailmdn:" + crud.Str(o[0]), "event_at": eventAt(t)}); err != nil {
					m.log.Debug("Lesebestätigung im Vorgang", "process", proc, "error", err)
				}
			}
		}
	}
	m.fileOpenMDNs(ctx)
	return n, nil
}

// fileOpenMDNs: schon zugeordnete Lesebestätigungen, die noch in der Liste stehen
// (z. B. vor 0.9.1 eingegangen oder Ablegen fehlgeschlagen), nachträglich ablegen.
func (m *Module) fileOpenMDNs(ctx context.Context) {
	res, err := m.db.Query(ctx, `SELECT o.company_code, o.mdn_msg, o.out_id FROM mail__outgoing o
		JOIN mail__message g ON g.company_code = o.company_code AND g.msg_id = o.mdn_msg AND g.parent_id IS NULL`)
	if err != nil {
		m.log.Warn("Lesebestätigungen nachträglich ablegen", "error", err)
		return
	}
	for _, r := range res.Rows {
		if _, err := m.fileMDN(ctx, crud.Str(r[0]), crud.Str(r[1]), crud.Str(r[2])); err != nil {
			m.log.Warn("Lesebestätigung ablegen", "message", crud.Str(r[0])+"|"+crud.Str(r[1]), "error", err)
		}
	}
}

// fileAccountKey: interne Angabe an assign – Ablage der Mail im DMS (nicht im Formular).
const fileAccountKey = "_file_account"

// fileMDN (seit 0.9.1): eine zugeordnete Lesebestätigung selbst ablegen, wenn das
// Postfach es vorsieht – zum Vorgang/Vertrag der gesendeten Mail, sonst in deren Ablage.
func (m *Module) fileMDN(ctx context.Context, cc, msgID, outID string) (bool, error) {
	row, err := m.loadMessage(ctx, cc+"|"+msgID)
	if err != nil {
		return false, nil // schon abgelegt bzw. nicht mehr in der Liste
	}
	b, err := m.loadBox(ctx, cc, row.Mailbox, false)
	if err != nil || !b.MDNFile || b.DocType == "" {
		return false, err
	}
	o, err := m.one(ctx, `SELECT COALESCE(process_id, ''), COALESCE(contract_id, ''), COALESCE(document_id, ''), COALESCE(partner_id, '')
		FROM mail__outgoing WHERE company_code = ? AND out_id = ?`, cc, outID)
	if err != nil || o == nil {
		return false, err
	}
	proc, contract, doc := crud.Str(o[0]), crud.Str(o[1]), crud.Str(o[2])
	d := map[string]any{quietKey: "1", "sel_note": "Lesebestätigung zu " + outID, "sel_partner": firstNonEmpty(row.Partner, crud.Str(o[3]))}
	if contract != "" {
		d["sel_contract"] = contract
	}
	a := actDMS
	if proc != "" && m.available(ctx, "Process") {
		a, d["sel_process"] = actAssign, proc
	} else {
		if doc == "" {
			return false, nil // gesendete Mail noch nicht im DMS: Ablage unbekannt
		}
		acc, err := m.docFileAccount(ctx, doc)
		if err != nil || acc == "" {
			return false, err
		}
		d[fileAccountKey] = acc
	}
	if _, err := m.assign(ctx, b, row, a, d); err != nil {
		return false, err
	}
	return true, nil
}

// docFileAccount: Ablage eines DMS-Dokuments.
func (m *Module) docFileAccount(ctx context.Context, id string) (string, error) {
	resp, err := m.services.Call(ctx, "DmsDocument", "get", map[string]any{"id": id})
	if err != nil {
		return "", err
	}
	var d struct {
		FileAccount string `json:"file_account"`
	}
	_ = sdk.Decode(resp.Payload, &d)
	return d.FileAccount, nil
}

// protocol: Versand und Bestätigungen einer gesendeten Mail als Text (Postausgang, DMS-Notiz).
func protocol(rec crud.Record) string {
	at := func(k string) string {
		if d, err := time.Parse(time.RFC3339, crud.Str(rec[k])); err == nil {
			return germanTime(d)
		}
		return crud.Str(rec[k])
	}
	var l []string
	if crud.Str(rec["sent_at"]) == "" {
		return ""
	}
	l = append(l, fmt.Sprintf("%s gesendet an %s (Message-ID %s)", at("sent_at"), crud.Str(rec["recipients"]), crud.Str(rec["message_ident"])))
	if d := crud.Str(rec["document_name"]); d != "" {
		l = append(l, "im DMS abgelegt: "+d)
	} else {
		l = append(l, "noch nicht im DMS abgelegt")
	}
	if crud.Str(rec["mdn_at"]) != "" {
		s := fmt.Sprintf("%s Lesebestätigung per Mail: %s", at("mdn_at"), firstNonEmpty(crud.Str(rec["mdn_note"]), "bestätigt"))
		if by := crud.Str(rec["mdn_by"]); by != "" {
			s += " (" + by + ")"
		}
		l = append(l, s)
	} else if crud.Str(rec["status"]) == outSent {
		l = append(l, "Lesebestätigung per Mail: keine")
	}
	switch {
	case crud.Str(rec["confirmed_at"]) != "" && crud.Str(rec["confirm_note"]) != "":
		l = append(l, fmt.Sprintf("%s Link aufgerufen, vermutlich automatisch: %s", at("confirmed_at"), crud.Str(rec["confirm_note"])))
	case crud.Str(rec["confirmed_at"]) != "":
		l = append(l, fmt.Sprintf("%s Empfang über den Link bestätigt", at("confirmed_at")))
	case crud.Str(rec["track_id"]) != "":
		l = append(l, "Empfangsbestätigung über den Link: offen")
	}
	return strings.Join(l, "\n")
}

var protocolCols = []string{"status", "sent_at", "recipients", "message_ident", "document_id", "document_name", "mdn_at", "mdn_by", "mdn_note", "confirmed_at", "confirm_note", "track_id"}

func (m *Module) protocolOf(ctx context.Context, cc, outID string) (crud.Record, error) {
	r, err := m.one(ctx, "SELECT "+strings.Join(protocolCols, ", ")+" FROM mail__outgoing WHERE company_code = ? AND out_id = ?", cc, outID)
	if err != nil || r == nil {
		return nil, err
	}
	rec := crud.Record{}
	for i, c := range protocolCols {
		rec[c] = r[i]
	}
	return rec, nil
}

// syncProtocol: Protokoll in die Notiz des Dokuments im DMS (falls abgelegt).
func (m *Module) syncProtocol(ctx context.Context, cc, outID string) {
	rec, err := m.protocolOf(ctx, cc, outID)
	if err != nil || rec == nil || crud.Str(rec["document_id"]) == "" {
		return
	}
	note := "Versandprotokoll " + outID + "\n" + protocol(rec)
	if _, err := m.services.Call(ctx, "DmsDocument", "update", map[string]any{"id": crud.Str(rec["document_id"]), "data": map[string]any{"note": note}}); err != nil &&
		!strings.Contains(err.Error(), sdk.ErrUnimplemented.Error()) {
		m.log.Warn("Versandprotokoll im DMS", "out", cc+"|"+outID, "error", err)
	}
}
