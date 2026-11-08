package mail

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/coremesh-labs/coremesh/pkg/sdk"
	"github.com/coremesh-labs/coremesh/pkg/sdk/crud"
	"github.com/coremesh-labs/coremesh/pkg/sdk/metamodel"
)

// Gedächtnis (MailSeen) und Löschen in zwei Schritten (Konzept 6): vormerken
// (Entscheidung bzw. hier von Hand), dann „Im Postfach löschen“ – in den Papierkorb.

var decisionOptions = []metamodel.Option{
	{Value: decOpen, Label: "in der Liste", Tone: metamodel.ToneInfo},
	{Value: decDone, Label: "verarbeitet", Tone: metamodel.ToneSuccess},
	{Value: decIrrelevant, Label: "irrelevant", Tone: metamodel.ToneMuted},
	{Value: decDuplicate, Label: "doppelt (anderer Ordner)", Tone: metamodel.ToneMuted},
	{Value: decGone, Label: "im Postfach nicht mehr vorhanden", Tone: metamodel.ToneMuted},
}

var deleteOptions = []metamodel.Option{
	{Value: delNone, Label: "–", Tone: metamodel.ToneMuted},
	{Value: delMarked, Label: "zum Löschen vorgemerkt", Tone: metamodel.ToneAttention},
	{Value: delDone, Label: "im Papierkorb", Tone: metamodel.ToneSuccess},
	{Value: delFailed, Label: "Löschen fehlgeschlagen", Tone: metamodel.ToneDanger},
	{Value: delMove, Label: "zum Verschieben vorgemerkt", Tone: metamodel.ToneAttention},
	{Value: delMoved, Label: "in den Ordner für Abgelegtes verschoben", Tone: metamodel.ToneSuccess},
}

func (m *Module) seen() *crud.Entity {
	return &crud.Entity{
		Object: seenObject, Title: "Gedächtnis (entschiedene Mails)", Icon: "icon-archive", Table: "mail__seen", Section: "Posteingang", ReadOnly: true,
		Keys: []string{"company_code", "seen_id"}, Order: "company_code, mail_date DESC, seen_id", TitleField: "subject",
		Filters: []string{"company_code", "mailbox", "folder", "decision", "delete_status"}, Search: []string{"sender", "subject", "message_ident", "refs"},
		Fields: []crud.Field{
			{Key: "company_code", Label: "Buchungskreis", Short: "BuKr", Type: tText, ReadOnly: true, Lookup: lookupCC},
			{Key: "seen_id", Label: "ID", Type: tText, ReadOnly: true},
			{Key: "datum", Label: "Datum", Type: tText, ReadOnly: true, Virtual: true, Listable: true},
			{Key: "sender", Label: "Von", Type: tText, ReadOnly: true, Listable: true},
			{Key: "subject", Label: "Betreff", Type: tText, ReadOnly: true, Listable: true, Wide: true},
			{Key: "folder", Label: "Ordner", Type: tText, ReadOnly: true, Listable: true},
			{Key: "decision", Label: "Entscheidung", Type: tSel, ReadOnly: true, Listable: true, Options: decisionOptions},
			{Key: "delete_status", Label: "Im Postfach", Short: "Postfach", Type: tSel, ReadOnly: true, Listable: true, Options: deleteOptions},
			{Key: "refs", Label: "Zugeordnet zu", Type: tText, ReadOnly: true, Listable: true},
			{Key: "documents", Label: "Dokumente im DMS", Type: tText, ReadOnly: true},
			{Key: "reason", Label: "Grund", Type: tText, ReadOnly: true},
			{Key: "delete_reason", Label: "Grund für das Löschen", Type: tText, ReadOnly: true},
			{Key: "deleted_at", Label: "In den Papierkorb am", Type: tText, ReadOnly: true},
			{Key: "delete_error", Label: "Fehler beim Löschen", Type: tText, ReadOnly: true},
			{Key: "decided_at", Label: "Entschieden am", Type: tText, ReadOnly: true},
			{Key: "decided_by", Label: "Entschieden von", Type: tText, ReadOnly: true},
			{Key: "mailbox", Label: "Postfach", Type: tText, ReadOnly: true, Lookup: lookupMailbox},
			{Key: "mail_date", Label: "Datum (UTC)", Type: tText, ReadOnly: true},
			{Key: "message_ident", Label: "Message-ID", Type: tText, ReadOnly: true},
			{Key: "provider_id", Label: "Kennung beim Anbieter", Type: tText, ReadOnly: true},
			{Key: "uid", Label: "UID im Ordner", Type: tNum, ReadOnly: true},
			{Key: "uid_validity", Label: "UIDVALIDITY", Type: tNum, ReadOnly: true},
			{Key: "duplicate_of", Label: "Doppelt zu", Type: tText, ReadOnly: true},
			{Key: "first_seen_at", Label: "Zuerst abgerufen", Type: tText, ReadOnly: true},
		},
		Actions: []crud.Action{
			{ActionConfig: metamodel.ActionConfig{Name: "mark", Label: "Zum Löschen vormerken", Icon: "icon-flag", Record: true, Bulk: true}, Handle: m.markAction(true)},
			{ActionConfig: metamodel.ActionConfig{Name: "markMove", Label: "Zum Verschieben vormerken", Icon: "icon-folder", Record: true, Bulk: true},
				Handle: m.markMoveAction},
			{ActionConfig: metamodel.ActionConfig{Name: "unmark", Label: "Vormerkung zurücknehmen", Icon: "icon-undo", Record: true, Bulk: true}, Handle: m.markAction(false)},
			{ActionConfig: metamodel.ActionConfig{Name: "trash", Label: "Im Postfach löschen", Icon: "icon-trash", Record: true, Bulk: true,
				Confirm: "Die Mail im Postfach in den Papierkorb verschieben? Dort lässt sie sich noch zurückholen."}, Handle: m.trashAction},
			{ActionConfig: metamodel.ActionConfig{Name: "reopen", Label: "Wieder in die Liste", Icon: "icon-refresh", Record: true, Bulk: true,
				Confirm: "Die Entscheidung vergessen? Die Mail kommt beim nächsten Abruf wieder in die Liste (sofern noch im Postfach)."}, Handle: m.reopenAction},
		},
		Decorate: func(ctx context.Context, rec crud.Record) error {
			if t, err := time.Parse(time.RFC3339, crud.Str(rec["mail_date"])); err == nil {
				rec["datum"] = germanTime(t)
			}
			return nil
		},
		Access: access(),
	}
}

type seenRow struct {
	CC, ID, Mailbox, Folder, Decision, Delete, Provider string
	UID, Validity                                       int64
}

func (m *Module) loadSeen(ctx context.Context, id string) (*seenRow, error) {
	cc, sid, err := splitKey(id, "Mail im Gedächtnis")
	if err != nil {
		return nil, err
	}
	r, err := m.one(ctx, "SELECT mailbox, folder, decision, delete_status, COALESCE(provider_id, ''), uid, uid_validity FROM mail__seen WHERE company_code = ? AND seen_id = ?", cc, sid)
	if err != nil {
		return nil, err
	}
	if r == nil {
		return nil, crud.Invalid("Mail %s nicht im Gedächtnis", sid)
	}
	return &seenRow{CC: cc, ID: sid, Mailbox: crud.Str(r[0]), Folder: crud.Str(r[1]), Decision: crud.Str(r[2]), Delete: crud.Str(r[3]),
		Provider: crud.Str(r[4]), UID: int64(toInt(r[5])), Validity: int64(toInt(r[6]))}, nil
}

func (m *Module) markAction(mark bool) func(ctx context.Context, req sdk.Request) (sdk.Response, error) {
	return func(ctx context.Context, req sdk.Request) (sdk.Response, error) {
		var in recordInput
		if err := sdk.Decode(req.Payload, &in); err != nil {
			return sdk.Response{}, err
		}
		s, err := m.loadSeen(ctx, in.ID)
		if err != nil {
			return sdk.Response{}, err
		}
		if err := requireWrite(ctx, seenObject, "mark", s.CC); err != nil {
			return sdk.Response{}, err
		}
		if !mark {
			if s.Delete != delMarked && s.Delete != delFailed && s.Delete != delMove {
				return sdk.Response{}, crud.Invalid("Mail ist nicht zum Löschen vorgemerkt")
			}
			_, err := m.db.Exec(ctx, "UPDATE mail__seen SET delete_status = ?, delete_reason = NULL, delete_error = NULL WHERE company_code = ? AND seen_id = ?", delNone, s.CC, s.ID)
			return sdk.Response{Payload: map[string]any{"message": "Vormerkung zurückgenommen"}}, err
		}
		b, err := m.loadBox(ctx, s.CC, s.Mailbox, false)
		if err != nil {
			return sdk.Response{}, err
		}
		switch {
		case s.Decision == decOpen:
			return sdk.Response{}, crud.Invalid("Erst entscheiden (die Mail steht noch in der Liste)")
		case s.Delete == delDone:
			return sdk.Response{}, crud.Invalid("Mail ist schon im Papierkorb")
		case s.Delete == delMoved:
			return sdk.Response{}, crud.Invalid("Mail liegt schon im Ordner %s – dort im Mailprogramm löschen", firstNonEmpty(b.FileFolder, "für Abgelegtes"))
		}
		_, err = m.db.Exec(ctx, "UPDATE mail__seen SET delete_status = ?, delete_reason = ?, delete_error = NULL WHERE company_code = ? AND seen_id = ?",
			delMarked, "von Hand", s.CC, s.ID)
		return sdk.Response{Payload: map[string]any{"message": "Zum Löschen vorgemerkt" + deleteHint(b)}}, err
	}
}

func (m *Module) reopenAction(ctx context.Context, req sdk.Request) (sdk.Response, error) {
	var in recordInput
	if err := sdk.Decode(req.Payload, &in); err != nil {
		return sdk.Response{}, err
	}
	s, err := m.loadSeen(ctx, in.ID)
	if err != nil {
		return sdk.Response{}, err
	}
	if err := requireWrite(ctx, seenObject, "reopen", s.CC); err != nil {
		return sdk.Response{}, err
	}
	if s.Decision != decIrrelevant {
		return sdk.Response{}, crud.Invalid("Nur irrelevante Mails kommen wieder in die Liste (verarbeitete stehen im DMS)")
	}
	if s.Delete == delDone {
		return sdk.Response{}, crud.Invalid("Mail ist im Papierkorb – erst im Postfach zurückholen")
	}
	_, err = m.db.Exec(ctx, "DELETE FROM mail__seen WHERE company_code = ? AND (seen_id = ? OR duplicate_of = ?)", s.CC, s.ID, s.ID)
	return sdk.Response{Payload: map[string]any{"message": "Vergessen – die Mail kommt beim nächsten Abruf wieder in die Liste"}}, err
}

func (m *Module) trashAction(ctx context.Context, req sdk.Request) (sdk.Response, error) {
	var in recordInput
	if err := sdk.Decode(req.Payload, &in); err != nil {
		return sdk.Response{}, err
	}
	s, err := m.loadSeen(ctx, in.ID)
	if err != nil {
		return sdk.Response{}, err
	}
	if err := requireWrite(ctx, seenObject, "trash", s.CC); err != nil {
		return sdk.Response{}, err
	}
	if s.Delete != delMarked && s.Delete != delFailed {
		return sdk.Response{}, crud.Invalid("Nur vorgemerkte Mails werden gelöscht – erst „Zum Löschen vormerken“")
	}
	n, failed, err := m.trash(ctx, s.CC, s.Mailbox, []string{s.ID})
	if err != nil {
		return sdk.Response{}, err
	}
	if failed > 0 || n == 0 {
		r, _ := m.one(ctx, "SELECT COALESCE(delete_error, '') FROM mail__seen WHERE company_code = ? AND seen_id = ?", s.CC, s.ID)
		reason := ""
		if r != nil {
			reason = crud.Str(r[0])
		}
		return sdk.Response{}, crud.Invalid("Löschen fehlgeschlagen: %s", reason)
	}
	return sdk.Response{Payload: map[string]any{"message": "Im Papierkorb des Postfachs"}}, nil
}

func (m *Module) trashMarkedAction(ctx context.Context, req sdk.Request) (sdk.Response, error) {
	var in recordInput
	if err := sdk.Decode(req.Payload, &in); err != nil {
		return sdk.Response{}, err
	}
	cc, code, err := splitKey(in.ID, "Postfach")
	if err != nil {
		return sdk.Response{}, err
	}
	if err := requireWrite(ctx, seenObject, "trash", cc); err != nil {
		return sdk.Response{}, err
	}
	res, err := m.db.Query(ctx, "SELECT seen_id FROM mail__seen WHERE company_code = ? AND mailbox = ? AND delete_status IN (?, ?)", cc, code, delMarked, delFailed)
	if err != nil {
		return sdk.Response{}, err
	}
	if len(res.Rows) == 0 {
		return sdk.Response{Payload: map[string]any{"message": "Keine Mail zum Löschen vorgemerkt"}}, nil
	}
	var ids []string
	for _, r := range res.Rows {
		ids = append(ids, crud.Str(r[0]))
	}
	n, failed, err := m.trash(ctx, cc, code, ids)
	if err != nil {
		return sdk.Response{}, err
	}
	msg := fmt.Sprintf("%d Mail(s) in den Papierkorb des Postfachs verschoben", n)
	if failed > 0 {
		msg += fmt.Sprintf("; %d fehlgeschlagen (siehe Gedächtnis, Filter „Löschen fehlgeschlagen“)", failed)
	}
	return sdk.Response{Payload: map[string]any{"message": msg}}, nil
}

// trash: vorgemerkte Mails je Ordner in den Papierkorb. Gilt die UIDVALIDITY nicht mehr,
// bleibt die Mail vorgemerkt mit Fehler (der nächste Abruf zieht die Kennungen nach).
func (m *Module) trash(ctx context.Context, cc, code string, ids []string) (int, int, error) {
	return m.clean(ctx, cc, code, ids, false)
}

// moveFiled (seit 0.9.3): zum Verschieben vorgemerkte Mails in den Ordner für Abgelegtes.
func (m *Module) moveFiled(ctx context.Context, cc, code string) (int, int, error) {
	res, err := m.db.Query(ctx, "SELECT seen_id FROM mail__seen WHERE company_code = ? AND mailbox = ? AND delete_status = ?", cc, code, delMove)
	if err != nil || len(res.Rows) == 0 {
		return 0, 0, err
	}
	var ids []string
	for _, r := range res.Rows {
		ids = append(ids, crud.Str(r[0]))
	}
	return m.clean(ctx, cc, code, ids, true)
}

// clean: in den Papierkorb bzw. (move) in den Ordner für Abgelegtes.
func (m *Module) clean(ctx context.Context, cc, code string, ids []string, move bool) (int, int, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	b, err := m.loadBox(ctx, cc, code, true)
	if err != nil {
		return 0, 0, err
	}
	if !b.DeleteAllowed {
		return 0, 0, crud.Invalid("Postfach %s: Löschen im Postfach ist nicht erlaubt – am Postfach „Löschen im Postfach erlaubt“ ankreuzen; die Vormerkungen bleiben bis dahin", code)
	}
	byFolder := map[string][]*seenRow{}
	var order []string
	for _, id := range ids {
		s, err := m.loadSeen(ctx, cc+"|"+id)
		if err != nil {
			return 0, 0, err
		}
		if _, ok := byFolder[s.Folder]; !ok {
			order = append(order, s.Folder)
		}
		byFolder[s.Folder] = append(byFolder[s.Folder], s)
	}
	sess, err := m.connect(ctx, b)
	if err != nil {
		return 0, 0, err
	}
	defer sess.Close()
	fail := func(s *seenRow, why string) error {
		_, err := m.db.Exec(ctx, "UPDATE mail__seen SET delete_status = ?, delete_error = ? WHERE company_code = ? AND seen_id = ?", delFailed, why, cc, s.ID)
		return err
	}
	done, failed := 0, 0
	for _, folder := range order {
		st, err := sess.Open(ctx, folder)
		var uids []uint32
		var rows []*seenRow
		for _, s := range byFolder[folder] {
			switch {
			case err != nil:
				failed++
				if e := fail(s, "Ordner "+folder+": "+err.Error()); e != nil {
					return done, failed, e
				}
			case s.Validity != int64(st.Validity):
				failed++
				if e := fail(s, "Kennungen des Ordners haben sich geändert – nach dem nächsten Abruf erneut versuchen"); e != nil {
					return done, failed, e
				}
			default:
				uids, rows = append(uids, uint32(s.UID)), append(rows, s)
			}
		}
		if len(uids) == 0 {
			continue
		}
		var err2 error
		if move {
			err2 = sess.Move(ctx, folder, uids, b.FileFolder)
		} else {
			err2 = sess.Trash(ctx, folder, uids)
		}
		if err := err2; err != nil {
			for _, s := range rows {
				failed++
				if e := fail(s, err.Error()); e != nil {
					return done, failed, e
				}
			}
			continue
		}
		for _, s := range rows {
			done++
			if move {
				if _, err := m.db.Exec(ctx, "UPDATE mail__seen SET delete_status = ?, deleted_at = ?, delete_error = NULL WHERE company_code = ? AND seen_id = ?",
					delMoved, m.stamp(), cc, s.ID); err != nil {
					return done, failed, err
				}
				continue
			}
			if _, err := m.db.Exec(ctx, "UPDATE mail__seen SET delete_status = ?, deleted_at = ?, delete_error = NULL WHERE company_code = ? AND seen_id = ?",
				delDone, m.stamp(), cc, s.ID); err != nil {
				return done, failed, err
			}
			if s.Provider != "" && b.Account.Protocol == "IMAP" && strings.HasPrefix(s.Provider, "gm:") {
				// Gmail: der Papierkorb nimmt die Mail aus allen Labels – die doppelten auch
				if _, err := m.db.Exec(ctx, "UPDATE mail__seen SET delete_status = ?, deleted_at = ? WHERE company_code = ? AND mailbox = ? AND provider_id = ? AND seen_id <> ?",
					delDone, m.stamp(), cc, code, s.Provider, s.ID); err != nil {
					return done, failed, err
				}
			}
		}
	}
	return done, failed, nil
}

// markMoveAction (seit 0.9.3): entschiedene Mail zum Verschieben in den Ordner für Abgelegtes vormerken.
func (m *Module) markMoveAction(ctx context.Context, req sdk.Request) (sdk.Response, error) {
	var in recordInput
	if err := sdk.Decode(req.Payload, &in); err != nil {
		return sdk.Response{}, err
	}
	s, err := m.loadSeen(ctx, in.ID)
	if err != nil {
		return sdk.Response{}, err
	}
	if err := requireWrite(ctx, seenObject, "mark", s.CC); err != nil {
		return sdk.Response{}, err
	}
	b, err := m.loadBox(ctx, s.CC, s.Mailbox, false)
	if err != nil {
		return sdk.Response{}, err
	}
	switch {
	case strings.TrimSpace(b.FileFolder) == "":
		return sdk.Response{}, crud.Invalid("Postfach %s: erst den „Ordner für Abgelegtes“ angeben", s.Mailbox)
	case s.Decision == decOpen:
		return sdk.Response{}, crud.Invalid("Erst entscheiden (die Mail steht noch in der Liste)")
	case s.Delete == delDone || s.Delete == delMoved:
		return sdk.Response{}, crud.Invalid("Mail liegt nicht mehr im Posteingang")
	}
	_, err = m.db.Exec(ctx, "UPDATE mail__seen SET delete_status = ?, delete_reason = ?, delete_error = NULL WHERE company_code = ? AND seen_id = ?",
		delMove, "von Hand", s.CC, s.ID)
	return sdk.Response{Payload: map[string]any{"message": "Wird beim nächsten Abruf nach " + b.FileFolder + " verschoben"}}, err
}
