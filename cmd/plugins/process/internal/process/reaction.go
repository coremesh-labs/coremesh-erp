package process

import (
	"context"
	"fmt"
	"strings"

	"github.com/coremesh-labs/coremesh/pkg/sdk"
	"github.com/coremesh-labs/coremesh/pkg/sdk/crud"
)

// Neue Reaktionen (seit 0.16.0): was ohne Zutun in den Verlauf kommt – Antwort per
// Mail (selbst abgelegt), Anmerkung bzw. Meldung aus der App – markiert den Vorgang
// (reaction_new, reaction_at, reaction_note) und meldet es den Verantwortlichen.
// „Zur Kenntnis genommen“ (auch für mehrere) bzw. ein eigener Eintrag nimmt die Marke weg.
// Sicht mit „Nur mit neuer Reaktion“ (Vorschlag NEU_REAKTION).

const (
	actSeen          = "seen"
	actRemovePartner = "remove"
	noticeReaction   = "REACTION"
)

// markReaction: Vorgang als „neue Reaktion“ markieren und den Verantwortlichen melden.
func (m *Module) markReaction(ctx context.Context, cc, id, note string, notify bool) error {
	note = strings.TrimSpace(note)
	if len([]rune(note)) > 200 {
		note = string([]rune(note)[:199]) + "…"
	}
	if _, err := m.db.Exec(ctx, "UPDATE process__process SET reaction_new = ?, reaction_at = ?, reaction_note = ? WHERE company_code = ? AND process_id = ?",
		true, m.stamp(), nilIfEmpty(note), cc, id); err != nil {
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
		if err := m.notify(ctx, cc, u, id, noticeReaction, "Neue Reaktion: "+firstNonEmpty(note, crud.Str(row[0]))); err != nil {
			return err
		}
	}
	return nil
}

// clearReaction: Marke weg, Hinweise „neue Reaktion“ erledigt.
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
	if !ok {
		return sdk.Response{Payload: map[string]any{"message": fmt.Sprintf("Vorgang %s: keine neue Reaktion", id)}}, nil
	}
	return sdk.Response{Payload: map[string]any{"message": fmt.Sprintf("Vorgang %s: zur Kenntnis genommen", id)}}, nil
}
