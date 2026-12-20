package contract

import (
	"context"
	"fmt"
	"math/big"
	"strings"

	"github.com/coremesh-labs/coremesh/pkg/sdk"
	"github.com/coremesh-labs/coremesh/pkg/sdk/crud"
)

// Kondition anpassen (Aktion „Anpassen ab …“ an der Kondition, seit 0.64.0): Die
// am Tag „Ab“ gültige Zeitscheibe endet am Vortag, eine neue mit dem neuen
// Einzelpreis beginnt dort und reicht so weit wie die alte (gleiche Werte sonst,
// Gesamtpreis neu gerechnet). Beginnt die Zeitscheibe schon an dem Tag, ändert
// sich nur der Preis. Z. B. Beitragsanpassung einer Versicherung laut
// Beitragsrechnung – auch aus dem Dokumenteneingang (Beschaffung,
// SupplierInvoice.contractAdjust).
//
//	ContractCondition.adjust {id, data {adjust_from, adjust_price}} → {id, message}
//
// id darf ohne „Gültig ab“ kommen (Buchungskreis|Vertrag|Gegenstand|Objekt|Position):
// gemeint ist dann die am Tag „Ab“ gültige Zeitscheibe.

const adjustAction = "adjust"

func (m *Module) adjustConditionAction(ctx context.Context, req sdk.Request) (sdk.Response, error) {
	var in struct {
		ID   string `json:"id"`
		Data struct {
			From  string `json:"adjust_from"`
			Price any    `json:"adjust_price"`
		} `json:"data"`
	}
	if err := sdk.Decode(req.Payload, &in); err != nil {
		return sdk.Response{}, err
	}
	from, err := crud.ParseDate(in.Data.From)
	if err != nil || from == "" {
		return sdk.Response{}, crud.Invalid("Ab ist Pflicht (JJJJ-MM-TT)")
	}
	cond := m.set.Entity("ContractCondition")
	key, err := cond.ParseID(in.ID)
	if err != nil {
		return sdk.Response{}, err
	}
	cc, contract := crud.Str(key["company_code"]), crud.Str(key["contract_id"])
	if err := requireWrite(ctx, "Contract", "update", cc); err != nil {
		return sdk.Response{}, err
	}
	c, err := m.contractOf(ctx, cc, contract)
	if err != nil {
		return sdk.Response{}, err
	}
	dec := m.currencyDecimals(ctx, c.Currency)
	price, err := priceText(in.Data.Price, dec)
	if err != nil {
		return sdk.Response{}, err
	}
	obj := crud.Str(key["object_id"])
	res, err := m.db.Query(ctx, `SELECT valid_from, valid_to, calc_method, unit_price, `+strings.Join(copyFields, ", ")+`
		FROM contract__condition WHERE company_code = ? AND contract_id = ? AND condition_type = ? AND COALESCE(object_id, '') = ? AND position = ?
		AND valid_from <= ? AND valid_to >= ?`, cc, contract, key["condition_type"], obj, key["position"], from, from)
	if err != nil {
		return sdk.Response{}, err
	}
	if len(res.Rows) == 0 {
		return sdk.Response{}, crud.Invalid("Vertrag %s: keine Kondition %s am %s", contract, crud.Str(key["condition_type"]), from)
	}
	r := res.Rows[0]
	vf, _ := crud.ParseDate(r[0])
	vt, _ := crud.ParseDate(r[1])
	if crud.Str(r[2]) == calcDependent {
		return sdk.Response{}, crud.Invalid("Nachgelagerte Konditionen rechnen sich aus anderen – bitte deren Preis anpassen")
	}
	oldPrice := crud.Str(r[3])
	id := cond.RecordID(crud.Record{"company_code": cc, "contract_id": contract, "condition_type": key["condition_type"], "object_id": obj,
		"position": key["position"], "valid_from": vf})
	var newID string
	err = m.db.InTx(ctx, nil, func(ctx context.Context) error {
		if vf == from {
			resp, err := cond.Update(ctx, map[string]any{"id": id, "data": map[string]any{"unit_price": price, "amount": nil}})
			if err != nil {
				return err
			}
			newID = recordID(resp, id)
			return nil
		}
		if _, err := cond.Expire(ctx, map[string]any{"id": id, "valid_to": dayBefore(from)}); err != nil {
			return fmt.Errorf("Zeitscheibe ab %s beenden: %w", vf, err)
		}
		data := map[string]any{"company_code": cc, "contract_id": contract, "condition_type": key["condition_type"], "position": key["position"],
			"valid_from": from, "valid_to": vt}
		if obj != "" {
			data["object_id"] = obj
		}
		for i, k := range copyFields {
			if v := r[4+i]; v != nil && crud.Str(v) != "" {
				data[k] = v
			}
		}
		data["unit_price"] = price
		resp, err := cond.Create(ctx, map[string]any{"data": data})
		if err != nil {
			return fmt.Errorf("Zeitscheibe ab %s anlegen: %w", from, err)
		}
		newID = recordID(resp, "")
		return nil
	})
	if err != nil {
		return sdk.Response{}, err
	}
	name, _ := m.conditionTypeOf(ctx, cc, crud.Str(key["condition_type"]))
	return sdk.Response{Payload: map[string]any{"id": newID, "message": fmt.Sprintf("Vertrag %s: %s ab %s Einzelpreis %s (bisher %s)",
		contract, firstNonEmpty(name, crud.Str(key["condition_type"])), from, price, oldPrice)}}, nil
}

// priceText: Einzelpreis als Zahl mit Punkt (Eingabe auch 2.157,44); Nachkommastellen
// der Währung, mindestens zwei.
func priceText(v any, dec int) (string, error) {
	s := strings.TrimSpace(crud.Str(v))
	if s == "" {
		return "", crud.Invalid("Neuer Einzelpreis ist Pflicht")
	}
	if strings.Contains(s, ",") {
		s = strings.ReplaceAll(strings.ReplaceAll(s, ".", ""), ",", ".")
	}
	r, ok := new(big.Rat).SetString(s)
	if !ok {
		return "", crud.Invalid("Neuer Einzelpreis: %q ist keine Zahl", crud.Str(v))
	}
	if r.Sign() < 0 {
		return "", crud.Invalid("Neuer Einzelpreis darf nicht negativ sein")
	}
	return r.FloatString(max(dec, 2)), nil
}

func recordID(resp sdk.Response, def string) string {
	if rec, ok := resp.Payload.(crud.Record); ok {
		if id := crud.Str(rec["_id"]); id != "" {
			return id
		}
	}
	if rec, ok := resp.Payload.(map[string]any); ok {
		if id := crud.Str(rec["_id"]); id != "" {
			return id
		}
	}
	return def
}
