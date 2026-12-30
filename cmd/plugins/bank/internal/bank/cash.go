package bank

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/coremesh-labs/coremesh/pkg/sdk"
	"github.com/coremesh-labs/coremesh/pkg/sdk/crud"
	"github.com/coremesh-labs/coremesh/pkg/sdk/metamodel"
)

// Bargeld und Wallets (seit 0.14.0): Geldbörsen wie Bargeld EUR/CHF oder WeChat
// Pay und Alipay führt das Bank-Modul als Bankkonten einer Kontoart mit dem
// Kennzeichen „Bargeld / Wallet“ (Katalog bank__account_type, Spalte cash):
//
//   - keine IBAN nötig, kein Kontoauszug – Umsätze erfasst man von Hand
//     („Umsatz erfassen …“), gleich mit Zuordnung; gebucht wird wie bei der Bank.
//   - Bestand = Summe der Umsätze (ohne ignorierte); den Anfangsbestand erfasst
//     man als ersten Umsatz (z. B. an Sachkonto Eigenkapital).
//   - „Bestand zählen …“: gezählter Bestand gegen Buchbestand; den Unterschied
//     legt das Modul als offenen Umsatz „Kassendifferenz“ an.
//   - Geld zwischen Börsen und Banken (Abhebung, Aufladen, Umtausch) läuft über
//     ein Geldtransitkonto: beide Seiten an dasselbe Sachkonto.

const (
	addTxnAction    = "addTxn"
	countCashAction = "countCash"
	dirOut          = "OUT"
	dirIn           = "IN"
	srcCash         = "CASH" // seit 0.20.0: Bargeldanteil beim Einlesen abgetrennt
)

var cashDirectionOptions = []metamodel.Option{{Value: dirOut, Label: "Ausgabe"}, {Value: dirIn, Label: "Einnahme"}}

var (
	showCashContract = &metamodel.Condition{Field: "cash_target_type", Values: []string{tgContract, tgAccount}}
	showCashPartner  = &metamodel.Condition{Field: "cash_target_type", Values: []string{tgPartner}}
	showCashAccount  = &metamodel.Condition{Field: "cash_target_type", Values: []string{tgAccount}}
)

// cashFields: Eingaben der Aktionen „Umsatz erfassen …“ und „Bestand zählen …“.
func cashFields() []crud.Field {
	return []crud.Field{
		{Key: "balance", Label: "Bestand", Help: "Nur bei Bargeld / Wallet: Summe der erfassten Umsätze (ohne ignorierte)", Type: tText,
			Virtual: true, ReadOnly: true, Listable: true},
		{Key: "cash_date", Label: "Datum", Type: tDate, Required: true, ActionOnly: true},
		{Key: "cash_direction", Label: "Art", Type: tSel, Required: true, Options: cashDirectionOptions, ActionOnly: true},
		{Key: "cash_amount", Label: "Betrag", Help: "In der Währung des Kontos, ohne Vorzeichen", Type: tText, Required: true, ActionOnly: true},
		{Key: "cash_counterparty", Label: "Bei / von", Help: "Geschäft, Person oder Anlass, z. B. Migros, Markt, Taxi", Type: tText, ActionOnly: true},
		{Key: "cash_purpose", Label: "Zweck", Type: tText, ActionOnly: true},
		{Key: "cash_target_type", Label: "Zuordnung zu", Help: "Leer = später zuordnen (Umsatz bleibt offen)", Type: tSel, Options: targetTypeOptions,
			ActionOnly: true, Group: "Zuordnung"},
		{Key: "cash_gl_account", Label: "Sachkonto", Type: tText, Lookup: lookupAccount, ActionOnly: true, Group: "Zuordnung", ShowIf: showCashAccount},
		{Key: "cash_contract_id", Label: "Vertrag", Type: tText, Lookup: lookupContract, ActionOnly: true, Group: "Zuordnung", ShowIf: showCashContract},
		{Key: "cash_partner_id", Label: "Geschäftspartner", Type: tText, Lookup: lookupPartner, ActionOnly: true, Group: "Zuordnung", ShowIf: showCashPartner},
		{Key: "cash_role_code", Label: "Rolle des Partners", Help: "Finanzrolle; leer = einzige", Type: tText, Lookup: lookupRole, ActionOnly: true,
			Group: "Zuordnung", ShowIf: showCashPartner},
		{Key: "cash_asset_id", Label: "Objekt", Help: "Kostenträger; leer = ohne", Type: tText, Lookup: lookupAsset, ActionOnly: true, Group: "Zuordnung"},
		{Key: "cash_counted", Label: "Gezählter Bestand", Help: "Was tatsächlich in der Börse ist, in der Währung des Kontos", Type: tText,
			Required: true, ActionOnly: true},
	}
}

func cashActions(m *Module) []crud.Action {
	return []crud.Action{
		{ActionConfig: metamodel.ActionConfig{Name: addTxnAction, Label: "Umsatz erfassen …", Record: true,
			Fields: []string{"cash_date", "cash_direction", "cash_amount", "cash_counterparty", "cash_purpose", "cash_target_type",
				"cash_gl_account", "cash_contract_id", "cash_partner_id", "cash_role_code", "cash_asset_id"}}, Handle: m.addTxnAction},
		{ActionConfig: metamodel.ActionConfig{Name: countCashAction, Label: "Bestand zählen …", Record: true,
			Fields: []string{"cash_date", "cash_counted"}}, Handle: m.countCashAction},
	}
}

// isCashType: Kontoart mit Kennzeichen „Bargeld / Wallet“.
func (m *Module) isCashType(ctx context.Context, accountType string) (bool, error) {
	if accountType == "" {
		return false, nil
	}
	res, err := m.db.Query(ctx, `SELECT cash FROM bank__account_type WHERE code = ?`, accountType)
	if err != nil || len(res.Rows) == 0 {
		return false, err
	}
	return crud.AsBool(res.Rows[0][0]), nil
}

func (m *Module) isCashAccount(ctx context.Context, cc, id string) (bool, error) {
	res, err := m.db.Query(ctx, `SELECT COALESCE(account_type, '') FROM bank__account WHERE company_code = ? AND account_id = ?`, cc, id)
	if err != nil || len(res.Rows) == 0 {
		return false, err
	}
	return m.isCashType(ctx, crud.Str(res.Rows[0][0]))
}

// cashBalance: Summe der Umsätze ohne ignorierte (kleinste Einheit).
func (m *Module) cashBalance(ctx context.Context, cc, id, until string) (int64, error) {
	q := `SELECT COALESCE(SUM(amount), 0) FROM bank__transaction WHERE company_code = ? AND account_id = ? AND status NOT IN (?, ?)`
	args := []any{cc, id, stIgnored, stIgnoredPosted}
	if until != "" {
		q += ` AND booking_date <= ?`
		args = append(args, until)
	}
	res, err := m.db.Query(ctx, q, args...)
	if err != nil {
		return 0, err
	}
	return toInt(res.Rows[0][0]), nil
}

// decorateAccount: Bestand an Börsen (Bargeld / Wallet).
func (m *Module) decorateAccount(ctx context.Context, rec crud.Record) error {
	cash, err := m.isCashType(ctx, crud.Str(rec["account_type"]))
	if err != nil || !cash {
		return err
	}
	b, err := m.cashBalance(ctx, crud.Str(rec["company_code"]), crud.Str(rec["account_id"]), "")
	if err != nil {
		return err
	}
	cur := crud.Str(rec["currency"])
	rec["balance"] = formatAmount(b, m.currencyDecimals(ctx, cur)) + " " + cur
	return nil
}

func (m *Module) cashAccountOf(ctx context.Context, payload any, action string) (*accountRow, map[string]any, error) {
	a, data, err := m.accountOfRequest(ctx, payload)
	if err != nil {
		return nil, nil, err
	}
	if err := requireWrite(ctx, accountObject, action, a.CC); err != nil {
		return nil, nil, err
	}
	cash, err := m.isCashAccount(ctx, a.CC, a.ID)
	if err != nil {
		return nil, nil, err
	}
	if !cash {
		return nil, nil, crud.Invalid("Bankkonto %s ist keine Geldbörse – Umsätze von Hand nur bei einer Kontoart „Bargeld / Wallet“", a.ID)
	}
	if data == nil {
		data = map[string]any{}
	}
	return a, data, nil
}

// insertManualTxn: Umsatz von Hand (ohne Einlesung), Status offen.
func (m *Module) insertManualTxn(ctx context.Context, a *accountRow, date string, amount int64, counterparty, purpose string) (int64, error) {
	res, err := m.db.Query(ctx, `SELECT COALESCE(MAX(txn_no), 0) FROM bank__transaction WHERE company_code = ? AND account_id = ?`, a.CC, a.ID)
	if err != nil {
		return 0, err
	}
	no := toInt(res.Rows[0][0]) + 1
	_, err = m.db.Exec(ctx, `INSERT INTO bank__transaction (company_code, account_id, txn_no, booking_date, value_date, amount, currency,
		counterparty_name, purpose, booking_text, fingerprint, status, changed_at, changed_by) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		a.CC, a.ID, no, date, date, amount, a.Currency, nilIfEmpty(counterparty), nilIfEmpty(purpose), "von Hand erfasst",
		fmt.Sprintf("MANUAL-%d", no), stOpen, now(), nilIfEmpty(sdk.CallFromContext(ctx).UserID))
	return no, err
}

func cashDate(v any) (string, error) {
	d, err := crud.ParseDate(v)
	if err != nil || d == "" {
		return "", crud.Invalid("Datum ist Pflicht")
	}
	if d > time.Now().Format(time.DateOnly) {
		return "", crud.Invalid("Datum %s liegt in der Zukunft", d)
	}
	return d, nil
}

// addTxnAction: „Umsatz erfassen …“ – mit Zuordnung gleich buchbar.
func (m *Module) addTxnAction(ctx context.Context, req sdk.Request) (sdk.Response, error) {
	a, data, err := m.cashAccountOf(ctx, req.Payload, addTxnAction)
	if err != nil {
		return sdk.Response{}, err
	}
	date, err := cashDate(data["cash_date"])
	if err != nil {
		return sdk.Response{}, err
	}
	amt, err := parseUserAmount(crud.Str(data["cash_amount"]), m.currencyDecimals(ctx, a.Currency))
	if err != nil {
		return sdk.Response{}, crud.Invalid("%v", err)
	}
	if amt < 0 {
		amt = -amt
	}
	if amt == 0 {
		return sdk.Response{}, crud.Invalid("Betrag ist Pflicht")
	}
	switch strings.ToUpper(crud.Str(data["cash_direction"])) {
	case dirOut:
		amt = -amt
	case dirIn:
	default:
		return sdk.Response{}, crud.Invalid("Art: Ausgabe oder Einnahme")
	}
	tt := strings.ToUpper(strings.TrimSpace(crud.Str(data["cash_target_type"])))
	var t target
	if tt != "" {
		if tt == tgInvoice {
			return sdk.Response{}, crud.Invalid("Zuordnung zu einer Rechnung bitte am Umsatz („Zuordnen …“)")
		}
		t, err = m.resolve(ctx, a.CC, targetOf(map[string]any{"target_type": tt, "gl_account": data["cash_gl_account"], "contract_id": data["cash_contract_id"],
			"partner_id": data["cash_partner_id"], "role_code": data["cash_role_code"], "asset_id": data["cash_asset_id"]}))
		if err != nil {
			return sdk.Response{}, err
		}
	}
	var no int64
	err = m.db.InTx(ctx, nil, func(ctx context.Context) error {
		if no, err = m.insertManualTxn(ctx, a, date, amt, strings.TrimSpace(crud.Str(data["cash_counterparty"])),
			strings.TrimSpace(crud.Str(data["cash_purpose"]))); err != nil {
			return err
		}
		if tt == "" {
			return nil
		}
		return m.setTarget(ctx, txnKey{CC: a.CC, Account: a.ID, No: no}, t, stMatched, "MANUAL", "von Hand erfasst und zugeordnet", nil)
	})
	if err != nil {
		return sdk.Response{}, err
	}
	msg := fmt.Sprintf("Umsatz %d erfasst", no)
	if tt == "" {
		msg += " – noch nicht zugeordnet"
	} else {
		msg += " und zugeordnet – „Buchen …“ bucht ihn"
	}
	return sdk.Response{Payload: map[string]any{"message": msg, "txn_no": no}}, nil
}

// countCashAction: „Bestand zählen …“ – Unterschied als offener Umsatz.
func (m *Module) countCashAction(ctx context.Context, req sdk.Request) (sdk.Response, error) {
	a, data, err := m.cashAccountOf(ctx, req.Payload, countCashAction)
	if err != nil {
		return sdk.Response{}, err
	}
	date, err := cashDate(data["cash_date"])
	if err != nil {
		return sdk.Response{}, err
	}
	dec := m.currencyDecimals(ctx, a.Currency)
	counted, err := parseUserAmount(crud.Str(data["cash_counted"]), dec)
	if err != nil {
		return sdk.Response{}, crud.Invalid("%v", err)
	}
	book, err := m.cashBalance(ctx, a.CC, a.ID, date)
	if err != nil {
		return sdk.Response{}, err
	}
	diff := counted - book
	if diff == 0 {
		return sdk.Response{Payload: map[string]any{"message": fmt.Sprintf("Bestand stimmt: %s %s", formatAmount(book, dec), a.Currency)}}, nil
	}
	purpose := fmt.Sprintf("Kassendifferenz: gezählt %s, Buchbestand %s %s", formatAmount(counted, dec), formatAmount(book, dec), a.Currency)
	var no int64
	err = m.db.InTx(ctx, nil, func(ctx context.Context) error {
		no, err = m.insertManualTxn(ctx, a, date, diff, "Kassendifferenz", purpose)
		return err
	})
	if err != nil {
		return sdk.Response{}, err
	}
	return sdk.Response{Payload: map[string]any{"txn_no": no, "message": fmt.Sprintf("Differenz %s %s als Umsatz %d angelegt – bitte zuordnen (z. B. Sachkonto Sonstige Ausgaben) und buchen",
		formatAmount(diff, dec), a.Currency, no)}}, nil
}

// parseUserAmount: Eingabe von Hand – 12,50 wie 12.50; das letzte Komma oder der
// letzte Punkt ist das Dezimaltrennzeichen, wenn danach höchstens zwei Ziffern folgen.
func parseUserAmount(s string, decimals int) (int64, error) {
	t := strings.TrimSpace(s)
	sep := "."
	if i := strings.LastIndexAny(t, ",."); i >= 0 && t[i] == ',' && len(t)-i-1 <= 2 {
		sep = ","
	}
	return parseDecimal(t, sep, decimals)
}
