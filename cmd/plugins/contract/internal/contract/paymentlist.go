package contract

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"

	"github.com/coremesh-labs/coremesh/pkg/sdk"
	"github.com/coremesh-labs/coremesh/pkg/sdk/crud"
	"github.com/coremesh-labs/coremesh/pkg/sdk/metamodel"
	"github.com/coremesh-labs/coremesh/pkg/sdk/module"

	"github.com/coremesh-labs/coremesh-erp/pkg/banktransfer"
	"github.com/coremesh-labs/coremesh-erp/pkg/pricing"
)

// Zahlungsliste (seit 0.63.0, Auswertungen): alles, was wir bis „Fällig bis“ selbst
// überweisen müssen – je Zahlung ein Block mit GiroCode und Empfänger, IBAN, BIC,
// Betrag und Verwendungszweck zum Kopieren (webserver 0.75.0, {"blocks": …}).
//
//   - Offene Posten der Kreditoren aus dem Hauptbuch (OpenItem.list): Eingangsrechnungen
//     (Empfänger, Bank und Verwendungszweck wie „Überweisung …“ an der Rechnung,
//     SupplierInvoice.transfer) und gebuchte Sollstellungen (Verwendungszweck der
//     Vertragsart plus Text des Postens); Betrag = offener Betrag.
//   - Noch nicht gebuchte Fälligkeiten der Verträge, die wir bezahlen (Richtung
//     Verbindlichkeit), bis „Fällig bis“ – Betrag nach den am Fälligkeitstag gültigen
//     Konditionen (z. B. der neue Jahresbeitrag ab 01.01.).
//   - Verträge, deren Konditionen nur Rechnungsvorlagen sind (Abrechnungsweg Eingangs-
//     rechnung, z. B. Hausmeister), erscheinen über ihre Eingangsrechnungen, nicht als Fälligkeit.
//   - Nicht aufgeführt: Verträge mit Zahlweg, der selbst zahlt (Katalog Zahlwege:
//     „Mandat“ = Lastschrift, „Dauerauftrag“); ihre Zahl steht in der Meldung.
//
// Gebucht wird nichts – die Zahlung kommt mit dem Kontoauszug.

const (
	payListObject    = "ContractPaymentList"
	payListFormState = "formState"
	defaultListDays  = 30
)

var payListDef = metamodel.ObjectDefinition{
	Name: payListObject, Title: "Zahlungsliste", Icon: "icon-credit-card", FormState: payListFormState,
	Lifecycle: metamodel.Lifecycle{Type: metamodel.LifecycleImmutable},
	Fields: []metamodel.FieldDefinition{
		{Key: "company_code", Label: "Buchungskreis", Short: "BuKr", Type: tText, Required: true, Editable: true, ActionOnly: true, Lookup: lookupCC},
		{Key: "pay_to", Label: "Fällig bis", Help: "Offene Rechnungen und Sollstellungen bis zu diesem Tag (auch schon fällige) und Vertragszahlungen, die bis dahin fällig werden. " +
			"Vorschlag: heute plus die Tage der Einstellung „Zahlungshinweise“.", Type: tDate, Required: true, Editable: true, ActionOnly: true},
	},
	Actions: []metamodel.ActionConfig{{Name: "run", Kind: metamodel.KindCustom, Label: "Zahlungsliste erzeugen", FormState: true,
		Fields: []string{"company_code", "pay_to"}}},
}

func (m *Module) registerPaymentList(r *module.Router) {
	r.Object(payListObject).Section("Auswertungen").Describe(payListDef).
		Handle("run", m.paymentListAction).
		Handle(payListFormState, m.paymentListFormState)
}

func (m *Module) listDays(ctx context.Context, cc string) int {
	if _, _, err := m.hintDays(ctx, cc); err != nil { // legt die Einstellung an
		return defaultListDays
	}
	v := m.text(ctx, "SELECT COALESCE(list_days, '') FROM contract__payment_hint WHERE company_code = ?", cc)
	if strings.TrimSpace(v) == "" {
		return defaultListDays
	}
	return int(toInt(v))
}

func (m *Module) paymentListFormState(ctx context.Context, req sdk.Request) (sdk.Response, error) {
	var in metamodel.FormStateRequest
	if err := sdk.Decode(req.Payload, &in); err != nil {
		return sdk.Response{}, err
	}
	st := metamodel.FormState{Fields: map[string]metamodel.FieldState{}}
	cc := strings.TrimSpace(in.Values["company_code"])
	if cc == "" {
		if ccs := m.companyCodes(ctx); len(ccs) == 1 {
			cc = ccs[0]
			st.Fields["company_code"] = metamodel.FieldState{Value: &cc}
		}
	}
	if strings.TrimSpace(in.Values["pay_to"]) == "" && cc != "" {
		d := addDays(today(ctx), m.listDays(ctx, cc))
		st.Fields["pay_to"] = metamodel.FieldState{Value: &d}
	}
	return sdk.Response{Payload: st}, nil
}

// payment: eine Zeile der Zahlungsliste.
type payment struct {
	Due, Partner, Contract, Purpose, Source, Currency string
	Amount                                            string // Dezimalpunkt
	Minor                                             int64
	Bank                                              *banktransfer.Bank
	Payee, BankNote                                   string
}

// autoPay: Verträge, deren Zahlweg selbst zahlt (Lastschrift, Dauerauftrag) – Vertrag → Name des Zahlwegs.
func (m *Module) autoPay(ctx context.Context, cc string) (map[string]string, error) {
	res, err := m.db.Query(ctx, `SELECT k.contract_id, w.name FROM contract__contract k
		JOIN contract__payment_method w ON w.company_code = k.company_code AND w.code = k.payment_method
		WHERE k.company_code = ? AND (w.uses_mandate OR w.standing_order)`, cc)
	if err != nil {
		return nil, err
	}
	out := map[string]string{}
	for _, r := range res.Rows {
		out[crud.Str(r[0])] = crud.Str(r[1])
	}
	return out, nil
}

func (m *Module) paymentListAction(ctx context.Context, req sdk.Request) (sdk.Response, error) {
	var in struct {
		Data map[string]any `json:"data"`
	}
	if err := sdk.Decode(req.Payload, &in); err != nil {
		return sdk.Response{}, err
	}
	cc := strings.TrimSpace(crud.Str(in.Data["company_code"]))
	if cc == "" {
		return sdk.Response{}, crud.Invalid("Buchungskreis fehlt")
	}
	if ok, err := sdk.CheckAccess(ctx, "Contract", "read", cc); err != nil || !ok {
		return sdk.Response{}, fmt.Errorf("%w: Verträge im Buchungskreis %s", sdk.ErrPermissionDenied, cc)
	}
	to, err := crud.ParseDate(in.Data["pay_to"])
	if err != nil || to == "" {
		return sdk.Response{}, crud.Invalid("„Fällig bis“ fehlt bzw. ist kein Datum")
	}
	day := today(ctx) // Stichtag des Aufrufs, sonst heute
	auto, err := m.autoPay(ctx, cc)
	if err != nil {
		return sdk.Response{}, err
	}
	skipped := map[string]bool{}
	var list []*payment
	var problems []string

	open, err := m.openPayables(ctx, cc, to, auto, skipped)
	if err != nil {
		problems = append(problems, err.Error())
	}
	list = append(list, open...)
	due, err := m.duePayables(ctx, cc, day, to, auto, skipped)
	if err != nil {
		return sdk.Response{}, err
	}
	list = append(list, due...)
	sort.SliceStable(list, func(i, j int) bool { return list[i].Due < list[j].Due })

	blocks := make([]map[string]any, 0, len(list))
	totals := map[string]int64{}
	dec := map[string]int{}
	for _, p := range list {
		totals[p.Currency] += p.Minor
		dec[p.Currency] = len(p.Amount) - strings.LastIndex(p.Amount, ".") - 1
		if !strings.Contains(p.Amount, ".") {
			dec[p.Currency] = 0
		}
		blocks = append(blocks, m.payBlock(ctx, cc, p, day))
	}
	var sums []string
	for cur, v := range totals {
		sums = append(sums, pricing.FormatDE(formatAmount(v, dec[cur]))+" "+cur)
	}
	sort.Strings(sums)
	msg := fmt.Sprintf("%d Zahlungen bis %s", len(list), germanDate(to))
	if len(sums) > 0 {
		msg += ", zusammen " + strings.Join(sums, " + ")
	}
	msg += "."
	if n := len(skipped); n > 0 {
		msg += fmt.Sprintf(" %d Verträge mit Lastschrift bzw. Dauerauftrag nicht aufgeführt.", n)
	}
	if len(problems) > 0 {
		msg += " Hinweis: " + strings.Join(problems, "; ")
	}
	return sdk.Response{Payload: map[string]any{"message": msg, "blocks": blocks}}, nil
}

// payBlock: Block mit GiroCode und Kopierfeldern; ohne Bankverbindung nur Betrag und Zweck.
func (m *Module) payBlock(ctx context.Context, cc string, p *payment, today string) map[string]any {
	when := "fällig " + germanDate(p.Due)
	if p.Due < today {
		when = "fällig seit " + germanDate(p.Due)
	}
	note := strings.Join(nonEmpty(when, p.Source, p.BankNote), " · ")
	title := firstNonEmpty(p.Payee, banktransfer.PayeeName(ctx, m.services, p.Partner), p.Partner) + " – " + pricing.FormatDE(p.Amount) + " " + p.Currency
	if p.Bank == nil {
		return map[string]any{"title": title, "note": note, "copy": []map[string]any{
			{"label": "Betrag", "value": pricing.FormatDE(p.Amount) + " " + p.Currency, "copy": strings.ReplaceAll(p.Amount, ".", ",")},
			{"label": "Verwendungszweck", "value": p.Purpose}}}
	}
	pl := banktransfer.Payload(firstNonEmpty(p.Payee, p.Partner), *p.Bank, p.Amount, p.Currency, p.Purpose, "")
	return map[string]any{"title": title, "note": note, "copy": pl["copy"], "qr": pl["qr"]}
}

func nonEmpty(s ...string) []string {
	var out []string
	for _, x := range s {
		if strings.TrimSpace(x) != "" {
			out = append(out, x)
		}
	}
	return out
}

// withBank: Bankverbindung und Empfänger des Partners; fehlt sie, steht das im Hinweis.
func (m *Module) withBank(ctx context.Context, cc string, p *payment) {
	q := map[string]any{"company_code": cc, "partner_id": p.Partner}
	if p.Contract != "" {
		q = map[string]any{"company_code": cc, "contract_id": p.Contract}
	}
	bank, note, err := banktransfer.Find(ctx, m.services, p.Partner, firstNonEmpty(p.Due, today(ctx)), "Partner", q)
	if err != nil {
		p.BankNote = "keine Bankverbindung: " + err.Error()
		return
	}
	p.Bank, p.BankNote = &bank, note
	p.Payee = firstNonEmpty(bank.Holder, banktransfer.PayeeName(ctx, m.services, p.Partner))
}

// openPayables: offene Habenposten der Kreditoren bis zum Stichtag.
func (m *Module) openPayables(ctx context.Context, cc, to string, auto map[string]string, skipped map[string]bool) ([]*payment, error) {
	resp, err := m.services.Call(ctx, "OpenItem", "list", map[string]any{"query": map[string]any{"company_code": cc, "kind": "SUPPLIER", "open_only": true, "date_to": to}})
	if errors.Is(err, sdk.ErrUnimplemented) {
		return nil, fmt.Errorf("offene Posten nicht verfügbar – Hauptbuch nicht gestartet")
	}
	if err != nil {
		return nil, fmt.Errorf("offene Posten: %v", err)
	}
	var out []*payment
	invoices := map[string]map[string]map[string]any{} // Lieferant → Beleg → Rechnung
	for _, it := range listOf(resp.Payload) {
		minor := toInt(it["open_minor"]) // offener Betrag ohne Vorzeichen; Seite laut amount_minor
		if minor < 0 {
			minor = -minor
		}
		if toInt(it["amount_minor"]) >= 0 || minor == 0 {
			continue // Soll: Zahlung oder Gutschrift
		}
		contract := crud.Str(it["contract_id"])
		if auto[contract] != "" {
			skipped[contract] = true
			continue
		}
		p := &payment{Due: crud.Str(it["posting_date"]), Partner: crud.Str(it["partner_id"]), Contract: contract,
			Currency: firstNonEmpty(crud.Str(it["currency"]), "EUR"), Minor: minor, Amount: strings.TrimPrefix(crud.Str(it["open"]), "-")}
		doc, text := crud.Str(it["document_number"]), strings.TrimSpace(crud.Str(it["item_text"]))
		p.Source = "Beleg " + doc
		if inv := m.invoiceOfDoc(ctx, cc, p.Partner, doc, invoices); inv != nil {
			if m.fromInvoice(ctx, cc, inv, p) {
				out = append(out, p)
				continue
			}
		}
		if contract != "" {
			if c, err := m.contractOf(ctx, cc, contract); err == nil {
				p.Purpose = strings.TrimSpace(m.contractPurpose(ctx, c) + " " + text)
				p.Source += " · Vertrag " + c.ID + " " + c.Designation
			}
		}
		if p.Purpose == "" {
			p.Purpose = text
		}
		m.withBank(ctx, cc, p)
		out = append(out, p)
	}
	return out, nil
}

// invoiceOfDoc: Eingangsrechnung (Beschaffung) zum Beleg; ohne Beschaffung nichts.
func (m *Module) invoiceOfDoc(ctx context.Context, cc, supplier, doc string, cache map[string]map[string]map[string]any) map[string]any {
	byDoc, ok := cache[supplier]
	if !ok {
		byDoc = map[string]map[string]any{}
		if resp, err := m.services.Call(ctx, "SupplierInvoice", "list", map[string]any{"query": map[string]any{"company_code": cc, "supplier_id": supplier}}); err == nil {
			for _, inv := range listOf(resp.Payload) {
				if d := crud.Str(inv["document_number"]); d != "" {
					byDoc[d] = inv
				}
			}
		}
		cache[supplier] = byDoc
	}
	return byDoc[doc]
}

// fromInvoice: Empfänger, Bank und Verwendungszweck wie „Überweisung …“ an der Rechnung.
func (m *Module) fromInvoice(ctx context.Context, cc string, inv map[string]any, p *payment) bool {
	id := crud.Str(inv["invoice_id"])
	resp, err := m.services.Call(ctx, "SupplierInvoice", "transfer", map[string]any{"id": cc + "|" + id})
	if err != nil {
		return false
	}
	var pl struct {
		Copy []struct {
			Label, Value, Copy string
		} `json:"copy"`
	}
	if sdk.Decode(resp.Payload, &pl) != nil {
		return false
	}
	var bank banktransfer.Bank
	for _, f := range pl.Copy {
		switch f.Label {
		case "An (Empfänger)":
			p.Payee = f.Value
		case "IBAN":
			bank.IBAN = firstNonEmpty(f.Copy, strings.ReplaceAll(f.Value, " ", ""))
		case "BIC":
			bank.BIC = f.Value
		case "Verwendungszweck":
			p.Purpose = f.Value
		}
	}
	if bank.IBAN == "" {
		return false
	}
	p.Bank = &bank
	if d, _ := crud.ParseDate(inv["due_date"]); d != "" {
		p.Due = d
	}
	p.Source = strings.TrimSpace("Rechnung " + id + " " + crud.Str(inv["reference"]) + " · " + p.Source)
	return true
}

// duePayables: noch nicht gebuchte Fälligkeiten der Verträge, die wir bezahlen.
func (m *Module) duePayables(ctx context.Context, cc, today, to string, auto map[string]string, skipped map[string]bool) ([]*payment, error) {
	res, err := m.db.Query(ctx, `SELECT contract_id FROM contract__contract WHERE company_code = ? AND direction = ? AND status = ?
		AND valid_from <= ? AND (valid_to IS NULL OR valid_to = '' OR valid_to >= ?) ORDER BY contract_id`, cc, dirPayable, statusActive, to, today)
	if err != nil {
		return nil, err
	}
	var out []*payment
	for _, r := range res.Rows {
		id := crud.Str(r[0])
		if auto[id] != "" {
			skipped[id] = true
			continue
		}
		// seit 0.63.2: nur Rechnungsvorlagen (Abrechnungsweg Eingangsrechnung) – gezahlt wird
		// die Eingangsrechnung, sie steht unter den offenen Posten
		if m.text(ctx, `SELECT COUNT(*) FROM contract__condition k `+templateJoins+` WHERE k.company_code = ? AND k.contract_id = ?
			AND NOT `+templateSQL+` AND NOT `+memoSQL+` AND k.valid_to >= ? AND k.valid_from <= ?`, cc, id, today, to) == "0" {
			continue
		}
		c, err := m.contractOf(ctx, cc, id)
		if err != nil {
			continue
		}
		start := today
		if c.ValidFrom > start {
			start = c.ValidFrom
		}
		groups, dec, err := m.payGroups(ctx, c, start)
		if err != nil {
			continue
		}
		for _, g := range groups {
			for d, n := nextDue(g, start), 0; d <= to && n < 100; d, n = nextDue(g, addDays(d, 1)), n+1 {
				if c.ValidTo != "" && d > c.ValidTo {
					break
				}
				if m.text(ctx, "SELECT COUNT(*) FROM contract__posting WHERE company_code = ? AND contract_id = ? AND due_date = ?", cc, id, d) != "0" {
					continue // gebucht bzw. vorerfasst – offen steht es unter den Posten
				}
				amount := g.Amount
				if gd, _, err := m.payGroups(ctx, c, d); err == nil { // Konditionen am Fälligkeitstag
					amount = 0
					for _, x := range gd {
						if x.key() == g.key() {
							amount = x.Amount
						}
					}
				}
				if amount <= 0 {
					continue
				}
				p := &payment{Due: d, Partner: c.Partner, Contract: c.ID, Currency: firstNonEmpty(c.Currency, "EUR"), Minor: amount,
					Amount: formatAmount(amount, dec), Purpose: m.contractPurpose(ctx, c),
					Source: "Vertrag " + c.ID + " " + c.Designation + " · noch nicht gebucht (" + frequencyText(g.Frequency) + ")"}
				m.withBank(ctx, cc, p)
				out = append(out, p)
			}
		}
	}
	return out, nil
}

func listOf(p any) []map[string]any {
	var r struct {
		Items []map[string]any `json:"items"`
	}
	_ = sdk.Decode(p, &r)
	return r.Items
}
