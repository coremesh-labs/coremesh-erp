package process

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
	rejectEvent string // Action, die der Event-Dispatcher ablehnt
	db          *sql.DB
	rules       map[string][]sdk.GrantRule
	// Partnermodul (Attrappe): Name je Partner.
	partners   map[string]string
	refs       map[string]bool // Object|Buchungskreis|Schlüssel anderer Module
	events     []map[string]any
	transfers  []map[string]any            // DmsDocument.transfer
	texts      []map[string]any            // Texts.list (alle Datensätze)
	renders    []map[string]any            // Template.render
	stored     []map[string]any            // DmsDocument.store
	addRefs    []map[string]any            // DmsDocument.addRef
	catObjects []map[string]any            // DmsCategoryObject.create
	records    map[string]map[string]any   // Object|Schlüssel → Datensatz (get mit Feldern)
	composed   []map[string]any            // MailOutgoing.compose
	dmsByRef   map[string][]map[string]any // DmsDocument.list: Bezug → Dokumente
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
		if h.rejectEvent != "" && ev["action"] == h.rejectEvent {
			return sdk.Response{}, sdk.ErrInvalidArgument
		}
		h.events = append(h.events, ev)
		return sdk.Response{Payload: map[string]any{"subscribers": 0}}, nil
	case "DmsDocument.list":
		q, _ := p["query"].(map[string]any)
		items := []any{}
		for _, d := range h.dmsByRef[fmt.Sprint(q["ref"])] {
			items = append(items, d)
		}
		return sdk.Response{Payload: map[string]any{"items": items}}, nil
	case "Contract.get", "RentObject.get", "BusinessEntity.get", "Building.get", "Asset.get":
		if r, ok := h.records[req.Object+"|"+fmt.Sprint(p["id"])]; ok {
			return sdk.Response{Payload: r}, nil
		}
		if !h.refs[req.Object+"|"+fmt.Sprint(p["id"])] {
			return sdk.Response{}, sdk.ErrNotFound
		}
		return sdk.Response{Payload: map[string]any{"id": p["id"]}}, nil
	case "Contract.buildingTenants": // seit 0.20.0
		if p["id"] == "1000|AUERB" {
			return sdk.Response{Payload: map[string]any{"items": []any{map[string]any{"rolle": "TENANT", "partner_id": "BP-FROSCH"},
				map[string]any{"rolle": "TENANT", "partner_id": "BP-BRANDER"}}}}, nil
		}
		return sdk.Response{Payload: map[string]any{"items": []any{}}}, nil
	case "MailOutgoing.replyFiled": // seit 0.27.0
		h.composed = append(h.composed, p)
		return sdk.Response{Payload: map[string]any{"id": "1000|OUT-2", "out_id": "OUT-2"}}, nil
	case "MailOutgoing.compose":
		h.composed = append(h.composed, p)
		return sdk.Response{Payload: map[string]any{"id": "1000|OUT-1", "out_id": "OUT-1", "status": "DRAFT"}}, nil
	case "BusinessPartner.get":
		name, ok := h.partners[fmt.Sprint(p["id"])]
		if !ok {
			return sdk.Response{}, sdk.ErrNotFound
		}
		return sdk.Response{Payload: map[string]any{"id": p["id"], "name1": name}}, nil
	case "DmsDocument.store":
		h.stored = append(h.stored, p)
		return sdk.Response{Payload: map[string]any{"id": fmt.Sprintf("DOC-%d", len(h.stored)), "name": "VG_" + fmt.Sprint(len(h.stored))}}, nil
	case "DmsDocument.content":
		for i, st := range h.stored {
			if fmt.Sprint(p["id"]) == fmt.Sprintf("DOC-%d", i+1) {
				return sdk.Response{Payload: map[string]any{"content": st["content"], "content_type": st["content_type"], "file_name": st["file_name"]}}, nil
			}
		}
		return sdk.Response{}, sdk.ErrNotFound
	case "DmsDocType.get":
		return sdk.Response{Payload: map[string]any{"code": p["id"], "category": "OTHER"}}, nil
	case "DmsCategoryObject.list":
		items := []any{}
		for _, c := range h.catObjects {
			items = append(items, c)
		}
		return sdk.Response{Payload: map[string]any{"items": items}}, nil
	case "DmsCategoryObject.create":
		h.catObjects = append(h.catObjects, p["data"].(map[string]any))
		return sdk.Response{Payload: p["data"]}, nil
	case "DmsDocument.addRef":
		h.addRefs = append(h.addRefs, p)
		return sdk.Response{Payload: map[string]any{"message": "Bezug hinzugefügt"}}, nil
	case "DmsDocument.transfer":
		h.transfers = append(h.transfers, p)
		return sdk.Response{Payload: map[string]any{"moved": []any{"HGA.pdf → 7.1.0"}, "message": "1 Dokumente übernommen"}}, nil
	case "CompanyCode.get":
		if fmt.Sprint(p["id"]) == "1000" {
			return sdk.Response{Payload: map[string]any{"code": "1000"}}, nil
		}
		return sdk.Response{}, fmt.Errorf("%w: Buchungskreis %v", sdk.ErrNotFound, p["id"])
	case "Texts.list":
		return sdk.Response{Payload: map[string]any{"items": h.texts, "categories": []any{
			map[string]any{"code": "NOTE", "name": "Anmerkung"}, map[string]any{"code": "RESULT", "name": "Ergebnis"}}}}, nil
	case "TemplateDefinition.list":
		return sdk.Response{Payload: map[string]any{"items": []any{map[string]any{"code": "PROCESS_SHEET", "language": "de", "name": "Vorgang", "target": "PDF"}}}}, nil
	case "Template.render":
		h.renders = append(h.renders, p)
		return sdk.Response{Payload: map[string]any{"job_number": "J-1"}}, nil
	case "Template.get":
		return sdk.Response{Payload: map[string]any{"status": "DONE", "file_name": "Vorgang.pdf", "content_type": "application/pdf", "content": "JVBERg=="}}, nil
	case "TextCategory.list":
		return sdk.Response{Payload: map[string]any{"items": []any{}}}, nil
	case "TextCategory.get", "TextAssignment.get":
		if !h.refs[req.Object+"|"+fmt.Sprint(p["id"])] {
			return sdk.Response{}, sdk.ErrNotFound
		}
		return sdk.Response{Payload: map[string]any{"id": p["id"]}}, nil
	case "TextCategory.create", "TextAssignment.create":
		d, _ := p["data"].(map[string]any)
		id := fmt.Sprint(d["code"])
		if req.Object == "TextAssignment" {
			id = fmt.Sprintf("%v|%v|%v", d["entity_type"], d["company_code"], d["category"])
		}
		h.refs[req.Object+"|"+id] = true
		return sdk.Response{Payload: d}, nil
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
	h := &testHost{db: db, rules: map[string][]sdk.GrantRule{}, partners: map[string]string{}, refs: map[string]bool{}}
	mod := New()
	p := module.NewPlugin(module.Info{Name: Name, Version: "test"}, mod)
	if err := p.Err(); err != nil {
		t.Fatal(err)
	}
	hctx := sdk.WithHost(ctx, h)
	settings := map[string]any{"modules": map[string]any{Name: map[string]any{"check_minutes": -1}}} // ohne Zeitgeber
	if err := p.Configure(hctx, sdk.Config{Host: h, Settings: settings}); err != nil {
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
	return &env{t: t, m: mod, p: p, h: h, ctx: sdk.WithCall(hctx, sdk.CallContext{RequestID: "test", UserID: "mephisto"})}
}

func (e *env) call(object, action string, payload any) (map[string]any, error) {
	resp, err := e.p.Handle(e.ctx, sdk.Request{Object: object, Action: action, Payload: payload})
	if err != nil {
		return nil, err
	}
	m, ok := resp.Payload.(map[string]any)
	if !ok && resp.Payload != nil { // Struktur (z. B. metamodel.Content) wie über die Leitung
		_ = sdk.Decode(resp.Payload, &m)
	}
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
