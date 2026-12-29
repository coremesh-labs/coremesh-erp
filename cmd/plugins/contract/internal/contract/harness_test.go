package contract

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"maps"
	"path/filepath"
	"strings"
	"testing"

	"ariga.io/atlas/sql/schema"
	"ariga.io/atlas/sql/sqlite"
	_ "modernc.org/sqlite"

	"github.com/coremesh-labs/coremesh/pkg/sdk"
	"github.com/coremesh-labs/coremesh/pkg/sdk/hook"
	"github.com/coremesh-labs/coremesh/pkg/sdk/module"
	"github.com/coremesh-labs/coremesh/pkg/sdk/numrange"
)

// testHost: SQLite und Attrappen der anderen Plugins – Rechte (rules je
// "Object.action"; ohne Eintrag alles erlaubt), Partnermodul, Nummernkreise,
// Immobilien, Hauptbuch, Hooks und Events.
type testHost struct {
	db    *sql.DB
	rules map[string][]sdk.GrantRule

	partners     map[string]string             // Partner → Name
	partnerRoles map[string][]partnerRoleSlice // Partner → Rollen
	objects      map[string]map[string]any     // "<Object>|<cc>|<id>" → Datensatz
	composite    []map[string]any              // Bestandteile (CompositeItem)
	accounts     map[string]string             // "<cc>|<Konto>" → Bezeichnung ("!" am Anfang = gesperrt)
	recon        map[string]string             // "<cc>|<Konto>" → Abstimmkontoart (CUSTOMER, SUPPLIER; fehlt = NONE)
	partnerCC    map[string]string             // "<Partner>|<cc>|<Rolle>" → Abstimmkonto (Buchungskreisdaten)
	rekeyed      map[string]string             // alte Partner-ID → BP-Nummer (BusinessPartnerService.resolve)
	charts       []string                      // Kontenpläne (ChartOfAccounts.list); nil: Hauptbuch nicht erreichbar
	measurements map[string]string             // "Objekt|Bemessungsart" → Wert (Measurement.list)
	numbers      map[string]int                // Nummernkreis-Stand
	tags         map[string]map[string]any     // Tag-Definitionen "<Object>|<id>" (nil = Tag-Plugin fehlt)
	ledgerItems  map[string]bool               // "<cc>|<Vertrag>" mit Positionen im Hauptbuch (JournalEntryItem.list)
	drafts       map[string]string             // Vorerfassung → Status (JournalDraft.get; fehlt = nicht gefunden)
	events       []map[string]any
	hookVeto     string // Meldung E im Hook contract.activate (check)
	hookCalls    []string
	supplierInv  []map[string]any          // seit 0.63.0: SupplierInvoice.list / transfer
	fromTemplate map[string]any            // letzter Aufruf SupplierInvoice.fromTemplate
	rendered     map[string]any            // letzter Aufruf Template.render
	entityTags   map[string][]any          // "<Object>|<id>" → Tag-Werte (Tags.get)
	entityTexts  map[string]map[string]any // "<Object>|<id>" → Kategorie → Text (Texts.list)
	filed        map[string]bool           // "<ref_object>|<ref_key>" mit abgelegtem DMS-Dokument
	openItems    []any                     // offene Posten im Hauptbuch (OpenItem.list)
	ledger       []sdk.Request             // Vorerfassung, Positionen, Buchen, Storno (seit 0.61.0)
	dmsRefs      []string                  // DmsDocument.addRef: "<Dokument>|<Object>|<Schlüssel>"
	docLinks     map[string]bool           // Documents.list: "<Object>|<Schlüssel>" mit Dokument
	suppress     map[string]bool           // Feldstatus: Felder SUPPRESS
	balances     map[string]int64          // seit 0.66.0: LedgerReport.accountBalance je Konto
	stored       []map[string]any          // seit 0.66.0: DmsDocument.store
}

type partnerRoleSlice struct{ role, from, to string }

var roleTypes = []any{
	map[string]any{"code": "TENANT", "description": "Mieter", "is_debitor": true},
	map[string]any{"code": "LANDLORD", "description": "Vermieter", "is_creditor": true},
	map[string]any{"code": "OWNER", "description": "Eigentümer", "is_debitor": true}, // zahlt Hausgeld
	map[string]any{"code": "CREDITOR", "description": "Kreditor", "is_creditor": true},
	map[string]any{"code": "DEBITOR", "description": "Debitor", "is_debitor": true},
	map[string]any{"code": "GUARANTOR", "description": "Bürge"},
	map[string]any{"code": "AUTHORITY", "description": "Behörde / Amt", "is_creditor": true},
}

func (h *testHost) Log(context.Context, sdk.LogLevel, string, map[string]string) error { return nil }

func (h *testHost) Query(ctx context.Context, _ string, q string, args ...any) (*sdk.QueryResult, error) {
	rows, err := h.db.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	cols, _ := rows.Columns()
	out := &sdk.QueryResult{Columns: cols}
	for rows.Next() {
		vals := make([]any, len(cols))
		ptrs := make([]any, len(cols))
		for i := range vals {
			ptrs[i] = &vals[i]
		}
		if err := rows.Scan(ptrs...); err != nil {
			return nil, err
		}
		out.Rows = append(out.Rows, vals)
	}
	return out, rows.Err()
}

func (h *testHost) Exec(ctx context.Context, _ string, q string, args ...any) (sdk.ExecResult, error) {
	res, err := h.db.ExecContext(ctx, q, args...)
	if err != nil {
		return sdk.ExecResult{}, err
	}
	n, _ := res.RowsAffected()
	return sdk.ExecResult{RowsAffected: n}, nil
}

func (h *testHost) BeginTx(context.Context, string, sql.TxOptions) (string, error) { return "tx", nil }
func (h *testHost) CommitTx(context.Context, string) error                         { return nil }
func (h *testHost) RollbackTx(context.Context, string) error                       { return nil }

func (h *testHost) grants(object, action string) sdk.GrantSet {
	if rules, ok := h.rules[object+"."+action]; ok {
		return sdk.GrantSet{Rules: rules}
	}
	return sdk.GrantSet{CompanyCodeGrant: sdk.CompanyCodeGrant{All: true}, Rules: []sdk.GrantRule{{CompanyCodes: []string{"*"}}}}
}

func (h *testHost) Handle(_ context.Context, req sdk.Request) (sdk.Response, error) {
	p, _ := req.Payload.(map[string]any)
	if p == nil {
		_ = sdk.Decode(req.Payload, &p)
	}
	q, _ := p["query"].(map[string]any)
	switch req.Object + "." + req.Action {
	case "SupplierInvoice.list":
		var items []any
		for _, inv := range h.supplierInv {
			if inv["supplier_id"] == q["supplier_id"] {
				items = append(items, inv)
			}
		}
		return sdk.Response{Payload: map[string]any{"items": items}}, nil
	case "SupplierInvoice.transfer":
		for _, inv := range h.supplierInv {
			if "1000|"+fmt.Sprint(inv["invoice_id"]) == fmt.Sprint(p["id"]) {
				return sdk.Response{Payload: map[string]any{"copy": []any{
					map[string]any{"label": "An (Empfänger)", "value": "Auerbachs Keller"},
					map[string]any{"label": "IBAN", "value": "DE75 5121 0800 1245 1261 99", "copy": "DE75512108001245126199"},
					map[string]any{"label": "BIC", "value": "SOGEDEFFXXX"},
					map[string]any{"label": "Verwendungszweck", "value": "Rechnung " + fmt.Sprint(inv["reference"])}}}}, nil
			}
		}
		return sdk.Response{}, sdk.ErrNotFound
	case "SystemEvent.Push":
		h.events = append(h.events, p)
		return sdk.Response{Payload: map[string]any{"subscribers": 0}}, nil
	case "Account.Check":
		attrs := sdk.Attrs{}
		if a, ok := p["attrs"].(map[string]string); ok {
			maps.Copy(attrs, a)
		}
		return sdk.Response{Payload: map[string]any{"allowed": h.grants(fmt.Sprint(p["object"]), fmt.Sprint(p["action"])).Allows(attrs)}}, nil
	case "Account.Granted":
		return sdk.Response{Payload: h.grants(fmt.Sprint(p["object"]), fmt.Sprint(p["action"]))}, nil
	case "NumberRange.Define":
		return sdk.Response{Payload: map[string]any{"object": p["object"]}}, nil
	case "NumberRange.Next":
		var r numrange.Request
		_ = sdk.Decode(req.Payload, &r)
		key := r.Object + "|" + r.CompanyCode + "|" + r.Key
		h.numbers[key]++
		n := h.numbers[key]
		if r.Object == rangeContract {
			return sdk.Response{Payload: numrange.Result{Number: fmt.Sprintf("%s-2026-%04d", r.Key, n), Value: int64(n)}}, nil
		}
		return sdk.Response{Payload: numrange.Result{Number: fmt.Sprintf("%03d", n), Value: int64(n)}}, nil
	case "Hook.Define":
		return sdk.Response{Payload: map[string]any{}}, nil
	case "Hook.Call":
		h.hookCalls = append(h.hookCalls, fmt.Sprint(p["hook"])+"/"+fmt.Sprint(p["action"]))
		res := hook.Result{Data: p["data"], Messages: []hook.Message{}}
		if p["action"] == hook.PhaseCheck && h.hookVeto != "" {
			res.Messages = append(res.Messages, hook.Error("T-1", h.hookVeto))
		}
		return sdk.Response{Payload: res}, nil
	case "PartnerRoleType.list":
		return sdk.Response{Payload: map[string]any{"items": roleTypes}}, nil
	case "PartnerRole.list":
		items := []any{}
		for _, s := range h.partnerRoles[fmt.Sprint(q["bp_id"])] {
			if s.role == fmt.Sprint(q["role_code"]) {
				items = append(items, map[string]any{"valid_from": s.from, "valid_to": s.to})
			}
		}
		return sdk.Response{Payload: map[string]any{"items": items}}, nil
	case "BankTransaction.list": // seit 0.52.0: Bankverbindung aus der letzten Zahlung
		if q["contract_id"] == nil {
			return sdk.Response{Payload: map[string]any{"items": []any{}}}, nil
		}
		return sdk.Response{Payload: map[string]any{"items": []any{
			map[string]any{"booking_date": "2026-05-15", "amount": "-48.15", "counterparty_name": "STADT ALT", "counterparty_iban": "DE02120300000000202051"},
			map[string]any{"booking_date": "2026-08-15", "amount": "-48.15", "counterparty_name": "STADTVERWALTUNG", "counterparty_iban": "de89 3704 0044 0532 0130 00", "counterparty_bic": "cobadeffxxx"},
			map[string]any{"booking_date": "2026-09-01", "amount": "5.00", "counterparty_name": "Erstattung", "counterparty_iban": "DE75512108001245126199"},
		}}}, nil
	case "PartnerBankDetail.list": // seit 0.52.0: Überweisung / Dauerauftrag
		if q["bp_id"] == "INS" {
			return sdk.Response{Payload: map[string]any{"items": []any{map[string]any{"bp_id": "INS", "iban": "DE89370400440532013000",
				"bic": "COBADEFFXXX", "account_holder": "Allianz Versicherungs-AG", "is_default": true}}}}, nil
		}
		return sdk.Response{Payload: map[string]any{"items": []any{}}}, nil
	case "BusinessPartner.get":
		name, ok := h.partners[fmt.Sprint(p["id"])]
		if !ok {
			return sdk.Response{}, sdk.ErrNotFound
		}
		return sdk.Response{Payload: map[string]any{"id": p["id"], "name1": name}}, nil
	case "RentObject.get", "Building.get", "BusinessEntity.get", "Asset.get":
		o, ok := h.objects[req.Object+"|"+fmt.Sprint(p["id"])]
		if !ok {
			return sdk.Response{}, fmt.Errorf("%w: %s %v", sdk.ErrNotFound, req.Object, p["id"])
		}
		return sdk.Response{Payload: o}, nil
	case "CompositeItem.list":
		items := []any{}
		for _, it := range h.composite {
			match := true
			for _, k := range []string{"composite_id", "object_id"} {
				if v, ok := q[k]; ok && it[k] != v {
					match = false
				}
			}
			if match {
				items = append(items, it)
			}
		}
		return sdk.Response{Payload: map[string]any{"items": items}}, nil
	case "GLAccountCompany.list":
		// wie der Ledger: Filter mit oder ohne Kontenplan-Präfix, Antwort ohne
		nr := fmt.Sprint(q["account_number"])
		nr = strings.TrimPrefix(nr, "SKR25-")
		name, ok := h.accounts[fmt.Sprint(q["company_code_id"])+"|"+nr]
		if !ok {
			return sdk.Response{Payload: map[string]any{"items": []any{}}}, nil
		}
		blocked := strings.HasPrefix(name, "!")
		recon := h.recon[fmt.Sprint(q["company_code_id"])+"|"+nr]
		if recon == "" {
			recon = "NONE"
		}
		return sdk.Response{Payload: map[string]any{"items": []any{map[string]any{"account_number": nr,
			"account_name": strings.TrimPrefix(name, "!"), "is_blocked": blocked, "reconciliation_type": recon}}}}, nil
	case "Measurement.list":
		key := fmt.Sprint(q["object_id"]) + "|" + fmt.Sprint(q["measurement_type"])
		v, ok := h.measurements[key]
		if !ok {
			return sdk.Response{Payload: map[string]any{"items": []any{}}}, nil
		}
		return sdk.Response{Payload: map[string]any{"items": []any{map[string]any{"value": v, "valid_from": "2000-01-01", "valid_to": "9999-12-31"}}}}, nil
	case "ChartOfAccounts.list":
		if h.charts == nil {
			break
		}
		items := []any{}
		for _, c := range h.charts {
			items = append(items, map[string]any{"id": c})
		}
		return sdk.Response{Payload: map[string]any{"items": items}}, nil
	case "RentObject.list", "Building.list", "BusinessEntity.list":
		obj := strings.TrimSuffix(req.Object+"."+req.Action, ".list")
		items := []any{}
		for k, o := range h.objects {
			if strings.HasPrefix(k, obj+"|"+fmt.Sprint(q["company_code"])+"|") {
				items = append(items, o)
			}
		}
		return sdk.Response{Payload: map[string]any{"items": items}}, nil
	case "CompanyCode.list":
		return sdk.Response{Payload: map[string]any{"items": []any{map[string]any{"code": "1000"}}}}, nil
	case "CompanyCode.get":
		return sdk.Response{Payload: map[string]any{"code": p["id"], "description": "Testfirma", "partner_id": "INS"}}, nil
	case "PartnerAddress.list":
		return sdk.Response{Payload: map[string]any{"items": []any{map[string]any{"address_id": "A1", "address_role_code": "MAIN", "is_default": true}}}}, nil
	case "PartnerAddressData.get":
		return sdk.Response{Payload: map[string]any{"street": "Musterweg", "house_no": "1", "zip_code": "12345", "city": "Musterstadt"}}, nil
	case "TemplateDefinition.list":
		return sdk.Response{Payload: map[string]any{"items": []any{map[string]any{"code": "VERTRAEGE", "language": "de", "name": "Vertragsübersicht", "target": "PDF"}}}}, nil
	case "Tags.get":
		return sdk.Response{Payload: map[string]any{"entity_id": p["entity_id"], "values": h.entityTags[fmt.Sprint(p["entity_type"])+"|"+fmt.Sprint(p["entity_id"])]}}, nil
	case "Texts.list":
		items := []any{}
		for c, t := range h.entityTexts[fmt.Sprint(p["entity_type"])+"|"+fmt.Sprint(p["entity_id"])] {
			items = append(items, map[string]any{"category": c, "position": 1, "language": "de", "content": t})
		}
		return sdk.Response{Payload: map[string]any{"items": items}}, nil
	case "DmsDocument.list":
		items := []any{}
		if h.filed[fmt.Sprint(q["ref_object"])+"|"+fmt.Sprint(q["ref_key"])] && q["status"] == "FILED" {
			items = append(items, map[string]any{"id": "D1"})
		}
		return sdk.Response{Payload: map[string]any{"items": items}}, nil
	case "LedgerReport.accountBalance":
		return sdk.Response{Payload: map[string]any{"balance": h.balances[fmt.Sprint(p["account_number"])], "items": 1}}, nil
	case "DmsDocument.store":
		h.stored = append(h.stored, p)
		return sdk.Response{Payload: map[string]any{"id": "DOC1", "name": "LETTER_DA"}}, nil
	case "Template.render":
		h.rendered = p
		return sdk.Response{Payload: map[string]any{"job_number": "1000-2026-000001", "status": "DONE"}}, nil
	case "Template.get":
		return sdk.Response{Payload: map[string]any{"job_number": p["job_number"], "status": "DONE", "content_type": "application/pdf",
			"file_name": "Vertragsuebersicht.pdf", "content": "JVBERg=="}}, nil
	case "SupplierInvoice.fromTemplate":
		h.fromTemplate = p
		return sdk.Response{Payload: map[string]any{"id": "1000|ER-1"}}, nil
	case "ContractBilling.loanSchedule":
		return sdk.Response{Payload: map[string]any{"message": "Tilgungsplan: 2 Raten", "table": map[string]any{
			"columns": []any{"Fällig", "Art", "Zinsperiode", "Zins", "Tilgung", "Rate", "Restschuld"},
			"rows": []any{[]any{"01.01.2026", "Auszahlung", "", "0.00", "1000.00", "0.00", "1000.00"},
				[]any{"31.01.2026", "Rate", "01.01.2026–31.01.2026", "2.50", "500.00", "502.50", "500.00"},
				[]any{"28.02.2026", "Rate", "01.02.2026–28.02.2026", "1.25", "500.00", "501.25", "0.00"}}}}}, nil
	case "ContractBilling.run": // Lauf ohne Fälligkeiten
		return sdk.Response{Payload: map[string]any{"status": "DONE", "message": "0 Belege", "documents": 0, "items": 0}}, nil
	case "CostCategory.get":
		costs := map[string][2]string{"1000|WASSER": {"7000", "ALLOCABLE"}, "1000|VERWALT": {"7300", "NON_ALLOCABLE"},
			"1000|RUECKL": {"1550", "RESERVE"}, "1000|OHNE": {"", "ALLOCABLE"}}
		c, ok := costs[fmt.Sprint(p["id"])]
		if !ok {
			return sdk.Response{}, sdk.ErrNotFound
		}
		return sdk.Response{Payload: map[string]any{"account_number": c[0], "cost_type": c[1]}}, nil
	case "BusinessPartnerService.resolve":
		var in struct {
			IDs []string `json:"ids"`
		}
		_ = sdk.Decode(req.Payload, &in)
		out := map[string]string{}
		for _, id := range in.IDs {
			if n, ok := h.rekeyed[id]; ok {
				out[id] = n
			}
		}
		return sdk.Response{Payload: map[string]any{"ids": out}}, nil
	case "PartnerCompanyCode.list":
		items := []any{}
		if acc, ok := h.partnerCC[fmt.Sprint(q["bp_id"])+"|"+fmt.Sprint(q["company_code"])+"|"+fmt.Sprint(q["role_code"])]; ok {
			items = append(items, map[string]any{"bp_id": q["bp_id"], "company_code": q["company_code"], "role_code": q["role_code"],
				"reconciliation_account": acc})
		}
		return sdk.Response{Payload: map[string]any{"items": items}}, nil
	case "Unit.get":
		d := map[string]int{"STK": 0, "H": 2, "M2": 2}
		if v, ok := d[fmt.Sprint(p["id"])]; ok {
			return sdk.Response{Payload: map[string]any{"code": p["id"], "decimals": v}}, nil
		}
		return sdk.Response{}, sdk.ErrNotFound
	case "LedgerCompanyConfig.get":
		return sdk.Response{Payload: map[string]any{"company_code_id": p["id"]}}, nil
	case "RoundingRule.get":
		if p["id"] == "KFM4" {
			return sdk.Response{Payload: map[string]any{"code": "KFM4", "mode": "HALF_UP", "increment": "0.01", "price_decimals": 4}}, nil
		}
		return sdk.Response{}, sdk.ErrNotFound
	case "RoundingRule.list":
		return sdk.Response{Payload: map[string]any{"items": []any{map[string]any{"code": "KFM", "mode": "HALF_UP", "increment": "0.01",
			"price_decimals": 2, "is_default": true, "is_active": true}}}}, nil
	case "TaxCode.get":
		rates := map[string]string{"U19": "19", "U7": "7"}
		if r, ok := rates[fmt.Sprint(p["id"])]; ok {
			return sdk.Response{Payload: map[string]any{"code": p["id"], "rate": r, "kind": "OUTPUT", "account_number": "3806"}}, nil
		}
		return sdk.Response{}, sdk.ErrNotFound
	case "JournalEntryItem.list":
		items := []any{}
		if h.ledgerItems[fmt.Sprint(q["company_code_id"])+"|"+fmt.Sprint(q["rent_contract_id"])] {
			items = append(items, map[string]any{"rent_contract_id": q["rent_contract_id"]})
		}
		return sdk.Response{Payload: map[string]any{"items": items}}, nil
	case "OpenItem.list":
		return sdk.Response{Payload: map[string]any{"items": append([]any{}, h.openItems...)}}, nil
	case "JournalDraft.get":
		if st, ok := h.drafts[fmt.Sprint(p["id"])]; ok {
			return sdk.Response{Payload: map[string]any{"id": p["id"], "status": st}}, nil
		}
		return sdk.Response{}, sdk.ErrNotFound
	case "JournalDraft.create", "JournalDraftItem.create", "JournalEntry.reverse":
		h.ledger = append(h.ledger, req)
		return sdk.Response{Payload: map[string]any{"id": "D1", "document_number": "9000000001"}}, nil
	case "JournalDraft.post":
		h.ledger = append(h.ledger, req)
		return sdk.Response{Payload: map[string]any{"id": "1000|2026|1900000001", "document_number": "1900000001"}}, nil
	case "FieldStatus.list":
		items := []any{}
		for _, f := range []string{"rent_contract_id", "supplier_id", "sd_customer_id", "rent_object_id", "asset_id"} {
			st := "ONE_OF"
			if h.suppress[f] {
				st = "SUPPRESS"
			}
			items = append(items, map[string]any{"field_name": f, "status": st})
		}
		return sdk.Response{Payload: map[string]any{"items": items}}, nil
	case "DmsDocument.addRef":
		d, _ := p["data"].(map[string]any)
		h.dmsRefs = append(h.dmsRefs, fmt.Sprint(p["id"], "|", d["ref_object"], "|", d["ref_key"]))
		return sdk.Response{Payload: map[string]any{}}, nil
	case "Documents.list":
		items := []any{}
		if h.docLinks[fmt.Sprint(p["entity_type"], "|", p["entity_id"])] {
			items = append(items, map[string]any{"id": "L1", "title": "Rechnung"})
		}
		return sdk.Response{Payload: map[string]any{"items": items}}, nil
	case "Currency.get":
		decimals := 2
		if p["id"] == "JPY" {
			decimals = 0
		}
		return sdk.Response{Payload: map[string]any{"code": p["id"], "decimals": decimals}}, nil
	}
	if h.tags != nil && strings.HasPrefix(req.Object, "Tag") {
		var p map[string]any
		_ = sdk.Decode(req.Payload, &p)
		switch req.Action {
		case "get":
			if r, ok := h.tags[req.Object+"|"+fmt.Sprint(p["id"])]; ok {
				return sdk.Response{Payload: r}, nil
			}
			return sdk.Response{}, sdk.ErrNotFound
		case "create":
			d, _ := p["data"].(map[string]any)
			id := map[string]string{
				"TagType":          fmt.Sprint(d["code"]),
				"TagSet":           fmt.Sprint(d["code"]),
				"TagSetItem":       fmt.Sprint(d["tag_set_code"]) + "|" + fmt.Sprint(d["tag_type_code"]),
				"TagSetAssignment": fmt.Sprint(d["entity_type"]) + "|" + fmt.Sprint(d["company_code"]) + "|" + fmt.Sprint(d["tag_set_code"]),
				"TagValueOption":   fmt.Sprint(d["tag_type_code"]) + "|" + fmt.Sprint(d["code"]),
				"TagSetRule":       fmt.Sprint(d["tag_set_code"]) + "|" + fmt.Sprint(d["source_tag"]) + "|" + fmt.Sprint(d["condition_value"]) + "|" + fmt.Sprint(d["target_tag"]),
			}[req.Object]
			h.tags[req.Object+"|"+id] = d
			return sdk.Response{Payload: d}, nil
		case "list":
			q, _ := p["query"].(map[string]any)
			items := []any{}
			for k, r := range h.tags {
				if strings.HasPrefix(k, req.Object+"|") && (q["tag_set_code"] == nil || r["tag_set_code"] == q["tag_set_code"]) {
					items = append(items, r)
				}
			}
			return sdk.Response{Payload: map[string]any{"items": items}}, nil
		}
	}
	return sdk.Response{}, fmt.Errorf("%w: %s.%s", sdk.ErrUnimplemented, req.Object, req.Action)
}

type env struct {
	t   *testing.T
	m   *Module
	p   *module.Plugin
	h   *testHost
	ctx context.Context
}

func setup(t *testing.T) *env {
	t.Helper()
	ctx := context.Background()
	db, err := sql.Open("sqlite", "file:"+filepath.Join(t.TempDir(), "t.db")+"?_pragma=foreign_keys(1)")
	if err != nil {
		t.Fatal(err)
	}
	db.SetMaxOpenConns(1)
	t.Cleanup(func() { db.Close() })
	h := &testHost{db: db, rules: map[string][]sdk.GrantRule{}, partners: map[string]string{}, partnerRoles: map[string][]partnerRoleSlice{},
		objects: map[string]map[string]any{}, numbers: map[string]int{}, partnerCC: map[string]string{},
		accounts: map[string]string{"1000|1200": "Forderungen aus Vermietung", "1000|1600": "Verbindlichkeiten aus Lieferungen"},
		recon:    map[string]string{"1000|1200": "CUSTOMER", "1000|1600": "SUPPLIER"}}
	mod := New()
	p := module.NewPlugin(module.Info{Name: Name, Version: "test"}, mod)
	if err := p.Err(); err != nil {
		t.Fatal(err)
	}
	hctx := sdk.WithHost(ctx, h)
	if err := p.Configure(hctx, sdk.Config{Host: h}); err != nil {
		t.Fatal(err)
	}
	resp, err := p.Handle(ctx, sdk.Request{Object: sdk.ObjectDBSchema, Action: sdk.ActionInit, Payload: sdk.SchemaInitRequest{Module: Name}})
	if err != nil {
		t.Fatal(err)
	}
	init := resp.Payload.(sdk.SchemaInitResponse)
	drv, err := sqlite.Open(db)
	if err != nil {
		t.Fatal(err)
	}
	var desired schema.Schema
	if err := sqlite.EvalHCLBytes([]byte(init.Schema), &desired, nil); err != nil {
		t.Fatalf("schemaHCL: %v", err)
	}
	desired.Name = "main"
	for _, tb := range desired.Tables {
		tb.Schema = &desired
		if !strings.HasPrefix(tb.Name, Name+"__") {
			t.Fatalf("Tabelle ohne Präfix: %s", tb.Name)
		}
	}
	current, _ := drv.InspectSchema(ctx, "main", nil)
	changes, err := drv.SchemaDiff(current, &desired)
	if err != nil {
		t.Fatal(err)
	}
	if err := drv.ApplyChanges(ctx, changes); err != nil {
		t.Fatal(err)
	}
	return &env{t: t, m: mod, p: p, h: h, ctx: sdk.WithCall(hctx, sdk.CallContext{RequestID: "test", UserID: "tester"})}
}

func (e *env) call(object, action string, payload any) (map[string]any, error) {
	resp, err := e.p.Handle(e.ctx, sdk.Request{Object: object, Action: action, Payload: payload})
	if err != nil {
		return nil, err
	}
	m, _ := resp.Payload.(map[string]any)
	return m, nil
}

func (e *env) must(object, action string, payload any) map[string]any {
	e.t.Helper()
	m, err := e.call(object, action, payload)
	if err != nil {
		e.t.Fatalf("%s.%s: %v", object, action, err)
	}
	return m
}

func (e *env) create(object string, data map[string]any) map[string]any {
	e.t.Helper()
	return e.must(object, "create", map[string]any{"data": data})
}

func (e *env) try(object string, data map[string]any) error {
	_, err := e.call(object, "create", map[string]any{"data": data})
	return err
}

func items(m map[string]any) []map[string]any {
	var out []map[string]any
	for _, it := range m["items"].([]any) {
		out = append(out, it.(map[string]any))
	}
	return out
}

func expect(t *testing.T, err error, target error, what string) {
	t.Helper()
	if !errors.Is(err, target) {
		t.Fatalf("%s: erwartet %v, bekommen %v", what, target, err)
	}
}

// partner legt einen Geschäftspartner mit Rollen (seit 2000) an; Finanzrollen
// bekommen Buchungskreisdaten in 1000 (Mieter/Eigentümer 1200, Kreditor/Vermieter 1600).
func (e *env) partner(id, name string, roles ...string) {
	e.h.partners[id] = name
	for _, r := range roles {
		e.h.partnerRoles[id] = append(e.h.partnerRoles[id], partnerRoleSlice{r, "2000-01-01", "9999-12-31"})
		switch r {
		case "TENANT", "OWNER":
			e.h.partnerCC[id+"|1000|"+r] = "1200"
		case "CREDITOR", "LANDLORD":
			e.h.partnerCC[id+"|1000|"+r] = "1600"
		}
	}
}

// rentObject legt ein Mietobjekt der Immobilienverwaltung an (Attrappe).
func (e *env) rentObject(id, kind, designation string) {
	e.h.objects["RentObject|1000|"+id] = map[string]any{"object_id": id, "kind": kind, "designation": designation,
		"valid_from": "2020-01-01", "valid_to": "9999-12-31"}
}

// basics: Buchungskreis 1000 eingerichtet, Partner Müller (Mieter), Wohnung und Stellplatz.
func (e *env) basics() {
	e.t.Helper()
	e.must(setupObject, "setupCompany", map[string]any{"company": "1000"})
	e.accountsAll("1000")
	e.partner("BP1", "Müller", "TENANT")
	e.partner("BP2", "Schulz", "TENANT", "GUARANTOR")
	e.partner("INS", "Allianz", "CREDITOR")
	e.rentObject("LpzBrn1WG001", "UNIT", "Wohnung 1. OG links")
	e.rentObject("LpzBrn1SP001", "UNIT", "Stellplatz 1")
}

// accountsAll: Kontenfindung 4999 (Standard) für jede Vertragsart × Gegenstand des
// Buchungskreises – eine Kondition lässt sich nur mit Kontenfindung speichern.
func (e *env) accountsAll(cc string) {
	e.t.Helper()
	e.h.accounts[cc+"|4999"] = "Sammelkonto Test"
	if _, err := e.h.db.Exec(`INSERT INTO contract__account (company_code, contract_type, condition_type, account_number, account_name, is_default, is_active)
		SELECT t.company_code, t.code, k.code, '4999', 'Sammelkonto Test', true, true FROM contract__contract_type t
		JOIN contract__condition_type k ON k.company_code = t.company_code WHERE t.company_code = ?
		AND NOT EXISTS (SELECT 1 FROM contract__account a WHERE a.company_code = t.company_code AND a.contract_type = t.code AND a.condition_type = k.code)`, cc); err != nil {
		e.t.Fatal(err)
	}
}

// rentContract: Mietvertrag MV mit Müller ab 2026-01-01, Wohnung, Kaltmiete 850,00.
func (e *env) rentContract() string {
	e.t.Helper()
	c := e.create("Contract", map[string]any{"company_code": "1000", "contract_type": "MV", "designation": "Mietvertrag Müller",
		"partner_id": "BP1", "valid_from": "2026-01-01"})
	id := c["contract_id"].(string)
	e.create("ContractObject", map[string]any{"company_code": "1000", "contract_id": id, "object_type": "RentObject",
		"object_id": "LpzBrn1WG001", "is_main": true, "valid_from": "2026-01-01"})
	e.create("ContractCondition", map[string]any{"company_code": "1000", "contract_id": id, "condition_type": "KM",
		"calc_method": "FIXED", "amount": "850,00", "frequency": "MONTHLY", "payment_mode": "IN_ADVANCE", "valid_from": "2026-01-01"})
	return id
}

func (h *testHost) Read(_ context.Context, req sdk.Request, _ sdk.RowWriter) (sdk.ReadEnd, error) {
	return sdk.ReadEnd{}, fmt.Errorf("%w: %s.%s", sdk.ErrUnimplemented, req.Object, req.Action)
}
