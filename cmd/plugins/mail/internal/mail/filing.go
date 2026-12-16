package mail

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/coremesh-labs/coremesh/pkg/sdk"
	"github.com/coremesh-labs/coremesh/pkg/sdk/crud"
)

// Ablage empfangener Mails (seit 0.23.0): Findet das DMS keine Ablage (z. B. Mail ohne
// Vorgang), gilt die beim Vormerken gewählte Ersatzablage, sonst „Ablage empfangener
// Mails“ am Postfach (leer = „Ablage gesendeter Mails“). Fehlt beides, sagt es schon das
// Vormerken und nicht erst „Ablegen“: DmsDocument.storeAccount ermittelt die Ablage ohne
// zu speichern.

// fallbackAccount: Ablage für den Fall, dass das DMS keine findet.
func fallbackAccount(b *box, d map[string]any) string {
	return firstNonEmpty(crud.Str(d["sel_file_account"]), b.InFileAccount)
}

// withFallback: ablegen; ohne feste Ablage und bei abgelehnter Eingabe noch einmal mit der Ersatzablage.
func withFallback(opt storeOpt, fallback string, store func(storeOpt) (string, string, error)) (string, string, error) {
	id, name, err := store(opt)
	if err != nil && opt.FileAccount == "" && fallback != "" && errors.Is(err, sdk.ErrInvalidArgument) {
		opt.FileAccount = fallback
		return store(opt)
	}
	return id, name, err
}

// filing: Ergebnis der Prüfung – Ablage der Mail und was ohne Ablage bliebe.
type filing struct {
	Account string
	Missing []string
}

// checkFiling: Ablage der Mail und ihrer direkt abgelegten Anhänge vorab ermitteln. Ein DMS
// ohne diesen Dienst: nichts zu melden.
func (m *Module) checkFiling(ctx context.Context, b *box, row *msgRow, a action, d map[string]any) (*filing, error) {
	f := &filing{}
	cc := row.CC
	contract := strings.TrimPrefix(strings.TrimSpace(crud.Str(d["sel_contract"])), cc+"|")
	partner := firstNonEmpty(crud.Str(d["sel_partner"]), row.Partner)
	var refs []any
	add := func(object, key string) {
		refs = append(refs, map[string]any{"object": object, "key": key})
	}
	if a == actAssign {
		process := strings.TrimPrefix(strings.TrimSpace(crud.Str(d["sel_process"])), cc+"|")
		if process == "" {
			return f, nil // erst mit Vorgang zu beurteilen
		}
		add("Process", cc+"|"+process)
		if contract == "" {
			contract, _ = m.processRefs(ctx, cc, process)
		}
	}
	if contract != "" {
		add("Contract", cc+"|"+contract)
	}
	if crud.Str(d["sel_target"]) != "" {
		t, err := m.targetRef(ctx, cc, d)
		if err != nil {
			return nil, err
		}
		add(t.Object, t.Key)
	}
	fallback := fallbackAccount(b, d)
	find := func(what, docType string, opt storeOpt, refs []any) (string, error) {
		if opt.FileAccount != "" {
			return opt.FileAccount, nil
		}
		resp, err := m.services.Call(ctx, "DmsDocument", "storeAccount", map[string]any{"company_code": cc, "doc_type": docType,
			"account_doc_type": opt.AccountDocType, "partner_id": partner, "refs": refs})
		if err != nil {
			return "", err
		}
		var out struct {
			Account string `json:"account"`
			Name    string `json:"name"`
		}
		if err := sdk.Decode(resp.Payload, &out); err != nil {
			return "", err
		}
		if out.Account != "" {
			return strings.TrimSpace(out.Account + " " + out.Name), nil
		}
		if fallback != "" {
			if resp, err = m.services.Call(ctx, "DmsDocument", "storeAccount", map[string]any{"company_code": cc, "doc_type": docType, "file_account": fallback}); err != nil {
				return "", err
			}
			if err := sdk.Decode(resp.Payload, &out); err != nil {
				return "", err
			}
			if out.Name == "" {
				return "", crud.Invalid("Ersatzablage %s gibt es im Ablageplan nicht", fallback)
			}
			return out.Account + " " + out.Name, nil
		}
		f.Missing = append(f.Missing, what)
		return "", nil
	}
	var err error
	if f.Account, err = find("die Mail", b.DocType, storeOpt{}, refs); err != nil {
		if errors.Is(err, sdk.ErrUnimplemented) {
			return f, nil
		}
		return nil, err
	}
	if row.Kind == "INLINE" { // Anhänge gehören zur äußeren Mail
		return f, nil
	}
	by, _, err := m.handlings(ctx, cc)
	if err != nil {
		return nil, err
	}
	all := by[crud.Str(trimUpper(d["sel_handling"]))]
	res, err := m.db.Query(ctx, `SELECT name, take, workflow, COALESCE(handling, ''), COALESCE(doc_type, ''), COALESCE(contract_id, ''), COALESCE(equipment_id, ''),
		COALESCE(point_id, ''), COALESCE(asset_id, ''), COALESCE(content_type, ''), inline FROM mail__part WHERE company_code = ? AND msg_id = ? ORDER BY part_no`, cc, row.ID)
	if err != nil {
		return nil, err
	}
	for _, r := range res.Rows {
		name, ctype, take, h := crud.Str(r[0]), crud.Str(r[9]), toBool(r[1]), by[crud.Str(r[3])]
		if all != nil && !toBool(r[10]) {
			h, take = all, !b.skipFile(name, ctype)
		}
		if !take || ctype == ctMDN || (h != nil && h.Kind != hdStore) || (h == nil && toBool(r[2])) {
			continue
		}
		docType, opt := firstNonEmpty(crud.Str(r[4]), b.DocType), storeOpt{}
		if h != nil {
			docType, opt = firstNonEmpty(crud.Str(r[4]), h.DocType, b.DocType), storeOpt{AccountDocType: h.AccountDocType, FileAccount: h.FileAccount}
		}
		own := append([]any{}, refs...)
		for i, obj := range []string{"Contract", "TechObject", "MeterPoint", "Asset"} {
			if k := strings.TrimPrefix(crud.Str(r[5+i]), cc+"|"); k != "" && !(obj == "Contract" && k == contract) {
				own = append(own, map[string]any{"object": obj, "key": cc + "|" + k})
			}
		}
		if _, err := find(name, docType, opt, own); err != nil {
			return nil, err
		}
	}
	return f, nil
}

// handlingSummary: Hinweis in der Maske – Verfahren der Anhänge, die übernommen werden.
func (m *Module) handlingSummary(ctx context.Context, row *msgRow) string {
	by, _, err := m.handlings(ctx, row.CC)
	if err != nil {
		return ""
	}
	res, err := m.db.Query(ctx, "SELECT COALESCE(handling, ''), COUNT(*) FROM mail__part WHERE company_code = ? AND msg_id = ? AND take = ? AND inline = ? GROUP BY COALESCE(handling, '') ORDER BY 1",
		row.CC, row.ID, true, false)
	if err != nil {
		return ""
	}
	var parts []string
	for _, r := range res.Rows {
		name := "ohne Verfahren"
		if h := by[crud.Str(r[0])]; h != nil {
			name = h.Name
		}
		parts = append(parts, fmt.Sprintf("%s (%d)", name, toInt(r[1])))
	}
	if len(parts) == 0 {
		return ""
	}
	return "Verfahren der Anhänge: " + strings.Join(parts, ", ")
}
