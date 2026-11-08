package mail

import (
	"context"
	"fmt"
	"strings"

	"github.com/coremesh-labs/coremesh/pkg/sdk"
	"github.com/coremesh-labs/coremesh/pkg/sdk/crud"
)

// An der Liste (seit 0.3.1): „Aktualisieren“ ruft alle aktiven Postfächer ab, auf die der
// Anwender zugreifen darf – Mails, die im Postfach nicht mehr da sind, verlassen die
// Liste, entschiedene sind schon draußen, das Fenster füllt sich nach. „Vorgemerkte im
// Postfach löschen“ verschiebt die vorgemerkten aller Postfächer, die Löschen erlauben.

// boxesFor: aktive Postfächer mit dem Recht object.action im Buchungskreis.
func (m *Module) boxesFor(ctx context.Context, object, action string) ([][2]string, error) {
	res, err := m.db.Query(ctx, "SELECT company_code, code FROM mail__mailbox WHERE is_active = ? ORDER BY company_code, sort_order, code", true)
	if err != nil {
		return nil, err
	}
	var out [][2]string
	for _, r := range res.Rows {
		cc := crud.Str(r[0])
		if requireWrite(ctx, object, action, cc) == nil {
			out = append(out, [2]string{cc, crud.Str(r[1])})
		}
	}
	if len(out) == 0 {
		return nil, crud.Invalid("Kein aktives Postfach (Einstellungen → Postfächer)")
	}
	return out, nil
}

func (m *Module) refreshAction(ctx context.Context, _ sdk.Request) (sdk.Response, error) {
	boxes, err := m.boxesFor(ctx, mailboxObject, "update")
	if err != nil {
		return sdk.Response{}, err
	}
	var parts []string
	for _, b := range boxes {
		res, err := m.fillAndMove(ctx, b[0], b[1])
		if err != nil {
			parts = append(parts, b[1]+": "+err.Error())
			continue
		}
		parts = append(parts, b[1]+": "+res.text())
	}
	if c, s, errs := m.trackPoll(ctx, boxes); c+s > 0 || len(errs) > 0 {
		t := fmt.Sprintf("Empfangsbestätigungen: %d", c)
		if s > 0 {
			t += fmt.Sprintf(", %d automatisch?", s)
		}
		if len(errs) > 0 {
			t += " – " + strings.Join(errs, "; ")
		}
		parts = append(parts, t)
	}
	return sdk.Response{Payload: map[string]any{"message": strings.Join(parts, " · ")}}, nil
}

func (m *Module) trashAllAction(ctx context.Context, _ sdk.Request) (sdk.Response, error) {
	boxes, err := m.boxesFor(ctx, seenObject, "trash")
	if err != nil {
		return sdk.Response{}, err
	}
	var parts []string
	for _, bx := range boxes {
		res, err := m.db.Query(ctx, "SELECT seen_id FROM mail__seen WHERE company_code = ? AND mailbox = ? AND delete_status IN (?, ?)", bx[0], bx[1], delMarked, delFailed)
		if err != nil {
			return sdk.Response{}, err
		}
		if len(res.Rows) == 0 {
			continue
		}
		var ids []string
		for _, r := range res.Rows {
			ids = append(ids, crud.Str(r[0]))
		}
		n, failed, err := m.trash(ctx, bx[0], bx[1], ids)
		if err != nil {
			parts = append(parts, fmt.Sprintf("%s: %d vorgemerkt – %s", bx[1], len(ids), strings.TrimPrefix(err.Error(), sdk.ErrInvalidArgument.Error()+": ")))
			continue
		}
		s := fmt.Sprintf("%s: %d in den Papierkorb", bx[1], n)
		if failed > 0 {
			s += fmt.Sprintf(", %d fehlgeschlagen", failed)
		}
		parts = append(parts, s)
	}
	if len(parts) == 0 {
		return sdk.Response{Payload: map[string]any{"message": "Keine Mail zum Löschen vorgemerkt"}}, nil
	}
	return sdk.Response{Payload: map[string]any{"message": strings.Join(parts, " · ")}}, nil
}
