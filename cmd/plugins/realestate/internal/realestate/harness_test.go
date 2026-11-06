package realestate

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
	"github.com/coremesh-labs/coremesh/pkg/sdk/module"
)

// testHost: SQLite (Fremdschlüssel an) und Rechte als Attrappe: rules je
// "Object.action"; ohne Eintrag ist alles erlaubt.
type testHost struct {
	db    *sql.DB
	rules map[string][]sdk.GrantRule
	// Partnermodul (Attrappe): Name je Partner, Rollen je Partner.
	partners     map[string]string
	partnerRoles map[string][]partnerRoleSlice
	// Aufgezeichnet: SystemEvents und angelegte Darstellungsregeln (Object → data).
	events  []map[string]any
	display []string
	// tenant: Abonnent von realestate.partners ergänzt diesen Mieter (Vertrag V-1).
	tenant string
}

type partnerRoleSlice struct{ role, from, to string }

// roleTypes: Rollentypen des Partnermoduls (Attrappe).
var roleTypes = []any{
	map[string]any{"code": "OWNER", "description": "Eigentümer"},
	map[string]any{"code": "JANITOR", "description": "Hausmeister"},
	map[string]any{"code": "WEGADM", "description": "WEG-Verwalter"},
	map[string]any{"code": "SEADM", "description": "Verwalter Sondereigentum"},
	map[string]any{"code": "TENANT", "description": "Mieter"},
	map[string]any{"code": "EMERG_HEAT", "description": "Notdienst Heizung"},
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
	switch req.Object + "." + req.Action {
	case "SystemEvent.Push":
		var ev map[string]any
		_ = sdk.Decode(req.Payload, &ev)
		h.events = append(h.events, ev)
		return sdk.Response{Payload: map[string]any{"subscribers": 0}}, nil
	case "Hook.Call":
		if p["hook"] != partnersHook || h.tenant == "" {
			return sdk.Response{}, sdk.ErrUnimplemented
		}
		data, _ := p["data"].(map[string]any)
		var d PartnersHookData
		_ = sdk.Decode(data, &d)
		d.Partners = append(d.Partners, EffectivePartner{Role: "TENANT", RoleName: "Mieter", Partner: "T1", PartnerName: h.tenant, From: d.ObjectID, Contract: "V-1"})
		return sdk.Response{Payload: map[string]any{"data": d, "messages": []any{}}}, nil
	case "PartnerRoleType.list":
		return sdk.Response{Payload: map[string]any{"items": roleTypes}}, nil
	// seit 0.6.0: Mieter-App (property_test.go)
	case "CompanyCode.get":
		return sdk.Response{Payload: map[string]any{"description": "Verwaltung Faust", "partner_id": "ADM"}}, nil
	case "PartnerContact.list":
		q, _ := p["query"].(map[string]any)
		items := []any{}
		if tel, ok := testPhones[fmt.Sprint(q["bp_id"])]; ok {
			items = append(items, map[string]any{"comm_type_code": "PHONE_WORK", "value": tel, "is_default": true})
		}
		return sdk.Response{Payload: map[string]any{"items": items}}, nil
	case "PartnerCommType.get":
		return sdk.Response{Payload: map[string]any{"category_code": "PHONE"}}, nil
	case "Process.notices":
		var in struct {
			Objects []string `json:"objects"`
		}
		_ = sdk.Decode(req.Payload, &in)
		items := []any{}
		for _, o := range in.Objects {
			if o == "LpzBrn1" {
				items = append(items, map[string]any{"id": "AH-2026-0001", "titel": "Wasser abgestellt", "bis": "2026-11-12T12:00"})
			}
		}
		return sdk.Response{Payload: map[string]any{"items": items, "stand": "2026-11-05T10:00:00Z"}}, nil
	case "PartnerRole.list":
		q, _ := p["query"].(map[string]any)
		items := []any{}
		for _, s := range h.partnerRoles[fmt.Sprint(q["bp_id"])] {
			if s.role == fmt.Sprint(q["role_code"]) {
				items = append(items, map[string]any{"valid_from": s.from, "valid_to": s.to})
			}
		}
		return sdk.Response{Payload: map[string]any{"items": items}}, nil
	case "BusinessPartner.get":
		name, ok := h.partners[fmt.Sprint(p["id"])]
		if !ok {
			return sdk.Response{}, sdk.ErrNotFound
		}
		return sdk.Response{Payload: map[string]any{"id": p["id"], "name1": name}}, nil
	case "DisplayRule.list":
		items := []any{}
		for _, d := range h.display {
			if name, ok := strings.CutPrefix(d, "DisplayRule:"); ok {
				items = append(items, map[string]any{"name": name})
			}
		}
		return sdk.Response{Payload: map[string]any{"items": items}}, nil
	case "DisplayRule.create", "DisplayRuleCondition.create", "DisplayRuleField.create":
		data, _ := p["data"].(map[string]any)
		switch req.Object {
		case "DisplayRule":
			h.display = append(h.display, "DisplayRule:"+fmt.Sprint(data["name"]))
		case "DisplayRuleCondition":
			h.display = append(h.display, "cond:"+fmt.Sprint(data["field"])+"="+fmt.Sprint(data["field_values"]))
		default:
			h.display = append(h.display, fmt.Sprint(data["mode"])+":"+fmt.Sprint(data["field"]))
		}
		return sdk.Response{Payload: map[string]any{"id": fmt.Sprint(len(h.display))}}, nil
	case "Account.Check":
		attrs := sdk.Attrs{}
		if a, ok := p["attrs"].(map[string]string); ok {
			maps.Copy(attrs, a)
		}
		return sdk.Response{Payload: map[string]any{"allowed": h.grants(fmt.Sprint(p["object"]), fmt.Sprint(p["action"])).Allows(attrs)}}, nil
	case "Account.Granted":
		return sdk.Response{Payload: h.grants(fmt.Sprint(p["object"]), fmt.Sprint(p["action"]))}, nil
	}
	return sdk.Response{}, fmt.Errorf("%w: %s.%s", sdk.ErrUnimplemented, req.Object, req.Action)
}

// testPhones: Telefon je Geschäftspartner (Attrappe des Partnermoduls).
var testPhones = map[string]string{"P1": "0341 111", "N1": "0341 999", "ADM": "0341 000"}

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
	h := &testHost{db: db, rules: map[string][]sdk.GrantRule{}, partners: map[string]string{}, partnerRoles: map[string][]partnerRoleSlice{}}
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

// house: Wirtschaftseinheit LpzBrn mit Gebäude LpzBrn1 im Buchungskreis 1000.
func (e *env) house() {
	e.t.Helper()
	e.create("BusinessEntity", map[string]any{"company_code": "1000", "entity_id": "LpzBrn", "designation": "Leipzig Brunnenstraße",
		"entity_type": "WEG", "street": "Brunnenstraße 1", "zip": "04109", "city": "Leipzig"})
	e.create("Building", map[string]any{"company_code": "1000", "entity_id": "LpzBrn", "designation": "Vorderhaus", "building_type": "RES"})
}

func (h *testHost) Read(_ context.Context, req sdk.Request, _ sdk.RowWriter) (sdk.ReadEnd, error) {
	return sdk.ReadEnd{}, fmt.Errorf("%w: %s.%s", sdk.ErrUnimplemented, req.Object, req.Action)
}
