package contract

import (
	"context"
	"strings"
	"time"

	"github.com/coremesh-labs/coremesh/pkg/sdk/crud"
	"github.com/coremesh-labs/coremesh/pkg/sdk/metamodel"
)

// Zahlungshinweise (seit 0.57.0) im Dashboard der Verträge: gebuchte Sollstellungen, deren
// Beleg im Hauptbuch noch einen offenen Posten hat (nicht ausgeglichen).
//
//   - Wir zahlen (Vertrag mit Richtung Verbindlichkeit – wir sind der Schuldner): alles, was
//     in den nächsten … Tagen fällig ist oder schon fällig war.
//   - Wir erhalten (Richtung Forderung – wir sind der Gläubiger): alles, was seit mindestens
//     … Tagen fällig und nicht bezahlt ist.
//
// Die Tage stehen je Buchungskreis in den Einstellungen „Zahlungshinweise“
// (Vorschlag 5 und 3); der Eintrag entsteht beim ersten Berechnen.

const (
	payHintObject = "ContractPaymentHint"

	// Vorschlagswerte für einen neuen Buchungskreis
	defaultPayableDays    = 5
	defaultReceivableDays = 3

	hintPayable    = "PAYABLE_DUE"        // wir zahlen: bald fällig bzw. fällig, nicht ausgeglichen
	hintReceivable = "RECEIVABLE_OVERDUE" // wir erhalten: überfällig, nicht bezahlt
)

var hintOptions = []metamodel.Option{
	{Value: hintPayable, Label: "von uns zu zahlen – bald fällig oder fällig, nicht ausgeglichen"},
	{Value: hintReceivable, Label: "Zahlungseingang überfällig, nicht bezahlt"}}

func (m *Module) paymentHintSetting() *crud.Entity {
	return &crud.Entity{
		Object: payHintObject, Customizing: true, Title: "Zahlungshinweise", Icon: "icon-bell", Table: "contract__payment_hint", Section: "Einstellungen",
		Keys: []string{"company_code"}, Order: "company_code", Filters: []string{"company_code"},
		Fields: []crud.Field{
			{Key: "company_code", Label: "Buchungskreis", Short: "BuKr", Type: tText, Required: true, Listable: true, Immutable: true, Lookup: lookupCC},
			{Key: "payable_days", Label: "Wir zahlen: Hinweis … Tage vor der Fälligkeit", Short: "Tage vorher", Type: tNum, Required: true, Listable: true,
				Help: "Verträge mit Richtung Verbindlichkeit: Das Dashboard zeigt gebuchte, noch nicht ausgeglichene Sollstellungen, die in so vielen Tagen fällig werden oder schon fällig sind."},
			{Key: "receivable_days", Label: "Wir erhalten: Hinweis … Tage nach der Fälligkeit", Short: "Tage danach", Type: tNum, Required: true, Listable: true,
				Help: "Verträge mit Richtung Forderung: Das Dashboard zeigt gebuchte Sollstellungen, die seit so vielen Tagen fällig und nicht bezahlt sind."},
			{Key: "list_days", Label: "Zahlungsliste: Vertragszahlungen der nächsten … Tage", Short: "Zahlungsliste", Type: tNum, Listable: true,
				Help: "Vorschlag für „Fällig bis“ der Zahlungsliste: heute plus so viele Tage. Leer = 30."},
		},
		Access: &crud.Access{Records: true, CompanyCode: "company_code"},
		CheckRecord: func(ctx context.Context, action string, rec crud.Record) error {
			return requireWrite(ctx, payHintObject, action, crud.Str(rec["company_code"]))
		},
		Validate: func(_ context.Context, rec, _ crud.Record) error {
			if toInt(rec["payable_days"]) < 0 || toInt(rec["receivable_days"]) < 0 || toInt(rec["list_days"]) < 0 {
				return crud.Invalid("Tage der Zahlungshinweise sind nicht negativ")
			}
			return nil
		},
	}
}

// hintDays: Tage des Buchungskreises; fehlt der Eintrag, entsteht er mit den Vorschlagswerten.
func (m *Module) hintDays(ctx context.Context, cc string) (payable, receivable int, err error) {
	res, err := m.db.Query(ctx, "SELECT payable_days, receivable_days FROM contract__payment_hint WHERE company_code = ?", cc)
	if err != nil {
		return 0, 0, err
	}
	if len(res.Rows) > 0 {
		return int(toInt(res.Rows[0][0])), int(toInt(res.Rows[0][1])), nil
	}
	if _, err := m.db.Exec(ctx, "INSERT INTO contract__payment_hint (company_code, payable_days, receivable_days) VALUES (?, ?, ?)",
		cc, defaultPayableDays, defaultReceivableDays); err != nil {
		return 0, 0, err
	}
	return defaultPayableDays, defaultReceivableDays, nil
}

// payHint: Sollstellungen eines Hinweises.
type payHint struct {
	N      int64
	Sums   map[string]int64 // je Währung
	Docs   [][2]string      // Buchungskreis, Beleg (für den Filter der Liste)
	Cutoff string           // Fälligkeit bis (einheitlich über die Buchungskreise, sonst leer)
	mixed  bool
}

func (h *payHint) add(cc, doc, cur string, amount int64, seen map[[2]string]bool) {
	h.N++
	if h.Sums == nil {
		h.Sums = map[string]int64{}
	}
	h.Sums[cur] += amount
	if k := [2]string{cc, doc}; !seen[k] {
		seen[k] = true
		h.Docs = append(h.Docs, k)
	}
}

func (h *payHint) cutoff(day string) {
	if h.Cutoff != "" && h.Cutoff != day {
		h.mixed = true
	}
	h.Cutoff = day
}

// paymentHints ermittelt beide Hinweise für die Buchungskreise, die allowed zulässt (nil = alle).
func (m *Module) paymentHints(ctx context.Context, allowed func(cc string) bool) (payable, receivable payHint, err error) {
	today := time.Now().Format(time.DateOnly)
	res, err := m.db.Query(ctx, `SELECT p.company_code, p.document_id, p.due_date, p.amount, COALESCE(p.currency, ''), c.direction
		FROM contract__posting p JOIN contract__contract c ON c.company_code = p.company_code AND c.contract_id = p.contract_id
		WHERE p.status = ? AND p.document_id IS NOT NULL AND p.document_id <> '' AND p.due_date IS NOT NULL
		ORDER BY p.company_code, p.due_date`, postingPosted)
	if err != nil {
		return payable, receivable, err
	}
	type ccInfo struct {
		open                   map[string]bool
		payUntil, receiveUntil string
	}
	infos := map[string]*ccInfo{}
	seenP, seenR := map[[2]string]bool{}, map[[2]string]bool{}
	for _, r := range res.Rows {
		cc := crud.Str(r[0])
		if allowed != nil && !allowed(cc) {
			continue
		}
		info := infos[cc]
		if info == nil {
			pd, rd, err := m.hintDays(ctx, cc)
			if err != nil {
				return payable, receivable, err
			}
			open, err := m.openDocs(ctx, cc)
			if err != nil {
				return payable, receivable, err
			}
			info = &ccInfo{open: open, payUntil: addDays(today, pd), receiveUntil: addDays(today, -rd)}
			infos[cc] = info
			payable.cutoff(info.payUntil)
			receivable.cutoff(info.receiveUntil)
		}
		doc, due := crud.Str(r[1]), dateOf(r[2])
		if !info.open[doc] {
			continue // ausgeglichen
		}
		switch crud.Str(r[5]) {
		case dirPayable:
			if due <= info.payUntil {
				payable.add(cc, doc, crud.Str(r[4]), toInt(r[3]), seenP)
			}
		case dirReceivable:
			if due <= info.receiveUntil {
				receivable.add(cc, doc, crud.Str(r[4]), toInt(r[3]), seenR)
			}
		}
	}
	for _, h := range []*payHint{&payable, &receivable} {
		if h.mixed {
			h.Cutoff = ""
		}
	}
	return payable, receivable, nil
}

// hintFilter: Filter „Zahlungshinweis“ der Sollstellungen – dieselbe Auswahl wie im Dashboard.
func (m *Module) hintFilter(ctx context.Context, v any) (string, []any, error) {
	mode := trimUpper(v)
	if mode != hintPayable && mode != hintReceivable {
		return "", nil, crud.Invalid("Zahlungshinweis %s unbekannt", crud.Str(v))
	}
	payable, receivable, err := m.paymentHints(ctx, nil)
	if err != nil {
		return "", nil, err
	}
	h, dir := payable, dirPayable
	if mode == hintReceivable {
		h, dir = receivable, dirReceivable
	}
	if len(h.Docs) == 0 {
		return "1 = 0", nil, nil
	}
	today := time.Now().Format(time.DateOnly)
	var parts []string
	var args []any
	for _, d := range h.Docs {
		pd, rd, err := m.hintDays(ctx, d[0])
		if err != nil {
			return "", nil, err
		}
		until := addDays(today, pd)
		if mode == hintReceivable {
			until = addDays(today, -rd)
		}
		parts = append(parts, "(company_code = ? AND document_id = ? AND due_date <= ?)")
		args = append(args, d[0], d[1], until)
	}
	where := "status = ? AND (" + strings.Join(parts, " OR ") + `) AND contract_id IN (SELECT c.contract_id FROM contract__contract c
		WHERE c.company_code = contract__posting.company_code AND c.direction = ?)`
	return where, append(append([]any{postingPosted}, args...), dir), nil
}

// hintFigure: Zahl eines Hinweises mit Summe und Stichtag („1.234,56 EUR · fällig bis 17.11.2026“).
func (m *Module) hintFigure(ctx context.Context, key string, h payHint, tone, mode string) metamodel.DashboardFigure {
	f := dashboardSpec.NewFigure(key, h.N, tone, postingObject, map[string]string{"payment_hint": mode})
	var text []string
	if len(h.Sums) == 1 {
		for cur, sum := range h.Sums {
			if cur != "" {
				text = append(text, germanAmount(formatAmount(sum, m.currencyDecimals(ctx, cur)))+" "+cur)
			}
		}
	}
	if h.Cutoff != "" {
		text = append(text, "fällig bis "+germanDate(h.Cutoff))
	}
	f.Text = strings.Join(text, " · ")
	return f
}
