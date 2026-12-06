package dms

import (
	"context"
	"fmt"
	"strings"

	"github.com/coremesh-labs/coremesh/pkg/sdk"
	"github.com/coremesh-labs/coremesh/pkg/sdk/crud"
)

// redateAction (seit 0.44.0): Dokumentdatum eines abgelegten Dokuments
// berichtigen, z. B. wenn die Erkennung das Geburtsdatum statt des Bescheiddatums
// nahm. Die Kopfdaten bleiben sonst fest. Mit dem Datum ändern sich die
// Aufbewahrungsfrist, das Datum im Titel (oder ein eingegebener Titel), der Name
// nach dem Muster und die Verweise an den Bezügen; die Datei bleibt im Archiv,
// zieht nur bei neuem Namen um. Der alte Wert steht im Workflow-Protokoll.
func (m *Module) redateAction(ctx context.Context, req sdk.Request) (sdk.Response, error) {
	var in struct {
		Data struct {
			Date  string `json:"redate_date"`
			Title string `json:"redate_title"`
		} `json:"data"`
	}
	if err := sdk.Decode(req.Payload, &in); err != nil {
		return sdk.Response{}, err
	}
	d, err := m.writableDoc(ctx, req.Payload, "update")
	if err != nil {
		return sdk.Response{}, err
	}
	if d.Status != stFiled {
		return sdk.Response{}, crud.Invalid("Nur abgelegte Dokumente – im Eingang das Dokumentdatum direkt ändern")
	}
	date, err := parseDate(strings.TrimSpace(in.Data.Date), "")
	if err != nil || date == "" {
		return sdk.Response{}, crud.Invalid("Dokumentdatum %q ungültig", in.Data.Date)
	}
	title := strings.TrimSpace(in.Data.Title)
	if title == "" {
		title = d.Title
		if d.DocDate != "" {
			title = strings.ReplaceAll(title, d.DocDate, date)
		}
	}
	if date == d.DocDate && title == d.Title {
		return sdk.Response{Payload: map[string]any{"message": "Dokumentdatum stimmt: " + date}}, nil
	}
	until, err := m.retainUntil(ctx, d.Retention, date)
	if err != nil {
		return sdk.Response{}, err
	}
	if _, err := m.db.Exec(ctx, `UPDATE dms__document SET doc_date = ?, title = ?, retain_until = ? WHERE id = ? AND status = ?`,
		date, nilIfEmpty(title), nilIfEmpty(until), d.ID, stFiled); err != nil {
		return sdk.Response{}, err
	}
	line := fmt.Sprintf("Dokumentdatum berichtigt: %s → %s", d.DocDate, date)
	if title != d.Title {
		line += fmt.Sprintf("; Titel %q → %q", d.Title, title)
	}
	m.appendLog(ctx, d.ID, line)
	// Name nach dem Muster von heute; ohne neuen Namen die Verweise selbst erneuern.
	resp, err := m.renameAction(ctx, sdk.Request{Payload: map[string]any{"id": d.ID}})
	if err != nil {
		return sdk.Response{}, fmt.Errorf("Datum berichtigt, Name nicht: %w", err)
	}
	msg := line
	if renamed, _ := resp.Payload.(map[string]any); renamed != nil {
		if name := crud.Str(renamed["name"]); name != "" {
			msg += "; neuer Name " + name
		} else {
			nd, err := m.loadDoc(ctx, d.ID)
			if err != nil {
				return sdk.Response{}, err
			}
			if err := m.renewRefs(ctx, nd); err != nil {
				return sdk.Response{}, err
			}
			m.refreshSearch(ctx, d.ID)
		}
	}
	return sdk.Response{Payload: map[string]any{"message": msg, "doc_date": date, "title": title}}, nil
}
