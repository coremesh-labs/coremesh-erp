package ledger

import (
	"context"
	"strings"

	"github.com/coremesh-labs/coremesh/pkg/sdk"
	"github.com/coremesh-labs/coremesh/pkg/sdk/crud"
	"github.com/coremesh-labs/coremesh/pkg/sdk/metamodel"

	"github.com/coremesh-labs/coremesh-erp/pkg/dashkit"
)

// Dashboard (seit 0.41.0): Status des Hauptbuchs für die Startseite und die Übersicht des
// Moduls – Vorerfassungen, die noch zu buchen sind, offene Barauslagen und die offenen Posten
// auf den Abstimmkonten (Forderungen an Debitoren, Verbindlichkeiten an Kreditoren) mit Summe.
// Gezählt wird in den Buchungskreisen, die der Benutzer lesen darf.

const dashboardObject = "LedgerDashboard"

// dashboardTexts: Beschriftungen des Dashboards (Übersetzungsschlüssel → deutscher Text).
var dashboardTexts = map[string]string{
	Name + ".dashboard.drafts":        "Vorerfassung",
	Name + ".dashboard.draft_open":    "zu buchen",
	Name + ".dashboard.cash":          "Barauslagen",
	Name + ".dashboard.cash_open":     "offen",
	Name + ".dashboard.open_items":    "Offene Posten",
	Name + ".dashboard.customers":     "Debitoren (Forderungen)",
	Name + ".dashboard.suppliers":     "Kreditoren (Verbindlichkeiten)",
	Name + ".dashboard.sum_drafts":    "Vorerfassungen zu buchen",
	Name + ".dashboard.sum_cash":      "Barauslagen offen",
	Name + ".dashboard.sum_customers": "offene Posten Debitoren",
	Name + ".dashboard.sum_suppliers": "offene Posten Kreditoren",
}

var dashboardSpec = dashkit.Spec{Module: Name, Texts: dashboardTexts}

func (m *Module) dashboardAction(ctx context.Context, _ sdk.Request) (sdk.Response, error) {
	s := dashboardSpec
	acc := dashkit.NewAccess(ctx)
	count := func(object, sql string, args ...any) (int64, error) {
		res, err := m.db.Query(ctx, sql, args...)
		if err != nil {
			return 0, err
		}
		var n int64
		for _, r := range res.Rows {
			if acc.Read(object, crud.Str(r[0])) {
				n += toInt(r[1])
			}
		}
		return n, acc.Err
	}
	drafts, err := count("JournalDraft", `SELECT company_code_id, COUNT(*) FROM ledger__draft_header WHERE status = ? GROUP BY 1`, draftOpen)
	if err != nil {
		return sdk.Response{}, err
	}
	cash, err := count(cashExpenseObject, `SELECT company_code_id, COUNT(*) FROM ledger__cash_expense WHERE status = ? GROUP BY 1`, cashOpen)
	if err != nil {
		return sdk.Response{}, err
	}

	// Offene Posten je Abstimmkontoart: Anzahl und Summe je Währung.
	type side struct {
		n    int64
		sums map[string]int64
	}
	sides := map[string]*side{"CUSTOMER": {sums: map[string]int64{}}, "SUPPLIER": {sums: map[string]int64{}}}
	ccs, err := m.db.Query(ctx, `SELECT company_code_id FROM ledger__company_config`)
	if err != nil {
		return sdk.Response{}, err
	}
	for _, r := range ccs.Rows {
		cc := crud.Str(r[0])
		if m.openItemAuthorized(ctx, cc, false) != nil {
			continue
		}
		cfg, err := m.config(ctx, cc)
		if err != nil {
			continue // Buchungskreis ohne vollständige Einrichtung
		}
		items, err := m.loadItems(ctx, cc, cfg.Ledger, itemFilter{})
		if err != nil {
			return sdk.Response{}, err
		}
		for _, it := range items {
			sd := sides[it.Kind]
			if sd == nil || it.Open == 0 {
				continue
			}
			sd.n++
			// Vorzeichen aus Sicht der Kontoart: Forderung = Soll, Verbindlichkeit = Haben
			open := it.Open
			if it.debit() != (it.Kind == "CUSTOMER") {
				open = -open
			}
			sd.sums[it.Currency] += open
		}
	}
	amount := func(sd *side) string {
		if len(sd.sums) != 1 {
			return ""
		}
		for cur, sum := range sd.sums {
			return germanAmount(formatAmount(sum, m.dashDecimals(ctx, cur))) + " " + cur
		}
		return ""
	}
	q := func(status string) map[string]string { return map[string]string{"status": status} }
	tile := func(key, icon, object string, figures ...metamodel.DashboardFigure) metamodel.DashboardTile {
		title, titleKey := s.Label(key)
		return metamodel.DashboardTile{Key: key, Title: title, TitleKey: titleKey, Icon: icon, Object: object, Figures: figures}
	}
	item := func(key, kind string) metamodel.DashboardFigure {
		f := s.NewFigure(key, sides[kind].n, "", "", nil) // ohne Liste: Zahl ohne Verweis
		f.Text = amount(sides[kind])
		return f
	}
	out := metamodel.DashboardResponse{
		Summary: []metamodel.DashboardFigure{
			s.NewFigure("sum_drafts", drafts, metamodel.ToneAttention, "JournalDraft", q(draftOpen)),
			s.NewFigure("sum_cash", cash, metamodel.ToneAttention, cashExpenseObject, q(cashOpen)),
			item("sum_customers", "CUSTOMER"), item("sum_suppliers", "SUPPLIER"),
		},
		Tiles: []metamodel.DashboardTile{
			tile("drafts", "icon-edit", "JournalDraft", s.NewFigure("draft_open", drafts, metamodel.ToneAttention, "JournalDraft", q(draftOpen))),
			tile("cash", "icon-cash", cashExpenseObject, s.NewFigure("cash_open", cash, metamodel.ToneAttention, cashExpenseObject, q(cashOpen))),
			tile("open_items", "icon-list", "", item("customers", "CUSTOMER"), item("suppliers", "SUPPLIER")),
		},
	}
	return sdk.Response{Payload: out}, nil
}

// dashDecimals: Nachkommastellen der Währung (unbekannt = 2).
func (m *Module) dashDecimals(ctx context.Context, code string) int {
	res, err := m.db.Query(ctx, "SELECT decimals FROM ledger__currency WHERE code = ?", code)
	if err != nil || len(res.Rows) == 0 {
		return 2
	}
	return int(toInt(res.Rows[0][0]))
}

// germanAmount: "1234.56" → "1.234,56" (Anzeige; Tausenderpunkt, Dezimalkomma).
func germanAmount(s string) string {
	sign := ""
	if strings.HasPrefix(s, "-") {
		sign, s = "-", s[1:]
	}
	whole, frac, hasFrac := strings.Cut(s, ".")
	var b strings.Builder
	for i, c := range whole {
		if i > 0 && (len(whole)-i)%3 == 0 {
			b.WriteByte('.')
		}
		b.WriteRune(c)
	}
	if hasFrac {
		b.WriteString("," + frac)
	}
	return sign + b.String()
}
