package procurement

import (
	"context"
	"strings"
	"time"

	"github.com/coremesh-labs/coremesh/pkg/sdk"
	"github.com/coremesh-labs/coremesh/pkg/sdk/crud"
	"github.com/coremesh-labs/coremesh/pkg/sdk/metamodel"
)

// Dashboard (seit 0.25.0): Status der Beschaffung für die Startseite und die Übersicht
// des Moduls – Kacheln Eingangsrechnungen, Aufträge und Angebote. Gezählt wird in den
// Buchungskreisen, die der Benutzer lesen darf.
//
//   - Rechnungen: zu buchen (erfasst, vorerfasst), zu begleichen (gebucht, offener Posten
//     im Hauptbuch – wie bei den Zahlungserinnerungen), davon fällig (Fälligkeit erreicht).
//   - Aufträge: Entwürfe, erteilt und noch nicht (ganz) berechnet, davon mit überschrittener
//     geplanter Ausführung, und Aufträge, zu denen eine Rechnung zu begleichen ist.
//   - Angebote: offen.
//
// Die Zahlen führen in die Listen: Filter payment (Rechnungen) und open (Aufträge).

const (
	dashboardObject = "ProcurementDashboard"

	payUnpaid = "UNPAID" // gebucht, offener Posten im Hauptbuch
	payDue    = "DUE"    // davon Fälligkeit erreicht

	ordOpen    = "OPEN"    // erteilt, noch nicht (ganz) berechnet
	ordLate    = "LATE"    // davon geplante Ausführung überschritten
	ordPayable = "PAYABLE" // mit Rechnung, die zu begleichen ist
)

var (
	paymentOptions = []metamodel.Option{{Value: payUnpaid, Label: "zu begleichen"}, {Value: payDue, Label: "zu begleichen und fällig"}}
	openOptions    = []metamodel.Option{{Value: ordOpen, Label: "erteilt, noch nicht ganz berechnet"}, {Value: ordLate, Label: "Ausführung überfällig"},
		{Value: ordPayable, Label: "mit Rechnung zu begleichen"}}
)

// dashboardTexts: Beschriftungen des Dashboards (Übersetzungsschlüssel → deutscher Text).
var dashboardTexts = map[string]string{
	Name + ".dashboard.invoices":       "Eingangsrechnungen",
	Name + ".dashboard.orders":         "Aufträge",
	Name + ".dashboard.quotes":         "Angebote",
	Name + ".dashboard.to_post":        "zu buchen",
	Name + ".dashboard.unpaid":         "zu begleichen",
	Name + ".dashboard.due":            "davon fällig",
	Name + ".dashboard.reminders":      "Zahlungserinnerungen offen",
	Name + ".dashboard.order_drafts":   "Entwürfe",
	Name + ".dashboard.order_open":     "erteilt, offen",
	Name + ".dashboard.order_late":     "Ausführung überfällig",
	Name + ".dashboard.order_payable":  "mit Rechnung zu begleichen",
	Name + ".dashboard.quote_open":     "offen",
	Name + ".dashboard.sum_unpaid":     "Rechnungen zu begleichen",
	Name + ".dashboard.sum_to_post":    "Rechnungen zu buchen",
	Name + ".dashboard.sum_orders":     "Aufträge offen",
	Name + ".dashboard.sum_order_late": "Aufträge überfällig",
	Name + ".dashboard.sum_due":        "davon fällig",
}

func dashFigure(key string, n int64, tone, object string, query map[string]string) metamodel.DashboardFigure {
	k := Name + ".dashboard." + key
	return metamodel.DashboardFigure{Label: dashboardTexts[k], LabelKey: k, Count: n, Tone: tone, Object: object, Query: query}
}

func dashTitle(key string) (string, string) {
	k := Name + ".dashboard." + key
	return dashboardTexts[k], k
}

// unpaidInvoice: gebuchte Rechnung mit offenem Posten.
type unpaidInvoice struct {
	CC, ID, Order, Due, Currency string
	Open                         int64
}

// unpaidInvoices: gebuchte Rechnungen, deren Beleg im Hauptbuch noch einen offenen
// Posten hat – in den Buchungskreisen, die allowed zulässt (nil = alle).
func (m *Module) unpaidInvoices(ctx context.Context, allowed func(cc string) bool) ([]unpaidInvoice, error) {
	res, err := m.db.Query(ctx, `SELECT company_code, invoice_id, COALESCE(order_id, ''), due_date, COALESCE(document_id, ''), COALESCE(currency, '')
		FROM procurement__invoice WHERE status = ? ORDER BY company_code, invoice_id`, invoicePosted)
	if err != nil {
		return nil, err
	}
	opens := map[string]map[string]int64{}
	var out []unpaidInvoice
	for _, r := range res.Rows {
		cc := crud.Str(r[0])
		if allowed != nil && !allowed(cc) {
			continue
		}
		open, ok := opens[cc]
		if !ok {
			if open, err = m.openDocs(ctx, cc); err != nil {
				return nil, err
			}
			opens[cc] = open
		}
		p := strings.Split(crud.Str(r[4]), "|") // <Buchungskreis>|<Jahr>|<Beleg>
		if len(p) != 3 {
			continue
		}
		left := open[p[1]+"|"+p[2]]
		if left == 0 {
			continue
		}
		if left < 0 {
			left = -left
		}
		out = append(out, unpaidInvoice{CC: cc, ID: crud.Str(r[1]), Order: crud.Str(r[2]), Due: dateOf(r[3]), Currency: crud.Str(r[5]), Open: left})
	}
	return out, nil
}

func (u unpaidInvoice) due(today string) bool { return u.Due != "" && u.Due <= today }

// keysFilter: Bedingung „(company_code, column) in keys“; ohne Schlüssel trifft nichts.
func keysFilter(column string, keys [][2]string) (string, []any) {
	if len(keys) == 0 {
		return "1 = 0", nil
	}
	var parts []string
	var args []any
	for _, k := range keys {
		parts = append(parts, "(company_code = ? AND "+column+" = ?)")
		args = append(args, k[0], k[1])
	}
	return "(" + strings.Join(parts, " OR ") + ")", args
}

// paymentFilter: Filter payment der Rechnungsliste.
func (m *Module) paymentFilter(ctx context.Context, v any) (string, []any, error) {
	mode := trimUpper(v)
	if mode != payUnpaid && mode != payDue {
		return "", nil, crud.Invalid("Filter Zahlung: %s unbekannt", crud.Str(v))
	}
	unpaid, err := m.unpaidInvoices(ctx, nil)
	if err != nil {
		return "", nil, err
	}
	today := time.Now().Format(time.DateOnly)
	var keys [][2]string
	for _, u := range unpaid {
		if mode == payUnpaid || u.due(today) {
			keys = append(keys, [2]string{u.CC, u.ID})
		}
	}
	w, a := keysFilter("invoice_id", keys)
	return w, a, nil
}

// orderOpenSQL: erteilter Auftrag, der noch nicht (ganz) berechnet ist – Auftragssumme über
// den Rechnungen zum Auftrag (ohne stornierte und verworfene) bzw. ohne Summe noch keine Rechnung.
const orderOpenSQL = `status = ? AND (
	COALESCE(amount, 0) > (SELECT COALESCE(SUM(COALESCE(i.invoice_amount, (SELECT SUM(t.amount) FROM procurement__invoice_item t
		WHERE t.company_code = i.company_code AND t.invoice_id = i.invoice_id AND t.is_active = ?))), 0)
		FROM procurement__invoice i WHERE i.company_code = procurement__order.company_code AND i.order_id = procurement__order.order_id AND i.status NOT IN (?, ?))
	OR (COALESCE(amount, 0) = 0 AND NOT EXISTS (SELECT 1 FROM procurement__invoice i WHERE i.company_code = procurement__order.company_code
		AND i.order_id = procurement__order.order_id AND i.status NOT IN (?, ?))))`

func orderOpenArgs() []any {
	return []any{orderIssued, true, invoiceCancelled, invoiceDiscarded, invoiceCancelled, invoiceDiscarded}
}

// orderLateSQL: zusätzlich zu orderOpenSQL – geplante Ausführung überschritten.
const orderLateSQL = ` AND COALESCE(planned_to, planned_from) IS NOT NULL AND COALESCE(planned_to, planned_from) < ?`

// openFilter: Filter open der Auftragsliste.
func (m *Module) openFilter(ctx context.Context, v any) (string, []any, error) {
	today := time.Now().Format(time.DateOnly)
	switch trimUpper(v) {
	case ordOpen:
		return orderOpenSQL, orderOpenArgs(), nil
	case ordLate:
		return orderOpenSQL + orderLateSQL, append(orderOpenArgs(), today), nil
	case ordPayable:
		unpaid, err := m.unpaidInvoices(ctx, nil)
		if err != nil {
			return "", nil, err
		}
		w, a := keysFilter("order_id", payableOrders(unpaid))
		return w, a, nil
	}
	return "", nil, crud.Invalid("Filter offen: %s unbekannt", crud.Str(v))
}

// payableOrders: Aufträge (Buchungskreis, Nummer) der Rechnungen, die zu begleichen sind.
func payableOrders(unpaid []unpaidInvoice) [][2]string {
	seen := map[[2]string]bool{}
	var out [][2]string
	for _, u := range unpaid {
		k := [2]string{u.CC, u.Order}
		if u.Order != "" && !seen[k] {
			seen[k] = true
			out = append(out, k)
		}
	}
	return out
}

// amountText: Summe als Text, wenn alle Beträge dieselbe Währung haben („1.234,56 EUR“).
func (m *Module) amountText(ctx context.Context, sums map[string]int64) string {
	if len(sums) != 1 {
		return ""
	}
	for cur, sum := range sums {
		if sum != 0 && cur != "" {
			return germanAmount(formatAmount(sum, m.currencyDecimals(ctx, cur))) + " " + cur
		}
	}
	return ""
}

func (m *Module) dashboardAction(ctx context.Context, _ sdk.Request) (sdk.Response, error) {
	access := map[string]bool{}
	var accessErr error
	allowed := func(object string) func(string) bool {
		return func(cc string) bool {
			k := object + "|" + cc
			ok, seen := access[k]
			if !seen {
				var err error
				if ok, err = sdk.CheckAccess(ctx, object, "read", cc); err != nil {
					accessErr, ok = err, false
				}
				access[k] = ok
			}
			return ok
		}
	}
	// count: Anzahl (und Summe je Währung, wenn die Abfrage Währung und Betrag liefert) je Buchungskreis.
	count := func(object, sql string, args ...any) (int64, map[string]int64, error) {
		res, err := m.db.Query(ctx, sql, args...)
		if err != nil {
			return 0, nil, err
		}
		ok := allowed(object)
		var n int64
		sums := map[string]int64{}
		for _, r := range res.Rows {
			if !ok(crud.Str(r[0])) {
				continue
			}
			n += toInt(r[1])
			if len(r) >= 4 {
				sums[crud.Str(r[2])] += toInt(r[3])
			}
		}
		return n, sums, nil
	}
	today := time.Now().Format(time.DateOnly)
	q := func(kv ...string) map[string]string {
		out := map[string]string{}
		for i := 0; i+1 < len(kv); i += 2 {
			out[kv[i]] = kv[i+1]
		}
		return out
	}

	// --- Eingangsrechnungen ---
	toPost, _, err := count(invoiceObject, `SELECT company_code, COUNT(*) FROM procurement__invoice WHERE status IN (?, ?) GROUP BY company_code`, invoiceOpen, invoiceDraft)
	if err != nil {
		return sdk.Response{}, err
	}
	// Erinnerungen wie beim Öffnen ihrer Liste erst ermitteln – sonst zählen bezahlte mit.
	m.refreshReminders(ctx)
	reminders, _, err := count(invoiceObject, `SELECT company_code, COUNT(*) FROM procurement__invoice_reminder WHERE status = ? GROUP BY company_code`, remOpen)
	if err != nil {
		return sdk.Response{}, err
	}
	invFigures := []metamodel.DashboardFigure{dashFigure("to_post", toPost, metamodel.ToneAttention, invoiceObject, q("status", invoiceOpen+","+invoiceDraft))}
	sumFigures := []metamodel.DashboardFigure{}
	var payable int64
	unpaid, err := m.unpaidInvoices(ctx, allowed(invoiceObject))
	ledgerOK := err == nil
	if !ledgerOK {
		// Ohne Hauptbuch keine Aussage über Zahlungen – der Rest bleibt.
		m.log.WarnContext(ctx, "Dashboard: offene Posten nicht ermittelt", "err", err.Error())
	} else {
		var nDue int64
		sums, dueSums := map[string]int64{}, map[string]int64{}
		for _, u := range unpaid {
			sums[u.Currency] += u.Open
			if u.due(today) {
				nDue++
				dueSums[u.Currency] += u.Open
			}
		}
		payable = int64(len(payableOrders(unpaid)))
		fUnpaid := dashFigure("unpaid", int64(len(unpaid)), metamodel.ToneAttention, invoiceObject, q("payment", payUnpaid))
		fUnpaid.Text = m.amountText(ctx, sums)
		fDue := dashFigure("due", nDue, metamodel.ToneDanger, invoiceObject, q("payment", payDue))
		fDue.Text = m.amountText(ctx, dueSums)
		invFigures = append(invFigures, fUnpaid, fDue)
		sUnpaid := fUnpaid
		sUnpaid.Label, sUnpaid.LabelKey = dashTitle("sum_unpaid")
		sDue := fDue
		sDue.Label, sDue.LabelKey = dashTitle("sum_due")
		sumFigures = append(sumFigures, sUnpaid, sDue)
	}
	invFigures = append(invFigures, dashFigure("reminders", reminders, metamodel.ToneAttention, reminderObject, q("status", remOpen)))
	sToPost := dashFigure("sum_to_post", toPost, metamodel.ToneAttention, invoiceObject, q("status", invoiceOpen+","+invoiceDraft))
	sumFigures = append(sumFigures, sToPost)

	// --- Aufträge ---
	drafts, _, err := count(orderObject, `SELECT company_code, COUNT(*) FROM procurement__order WHERE status = ? GROUP BY company_code`, orderDraft)
	if err != nil {
		return sdk.Response{}, err
	}
	open, _, err := count(orderObject, `SELECT company_code, COUNT(*) FROM procurement__order WHERE `+orderOpenSQL+` GROUP BY company_code`, orderOpenArgs()...)
	if err != nil {
		return sdk.Response{}, err
	}
	late, _, err := count(orderObject, `SELECT company_code, COUNT(*) FROM procurement__order WHERE `+orderOpenSQL+orderLateSQL+` GROUP BY company_code`,
		append(orderOpenArgs(), today)...)
	if err != nil {
		return sdk.Response{}, err
	}
	ordFigures := []metamodel.DashboardFigure{
		dashFigure("order_drafts", drafts, "", orderObject, q("status", orderDraft)),
		dashFigure("order_open", open, "", orderObject, q("open", ordOpen)),
		dashFigure("order_late", late, metamodel.ToneDanger, orderObject, q("open", ordLate)),
	}
	if ledgerOK {
		ordFigures = append(ordFigures, dashFigure("order_payable", payable, metamodel.ToneAttention, orderObject, q("open", ordPayable)))
	}
	sumFigures = append(sumFigures, dashFigure("sum_orders", open, "", orderObject, q("open", ordOpen)))
	if late > 0 {
		sumFigures = append(sumFigures, dashFigure("sum_order_late", late, metamodel.ToneDanger, orderObject, q("open", ordLate)))
	}

	// --- Angebote ---
	quotes, _, err := count(quoteObject, `SELECT company_code, COUNT(*) FROM procurement__quote WHERE status = ? GROUP BY company_code`, quoteOpen)
	if err != nil {
		return sdk.Response{}, err
	}
	if accessErr != nil {
		return sdk.Response{}, accessErr
	}

	tile := func(key, icon, object string, figures []metamodel.DashboardFigure) metamodel.DashboardTile {
		title, titleKey := dashTitle(key)
		return metamodel.DashboardTile{Key: key, Title: title, TitleKey: titleKey, Icon: icon, Object: object, Figures: figures}
	}
	return sdk.Response{Payload: metamodel.DashboardResponse{
		Summary: sumFigures,
		Tiles: []metamodel.DashboardTile{
			tile("invoices", "icon-file", invoiceObject, invFigures),
			tile("orders", "icon-cart", orderObject, ordFigures),
			tile("quotes", "icon-file", quoteObject, []metamodel.DashboardFigure{dashFigure("quote_open", quotes, "", quoteObject, q("status", quoteOpen))}),
		},
	}}, nil
}
