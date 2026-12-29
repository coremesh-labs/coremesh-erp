package contract

import (
	"context"
	"fmt"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/coremesh-labs/coremesh/pkg/sdk"
	"github.com/coremesh-labs/coremesh/pkg/sdk/crud"
	"github.com/coremesh-labs/coremesh/pkg/sdk/metamodel"

	"github.com/coremesh-labs/coremesh-erp/pkg/reportapi"
)

// Jahresaufstellung eines Darlehens (seit 0.66.0): Brief an die Partner des Vertrags
// (Rolle der Vertragsart, z. B. die Darlehensgeber) mit den Zinsen, der Tilgung und
// der Restschuld eines Kalenderjahres – für deren Steuererklärung und als Beleg der
// Darlehensentwicklung. Grundlage sind die gebuchten Sollstellungen des Vertrags
// (Konditionsarten der Darlehenskondition), nicht der Plan: je Fälligkeit Zins,
// Tilgung und Sondertilgung, der Tag der Zahlung aus dem Ausgleich im Hauptbuch und
// die Restschuld aus dem Darlehenskonto am Jahresende.
//
// Vorlage und Dokumentart im DMS stehen an der Vertragsart (statement_template,
// statement_doc_type); die Vorlage entscheidet über Form und Text – endfällige
// Darlehen (nur Zinsen) zeigt die mitgelieferte Vorlage als kurze Tabelle, andere
// mit allen Raten. Datenformat contract.loan_statement/1.

const (
	loanStatementAction = "loanStatement"
	loanStatementFormat = "contract.loan_statement/1"
)

// loanStmtTerm: Angaben der Darlehenskondition am Jahresende.
type loanStmtTerm struct {
	Account, Rate, Repayment, Purpose        string
	InterestType, PrincipalType, SpecialType string
	DisbursementType                         string
	Principal, Original, Prior               int64
}

func (m *Module) loanStmtTerm(ctx context.Context, cc, id, date string) (*loanStmtTerm, error) {
	res, err := m.db.Query(ctx, `SELECT loan_account, interest_rate, repayment_type, COALESCE(purpose, ''), interest_type, principal_type,
		COALESCE(special_type, ''), COALESCE(disbursement_type, ''), principal, original_amount, prior_installments
		FROM contract__loan WHERE company_code = ? AND contract_id = ? AND valid_from <= ? ORDER BY valid_from DESC`, cc, id, date)
	if err != nil {
		return nil, err
	}
	if len(res.Rows) == 0 {
		return nil, crud.Invalid("Vertrag %s hat am %s keine Darlehenskondition", id, germanDate(date))
	}
	r := res.Rows[0]
	t := &loanStmtTerm{Account: crud.Str(r[0]), Rate: crud.Str(r[1]), Repayment: crud.Str(r[2]), Purpose: crud.Str(r[3]),
		InterestType: crud.Str(r[4]), PrincipalType: crud.Str(r[5]), SpecialType: crud.Str(r[6]), DisbursementType: crud.Str(r[7]),
		Principal: toInt(r[8]), Original: toInt(r[9]), Prior: toInt(r[10])}
	if r[9] == nil {
		t.Original = t.Principal
	}
	return t, nil
}

// loanStmtRow: eine Fälligkeit im Jahr.
type loanStmtRow struct {
	Due, From, To, Paid               string
	Interest, Principal, Special, Out int64
	Docs                              []string
}

func (m *Module) loanStatementAction(ctx context.Context, req sdk.Request) (sdk.Response, error) {
	var in struct {
		ID   string `json:"id"`
		Data struct {
			Year     any    `json:"yr_year"`
			Date     string `json:"yr_date"`
			Template string `json:"yr_template"`
			Store    any    `json:"yr_store"`
		} `json:"data"`
	}
	if err := sdk.Decode(req.Payload, &in); err != nil {
		return sdk.Response{}, err
	}
	key, err := m.set.Entity("Contract").ParseID(in.ID)
	if err != nil {
		return sdk.Response{}, err
	}
	cc, id := crud.Str(key["company_code"]), crud.Str(key["contract_id"])
	store := crud.AsBool(in.Data.Store)
	right := "get"
	if store {
		right = "update"
	}
	if ok, err := sdk.CheckAccess(ctx, "Contract", right, cc); err != nil || !ok {
		return sdk.Response{}, fmt.Errorf("%w: Vertrag %s", sdk.ErrPermissionDenied, id)
	}
	year := int(toInt(in.Data.Year))
	if year == 0 {
		year = defaultStatementYear(crud.KeyDate(ctx))
	}
	if year < 1900 || year > 9999 {
		return sdk.Response{}, crud.Invalid("Jahr: vierstellig, z. B. 2026")
	}
	letterDate, err := optDate(in.Data.Date, "Briefdatum")
	if err != nil {
		return sdk.Response{}, err
	}
	if letterDate == "" {
		letterDate = crud.KeyDate(ctx)[:10]
	}
	c, err := m.contractOf(ctx, cc, id)
	if err != nil {
		return sdk.Response{}, err
	}
	template, docType, err := m.statementSettings(ctx, cc, c.Type)
	if err != nil {
		return sdk.Response{}, err
	}
	if t := strings.TrimSpace(in.Data.Template); t != "" {
		template = t
	}
	if template == "" {
		if opts := reportapi.Templates(ctx, m.services, usageLoanStatement); len(opts) > 0 {
			template = opts[0].Value
		} else {
			return sdk.Response{}, crud.Invalid("Keine Vorlage mit der Verwendung %s (Vorlagen → Vorlagen; „Beispiele anlegen …“ legt LOAN_STATEMENT an)", usageLoanStatement)
		}
	}
	if !strings.Contains(template, "|") {
		template += "|de"
	}
	data, info, err := m.loanStatementData(ctx, c, year, letterDate)
	if err != nil {
		return sdk.Response{}, err
	}
	head := fmt.Sprintf("Jahresaufstellung %d %s", year, c.ID)
	out, err := reportapi.Render(ctx, m.services, cc, template, head, data)
	if err != nil {
		return sdk.Response{}, err
	}
	msg := crud.Str(out["message"])
	if store {
		var file metamodel.Content
		if d, ok := out["download"]; !ok || sdk.Decode(d, &file) != nil || file.Content == "" {
			return sdk.Response{}, crud.Invalid("%s: kein Ergebnis (%s)", head, msg)
		}
		if docType == "" {
			return sdk.Response{}, crud.Invalid("Vertragsart %s: Dokumentart im DMS fehlt (Abschnitt Jahresaufstellung) – ohne „Im DMS ablegen“ nur herunterladen", c.Type)
		}
		refs := []any{map[string]any{"object": "Contract", "key": cc + "|" + id}}
		resp, err := m.services.Call(ctx, "DmsDocument", "store", map[string]any{"company_code": cc, "content": file.Content,
			"file_name": firstNonEmpty(file.FileName, id+".pdf"), "content_type": firstNonEmpty(file.ContentType, "application/pdf"),
			"doc_type": docType, "doc_date": letterDate, "title": fmt.Sprintf("Jahresaufstellung %d %s %s", year, id, c.Designation),
			"partner_id": c.Partner, "refs": refs})
		if err != nil {
			return sdk.Response{}, crud.Invalid("Jahresaufstellung nicht im DMS abgelegt: %v", err)
		}
		var d struct {
			Name string `json:"name"`
		}
		_ = sdk.Decode(resp.Payload, &d)
		msg += " – im DMS: " + d.Name
	}
	if info != "" {
		msg += " – " + info
	}
	out["message"] = msg
	return sdk.Response{Payload: out}, nil
}

// defaultStatementYear: im Januar das Vorjahr, sonst das laufende Jahr.
func defaultStatementYear(keyDate string) int {
	t, err := time.Parse("2006-01-02", keyDate[:min(len(keyDate), 10)])
	if err != nil {
		return time.Now().Year()
	}
	if t.Month() == time.January {
		return t.Year() - 1
	}
	return t.Year()
}

// statementSettings: Vorlage und Dokumentart der Jahresaufstellung an der Vertragsart.
func (m *Module) statementSettings(ctx context.Context, cc, typ string) (string, string, error) {
	res, err := m.db.Query(ctx, `SELECT COALESCE(statement_template, ''), COALESCE(statement_doc_type, '')
		FROM contract__contract_type WHERE company_code = ? AND code = ?`, cc, typ)
	if err != nil {
		return "", "", err
	}
	if len(res.Rows) == 0 {
		return "", "", nil
	}
	return strings.TrimSpace(crud.Str(res.Rows[0][0])), strings.TrimSpace(crud.Str(res.Rows[0][1])), nil
}

// loanStatementData: Daten im Format contract.loan_statement/1; info = Hinweise
// (noch nicht bezahlte oder nicht gebuchte Fälligkeiten) für die Meldung.
func (m *Module) loanStatementData(ctx context.Context, c *contractRow, year int, letterDate string) (map[string]any, string, error) {
	cc, id := c.CompanyCode, c.ID
	from, to := fmt.Sprintf("%04d-01-01", year), fmt.Sprintf("%04d-12-31", year)
	term, err := m.loanStmtTerm(ctx, cc, id, to)
	if err != nil {
		return nil, "", err
	}
	dec := m.currencyDecimals(ctx, c.Currency)
	money := func(v int64) float64 { f, _ := strconv.ParseFloat(formatAmount(v, dec), 64); return f }

	// Sollstellungen des Jahres je Fälligkeit (Original und Nachberechnung, nur gebucht)
	res, err := m.db.Query(ctx, `SELECT due_date, condition_type, amount, period_from, period_to, status, COALESCE(document_number, '')
		FROM contract__posting WHERE company_code = ? AND contract_id = ? AND due_date >= ? AND due_date <= ? AND status <> ?
		ORDER BY due_date`, cc, id, from, to, postingReversed)
	if err != nil {
		return nil, "", err
	}
	rows := map[string]*loanStmtRow{}
	drafts := 0
	for _, r := range res.Rows {
		if crud.Str(r[5]) != postingPosted {
			drafts++
			continue
		}
		due := dateOf(r[0])
		row := rows[due]
		if row == nil {
			row = &loanStmtRow{Due: due}
			rows[due] = row
		}
		pf, pt := dateOf(r[3]), dateOf(r[4])
		if row.From == "" || pf < row.From {
			row.From = pf
		}
		if pt > row.To {
			row.To = pt
		}
		amt := toInt(r[2])
		switch crud.Str(r[1]) {
		case term.InterestType:
			row.Interest += amt
		case term.PrincipalType:
			row.Principal += amt
		case term.SpecialType:
			row.Special += amt
		case term.DisbursementType:
			row.Out += amt
		default:
			continue
		}
		if d := crud.Str(r[6]); d != "" && !slices.Contains(row.Docs, d) {
			row.Docs = append(row.Docs, d)
		}
	}
	if len(rows) == 0 {
		msg := fmt.Sprintf("Vertrag %s: %d keine gebuchten Fälligkeiten", id, year)
		if drafts > 0 {
			msg += fmt.Sprintf(" (%d vorerfasst – zuerst buchen)", drafts)
		}
		return nil, "", crud.Invalid("%s – Sollstellungen mit „Buchen …“ am Vertrag", msg)
	}
	paid := m.loanPaidDates(ctx, cc, id)

	// laufende Nummer: Raten vor der Übernahme + gebuchte Fälligkeiten bis zur Rate
	counted, err := m.db.Query(ctx, `SELECT DISTINCT due_date FROM contract__posting WHERE company_code = ? AND contract_id = ? AND status = ?
		AND condition_type IN (?, ?) AND due_date <= ? ORDER BY due_date`, cc, id, postingPosted, term.InterestType, term.PrincipalType, to)
	if err != nil {
		return nil, "", err
	}
	number := map[string]int64{}
	for i, r := range counted.Rows {
		number[dateOf(r[0])] = term.Prior + int64(i) + 1
	}

	// Restschuld: Darlehenskonto am Jahresende; Anfang = Ende + Tilgung − Auszahlung des Jahres
	endBal, err := m.loanBalance(ctx, cc, id, term.Account, to)
	if err != nil {
		return nil, "", err
	}
	dues := make([]string, 0, len(rows))
	var sumInt, sumPrin, sumSpec, sumOut int64
	for d, r := range rows {
		dues = append(dues, d)
		sumInt += r.Interest
		sumPrin += r.Principal
		sumSpec += r.Special
		sumOut += r.Out
	}
	sort.Strings(dues)
	startBal := endBal + sumPrin + sumSpec - sumOut
	bal := startBal
	var list []any
	open := 0
	for _, d := range dues {
		r := rows[d]
		capital := bal
		bal = bal - r.Principal - r.Special + r.Out
		r.Paid = paidOf(paid, r.Docs)
		if r.Paid == "" && r.Interest+r.Principal+r.Special > 0 {
			open++
		}
		item := map[string]any{"due": r.Due, "period_from": r.From, "period_to": r.To, "capital": money(capital),
			"interest": money(r.Interest), "principal": money(r.Principal), "special": money(r.Special), "disbursement": money(r.Out),
			"repayment": money(r.Principal + r.Special), "payment": money(r.Interest + r.Principal + r.Special), "balance": money(bal), "paid_on": r.Paid}
		if n := number[d]; n > 0 {
			item["no"] = n
		}
		list = append(list, item)
	}
	recipient, err := m.statementRecipient(ctx, c, to)
	if err != nil {
		return nil, "", err
	}
	sender := map[string]any{}
	if p, ok := reportapi.Company(ctx, m.services, cc)["partner"].(map[string]any); ok {
		if bp := reportapi.Partner(ctx, m.services, crud.Str(p["id"])); bp != nil {
			sender = bp
		}
	}
	signed := m.text(ctx, `SELECT signed_date FROM contract__contract WHERE company_code = ? AND contract_id = ?`, cc, id)
	number0 := m.text(ctx, `SELECT COALESCE(external_number, '') FROM contract__contract WHERE company_code = ? AND contract_id = ?`, cc, id)
	data := map[string]any{"format": loanStatementFormat, "company": reportapi.Company(ctx, m.services, cc), "sender": sender, "recipient": recipient,
		"date": letterDate, "year": year, "period_from": from, "period_to": to, "currency": c.Currency,
		"contract": map[string]any{"id": id, "designation": c.Designation, "external_number": number0, "signed_date": dateOf(signed),
			"valid_from": dateOf(c.ValidFrom), "direction": c.Direction},
		"loan": map[string]any{"amount": money(term.Original), "interest_rate": strings.ReplaceAll(term.Rate, ".", ","), "repayment_type": term.Repayment,
			"interest_only": sumPrin == 0 && sumSpec == 0 && sumOut == 0, "purpose": term.Purpose,
			"balance_start": money(startBal), "balance_end": money(bal)},
		"rows": list, "count": len(list),
		"totals": map[string]any{"interest": money(sumInt), "principal": money(sumPrin), "special": money(sumSpec), "disbursement": money(sumOut),
			"repayment": money(sumPrin + sumSpec), "payment": money(sumInt + sumPrin + sumSpec)},
		"open": open}
	var notes []string
	if bal != endBal {
		notes = append(notes, fmt.Sprintf("Restschuld laut Aufstellung %s weicht vom Darlehenskonto %s ab", formatAmount(bal, dec), formatAmount(endBal, dec)))
	}
	if open > 0 {
		notes = append(notes, fmt.Sprintf("%d Fälligkeit(en) noch nicht bezahlt (im Brief „offen“)", open))
	}
	if drafts > 0 {
		notes = append(notes, fmt.Sprintf("%d Sollstellung(en) nur vorerfasst – nicht enthalten", drafts))
	}
	return data, strings.Join(notes, "; "), nil
}

// loanBalance: Restschuld am Stichtag (Betrag des Darlehenskontos, ggf. nur der Vertrag).
func (m *Module) loanBalance(ctx context.Context, cc, id, account, date string) (int64, error) {
	_, shared, err := m.loanTermAt(ctx, cc, id, date)
	if err != nil {
		return 0, err
	}
	call := map[string]any{"company_code": cc, "account_number": account, "date": date}
	if shared {
		call["contract_id"] = id
	}
	resp, err := m.ledgerCall(ctx, "accountBalance", call)
	if err != nil {
		return 0, err
	}
	var b struct {
		Balance int64 `json:"balance"`
	}
	if err := sdk.Decode(resp.Payload, &b); err != nil {
		return 0, err
	}
	if b.Balance < 0 {
		return -b.Balance, nil
	}
	return b.Balance, nil
}

// loanPaidDates: Beleg der Sollstellung → Tag der Zahlung, die ihn ganz ausgeglichen
// hat (letzte Zahlung; leer = noch offen).
func (m *Module) loanPaidDates(ctx context.Context, cc, id string) map[string]string {
	out := map[string]string{}
	resp, err := m.services.Call(ctx, "OpenItem", "list", map[string]any{"query": map[string]any{"company_code": cc, "contract_id": id}})
	if err != nil {
		return out
	}
	var l struct {
		Items []struct {
			Doc       string `json:"document_number"`
			Open      int64  `json:"open_minor"`
			Clearings []struct {
				Payment bool   `json:"against_payment"`
				Date    string `json:"against_posting_date"`
			} `json:"clearings"`
		} `json:"items"`
	}
	if sdk.Decode(resp.Payload, &l) != nil {
		return out
	}
	openDoc := map[string]bool{}
	for _, it := range l.Items {
		if it.Open != 0 {
			openDoc[it.Doc] = true
			continue
		}
		for _, k := range it.Clearings {
			if k.Payment && k.Date > out[it.Doc] {
				out[it.Doc] = k.Date
			}
		}
	}
	for d := range openDoc {
		delete(out, d)
	}
	return out
}

func paidOf(paid map[string]string, docs []string) string {
	last := ""
	for _, d := range docs {
		p := paid[d]
		if p == "" {
			return ""
		}
		if p > last {
			last = p
		}
	}
	return last
}

// statementRecipient: Partner des Vertrags in der Rolle der Vertragsart am Jahresende
// (sonst der Vertragspartner) – Personen mit Anrede; Anschrift der ersten.
func (m *Module) statementRecipient(ctx context.Context, c *contractRow, date string) (map[string]any, error) {
	ct, err := m.contractTypeOf(ctx, c.CompanyCode, c.Type)
	if err != nil {
		return nil, err
	}
	res, err := m.db.Query(ctx, `SELECT partner_id FROM contract__partner WHERE company_code = ? AND contract_id = ? AND role_code = ?
		AND valid_from <= ? AND valid_to >= ? ORDER BY partner_id`, c.CompanyCode, c.ID, ct.MainRole, date, date)
	if err != nil {
		return nil, err
	}
	var ids []string
	for _, r := range res.Rows {
		if p := crud.Str(r[0]); !slices.Contains(ids, p) {
			ids = append(ids, p)
		}
	}
	if len(ids) == 0 && c.Partner != "" {
		ids = []string{c.Partner}
	}
	if len(ids) == 0 {
		return nil, crud.Invalid("Vertrag %s hat keinen Partner in der Rolle %s", c.ID, ct.MainRole)
	}
	var persons []any
	rec := map[string]any{}
	for i, pid := range ids {
		p := reportapi.Partner(ctx, m.services, pid)
		if p == nil {
			continue
		}
		persons = append(persons, p)
		if i == 0 || rec["street"] == nil {
			for _, k := range []string{"street", "zip", "city", "country"} {
				if v := crud.Str(p[k]); v != "" {
					rec[k] = v
				}
			}
		}
	}
	rec["persons"] = persons
	return rec, nil
}

// loanStatementFormState: Vorlagen der Verwendung, Vorschlag Jahr und Vorlage der Vertragsart.
func (m *Module) loanStatementFormState(ctx context.Context, req metamodel.FormStateRequest) (metamodel.FormState, error) {
	st := metamodel.FormState{Fields: map[string]metamodel.FieldState{}}
	st.Fields["yr_template"] = metamodel.FieldState{Options: reportapi.Templates(ctx, m.services, usageLoanStatement)}
	if req.Values["yr_year"] == "" {
		y := strconv.Itoa(defaultStatementYear(crud.KeyDate(ctx)))
		st.Fields["yr_year"] = metamodel.FieldState{Value: &y}
	}
	if key, err := m.set.Entity("Contract").ParseID(req.ID); err == nil && req.Values["yr_template"] == "" {
		if c, err := m.contractOf(ctx, crud.Str(key["company_code"]), crud.Str(key["contract_id"])); err == nil {
			if t, _, err := m.statementSettings(ctx, c.CompanyCode, c.Type); err == nil && t != "" {
				if !strings.Contains(t, "|") {
					t += "|de"
				}
				st.Fields["yr_template"] = metamodel.FieldState{Options: st.Fields["yr_template"].Options, Value: &t}
			}
		}
	}
	st.Message = "Zinsen, Tilgung und Restschuld des Jahres aus den gebuchten Sollstellungen; Zahlungstag aus dem Hauptbuch."
	return st, nil
}
