package process

import (
	"context"
	"fmt"
	"strings"

	"github.com/coremesh-labs/coremesh/pkg/sdk"
	"github.com/coremesh-labs/coremesh/pkg/sdk/crud"
)

// Antworten auf eine Mail des Verlaufs (seit 0.27.0): Die abgelegte Mail steht nicht mehr
// im Posteingang; MailOutgoing.replyFiled (mail 0.22.0) liest das Original und legt den
// Entwurf mit Empfänger, Betreff und Zitat an. Gesendet kommt er zum selben Vorgang.

const actReply = "reply"

// isMailRef: Eintrag aus dem Posteingang bzw. Postausgang (mailEntry).
func isMailRef(ref string) bool {
	return strings.HasPrefix(ref, "mail:") || strings.HasPrefix(ref, "mailout:")
}

func (m *Module) replyEntryAction(ctx context.Context, req sdk.Request) (sdk.Response, error) {
	var in struct {
		ID string `json:"id"`
	}
	if err := sdk.Decode(req.Payload, &in); err != nil {
		return sdk.Response{}, err
	}
	k := strings.Split(in.ID, "|")
	if len(k) != 3 {
		return sdk.Response{}, crud.Invalid("Eintrag des Verlaufs fehlt")
	}
	if err := requireWrite(ctx, processObject, "note", k[0]); err != nil {
		return sdk.Response{}, err
	}
	r, err := m.one(ctx, "SELECT COALESCE(source_ref, ''), COALESCE(event_at, entry_at) FROM process__entry WHERE company_code = ? AND process_id = ? AND entry_no = ?", k[0], k[1], toInt(k[2]))
	if err != nil {
		return sdk.Response{}, err
	}
	if r == nil || !isMailRef(crud.Str(r[0])) {
		return sdk.Response{}, crud.Invalid("Zu diesem Eintrag gehört keine Mail")
	}
	resp, err := m.services.Call(ctx, "MailOutgoing", "replyFiled", map[string]any{"company_code": k[0], "ref": crud.Str(r[0]), "event_at": crud.Str(r[1]), "process_id": k[1]})
	if err != nil {
		return sdk.Response{}, fmt.Errorf("Antwort: %w", err)
	}
	var out struct {
		ID    string `json:"id"`
		OutID string `json:"out_id"`
	}
	if err := sdk.Decode(resp.Payload, &out); err != nil || out.ID == "" {
		return sdk.Response{}, fmt.Errorf("Entwurf im Postausgang ohne Nummer")
	}
	return sdk.Response{Payload: map[string]any{"message": "Entwurf " + out.OutID + " im Postausgang – Antwort schreiben und senden",
		"open": map[string]any{"object": "MailOutgoing", "id": out.ID}}}, nil
}
