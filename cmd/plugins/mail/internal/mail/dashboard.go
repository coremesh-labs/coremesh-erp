package mail

import (
	"context"

	"github.com/coremesh-labs/coremesh/pkg/sdk"
	"github.com/coremesh-labs/coremesh/pkg/sdk/crud"
	"github.com/coremesh-labs/coremesh/pkg/sdk/metamodel"

	"github.com/coremesh-labs/coremesh-erp/pkg/dashkit"
)

// Dashboard (seit 0.12.0): Status des Posteingangs für die Startseite und die Übersicht
// des Moduls – je Postfach die Mails, über die noch nicht entschieden ist (offen, relevant)
// und die zum Ablegen vorgemerkten; dazu die Entwürfe im Postausgang.
// Die Zahlen führen in die Listen.

const dashboardObject = "MailDashboard"

// dashboardTexts: Beschriftungen des Dashboards (Übersetzungsschlüssel → deutscher Text).
var dashboardTexts = map[string]string{
	Name + ".dashboard.open":       "offen",
	Name + ".dashboard.relevant":   "relevant (Partner)",
	Name + ".dashboard.planned":    "davon zum Ablegen vorgemerkt",
	Name + ".dashboard.outgoing":   "Postausgang",
	Name + ".dashboard.drafts":     "Entwürfe",
	Name + ".dashboard.sum_drafts": "Entwürfe im Postausgang",
	Name + ".dashboard.shipments":  "Briefsendungen",
	Name + ".dashboard.ship_due":   "Status bei der Post abfragen",
	Name + ".dashboard.ship_risk":  "Frist in Gefahr (nicht zugestellt)",
}

var dashboardSpec = dashkit.Spec{Module: Name, Texts: dashboardTexts, Object: messageObject, AccessObject: mailboxObject, GroupParam: "mailbox", Icon: "icon-inbox",
	Figures: []dashkit.Figure{
		{Key: "open", Tone: metamodel.ToneAttention, Query: map[string]string{"status": stOpen}},
		{Key: "relevant", Tone: metamodel.ToneAttention, Query: map[string]string{"status": stRelevant}},
		{Key: "planned", Query: map[string]string{"planned": "true"}},
	}}

func (m *Module) dashboardAction(ctx context.Context, _ sdk.Request) (sdk.Response, error) {
	res, err := m.db.Query(ctx, `SELECT g.company_code, g.mailbox, COALESCE(MAX(b.name), ''), g.status,
			CASE WHEN g.plan_label IS NOT NULL AND g.plan_label <> '' THEN 1 ELSE 0 END, COUNT(*)
		FROM mail__message g LEFT JOIN mail__mailbox b ON b.company_code = g.company_code AND b.code = g.mailbox
		GROUP BY 1, 2, 4, 5`)
	if err != nil {
		return sdk.Response{}, err
	}
	// Jedes aktive Postfach bekommt eine Kachel, auch wenn nichts offen ist.
	boxes, err := m.db.Query(ctx, `SELECT company_code, code, COALESCE(name, '') FROM mail__mailbox WHERE is_active = ?`, true)
	if err != nil {
		return sdk.Response{}, err
	}
	var rows []dashkit.Row
	for _, r := range boxes.Rows {
		rows = append(rows, dashkit.Row{CC: crud.Str(r[0]), Group: crud.Str(r[1]), GroupName: crud.Str(r[1]) + " " + crud.Str(r[2])})
	}
	for _, r := range res.Rows {
		var figures []string
		switch crud.Str(r[3]) {
		case stOpen:
			figures = append(figures, "open")
		case stRelevant:
			figures = append(figures, "relevant")
		}
		if toInt(r[4]) == 1 {
			figures = append(figures, "planned")
		}
		name := crud.Str(r[1])
		if n := crud.Str(r[2]); n != "" {
			name += " " + n
		}
		rows = append(rows, dashkit.Row{CC: crud.Str(r[0]), Group: crud.Str(r[1]), GroupName: name, Figures: figures, N: int64(toInt(r[5]))})
	}
	out, err := dashboardSpec.Build(ctx, rows)
	if err != nil {
		return sdk.Response{}, err
	}
	// Postausgang: Entwürfe
	dres, err := m.db.Query(ctx, `SELECT company_code, COUNT(*) FROM mail__outgoing WHERE status = ? GROUP BY 1`, outDraft)
	if err != nil {
		return sdk.Response{}, err
	}
	acc := dashkit.NewAccess(ctx)
	var drafts int64
	for _, r := range dres.Rows {
		if acc.Read(mailboxObject, crud.Str(r[0])) {
			drafts += int64(toInt(r[1]))
		}
	}
	if acc.Err != nil {
		return sdk.Response{}, acc.Err
	}
	q := map[string]string{"status": outDraft}
	title, titleKey := dashboardSpec.Label("outgoing")
	out.Tiles = append(out.Tiles, metamodel.DashboardTile{Key: "outgoing", Title: title, TitleKey: titleKey, Icon: "icon-send", Object: outgoingObject,
		Figures: []metamodel.DashboardFigure{dashboardSpec.NewFigure("drafts", drafts, metamodel.ToneInfo, outgoingObject, q)}})
	out.Summary = append(out.Summary, dashboardSpec.NewFigure("sum_drafts", drafts, metamodel.ToneInfo, outgoingObject, q))
	// Briefsendungen (seit 0.25.0): fällige Statusabfragen, Fristen in Gefahr
	due, risk, err := m.shipmentFigures(ctx)
	if err != nil {
		return sdk.Response{}, err
	}
	var nDue, nRisk int64
	for cc, n := range due {
		if acc.Read(mailboxObject, cc) {
			nDue += n
			nRisk += risk[cc]
		}
	}
	qDue, qRisk := map[string]string{"check_due": "due"}, map[string]string{"check_due": "risk"}
	st, stKey := dashboardSpec.Label("shipments")
	out.Tiles = append(out.Tiles, metamodel.DashboardTile{Key: "shipments", Title: st, TitleKey: stKey, Icon: "icon-mail", Object: shipmentObject,
		Figures: []metamodel.DashboardFigure{dashboardSpec.NewFigure("ship_due", nDue, metamodel.ToneAttention, shipmentObject, qDue),
			dashboardSpec.NewFigure("ship_risk", nRisk, metamodel.ToneDanger, shipmentObject, qRisk)}})
	if nDue > 0 {
		out.Summary = append(out.Summary, dashboardSpec.NewFigure("ship_due", nDue, metamodel.ToneAttention, shipmentObject, qDue))
	}
	if nRisk > 0 {
		out.Summary = append(out.Summary, dashboardSpec.NewFigure("ship_risk", nRisk, metamodel.ToneDanger, shipmentObject, qRisk))
	}
	return sdk.Response{Payload: out}, nil
}
