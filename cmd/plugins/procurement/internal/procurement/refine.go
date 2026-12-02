package procurement

import (
	"context"
	"fmt"
	"sort"
	"strconv"
	"strings"

	"github.com/coremesh-labs/coremesh/pkg/sdk"
	"github.com/coremesh-labs/coremesh/pkg/sdk/crud"
)

// Entwurf einer Eingangsrechnung aus dem Dokument prüfen (seit 0.27.0, nichts wird
// gespeichert). Ob Vorsteuer abziehbar ist, steht nicht auf der Rechnung, sondern
// hängt an der Vermietung des Objekts: Voll abziehbare Kennzeichen der KI werden zu den
// aufzuteilenden zum gleichen Satz (Rechnungsart, tax_by_object); den Anteil rechnet
// das Buchen (taxsplit.go). Dazu braucht die Rechnung ein Objekt – ohne eigenes das des
// Dokuments.
//
//	SupplierInvoice.refineDraft {company_code, object_type, object_id, result {invoice, items}} → {result, message}
func (m *Module) refineDraftAction(ctx context.Context, req sdk.Request) (sdk.Response, error) {
	var in struct {
		CompanyCode string         `json:"company_code"`
		ObjectType  string         `json:"object_type"`
		ObjectID    string         `json:"object_id"`
		Result      map[string]any `json:"result"`
	}
	if err := sdk.Decode(req.Payload, &in); err != nil {
		return sdk.Response{}, err
	}
	head, _ := in.Result["invoice"].(map[string]any)
	if head == nil {
		return sdk.Response{Payload: map[string]any{"result": in.Result}}, nil
	}
	var notes []string
	if crud.Str(head["object_id"]) == "" && in.ObjectID != "" && objectTypeKnown(in.ObjectType) {
		head["object_type"], head["object_id"] = in.ObjectType, in.ObjectID
		notes = append(notes, "Objekt "+in.ObjectID+" aus dem Dokument")
	}
	note, err := m.taxByObject(ctx, strings.TrimSpace(in.CompanyCode), head, in.Result["items"])
	if err != nil {
		return sdk.Response{}, err
	}
	if note != "" {
		notes = append(notes, note)
	}
	return sdk.Response{Payload: map[string]any{"result": in.Result, "message": strings.Join(notes, " – ")}}, nil
}

func objectTypeKnown(t string) bool {
	for _, o := range objectTypeOptions {
		if o.Value == t {
			return true
		}
	}
	return false
}

// taxByObject ersetzt an Kopf und Positionen voll abziehbare durch aufzuteilende
// Vorsteuer zum gleichen Satz; ohne solches Kennzeichen im Katalog bleibt alles.
func (m *Module) taxByObject(ctx context.Context, cc string, head map[string]any, items any) (string, error) {
	// Rechnungsart der KI, sonst die einzige bzw. erste des Buchungskreises
	res, err := m.db.Query(ctx, `SELECT code, tax_by_object FROM procurement__invoice_type WHERE company_code = ? AND is_active = ? ORDER BY sort_order, code`, cc, true)
	if err != nil {
		return "", err
	}
	on := len(res.Rows) > 0 && crud.AsBool(res.Rows[0][1])
	for _, r := range res.Rows {
		if crud.Str(r[0]) == trimUpper(head["invoice_type"]) {
			on = crud.AsBool(r[1])
		}
	}
	if !on {
		return "", nil
	}
	swap, err := m.partialTaxCodes(ctx)
	if err != nil || len(swap) == 0 {
		return "", err
	}
	changed := map[string]bool{}
	replace := func(rec map[string]any) {
		code := trimUpper(rec["tax_code"])
		if to := swap[code]; to != "" {
			rec["tax_code"] = to
			changed[code+" → "+to] = true
		}
	}
	replace(head)
	if rows, ok := items.([]any); ok {
		for _, r := range rows {
			if rec, ok := r.(map[string]any); ok {
				replace(rec)
			}
		}
	}
	if len(changed) == 0 {
		return "", nil
	}
	list := make([]string, 0, len(changed))
	for c := range changed {
		list = append(list, c)
	}
	sort.Strings(list)
	return fmt.Sprintf("Steuerkennzeichen %s: Vorsteuer nur im Anteil steuerpflichtiger Vermietung", strings.Join(list, ", ")), nil
}

// partialTaxCodes: abziehbares Steuerkennzeichen → aufzuteilendes zum gleichen Satz
// (Katalog des Hauptbuchs; bei mehreren das erste nach Schlüssel).
func (m *Module) partialTaxCodes(ctx context.Context) (map[string]string, error) {
	resp, err := m.services.Call(ctx, "TaxCode", "list", map[string]any{"query": map[string]any{"pageSize": 500}})
	if err != nil {
		return nil, unavailable("Hauptbuch", err)
	}
	var out struct {
		Items []struct {
			Code     string `json:"code"`
			Kind     string `json:"kind"`
			Rate     any    `json:"rate"`
			IsActive any    `json:"is_active"`
		} `json:"items"`
	}
	if err := sdk.Decode(resp.Payload, &out); err != nil {
		return nil, err
	}
	rate := func(v any) float64 {
		f, _ := strconv.ParseFloat(strings.ReplaceAll(crud.Str(v), ",", "."), 64)
		return f
	}
	partial := map[float64]string{}
	for _, t := range out.Items {
		if t.IsActive != nil && !crud.AsBool(t.IsActive) || t.Kind != taxPartial {
			continue
		}
		if r := rate(t.Rate); partial[r] == "" || t.Code < partial[r] {
			partial[r] = t.Code
		}
	}
	swap := map[string]string{}
	for _, t := range out.Items {
		if to := partial[rate(t.Rate)]; t.Kind == taxInput && to != "" {
			swap[t.Code] = to
		}
	}
	return swap, nil
}
