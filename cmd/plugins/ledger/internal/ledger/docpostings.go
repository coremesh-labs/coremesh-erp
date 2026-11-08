package ledger

import (
	"context"
	"sort"
	"strings"
	"time"

	"github.com/coremesh-labs/coremesh/pkg/sdk"
	"github.com/coremesh-labs/coremesh/pkg/sdk/crud"
)

// Buchungssätze zu Dokumenten (seit 0.40.0; für die Sichten/Ablage der App: Zusatzangaben je
// Dokument): JournalReference.documents {company_code, dokumente: [{id, refs: ["Object|Schlüssel", …]}]}
// → {items: {<Dokument>: [Angabe]}}. Bezüge:
//   - JournalEntry|<BuKr>|<Jahr>|<Belegnummer>: dieser Beleg;
//   - SupplierInvoice|<BuKr>|<Rechnung>: alle Belege mit Positionen zur Rechnung (invoice_id),
//     also Rechnungsbuchung und Zahlung bzw. Ausgleich.
// Angabe: {art: "buchung", beleg, jahr, belegart, datum, text, waehrung, zeilen: [{sh, konto,
// name, betrag, text}]} – Positionen des führenden Ledgers, Beträge in Belegwährung als
// Dezimaltext ohne Vorzeichen (die Seite steht in sh).

type docPostingIn struct {
	CompanyCode string `json:"company_code"`
	Dokumente   []struct {
		ID   string   `json:"id"`
		Refs []string `json:"refs"`
	} `json:"dokumente"`
}

type postingKey struct {
	year int64
	no   string
}

func (m *Module) documentPostings(ctx context.Context, req sdk.Request) (sdk.Response, error) {
	var in docPostingIn
	if err := sdk.Decode(req.Payload, &in); err != nil {
		return sdk.Response{}, err
	}
	cc := in.CompanyCode
	if cc == "" {
		return sdk.Response{}, crud.Invalid("company_code fehlt")
	}
	if err := requireRead(ctx, entryObject, cc); err != nil {
		return sdk.Response{}, err
	}
	out := map[string]any{}
	cache := map[postingKey]map[string]any{}
	for _, d := range in.Dokumente {
		var keys []postingKey
		seen := map[postingKey]bool{}
		add := func(k postingKey) {
			if !seen[k] {
				seen[k] = true
				keys = append(keys, k)
			}
		}
		for _, ref := range d.Refs {
			obj, rest, _ := strings.Cut(ref, "|")
			rc, key, _ := strings.Cut(rest, "|")
			if rc != cc || key == "" {
				continue
			}
			switch obj {
			case "JournalEntry":
				y, no, ok := strings.Cut(key, "|")
				if yy := toInt(y); ok && yy > 0 && no != "" {
					add(postingKey{yy, no})
				}
			case "SupplierInvoice":
				res, err := m.db.Query(ctx, `SELECT DISTINCT fiscal_year, document_number FROM ledger__journal_item WHERE company_code_id = ? AND invoice_id = ?`, cc, key)
				if err != nil {
					return sdk.Response{}, err
				}
				for _, r := range res.Rows {
					add(postingKey{toInt(r[0]), crud.Str(r[1])})
				}
			}
		}
		var list []map[string]any
		for _, k := range keys {
			a, ok := cache[k]
			if !ok {
				var err error
				if a, err = m.postingInfo(ctx, cc, k); err != nil {
					return sdk.Response{}, err
				}
				cache[k] = a
			}
			if a != nil {
				list = append(list, a)
			}
		}
		if len(list) == 0 {
			continue
		}
		sort.SliceStable(list, func(i, j int) bool {
			return crud.Str(list[i]["datum"])+crud.Str(list[i]["beleg"]) < crud.Str(list[j]["datum"])+crud.Str(list[j]["beleg"])
		})
		items := make([]any, len(list))
		for i, a := range list {
			items[i] = a
		}
		out[d.ID] = items
	}
	return sdk.Response{Payload: map[string]any{"items": out}}, nil
}

// postingInfo: ein Beleg mit seinen Positionen (führendes Ledger), nil wenn es ihn nicht gibt.
func (m *Module) postingInfo(ctx context.Context, cc string, k postingKey) (map[string]any, error) {
	h, err := m.db.Query(ctx, `SELECT COALESCE(document_type, ''), posting_date, COALESCE(header_text, ''), COALESCE(reference, ''), COALESCE(currency, ''),
		COALESCE(reversal_document_number, '') FROM ledger__journal_header WHERE company_code_id = ? AND fiscal_year = ? AND document_number = ?`, cc, k.year, k.no)
	if err != nil || len(h.Rows) == 0 {
		return nil, err
	}
	r := h.Rows[0]
	res, err := m.db.Query(ctx, `SELECT i.shkzg, i.account_number, COALESCE(a.name, ''), i.amount_document_curr, COALESCE(i.item_text, '')
		FROM ledger__journal_item i LEFT JOIN ledger__account_master a ON a.chart_of_accounts_id = i.chart_of_accounts_id AND a.account_number = i.account_number
		WHERE i.company_code_id = ? AND i.fiscal_year = ? AND i.document_number = ?
		AND i.ledger = COALESCE((SELECT c.leading_ledger FROM ledger__company_config c WHERE c.company_code_id = i.company_code_id), i.ledger)
		ORDER BY i.line_item_number`, cc, k.year, k.no)
	if err != nil {
		return nil, err
	}
	dec, err := m.cur.decimals(ctx, crud.Str(r[4]))
	if err != nil {
		dec = 2
	}
	var zeilen []any
	for _, x := range res.Rows {
		amt := toInt(x[3])
		if amt < 0 {
			amt = -amt
		}
		z := map[string]any{"sh": crud.Str(x[0]), "konto": crud.Str(x[1]), "name": crud.Str(x[2]), "betrag": formatAmount(amt, dec)}
		if t := crud.Str(x[4]); t != "" {
			z["text"] = t
		}
		zeilen = append(zeilen, z)
	}
	a := map[string]any{"art": "buchung", "beleg": k.no, "jahr": k.year, "belegart": crud.Str(r[0]), "datum": dateOnly(r[1]),
		"text": crud.Str(r[2]), "waehrung": crud.Str(r[4]), "zeilen": zeilen}
	if ref := crud.Str(r[3]); ref != "" {
		a["referenz"] = ref
	}
	if rev := crud.Str(r[5]); rev != "" {
		a["storniert_durch"] = rev
	}
	return a, nil
}

func dateOnly(v any) string {
	if t, ok := v.(time.Time); ok {
		return t.Format(time.DateOnly)
	}
	s := crud.Str(v)
	if len(s) > 10 {
		s = s[:10]
	}
	return s
}
