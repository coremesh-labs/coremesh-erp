package procurement

import (
	"context"
	"fmt"
	"math/big"
	"strings"

	"github.com/coremesh-labs/coremesh/pkg/sdk"
	"github.com/coremesh-labs/coremesh/pkg/sdk/crud"

	"github.com/coremesh-labs/coremesh-erp/pkg/pricing"
)

// Rechnung zum Vertrag gegen den Beleg prüfen (seit 0.30.0, für den Workflow des
// Dokumentenmanagements): Kommen die Positionen aus dem Vertrag, folgt der
// Rechnungsbetrag ihrer Summe – der Betrag laut Beleg (stated_amount, aus der
// Maske) ginge verloren. Weicht er ab, hat sich meist der Vertrag geändert
// (z. B. Beitragsanpassung einer Versicherung): erst den Vertrag anpassen, dann
// die Rechnung aus dem Vertrag.
//
//	SupplierInvoice.contractCompare {invoice, stated_amount, tolerance}            → {differs YES/NO, text, message}
//	SupplierInvoice.contractAdjust  {invoice, stated_amount, valid_from}           → {message}
//	SupplierInvoice.contractRefresh {invoice, stated_amount, date, tolerance}      → {differs YES/NO, text, message}
//	SupplierInvoice.statedAmount    {invoice, stated_amount}                       → {message}
//
// invoice = Buchungskreis|Rechnung; tolerance = erlaubte Abweichung (Betrag, leer = 0).

type contractCheckIn struct {
	Invoice   string `json:"invoice"`
	Stated    string `json:"stated_amount"`
	Tolerance string `json:"tolerance"`
	ValidFrom string `json:"valid_from"`
	Date      string `json:"date"`
}

func (m *Module) contractCheckInput(ctx context.Context, req sdk.Request, write bool) (*contractCheckIn, *invoiceRow, int, error) {
	var in contractCheckIn
	if err := sdk.Decode(req.Payload, &in); err != nil {
		return nil, nil, 0, err
	}
	inv, err := m.invoiceOf(ctx, strings.TrimSpace(in.Invoice))
	if err != nil {
		return nil, nil, 0, err
	}
	if write {
		if err := requireWrite(ctx, invoiceObject, "update", inv.CompanyCode); err != nil {
			return nil, nil, 0, err
		}
		if inv.Status != invoiceOpen {
			return nil, nil, 0, crud.Invalid("Rechnung %s ist %s und nicht mehr änderbar", inv.ID, statusText(inv.Status))
		}
	}
	return &in, inv, m.currencyDecimals(ctx, inv.Currency), nil
}

// compareStated: Betrag laut Beleg gegen die Summe der Positionen.
func (m *Module) compareStated(ctx context.Context, in *contractCheckIn, inv *invoiceRow, dec int) (map[string]any, error) {
	stated, err := parseAmount(in.Stated, dec)
	if err != nil {
		return nil, crud.Invalid("Betrag laut Beleg: %v", err)
	}
	tol := int64(0)
	if strings.TrimSpace(in.Tolerance) != "" {
		if tol, err = parseAmount(in.Tolerance, dec); err != nil {
			return nil, crud.Invalid("Toleranz: %v", err)
		}
	}
	total, err := m.docTotal(ctx, invoiceDoc, inv.CompanyCode, inv.ID, 0)
	if err != nil {
		return nil, err
	}
	diff := stated - total
	contract := strings.TrimPrefix(inv.Contract, inv.CompanyCode+"|")
	if abs64(diff) <= abs64(tol) {
		return map[string]any{"differs": "NO", "text": "gleich (" + formatDE(stated, dec) + ")",
			"message": fmt.Sprintf("Rechnung %s: Betrag laut Beleg %s passt zum Vertrag %s", inv.ID, formatDE(stated, dec), contract)}, nil
	}
	text := fmt.Sprintf("Beleg %s, Vertrag %s, Differenz %s", formatDE(stated, dec), formatDE(total, dec), formatDE(diff, dec))
	return map[string]any{"differs": "YES", "text": text, "message": fmt.Sprintf("Rechnung %s weicht vom Vertrag %s ab: %s", inv.ID, contract, text)}, nil
}

func (m *Module) contractCompareAction(ctx context.Context, req sdk.Request) (sdk.Response, error) {
	in, inv, dec, err := m.contractCheckInput(ctx, req, false)
	if err != nil {
		return sdk.Response{}, err
	}
	out, err := m.compareStated(ctx, in, inv, dec)
	if err != nil {
		return sdk.Response{}, err
	}
	return sdk.Response{Payload: out}, nil
}

// contractRefreshAction: Positionen neu aus dem Vertrag (z. B. nachdem die Person ihn
// angepasst hat), dann wie contractCompare.
func (m *Module) contractRefreshAction(ctx context.Context, req sdk.Request) (sdk.Response, error) {
	in, inv, dec, err := m.contractCheckInput(ctx, req, true)
	if err != nil {
		return sdk.Response{}, err
	}
	if _, _, err := m.replaceByContract(ctx, inv, inv.Contract, firstNonEmpty(strings.TrimSpace(in.Date), inv.InvoiceDate)); err != nil {
		return sdk.Response{}, err
	}
	out, err := m.compareStated(ctx, in, inv, dec)
	if err != nil {
		return sdk.Response{}, err
	}
	return sdk.Response{Payload: out}, nil
}

// statedAmountAction: Rechnungsbetrag laut Beleg eintragen – eine Abweichung zeigt der
// Ausgleich als Differenzposition (bzw. in der Steuerzeile, wenn nur gerundet).
func (m *Module) statedAmountAction(ctx context.Context, req sdk.Request) (sdk.Response, error) {
	in, inv, dec, err := m.contractCheckInput(ctx, req, true)
	if err != nil {
		return sdk.Response{}, err
	}
	stated, err := parseAmount(in.Stated, dec)
	if err != nil {
		return sdk.Response{}, crud.Invalid("Betrag laut Beleg: %v", err)
	}
	if err := m.setStated(ctx, inv, stated, dec); err != nil {
		return sdk.Response{}, err
	}
	return sdk.Response{Payload: map[string]any{"message": fmt.Sprintf("Rechnung %s: Rechnungsbetrag laut Beleg %s", inv.ID, formatDE(stated, dec))}}, nil
}

func (m *Module) setStated(ctx context.Context, inv *invoiceRow, stated int64, dec int) error {
	_, err := m.set.Entity(invoiceObject).Update(ctx, map[string]any{"id": inv.CompanyCode + "|" + inv.ID,
		"data": map[string]any{"invoice_amount": formatAmount(stated, dec)}})
	return err
}

// contractAdjustAction: Vertrag an den Beleg anpassen – geht selbsttätig nur bei genau
// einer (nicht nachgelagerten) Kondition: ihr Einzelpreis × Beleg / Summe der Positionen,
// ab valid_from (ContractCondition.adjust). Danach Positionen neu aus dem Vertrag und
// Rechnungsbetrag laut Beleg (ein Rundungsrest bleibt sichtbar).
func (m *Module) contractAdjustAction(ctx context.Context, req sdk.Request) (sdk.Response, error) {
	in, inv, dec, err := m.contractCheckInput(ctx, req, true)
	if err != nil {
		return sdk.Response{}, err
	}
	if inv.Contract == "" {
		return sdk.Response{}, crud.Invalid("Rechnung %s hat keinen Vertrag", inv.ID)
	}
	stated, err := parseAmount(in.Stated, dec)
	if err != nil {
		return sdk.Response{}, crud.Invalid("Betrag laut Beleg: %v", err)
	}
	total, err := m.docTotal(ctx, invoiceDoc, inv.CompanyCode, inv.ID, 0)
	if err != nil {
		return sdk.Response{}, err
	}
	if total <= 0 || stated <= 0 {
		return sdk.Response{}, crud.Invalid("Rechnung %s: Summe %s, Beleg %s – anteilig nicht anpassbar", inv.ID, formatDE(total, dec), formatDE(stated, dec))
	}
	from := firstNonEmpty(strings.TrimSpace(in.ValidFrom), inv.InvoiceDate)
	if from, err = crud.ParseDate(from); err != nil || from == "" {
		return sdk.Response{}, crud.Invalid("Anpassen ab: Datum fehlt")
	}
	contract := strings.TrimPrefix(inv.Contract, inv.CompanyCode+"|")
	resp, err := m.services.Call(ctx, "ContractCondition", "list", map[string]any{"query": map[string]any{
		"company_code": inv.CompanyCode, "contract_id": contract, "includeHistory": "true"}})
	if err != nil {
		return sdk.Response{}, fmt.Errorf("Konditionen des Vertrags %s: %w", contract, err)
	}
	var list struct {
		Items []map[string]any `json:"items"`
	}
	if err := sdk.Decode(resp.Payload, &list); err != nil {
		return sdk.Response{}, err
	}
	var hit []map[string]any
	for _, c := range list.Items {
		vf, _ := crud.ParseDate(c["valid_from"])
		vt, _ := crud.ParseDate(c["valid_to"])
		if crud.Str(c["contract_id"]) == contract && vf <= from && from <= vt && crud.Str(c["calc_method"]) != "DEPENDENT" {
			hit = append(hit, c)
		}
	}
	if len(hit) != 1 {
		return sdk.Response{}, crud.Invalid("Vertrag %s hat am %s %d Konditionen – welche sich ändern, bitte im Vertrag anpassen", contract, from, len(hit))
	}
	c := hit[0]
	price, ok := new(big.Rat).SetString(amountText(c["unit_price"]))
	if !ok {
		return sdk.Response{}, crud.Invalid("Kondition %s: Einzelpreis %q ist keine Zahl", crud.Str(c["condition_type"]), crud.Str(c["unit_price"]))
	}
	price.Mul(price, big.NewRat(stated, total))
	newPrice := formatAmount(pricing.Builtin(dec).Minor(price, dec), dec)
	key := strings.Join([]string{inv.CompanyCode, contract, crud.Str(c["condition_type"]), crud.Str(c["object_id"]), crud.Str(c["position"])}, "|")
	adj, err := m.services.Call(ctx, "ContractCondition", "adjust", map[string]any{"id": key,
		"data": map[string]any{"adjust_from": from, "adjust_price": newPrice}})
	if err != nil {
		return sdk.Response{}, fmt.Errorf("Vertrag %s anpassen: %w", contract, err)
	}
	var a struct {
		Message string `json:"message"`
	}
	_ = sdk.Decode(adj.Payload, &a)
	if _, _, err := m.replaceByContract(ctx, inv, inv.Contract, firstNonEmpty(strings.TrimSpace(in.Date), from)); err != nil {
		return sdk.Response{}, err
	}
	msg := firstNonEmpty(a.Message, "Vertrag "+contract+" angepasst") + fmt.Sprintf(" – Rechnung %s neu aus dem Vertrag, Betrag laut Beleg %s", inv.ID, formatDE(stated, dec))
	if now, err := m.docTotal(ctx, invoiceDoc, inv.CompanyCode, inv.ID, 0); err == nil && now != stated {
		msg += fmt.Sprintf(" (Rest %s bitte prüfen)", formatDE(stated-now, dec))
	}
	if err := m.setStated(ctx, inv, stated, dec); err != nil {
		return sdk.Response{}, err
	}
	return sdk.Response{Payload: map[string]any{"message": msg}}, nil
}
