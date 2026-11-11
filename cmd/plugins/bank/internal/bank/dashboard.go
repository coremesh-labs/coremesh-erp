package bank

import (
	"context"

	"github.com/coremesh-labs/coremesh/pkg/sdk"
	"github.com/coremesh-labs/coremesh/pkg/sdk/crud"
	"github.com/coremesh-labs/coremesh/pkg/sdk/metamodel"

	"github.com/coremesh-labs/coremesh-erp/pkg/dashkit"
)

// Dashboard (seit 0.12.0): Status der Kontoumsätze für die Startseite und die Übersicht
// des Moduls – je Bankkonto die Umsätze, die noch nicht gebucht sind: nicht zugeordnet,
// Vorschlag zu prüfen, zugeordnet und zu buchen. Die Zahlen führen in die Liste der Umsätze.

const dashboardObject = "BankDashboard"

// dashboardTexts: Beschriftungen des Dashboards (Übersetzungsschlüssel → deutscher Text).
var dashboardTexts = map[string]string{
	Name + ".dashboard.open":     "nicht zugeordnet",
	Name + ".dashboard.proposed": "Vorschlag prüfen",
	Name + ".dashboard.matched":  "zugeordnet, zu buchen",
}

var dashboardSpec = dashkit.Spec{Module: Name, Texts: dashboardTexts, Object: txnObject, AccessObject: accountObject, GroupParam: "account_id", Icon: "icon-bank",
	Figures: []dashkit.Figure{
		{Key: "open", Tone: metamodel.ToneDanger, Query: map[string]string{"status": stOpen}},
		{Key: "proposed", Tone: metamodel.ToneAttention, Query: map[string]string{"status": stProposed}},
		{Key: "matched", Tone: metamodel.ToneAttention, Query: map[string]string{"status": stMatched}},
	}}

var dashboardFigure = map[string]string{stOpen: "open", stProposed: "proposed", stMatched: "matched"}

func (m *Module) dashboardAction(ctx context.Context, _ sdk.Request) (sdk.Response, error) {
	res, err := m.db.Query(ctx, `SELECT t.company_code, t.account_id, COALESCE(a.designation, t.account_id), t.status, COUNT(*)
		FROM bank__transaction t LEFT JOIN bank__account a ON a.company_code = t.company_code AND a.account_id = t.account_id
		WHERE t.status IN (?, ?, ?) GROUP BY 1, 2, 3, 4`, stOpen, stProposed, stMatched)
	if err != nil {
		return sdk.Response{}, err
	}
	// Jedes aktive Bankkonto bekommt eine Kachel, auch wenn nichts offen ist.
	accs, err := m.db.Query(ctx, `SELECT company_code, account_id, COALESCE(designation, '') FROM bank__account WHERE is_active = ?`, true)
	if err != nil {
		return sdk.Response{}, err
	}
	var rows []dashkit.Row
	for _, r := range accs.Rows {
		rows = append(rows, dashkit.Row{CC: crud.Str(r[0]), Group: crud.Str(r[1]), GroupName: crud.Str(r[1]) + " " + crud.Str(r[2])})
	}
	for _, r := range res.Rows {
		rows = append(rows, dashkit.Row{CC: crud.Str(r[0]), Group: crud.Str(r[1]), GroupName: crud.Str(r[1]) + " " + crud.Str(r[2]),
			Figures: []string{dashboardFigure[crud.Str(r[3])]}, N: toInt(r[4])})
	}
	out, err := dashboardSpec.Build(ctx, rows)
	return sdk.Response{Payload: out}, err
}
