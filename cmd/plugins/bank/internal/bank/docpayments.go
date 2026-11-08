package bank

import (
	"context"
	"fmt"
	"sort"
	"strings"

	"github.com/coremesh-labs/coremesh/pkg/sdk"
	"github.com/coremesh-labs/coremesh/pkg/sdk/crud"
	"github.com/coremesh-labs/coremesh/pkg/sdk/metamodel"
)

// Zahlungen zu Dokumenten (seit 0.11.0; für die Sichten/Ablage der App: Zusatzangaben je
// Dokument): BankTransaction.documentPayments {company_code, dokumente: [{id, refs}]}
// → {items: {<Dokument>: [Angabe]}}. Bezüge:
//   - SupplierInvoice|<BuKr>|<Rechnung>: gebuchte Umsätze zur Rechnung;
//   - JournalEntry|<BuKr>|<Jahr>|<Beleg>: der Umsatz, der als dieser Beleg gebucht ist.
// Angabe: {art: "zahlung", datum, betrag, waehrung, betreff (Verwendungszweck), gegenpartei,
// konto: {id, name}, beleg} – Betrag als Dezimaltext mit Vorzeichen wie im Kontoauszug (z. B. "-80.00").

func (m *Module) documentPaymentsAction(ctx context.Context, req sdk.Request) (sdk.Response, error) {
	var in struct {
		CompanyCode string `json:"company_code"`
		Dokumente   []struct {
			ID   string   `json:"id"`
			Refs []string `json:"refs"`
		} `json:"dokumente"`
	}
	if err := sdk.Decode(req.Payload, &in); err != nil {
		return sdk.Response{}, err
	}
	cc := in.CompanyCode
	if cc == "" {
		return sdk.Response{}, crud.Invalid("company_code fehlt")
	}
	ok, err := sdk.CheckAccess(ctx, accountObject, metamodel.ActionRead, cc)
	if err != nil {
		return sdk.Response{}, err
	}
	if !ok {
		return sdk.Response{}, fmt.Errorf("%w: keine Berechtigung für %s.read im Buchungskreis %s", sdk.ErrPermissionDenied, accountObject, cc)
	}
	const cols = `SELECT t.account_id, t.txn_no, t.booking_date, t.amount, COALESCE(t.currency, ''), COALESCE(t.purpose, ''), COALESCE(t.counterparty_name, ''),
		COALESCE(a.designation, ''), COALESCE(t.document_number, '') FROM bank__transaction t
		LEFT JOIN bank__account a ON a.company_code = t.company_code AND a.account_id = t.account_id
		WHERE t.company_code = ? AND t.status = ? AND `
	out := map[string]any{}
	for _, d := range in.Dokumente {
		seen := map[string]bool{}
		var list []map[string]any
		for _, ref := range d.Refs {
			obj, rest, _ := strings.Cut(ref, "|")
			rc, key, _ := strings.Cut(rest, "|")
			if rc != cc || key == "" {
				continue
			}
			var q string
			var args []any
			switch obj {
			case "SupplierInvoice":
				q, args = cols+"t.invoice_id = ?", []any{cc, stPosted, key}
			case "JournalEntry":
				y, no, ok := strings.Cut(key, "|")
				if !ok || no == "" {
					continue
				}
				q, args = cols+"t.document_number = ? AND substr(t.booking_date, 1, 4) = ?", []any{cc, stPosted, no, y}
			default:
				continue
			}
			res, err := m.db.Query(ctx, q, args...)
			if err != nil {
				return sdk.Response{}, err
			}
			for _, r := range res.Rows {
				id := crud.Str(r[0]) + "|" + crud.Str(r[1])
				if seen[id] {
					continue
				}
				seen[id] = true
				a := map[string]any{"art": "zahlung", "datum": dateOnly(r[2]), "betrag": formatAmount(toInt(r[3]), m.currencyDecimals(ctx, crud.Str(r[4]))), "waehrung": crud.Str(r[4]),
					"betreff": crud.Str(r[5]), "gegenpartei": crud.Str(r[6]), "konto": map[string]any{"id": crud.Str(r[0]), "name": crud.Str(r[7])}}
				if b := crud.Str(r[8]); b != "" {
					a["beleg"] = b
				}
				list = append(list, a)
			}
		}
		if len(list) == 0 {
			continue
		}
		sort.SliceStable(list, func(i, j int) bool { return crud.Str(list[i]["datum"]) < crud.Str(list[j]["datum"]) })
		items := make([]any, len(list))
		for i, a := range list {
			items[i] = a
		}
		out[d.ID] = items
	}
	return sdk.Response{Payload: map[string]any{"items": out}}, nil
}
