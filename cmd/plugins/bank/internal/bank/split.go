package bank

import (
	"context"
	"fmt"
	"strings"

	"github.com/coremesh-labs/coremesh/pkg/sdk"
	"github.com/coremesh-labs/coremesh/pkg/sdk/crud"
)

// splitPart: ein Teil eines Sammelauftrags.
type splitPart struct {
	Amount             int64 // Betrag ohne Vorzeichen
	Counterparty, Text string
}

// parseSplitLines: je Zeile „Betrag; Empfänger; Zweck“ (Empfänger und Zweck freiwillig).
func parseSplitLines(s string, decimals int) ([]splitPart, error) {
	var parts []splitPart
	for i, line := range strings.Split(strings.ReplaceAll(s, "\r", ""), "\n") {
		if strings.TrimSpace(line) == "" {
			continue
		}
		f := strings.SplitN(line, ";", 3)
		amt, err := parseUserAmount(strings.ReplaceAll(strings.TrimSpace(f[0]), "'", ""), decimals)
		if err != nil || amt == 0 {
			return nil, crud.Invalid("Zeile %d: Betrag %q ungültig", i+1, strings.TrimSpace(f[0]))
		}
		if amt < 0 {
			amt = -amt
		}
		p := splitPart{Amount: amt}
		if len(f) > 1 {
			p.Counterparty = strings.TrimSpace(f[1])
		}
		if len(f) > 2 {
			p.Text = strings.TrimSpace(f[2])
		}
		parts = append(parts, p)
	}
	if len(parts) < 2 {
		return nil, crud.Invalid("Mindestens zwei Zeilen „Betrag; Empfänger; Zweck“ angeben")
	}
	return parts, nil
}

// splitAction (seit 0.16.0): „Aufteilen …“ – ein Sammelauftrag (eine Zeile im
// Kontoauszug, mehrere Zahlungen) wird zu einzelnen Umsätzen, die sich je für
// sich zuordnen und buchen lassen. Der erste Teil behält den Umsatz (und damit
// die Erkennung beim erneuten Einlesen), die weiteren kommen als neue Umsätze dazu.
func (m *Module) splitAction(ctx context.Context, req sdk.Request) (sdk.Response, error) {
	k, data, err := m.txnKeyOf(req.Payload)
	if err != nil {
		return sdk.Response{}, err
	}
	if err := requireWrite(ctx, txnObject, "split", k.CC); err != nil {
		return sdk.Response{}, err
	}
	res, err := m.db.Query(ctx, `SELECT status, amount, currency, booking_date, value_date, COALESCE(booking_text, ''), COALESCE(purpose, ''),
		COALESCE(fingerprint, ''), import_id FROM bank__transaction WHERE company_code = ? AND account_id = ? AND txn_no = ?`, k.CC, k.Account, k.No)
	if err != nil {
		return sdk.Response{}, err
	}
	if len(res.Rows) == 0 {
		return sdk.Response{}, fmt.Errorf("%w: Umsatz %s/%d", sdk.ErrNotFound, k.Account, k.No)
	}
	r := res.Rows[0]
	if st := crud.Str(r[0]); st == stPosted || st == stIgnoredPosted {
		return sdk.Response{}, crud.Invalid("Umsatz ist gebucht – erst die Buchung stornieren")
	}
	total, cur := toInt(r[1]), crud.Str(r[2])
	dec := m.currencyDecimals(ctx, cur)
	parts, err := parseSplitLines(crud.Str(data["split_lines"]), dec)
	if err != nil {
		return sdk.Response{}, err
	}
	sign, abs := int64(1), total
	if total < 0 {
		sign, abs = -1, -total
	}
	var sum int64
	for _, p := range parts {
		sum += p.Amount
	}
	if sum != abs {
		return sdk.Response{}, crud.Invalid("Summe der Teile %s %s ≠ Umsatz %s %s", formatAmount(sum, dec), cur, formatAmount(abs, dec), cur)
	}
	text, purpose, fp := crud.Str(r[5]), crud.Str(r[6]), crud.Str(r[7])
	n := len(parts)
	user := nilIfEmpty(sdk.CallFromContext(ctx).UserID)
	var nos []int64
	err = m.db.InTx(ctx, nil, func(ctx context.Context) error {
		q, err := m.db.Query(ctx, `SELECT COALESCE(MAX(txn_no), 0) FROM bank__transaction WHERE company_code = ? AND account_id = ?`, k.CC, k.Account)
		if err != nil {
			return err
		}
		next := toInt(q.Rows[0][0])
		for i, p := range parts {
			bt := fmt.Sprintf("%s (Teil %d/%d)", text, i+1, n)
			pp := strings.TrimSpace(strings.Join(nonEmpty(p.Text, purpose), " – "))
			if i == 0 {
				if _, err := m.db.Exec(ctx, `UPDATE bank__transaction SET amount = ?, counterparty_name = ?, purpose = ?, booking_text = ?, status = ?,
					target_type = NULL, contract_id = NULL, partner_id = NULL, role_code = NULL, invoice_id = NULL, gl_account = NULL, asset_id = NULL,
					match_source = NULL, match_note = ?, rule_no = NULL, changed_at = ?, changed_by = ? WHERE company_code = ? AND account_id = ? AND txn_no = ?`,
					sign*p.Amount, nilIfEmpty(p.Counterparty), nilIfEmpty(pp), bt, stOpen, fmt.Sprintf("aufgeteilt in %d Teile", n), now(), user, k.CC, k.Account, k.No); err != nil {
					return err
				}
				nos = append(nos, k.No)
				continue
			}
			next++
			if _, err := m.db.Exec(ctx, `INSERT INTO bank__transaction (company_code, account_id, txn_no, booking_date, value_date, amount, currency,
				counterparty_name, purpose, booking_text, fingerprint, import_id, status, match_note, changed_at, changed_by)
				VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
				k.CC, k.Account, next, r[3], r[4], sign*p.Amount, cur, nilIfEmpty(p.Counterparty), nilIfEmpty(pp), bt,
				fmt.Sprintf("%s#%d", fp, i+1), r[8], stOpen, fmt.Sprintf("Teil von Umsatz %d", k.No), now(), user); err != nil {
				return err
			}
			nos = append(nos, next)
		}
		return nil
	})
	if err != nil {
		return sdk.Response{}, err
	}
	return sdk.Response{Payload: map[string]any{"txn_nos": nos,
		"message": fmt.Sprintf("Umsatz %d in %d Teile aufgeteilt (Umsätze %v) – jetzt je Teil zuordnen", k.No, n, nos)}}, nil
}

func nonEmpty(s ...string) []string {
	var out []string
	for _, v := range s {
		if strings.TrimSpace(v) != "" {
			out = append(out, v)
		}
	}
	return out
}
