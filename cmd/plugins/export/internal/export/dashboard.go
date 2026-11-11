package export

import (
	"context"

	"github.com/coremesh-labs/coremesh/pkg/sdk"
	"github.com/coremesh-labs/coremesh/pkg/sdk/crud"
	"github.com/coremesh-labs/coremesh/pkg/sdk/metamodel"

	"github.com/coremesh-labs/coremesh-erp/pkg/dashkit"
)

// Dashboard (seit 0.20.0): Eingang aus der App für die Startseite und die Übersicht des
// Moduls – je Nachrichtenart, was mit den Nachrichten geschehen ist: wartet, Fehler (wird
// wiederholt), angehalten, abgewiesen bzw. ungültig, verarbeitet. Die Zahlen führen in den
// Eingang aus der App; dort steht je Nachricht der Verbleib.

const dashboardObject = "ExportDashboard"

// dashboardTexts: Beschriftungen des Dashboards (Übersetzungsschlüssel → deutscher Text).
var dashboardTexts = map[string]string{
	Name + ".dashboard.queued":   "wartet",
	Name + ".dashboard.error":    "Fehler, wird wiederholt",
	Name + ".dashboard.stopped":  "angehalten – bitte prüfen",
	Name + ".dashboard.rejected": "abgewiesen oder ungültig",
	Name + ".dashboard.done":     "verarbeitet",
}

var dashboardSpec = dashkit.Spec{Module: Name, Texts: dashboardTexts, Object: messageObject, AccessObject: participantObject, GroupParam: "art", Icon: "icon-inbox",
	Figures: []dashkit.Figure{
		{Key: "queued", Tone: metamodel.ToneInfo, Query: map[string]string{"status": msgQueued}},
		{Key: "error", Tone: metamodel.ToneAttention, Query: map[string]string{"status": msgError}},
		{Key: "stopped", Tone: metamodel.ToneDanger, Query: map[string]string{"status": msgStopped}},
		{Key: "rejected", Tone: metamodel.ToneDanger, Query: map[string]string{"status": msgRejected + "," + msgInvalid}},
		{Key: "done", Query: map[string]string{"status": msgDone}},
	}}

var dashboardFigure = map[string]string{msgQueued: "queued", msgError: "error", msgStopped: "stopped", msgRejected: "rejected", msgInvalid: "rejected", msgDone: "done"}

func (m *Module) dashboardAction(ctx context.Context, _ sdk.Request) (sdk.Response, error) {
	res, err := m.db.Query(ctx, `SELECT g.company_code, COALESCE(g.art, ''), COALESCE(MAX(t.name), ''), COALESCE(MAX(t.sort_order), 0), g.status, COUNT(*)
		FROM export__message g LEFT JOIN export__message_type t ON t.company_code = g.company_code AND t.code = g.art
		GROUP BY 1, 2, 5`)
	if err != nil {
		return sdk.Response{}, err
	}
	var rows []dashkit.Row
	for _, r := range res.Rows {
		f := dashboardFigure[crud.Str(r[4])]
		if f == "" {
			continue // abgebrochen: erledigt, keine Zahl
		}
		name := crud.Str(r[2])
		if name == "" {
			name = crud.Str(r[1])
		}
		rows = append(rows, dashkit.Row{CC: crud.Str(r[0]), Group: crud.Str(r[1]), GroupName: name, Sort: int64(toInt(r[3])), Figures: []string{f}, N: int64(toInt(r[5]))})
	}
	out, err := dashboardSpec.Build(ctx, rows)
	return sdk.Response{Payload: out}, err
}
