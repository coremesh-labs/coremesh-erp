package process

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/coremesh-labs/coremesh/pkg/sdk"
	"github.com/coremesh-labs/coremesh/pkg/sdk/crud"
)

// Mails aus dem Posteingang (seit 0.11.0, Modul mail):
//
//   - Process.mailEntry {company_code, object_id, kind, text, author, ref, event_at}
//     → {entry_no, duplicate, message}
//     Eintrag im Verlauf mit der Eintragsart des Postfachs (Vorschlag MAIL_INTERN, nicht
//     öffentlich: Mails gehen nicht in die Objektdaten für Mieter und Handwerker),
//     Zeitpunkt des Ereignisses = Datum der Mail, ref = Kennung der Mail im Posteingang
//     (doppelte werden erkannt). Recht Process.note im Buchungskreis.

func (m *Module) mailEntryAction(ctx context.Context, req sdk.Request) (sdk.Response, error) {
	var in struct {
		CompanyCode string `json:"company_code"`
		ObjectID    string `json:"object_id"`
		Kind        string `json:"kind"`
		Text        string `json:"text"`
		Author      string `json:"author"`
		Ref         string `json:"ref"`
		EventAt     string `json:"event_at"`
		Reaction    string `json:"reaction"` // seit 0.16.0: Text der Marke „neuer Eingang“; leer = keine Marke
		Own         bool   `json:"own"`      // seit 0.23.0: eigene (gesendete) Mail
	}
	if err := sdk.Decode(req.Payload, &in); err != nil {
		return sdk.Response{}, err
	}
	cc, id, text, ref := strings.TrimSpace(in.CompanyCode), strings.TrimPrefix(strings.TrimSpace(in.ObjectID), strings.TrimSpace(in.CompanyCode)+"|"), strings.TrimSpace(in.Text), strings.TrimSpace(in.Ref)
	if err := requireWrite(ctx, processObject, "note", cc); err != nil {
		return sdk.Response{}, err
	}
	if id == "" || text == "" || ref == "" {
		return sdk.Response{}, crud.Invalid("Mail im Verlauf: Vorgang, Text und Kennung der Mail nötig")
	}
	kind := strings.ToUpper(strings.TrimSpace(in.Kind))
	at := m.mailTime(in.EventAt)
	// Marke: neuer Eingang (wenn nicht schon beantwortet) bzw. eigene Mail danach
	mark := func(ctx context.Context) error {
		if in.Own {
			return m.ownMail(ctx, cc, id, at)
		}
		r := strings.TrimSpace(in.Reaction)
		if r == "" {
			return nil
		}
		done, err := m.answered(ctx, cc, id, at)
		if err != nil || done {
			return err
		}
		return m.markReaction(ctx, cc, id, r, at, true)
	}
	var out map[string]any
	err := m.db.InTx(ctx, nil, func(ctx context.Context) error {
		row, err := m.one(ctx, "SELECT subject FROM process__process WHERE company_code = ? AND process_id = ?", cc, id)
		if err != nil {
			return err
		}
		if row == nil {
			return crud.Invalid("Vorgang %s gibt es nicht", id)
		}
		dup, err := m.one(ctx, "SELECT entry_no FROM process__entry WHERE company_code = ? AND process_id = ? AND source_ref = ?", cc, id, ref)
		if err != nil {
			return err
		}
		if dup != nil {
			out = map[string]any{"entry_no": toInt(dup[0]), "duplicate": true, "message": fmt.Sprintf("Vorgang %s: Mail schon im Verlauf (Eintrag %d)", id, toInt(dup[0]))}
			return mark(ctx)
		}
		if kind == "" {
			return crud.Invalid("Mail im Verlauf: Eintragsart fehlt (am Postfach im Posteingang einstellen)")
		}
		k, err := m.one(ctx, "SELECT is_system FROM process__entry_kind WHERE company_code = ? AND code = ? AND is_active = ?", cc, kind, true)
		if err != nil {
			return err
		}
		if k == nil {
			return crud.Invalid("Eintragsart %s gibt es im Buchungskreis %s nicht (Einstellungen → Arten der Verlaufseinträge)", kind, cc)
		}
		var direction any
		if in.Own {
			direction = dirOut
		}
		no, err := m.nextEntryNo(ctx, cc, id)
		if err != nil {
			return err
		}
		if err := m.insertRow(ctx, "entry", map[string]any{"company_code": cc, "process_id": id, "entry_no": no, "kind": kind,
			"entry_at": m.stamp(), "event_at": at, "text": text, "direction": direction, "author": nilIfEmpty(strings.TrimSpace(in.Author)),
			"user_id": nilIfEmpty(sdk.CallFromContext(ctx).UserID), "source_ref": ref}); err != nil {
			return err
		}
		if err := m.journal(ctx, cc, id, "ENTRY", map[string]any{"kind": kind, "author": in.Author, "source": "mail"}); err != nil {
			return err
		}
		if err := mark(ctx); err != nil {
			return err
		}
		if err := m.touch(ctx, cc, id); err != nil {
			return err
		}
		out = map[string]any{"entry_no": no, "duplicate": false, "message": fmt.Sprintf("Vorgang %s: Mail im Verlauf (Eintrag %d)", id, no)}
		return m.refresh(ctx, cc, id)
	})
	if err != nil {
		return sdk.Response{}, err
	}
	return sdk.Response{Payload: out}, nil
}

// mailTime: Datum der Mail (RFC3339); leer bzw. in der Zukunft = jetzt.
func (m *Module) mailTime(s string) string {
	t, err := time.Parse(time.RFC3339, strings.TrimSpace(s))
	if err != nil || t.After(m.now().Add(time.Hour)) {
		return m.stamp()
	}
	return t.UTC().Format(time.RFC3339)
}
