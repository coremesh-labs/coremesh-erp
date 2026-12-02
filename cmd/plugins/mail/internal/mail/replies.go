package mail

import (
	"context"
	"fmt"
	"strings"

	"github.com/coremesh-labs/coremesh/pkg/sdk/crud"
)

// Antworten selbst ablegen (seit 0.10.0): eine empfangene Mail, die auf eine Mail
// mit Vorgang antwortet (In-Reply-To = gesendete Mail aus dem Postausgang oder eine
// schon zum Vorgang abgelegte Mail), geht beim Abruf zum selben Vorgang
// (und Vertrag). Abschaltbar am Postfach (no_reply_file). Lesebestätigungen sind keine
// Antworten (seit 0.16.0) – die ordnet scanMDN der gesendeten Mail zu.

// fileReplies: offene Antworten eines Postfachs ablegen; Anzahl abgelegt.
func (m *Module) fileReplies(ctx context.Context, b *box) (int, error) {
	if !b.ReplyFile || b.DocType == "" || !m.available(ctx, "Process") {
		return 0, nil
	}
	res, err := m.db.Query(ctx, `SELECT msg_id, in_reply_to FROM mail__message WHERE company_code = ? AND mailbox = ? AND parent_id IS NULL
		AND direction = ? AND in_reply_to IS NOT NULL AND COALESCE(plan_action, '') = ''
		AND NOT EXISTS (SELECT 1 FROM mail__part p WHERE p.company_code = mail__message.company_code AND p.msg_id = mail__message.msg_id AND p.content_type = ?)`,
		b.CC, b.Code, dirIn, ctMDN)
	if err != nil {
		return 0, err
	}
	n := 0
	for _, r := range res.Rows {
		msgID, irt := crud.Str(r[0]), crud.Str(r[1])
		proc, contract, via, err := m.replyTarget(ctx, b.CC, irt)
		if err != nil || proc == "" {
			continue
		}
		row, err := m.loadMessage(ctx, b.CC+"|"+msgID)
		if err != nil {
			continue
		}
		d := map[string]any{"sel_process": proc, "sel_note": "Antwort auf " + via,
			reactionKey: "Antwort per Mail von " + firstNonEmpty(row.SenderName, row.SenderEmail) + ": " + row.Subject}
		if contract != "" {
			d["sel_contract"] = contract
		}
		if row.Partner != "" {
			d["sel_partner"] = row.Partner
		}
		if _, err := m.assign(ctx, b, row, actAssign, d); err != nil {
			m.log.Warn("Antwort ablegen", "message", b.CC+"|"+msgID, "process", proc, "error", err)
			continue
		}
		n++
	}
	return n, nil
}

// replyTarget: Vorgang und Vertrag der Mail, auf die geantwortet wird.
func (m *Module) replyTarget(ctx context.Context, cc, irt string) (proc, contract, via string, err error) {
	o, err := m.one(ctx, `SELECT out_id, COALESCE(process_id, ''), COALESCE(contract_id, '') FROM mail__outgoing
		WHERE company_code = ? AND message_ident = ? AND status = ? AND process_id IS NOT NULL`, cc, irt, outSent)
	if err != nil {
		return "", "", "", err
	}
	if o != nil {
		return crud.Str(o[1]), crud.Str(o[2]), "gesendete Mail " + crud.Str(o[0]), nil
	}
	s, err := m.one(ctx, `SELECT COALESCE(refs, ''), COALESCE(subject, '') FROM mail__seen WHERE company_code = ? AND message_ident = ? AND decision = ?
		ORDER BY decided_at DESC`, cc, irt, decDone)
	if err != nil || s == nil {
		return "", "", "", err
	}
	for _, ref := range strings.Split(crud.Str(s[0]), ",") {
		ref = strings.TrimSpace(ref)
		if id, ok := strings.CutPrefix(ref, "Process "); ok && proc == "" {
			proc = id
		}
		if id, ok := strings.CutPrefix(ref, "Contract "); ok && contract == "" {
			contract = id
		}
	}
	return proc, contract, fmt.Sprintf("„%s“", crud.Str(s[1])), nil
}
