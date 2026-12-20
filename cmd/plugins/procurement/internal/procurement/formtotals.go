package procurement

import (
	"context"
	"math/big"
	"strconv"
	"strings"

	"github.com/coremesh-labs/coremesh/pkg/sdk"
	"github.com/coremesh-labs/coremesh/pkg/sdk/crud"
	"github.com/coremesh-labs/coremesh/pkg/sdk/metamodel"

	"github.com/coremesh-labs/coremesh-erp/pkg/pricing"
)

// Summenzeile der Maske einer neuen Rechnung (seit 0.31.0, metamodel.TotalsAction),
// z. B. der KI-Maske im Dokumenteneingang: Positionen, nachgelagerte Konditionen
// (Umsatzsteuer je Steuerkennzeichen der Position, sonst des Kopfs) und Rechnungsbetrag
// laut Beleg – gerechnet wie beim Anlegen (recalc): dieselben Arten (Kopf, sonst Vertrag,
// sonst Standard), Sätze und Rundung. Weicht die Summe nur in der Toleranz der
// Rechnungsart ab, gleicht später die Steuerzeile aus.
//
//	SupplierInvoice.formTotals {company_code, record: Kopf, children: {positionen: [Positionen]}}
//	  → metamodel.TotalsResult

func (m *Module) formTotalsAction(ctx context.Context, req sdk.Request) (sdk.Response, error) {
	var in struct {
		CompanyCode string                      `json:"company_code"`
		Record      map[string]any              `json:"record"`
		Children    map[string][]map[string]any `json:"children"`
	}
	if err := sdk.Decode(req.Payload, &in); err != nil {
		return sdk.Response{}, err
	}
	res, err := m.formTotals(ctx, firstNonEmpty(crud.Str(in.Record["company_code"]), in.CompanyCode), in.Record, in.Children["positionen"])
	if err != nil {
		return sdk.Response{}, err
	}
	return sdk.Response{Payload: res}, nil
}

func (m *Module) formTotals(ctx context.Context, cc string, head map[string]any, items []map[string]any) (metamodel.TotalsResult, error) {
	var out metamodel.TotalsResult
	if head == nil {
		head = map[string]any{}
	}
	dec := m.currencyDecimals(ctx, crud.Str(head["currency"]))
	text := func(v int64) string { return pricing.FormatDE(pricing.FromMinor(v, dec).FloatString(dec)) }
	var lines []pricing.Line
	var net int64
	var hints []string
	for i, it := range items {
		amount, ok := minorOf(it["amount"], dec)
		if !ok { // Betrag fehlt: Menge × Einzelpreis
			q, okQ := ratOf(it["quantity"])
			p, okP := ratOf(it["unit_price"])
			if !okP {
				hints = append(hints, "Position "+strconv.Itoa(i+1)+" ohne Betrag")
				continue
			}
			if !okQ {
				q = big.NewRat(1, 1)
			}
			amount = pricing.Builtin(dec).Minor(new(big.Rat).Mul(q, p), dec)
		}
		net += amount
		lines = append(lines, pricing.Line{Key: strconv.Itoa(i + 1), Kinds: []string{trimUpper(it["condition_type"]), trimUpper(it["cost_category"])},
			TaxCode: firstNonEmpty(strings.TrimSpace(crud.Str(it["tax_code"])), strings.TrimSpace(crud.Str(head["tax_code"]))), Amount: amount})
	}
	out.Lines = append(out.Lines, metamodel.TotalsLine{Label: "Summe der Positionen", Value: text(net)})
	total := net
	all, _ := m.dependentDefs(ctx, cc)
	codes := dependentCodes(head["dependent_types"])
	if codes == nil {
		codes = m.defaultDependents(ctx, cc, strings.TrimSpace(crud.Str(head["framework_contract"])), crud.Str(head["invoice_date"]), all)
	}
	want := map[string]bool{}
	for _, c := range codes {
		want[c] = true
	}
	var defs []pricing.Dependent
	for _, d := range all {
		if want[d.Code] {
			defs = append(defs, d)
		}
	}
	if len(lines) > 0 && len(defs) > 0 {
		results, err := pricing.Apply(defs, lines, dec, func(code string) (*big.Rat, error) {
			r, _, _, err := pricing.New(m.services).TaxRate(ctx, code)
			return r, err
		}, func(code string) pricing.Rounding { return pricing.New(m.services).Rounding(ctx, cc, code, dec) })
		if err != nil {
			hints = append(hints, err.Error())
		}
		for _, r := range results {
			if r.Dependent.Effect == pricing.EffectShare {
				continue // Anteil: aus den Positionen herausgerechnet, die Summe bleibt
			}
			total += r.Amount
			out.Lines = append(out.Lines, metamodel.TotalsLine{Label: r.Text(dec), Value: text(r.Amount)})
		}
	}
	if total != net {
		out.Lines = append(out.Lines, metamodel.TotalsLine{Label: "Zusammen", Value: text(total), State: "sum"})
	} else {
		out.Lines[0].State = "sum"
	}
	stated, ok := minorOf(head["invoice_amount"], dec)
	if !ok {
		hints = append(hints, "Rechnungsbetrag laut Beleg fehlt")
		out.Message = strings.Join(hints, " · ")
		return out, nil
	}
	out.Lines = append(out.Lines, metamodel.TotalsLine{Label: "Rechnungsbetrag laut Beleg", Value: text(stated)})
	diff := stated - total
	switch {
	case diff == 0:
		out.Lines = append(out.Lines, metamodel.TotalsLine{Label: "Differenz", Value: text(0), State: "ok"})
	case total != net && abs64(diff) <= m.typeTolerance(ctx, cc, crud.Str(head["invoice_type"]), dec):
		out.Lines = append(out.Lines, metamodel.TotalsLine{Label: "Differenz (Rundung)", Value: text(diff), State: "ok"})
		hints = append(hints, "Rundung: gleicht die Steuerzeile aus")
	default:
		out.Lines = append(out.Lines, metamodel.TotalsLine{Label: "Differenz", Value: text(diff), State: "warn"})
		hints = append(hints, "Beim Anlegen wird die Differenz eine weitere Position")
	}
	out.Message = strings.Join(hints, " · ")
	return out, nil
}

// dependentCodes: nachgelagerte Arten des Kopfs; nil = nicht angegeben (Standard),
// „-“ = keine.
func dependentCodes(v any) []string {
	var parts []string
	switch x := v.(type) {
	case nil:
		return nil
	case []any:
		for _, p := range x {
			parts = append(parts, crud.Str(p))
		}
	default:
		parts = strings.Split(crud.Str(x), ",")
	}
	codes := []string{}
	given := false
	for _, c := range parts {
		if c = trimUpper(c); c != "" {
			given = true
			if c != "-" {
				codes = append(codes, c)
			}
		}
	}
	if !given {
		return nil
	}
	return codes
}

// typeTolerance: Rundungsdifferenz der Rechnungsart in der kleinsten Einheit.
func (m *Module) typeTolerance(ctx context.Context, cc, typ string, dec int) int64 {
	t, err := m.invoiceTypeOf(ctx, cc, typ)
	if err != nil {
		return 0
	}
	v, err := parseAmount(t.TaxTolerance, dec)
	if err != nil || v < 0 {
		return 0
	}
	return v
}

// ratOf: Zahl aus der Maske (Text deutsch oder mit Punkt, Zahl).
func ratOf(v any) (*big.Rat, bool) {
	var s string
	switch x := v.(type) {
	case nil:
		return nil, false
	case float64:
		s = strconv.FormatFloat(x, 'f', -1, 64)
	default:
		s = crud.Str(x)
	}
	if strings.TrimSpace(s) == "" {
		return nil, false
	}
	r, err := pricing.ParseDecimal(s)
	return r, err == nil
}

// minorOf: Betrag aus der Maske in der kleinsten Einheit (gerundet).
func minorOf(v any, dec int) (int64, bool) {
	r, ok := ratOf(v)
	if !ok {
		return 0, false
	}
	return pricing.Builtin(dec).Minor(r, dec), true
}
