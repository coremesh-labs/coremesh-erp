package contract

import (
	"context"
	"time"

	"github.com/coremesh-labs/coremesh/pkg/sdk"
	"github.com/coremesh-labs/coremesh/pkg/sdk/crud"
	"github.com/coremesh-labs/coremesh/pkg/sdk/metamodel"

	"github.com/coremesh-labs/coremesh-erp/pkg/dashkit"
)

// Dashboard (seit 0.56.0): Status der Verträge für die Startseite und die Übersicht des
// Moduls – je Vertragsart Entwürfe, laufende Verträge und davon solche, deren Ende feststeht;
// dazu offene Erinnerungen, Vertragsabrechnungen und noch nicht gebuchte Sollstellungen.
// Die Zahlen führen in die Listen (Filter „Laufzeit“ an den Verträgen).

const (
	dashboardObject = "ContractDashboard"

	termRunning = "RUNNING" // aktiv, Ende noch nicht erreicht
	termEnding  = "ENDING"  // davon mit festem Ende
)

var termOptions = []metamodel.Option{{Value: termRunning, Label: "laufend"}, {Value: termEnding, Label: "laufend, Ende steht fest"}}

// dashboardTexts: Beschriftungen des Dashboards (Übersetzungsschlüssel → deutscher Text).
var dashboardTexts = map[string]string{
	Name + ".dashboard.draft":            "Entwurf",
	Name + ".dashboard.running":          "laufend",
	Name + ".dashboard.ending":           "davon Ende steht fest",
	Name + ".dashboard.reminders":        "Erinnerungen",
	Name + ".dashboard.reminders_open":   "offen",
	Name + ".dashboard.settlements":      "Vertragsabrechnungen",
	Name + ".dashboard.settlement_open":  "offen",
	Name + ".dashboard.settlement_draft": "vorerfasst",
	Name + ".dashboard.postings":         "Sollstellungen",
	Name + ".dashboard.posting_draft":    "vorerfasst, noch nicht gebucht",
	Name + ".dashboard.sum_reminders":    "Erinnerungen offen",
	Name + ".dashboard.sum_settlements":  "Abrechnungen offen",
	Name + ".dashboard.sum_postings":     "Sollstellungen zu buchen",
	// seit 0.57.0: Zahlungshinweise
	Name + ".dashboard.payments":         "Zahlungen",
	Name + ".dashboard.pay_due":          "von uns zu zahlen, nicht ausgeglichen",
	Name + ".dashboard.receive_late":     "Zahlungseingang überfällig",
	Name + ".dashboard.sum_pay_due":      "von uns zu zahlen",
	Name + ".dashboard.sum_receive_late": "Zahlungseingänge überfällig",
}

var dashboardSpec = dashkit.Spec{Module: Name, Texts: dashboardTexts, Object: "Contract", GroupParam: "contract_type", Icon: "icon-file",
	Figures: []dashkit.Figure{
		{Key: "draft", Tone: metamodel.ToneAttention, Query: map[string]string{"status": statusDraft}},
		{Key: "running", Query: map[string]string{"term": termRunning}},
		{Key: "ending", Tone: metamodel.ToneAttention, Query: map[string]string{"term": termEnding}},
	}}

// termFilter: Filter „Laufzeit“ der Vertragsliste.
func termFilter(v any) (string, []any) {
	today := time.Now().Format(time.DateOnly)
	switch trimUpper(v) {
	case termEnding:
		return "status = ? AND valid_to >= ? AND valid_to < ?", []any{statusActive, today, openEnd}
	case termRunning:
		return "status = ? AND (valid_to IS NULL OR valid_to >= ?)", []any{statusActive, today}
	}
	return "1 = 0", nil
}

func (m *Module) dashboardAction(ctx context.Context, _ sdk.Request) (sdk.Response, error) {
	today := time.Now().Format(time.DateOnly)
	res, err := m.db.Query(ctx, `SELECT c.company_code, c.contract_type, COALESCE(MAX(t.name), ''), COALESCE(MAX(t.sort_order), 0), c.status,
			CASE WHEN c.valid_to IS NULL OR c.valid_to >= ? THEN 1 ELSE 0 END,
			CASE WHEN c.valid_to IS NOT NULL AND c.valid_to < ? THEN 1 ELSE 0 END, COUNT(*)
		FROM contract__contract c LEFT JOIN contract__contract_type t ON t.company_code = c.company_code AND t.code = c.contract_type
		GROUP BY 1, 2, 5, 6, 7`, today, openEnd)
	if err != nil {
		return sdk.Response{}, err
	}
	var rows []dashkit.Row
	for _, r := range res.Rows {
		var figures []string
		switch {
		case crud.Str(r[4]) == statusDraft:
			figures = []string{"draft"}
		case crud.Str(r[4]) == statusActive && toInt(r[5]) == 1:
			figures = []string{"running"}
			if toInt(r[6]) == 1 {
				figures = append(figures, "ending")
			}
		}
		name := crud.Str(r[1])
		if n := crud.Str(r[2]); n != "" {
			name += " " + n
		}
		rows = append(rows, dashkit.Row{CC: crud.Str(r[0]), Group: crud.Str(r[1]), GroupName: name, Sort: toInt(r[3]), Figures: figures, N: toInt(r[7])})
	}
	out, err := dashboardSpec.Build(ctx, rows)
	if err != nil {
		return sdk.Response{}, err
	}

	// Erinnerungen wie beim Öffnen ihrer Liste erst ermitteln, dann zählen.
	m.refreshReminders(ctx)
	acc := dashkit.NewAccess(ctx)
	count := func(sql string, args ...any) (int64, error) {
		res, err := m.db.Query(ctx, sql, args...)
		if err != nil {
			return 0, err
		}
		var n int64
		for _, r := range res.Rows {
			if acc.Read("Contract", crud.Str(r[0])) {
				n += toInt(r[1])
			}
		}
		return n, acc.Err
	}
	reminders, err := count(`SELECT company_code, COUNT(*) FROM contract__reminder WHERE status = ? GROUP BY 1`, remOpen)
	if err != nil {
		return sdk.Response{}, err
	}
	setOpen, err := count(`SELECT company_code, COUNT(*) FROM contract__settlement WHERE status = ? GROUP BY 1`, settlementOpen)
	if err != nil {
		return sdk.Response{}, err
	}
	setDraft, err := count(`SELECT company_code, COUNT(*) FROM contract__settlement WHERE status = ? GROUP BY 1`, settlementDraft)
	if err != nil {
		return sdk.Response{}, err
	}
	postDraft, err := count(`SELECT company_code, COUNT(*) FROM contract__posting WHERE status = ? GROUP BY 1`, postingDraft)
	if err != nil {
		return sdk.Response{}, err
	}
	// Zahlungshinweise: ohne Hauptbuch keine Aussage – der Rest bleibt.
	payable, receivable, hintErr := m.paymentHints(ctx, func(cc string) bool { return acc.Read("Contract", cc) })
	if hintErr != nil {
		m.log.WarnContext(ctx, "Dashboard: Zahlungshinweise nicht ermittelt", "err", hintErr.Error())
	}
	s := dashboardSpec
	q := func(status string) map[string]string { return map[string]string{"status": status} }
	tile := func(key, icon, object string, figures ...metamodel.DashboardFigure) metamodel.DashboardTile {
		title, titleKey := s.Label(key)
		return metamodel.DashboardTile{Key: "_" + key, Title: title, TitleKey: titleKey, Icon: icon, Object: object, Figures: figures}
	}
	out.Tiles = append(out.Tiles,
		tile("reminders", "icon-bell", reminderObject, s.NewFigure("reminders_open", reminders, metamodel.ToneAttention, reminderObject, q(remOpen))),
		tile("settlements", "icon-file", settlementObject,
			s.NewFigure("settlement_open", setOpen, metamodel.ToneAttention, settlementObject, q(settlementOpen)),
			s.NewFigure("settlement_draft", setDraft, metamodel.ToneInfo, settlementObject, q(settlementDraft))),
		tile("postings", "icon-list", postingObject, s.NewFigure("posting_draft", postDraft, metamodel.ToneAttention, postingObject, q(postingDraft))))
	if hintErr == nil {
		pay := m.hintFigure(ctx, "pay_due", payable, metamodel.ToneAttention, hintPayable)
		late := m.hintFigure(ctx, "receive_late", receivable, metamodel.ToneDanger, hintReceivable)
		// Zahlungen stehen vorn: Kachel der Übersicht und Zahlen der Startseite
		out.Tiles = append([]metamodel.DashboardTile{tile("payments", "icon-cash", postingObject, pay, late)}, out.Tiles...)
		sumPay, sumLate := pay, late
		sumPay.Label, sumPay.LabelKey = s.Label("sum_pay_due")
		sumLate.Label, sumLate.LabelKey = s.Label("sum_receive_late")
		out.Summary = append([]metamodel.DashboardFigure{sumPay, sumLate}, out.Summary...)
	}
	out.Summary = append(out.Summary,
		s.NewFigure("sum_reminders", reminders, metamodel.ToneAttention, reminderObject, q(remOpen)),
		s.NewFigure("sum_settlements", setOpen, metamodel.ToneAttention, settlementObject, q(settlementOpen)),
		s.NewFigure("sum_postings", postDraft, metamodel.ToneAttention, postingObject, q(postingDraft)))
	return sdk.Response{Payload: out}, nil
}
