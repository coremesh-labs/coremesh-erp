package dms

import (
	"context"

	"github.com/coremesh-labs/coremesh/pkg/sdk"
	"github.com/coremesh-labs/coremesh/pkg/sdk/crud"
	"github.com/coremesh-labs/coremesh/pkg/sdk/metamodel"

	"github.com/coremesh-labs/coremesh-erp/pkg/dashkit"
)

// Dashboard (seit 0.39.0): Status der Dokumente im Eingang für die Startseite und die
// Übersicht des Moduls – je Eingangsverzeichnis die noch nicht abgelegten Dokumente, davon
// mit einer Frage des Workflows (wartet auf eine Entscheidung) und mit einem Fehler.
// Die Zahlen führen in die Liste der Dokumente.

const dashboardObject = "DmsDashboard"

// dashboardTexts: Beschriftungen des Dashboards (Übersetzungsschlüssel → deutscher Text).
var dashboardTexts = map[string]string{
	Name + ".dashboard.inbox":   "im Eingang",
	Name + ".dashboard.waiting": "wartet auf Entscheidung",
	Name + ".dashboard.failed":  "Fehler im Workflow",
}

var dashboardSpec = dashkit.Spec{Module: Name, Texts: dashboardTexts, Object: docObject, GroupParam: "inbox", Icon: "icon-inbox",
	BaseQuery: map[string]string{"status": stInbox},
	Figures: []dashkit.Figure{
		{Key: "inbox"},
		{Key: "waiting", Tone: metamodel.ToneAttention, Query: map[string]string{"wf_status": wfWaiting}},
		{Key: "failed", Tone: metamodel.ToneDanger, Query: map[string]string{"wf_status": wfFailed}},
	}}

func (m *Module) dashboardAction(ctx context.Context, _ sdk.Request) (sdk.Response, error) {
	res, err := m.db.Query(ctx, `SELECT COALESCE(d.company_code, ''), COALESCE(d.inbox, ''), COALESCE(MAX(i.name), ''), COALESCE(d.wf_status, ''), COUNT(*)
		FROM dms__document d LEFT JOIN dms__inbox i ON i.company_code = d.company_code AND i.code = d.inbox
		WHERE d.status = ? GROUP BY 1, 2, 4`, stInbox)
	if err != nil {
		return sdk.Response{}, err
	}
	// Jedes aktive Eingangsverzeichnis bekommt eine Kachel, auch wenn es leer ist.
	inboxes, err := m.db.Query(ctx, `SELECT company_code, code, COALESCE(name, '') FROM dms__inbox WHERE is_active = ?`, true)
	if err != nil {
		return sdk.Response{}, err
	}
	var rows []dashkit.Row
	for _, r := range inboxes.Rows {
		rows = append(rows, dashkit.Row{CC: crud.Str(r[0]), Group: crud.Str(r[1]), GroupName: crud.Str(r[1]) + " " + crud.Str(r[2])})
	}
	for _, r := range res.Rows {
		figures := []string{"inbox"}
		switch crud.Str(r[3]) {
		case wfWaiting:
			figures = append(figures, "waiting")
		case wfFailed:
			figures = append(figures, "failed")
		}
		name := crud.Str(r[1])
		if n := crud.Str(r[2]); n != "" {
			name += " " + n
		}
		rows = append(rows, dashkit.Row{CC: crud.Str(r[0]), Group: crud.Str(r[1]), GroupName: name, Figures: figures, N: toInt(r[4])})
	}
	out, err := dashboardSpec.Build(ctx, rows)
	return sdk.Response{Payload: out}, err
}
