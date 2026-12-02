package process

import (
	"context"
	"fmt"
	"strings"

	"github.com/coremesh-labs/coremesh/pkg/sdk"
	"github.com/coremesh-labs/coremesh/pkg/sdk/crud"
)

// Neue Eingänge (seit 0.16.0): Mail im Verlauf (selbst oder seit 0.23.0 von Hand
// abgelegt), Anmerkung bzw. Meldung aus der App – markiert den Vorgang
// (reaction_new, reaction_at, reaction_note) und meldet es den Verantwortlichen.
// „Zur Kenntnis genommen“ (auch für mehrere) bzw. ein eigener Eintrag
// oder (seit 0.23.0) eine spätere eigene Mail nimmt die Marke weg.
// Sicht mit „Nur mit neuem Eingang“ (Vorschlag NEU_REAKTION).

const (
	actSeen          = "seen"
	actRemovePartner = "remove"
	noticeReaction   = "REACTION"
	dirOut           = "OUT" // Verlauf: eigene Mail
	newsNew          = "NEW"
)

// answered: gibt es im Verlauf eine eigene Mail, die nicht älter ist als at?
func (m *Module) answered(ctx context.Context, cc, id, at string) (bool, error) {
	row, err := m.one(ctx, `SELECT 1 FROM process__entry WHERE company_code = ? AND process_id = ? AND COALESCE(event_at, entry_at) >= ?
		AND (direction = ? OR source_ref LIKE 'mailout:%')`, cc, id, at, dirOut)
	return row != nil, err
}

// ownMail: eigene Mail vom Zeitpunkt at – der Eingang davor ist beantwortet.
func (m *Module) ownMail(ctx context.Context, cc, id, at string) error {
	row, err := m.one(ctx, "SELECT 1 FROM process__process WHERE company_code = ? AND process_id = ? AND reaction_new = ? AND COALESCE(reaction_at, '') <= ?", cc, id, true, at)
	if err != nil || row == nil {
		return err
	}
	_, err = m.clearReaction(ctx, cc, id)
	return err
}

// markReaction: Vorgang als „neuer Eingang“ markieren (at = Zeitpunkt des Eingangs) und
// den Verantwortlichen melden.
func (m *Module) markReaction(ctx context.Context, cc, id, note, at string, notify bool) error {
	note = strings.TrimSpace(note)
	if len([]rune(note)) > 200 {
		note = string([]rune(note)[:199]) + "…"
	}
	if _, err := m.db.Exec(ctx, "UPDATE process__process SET reaction_new = ?, reaction_at = ?, reaction_note = ? WHERE company_code = ? AND process_id = ?",
		true, at, nilIfEmpty(note), cc, id); err != nil {
		return err
	}
	if !notify {
		return nil
	}
	row, err := m.one(ctx, "SELECT subject, COALESCE(assignee, ''), COALESCE(deputy, '') FROM process__process WHERE company_code = ? AND process_id = ?", cc, id)
	if err != nil || row == nil {
		return err
	}
	for _, u := range uniq(crud.Str(row[1]), crud.Str(row[2])) {
		if err := m.notify(ctx, cc, u, id, noticeReaction, "Neuer Eingang: "+firstNonEmpty(note, crud.Str(row[0]))); err != nil {
			return err
		}
	}
	return nil
}

// clearReaction: Marke weg, Hinweise „neuer Eingang“ erledigt.
func (m *Module) clearReaction(ctx context.Context, cc, id string) (bool, error) {
	r, err := m.db.Exec(ctx, "UPDATE process__process SET reaction_new = ? WHERE company_code = ? AND process_id = ? AND reaction_new = ?", false, cc, id, true)
	if err != nil {
		return false, err
	}
	if _, err := m.db.Exec(ctx, "UPDATE process__notice SET is_open = ? WHERE company_code = ? AND process_id = ? AND kind IN (?, ?, ?) AND is_open = ?",
		false, cc, id, noticeReaction, noticeAppNote, noticeAppReport, true); err != nil {
		return false, err
	}
	return r.RowsAffected > 0, nil
}

// seenAction: Process.seen {id} – „Zur Kenntnis genommen“.
func (m *Module) seenAction(ctx context.Context, req sdk.Request) (sdk.Response, error) {
	var in recordInput
	if err := sdk.Decode(req.Payload, &in); err != nil {
		return sdk.Response{}, err
	}
	cc, id, err := processKey(in.ID)
	if err != nil {
		return sdk.Response{}, err
	}
	if err := requireWrite(ctx, processObject, "note", cc); err != nil {
		return sdk.Response{}, err
	}
	ok, err := m.clearReaction(ctx, cc, id)
	if err != nil {
		return sdk.Response{}, err
	}
	// im Posteingang ebenso („Zur Kenntnis“); ohne das Modul mail bleibt es beim Vorgang
	_, _ = m.services.Call(ctx, "MailNotice", "ackProcess", map[string]any{"company_code": cc, "process_id": id})
	if !ok {
		return sdk.Response{Payload: map[string]any{"message": fmt.Sprintf("Vorgang %s: kein neuer Eingang", id)}}, nil
	}
	return sdk.Response{Payload: map[string]any{"message": fmt.Sprintf("Vorgang %s: zur Kenntnis genommen", id)}}, nil
}
