package inspection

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
	// Fremdobjekte (Attrappe): "<Object>|<id>" → Datensatz; Listen je Object
	objects map[string]map[string]any
	lists   map[string][]map[string]any
	// Aufrufe anderer Module (Attrappe)
	readings, processes, steps, rendered, stored []map[string]any
	dmsObjects                                   []any
	meters                                       []map[string]any
	points                                       []any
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
		return sdk.Response{Payload: map[string]any{"subscribers": 0}}, nil
	case "BusinessPartner.get", "RentObject.get", "Contract.get", "CompanyCode.get":
		o, ok := h.objects[req.Object+"|"+fmt.Sprint(p["id"])]
		if !ok {
			return sdk.Response{}, sdk.ErrNotFound
		}
		return sdk.Response{Payload: o}, nil
	case "ContractObject.list", "Room.list", "RoomComponent.list", "ComponentType.list":
		q, _ := p["query"].(map[string]any)
		var out []any
		for _, o := range h.lists[req.Object] {
			ok := true
			for k, v := range q {
				if k != "includeHistory" && fmt.Sprint(o[k]) != fmt.Sprint(v) {
					ok = false
				}
			}
			if ok {
				out = append(out, o)
			}
		}
		return sdk.Response{Payload: map[string]any{"items": out}}, nil
	case "TechObjectSetup.pointsFor":
		return sdk.Response{Payload: map[string]any{"items": h.points}}, nil
	case "TechObjectSetup.meterTypes":
		return sdk.Response{Payload: map[string]any{"items": []any{map[string]any{"type_id": "GT0001", "designation": "Wasserzähler", "medium": "KW", "medium_name": "Kaltwasser",
			"registers": []any{map[string]any{"register_code": "1", "designation": "Kaltwasser", "unit": "m³"}}}}}}, nil
	case "TechObjectSetup.takeMeter":
		h.meters = append(h.meters, p)
		point, eq := str(p["point_id"]), "ZA0001"
		if p["kind"] == "NEW" {
			point, eq = "MP0002", "ZA0002"
		}
		return sdk.Response{Payload: map[string]any{"point_id": point, "equipment_id": eq, "recorded": p["kind"] == "REPLACED" && str(p["swapped_on"]) == "", "message": eq + " übernommen"}}, nil
	case "MeterReading.create":
		d, _ := p["data"].(map[string]any)
		h.readings = append(h.readings, d)
		return sdk.Response{Payload: d}, nil
	case "Process.create":
		d, _ := p["data"].(map[string]any)
		h.processes = append(h.processes, d)
		return sdk.Response{Payload: map[string]any{"process_id": "SM-2026-0001"}}, nil
	case "ProcessStep.create":
		d, _ := p["data"].(map[string]any)
		h.steps = append(h.steps, d)
		return sdk.Response{Payload: d}, nil
	case "TemplateDefinition.list":
		return sdk.Response{Payload: map[string]any{"items": []any{map[string]any{"code": "PROTOCOL_SHEET", "language": "de", "name": "Protokoll", "target": "PDF"}}}}, nil
	case "Template.render":
		h.rendered = append(h.rendered, p)
		return sdk.Response{Payload: map[string]any{"job_number": "J1"}}, nil
	case "Template.get":
		return sdk.Response{Payload: map[string]any{"status": "DONE", "file_name": "Protokoll.pdf", "content_type": "application/pdf", "content": "JVBERg=="}}, nil
	case "DmsDocType.get":
		return sdk.Response{Payload: map[string]any{"code": p["id"], "category": "OBJECT"}}, nil
	case "DmsCategoryObject.list":
		return sdk.Response{Payload: map[string]any{"items": h.dmsObjects}}, nil
	case "DmsCategoryObject.create":
		d, _ := p["data"].(map[string]any)
		h.dmsObjects = append(h.dmsObjects, d)
		return sdk.Response{Payload: d}, nil
	case "DmsDocument.store":
		h.stored = append(h.stored, p)
		return sdk.Response{Payload: map[string]any{"id": "D1", "name": "1000-BP-0001"}}, nil
	case "Documents.list":
		return sdk.Response{Payload: map[string]any{"items": []any{}}}, nil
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
	h := &testHost{db: db, rules: map[string][]sdk.GrantRule{}, objects: map[string]map[string]any{}, lists: map[string][]map[string]any{}}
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

func (h *testHost) Read(_ context.Context, req sdk.Request, _ sdk.RowWriter) (sdk.ReadEnd, error) {
	return sdk.ReadEnd{}, fmt.Errorf("%w: %s.%s", sdk.ErrUnimplemented, req.Object, req.Action)
}
