package process

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/coremesh-labs/coremesh/pkg/sdk"
	"github.com/coremesh-labs/coremesh/pkg/sdk/crud"
)

// Anmerkungen aus der App (seit 0.8.0, Rückkanal; PWA_Verteilung_Konzept.txt 4):
// Der Export holt Nachrichten der Geräte ab, prüft Gerät, Signatur und Berechtigung und
// gibt eine Anmerkung zu einem Vorgang hierher.
//
//   - Process.appNote {company_code, object_id, data {text}, author, partner_id, ref}
//     → {entry_no, duplicate, message}
//     (Form aller Nachrichten aus der App: object_id = Bezug, data = Daten der Nachricht)
//     Eintrag im Verlauf mit der Eintragsart „für Anmerkungen aus der App“ (Katalog),
//     Verfasser = Name des Teilnehmers, ref = Nachrichten-ID (doppelte werden erkannt);
//     Hinweis an die Verantwortlichen des Vorgangs.

func (m *Module) appNoteAction(ctx context.Context, req sdk.Request) (sdk.Response, error) {
	var in struct {
		CompanyCode string `json:"company_code"`
		ObjectID    string `json:"object_id"`
		Data        struct {
			Text string `json:"text"`
		} `json:"data"`
		Author   string `json:"author"`
		Ref      string `json:"ref"`
		Erstellt string `json:"erstellt"` // seit 0.10.0: auf dem Gerät geschrieben (Reihenfolge im Verlauf)
	}
	if err := sdk.Decode(req.Payload, &in); err != nil {
		return sdk.Response{}, err
	}
	cc, id, text, ref := strings.TrimSpace(in.CompanyCode), strings.TrimSpace(in.ObjectID), strings.TrimSpace(in.Data.Text), strings.TrimSpace(in.Ref)
	if err := requireWrite(ctx, processObject, "note", cc); err != nil {
		return sdk.Response{}, err
	}
	if id == "" || text == "" || ref == "" {
		return sdk.Response{}, crud.Invalid("Anmerkung aus der App: Vorgang, Text und Nachrichten-ID nötig")
	}
	var out map[string]any
	err := m.db.InTx(ctx, nil, func(ctx context.Context) error {
		row, err := m.one(ctx, "SELECT subject, COALESCE(assignee, ''), COALESCE(deputy, '') FROM process__process WHERE company_code = ? AND process_id = ?", cc, id)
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
			out = map[string]any{"entry_no": toInt(dup[0]), "duplicate": true, "message": fmt.Sprintf("Vorgang %s: schon im Verlauf (Eintrag %d)", id, toInt(dup[0]))}
			return nil
		}
		kind, err := m.one(ctx, "SELECT code FROM process__entry_kind WHERE company_code = ? AND app_note = ? AND is_active = ? ORDER BY sort_order, code", cc, true, true)
		if err != nil {
			return err
		}
		if kind == nil {
			return crud.Invalid("Buchungskreis %s: keine Eintragsart „für Anmerkungen aus der App“ (Einstellungen → Arten der Verlaufseinträge)", cc)
		}
		no, err := m.nextEntryNo(ctx, cc, id)
		if err != nil {
			return err
		}
		if err := m.insertRow(ctx, "entry", map[string]any{"company_code": cc, "process_id": id, "entry_no": no, "kind": kind[0],
			"entry_at": m.stamp(), "event_at": m.deviceTime(in.Erstellt), "text": text, "author": nilIfEmpty(strings.TrimSpace(in.Author)), "source_ref": ref}); err != nil {
			return err
		}
		if err := m.journal(ctx, cc, id, "ENTRY", map[string]any{"kind": kind[0], "text": text, "author": in.Author}); err != nil {
			return err
		}
		if err := m.touch(ctx, cc, id); err != nil {
			return err
		}
		if err := m.markReaction(ctx, cc, id, "Anmerkung aus der App ("+firstNonEmpty(strings.TrimSpace(in.Author), "Teilnehmer")+"): "+firstLine(text, 120), m.stamp(), false); err != nil {
			return err
		}
		subject := crud.Str(row[0])
		for _, u := range uniq(crud.Str(row[1]), crud.Str(row[2])) {
			if err := m.notify(ctx, cc, u, id, noticeAppNote, "Anmerkung aus der App ("+firstNonEmpty(strings.TrimSpace(in.Author), "Teilnehmer")+"): "+subject); err != nil {
				return err
			}
		}
		out = map[string]any{"entry_no": no, "duplicate": false, "message": fmt.Sprintf("Vorgang %s: Anmerkung im Verlauf (Eintrag %d)", id, no)}
		return m.refresh(ctx, cc, id)
	})
	if err != nil {
		return sdk.Response{}, err
	}
	return sdk.Response{Payload: out}, nil
}

// deviceTime: Zeitpunkt vom Gerät (RFC3339) als Zeitpunkt des Ereignisses; fehlt er bzw.
// liegt er (falsche Uhr) in der Zukunft, gilt jetzt.
func (m *Module) deviceTime(s string) string {
	t, err := time.Parse(time.RFC3339, strings.TrimSpace(s))
	if err != nil || t.After(m.now()) {
		return m.stamp()
	}
	return t.UTC().Format(time.RFC3339)
}
