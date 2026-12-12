package agent

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"maps"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"ariga.io/atlas/sql/schema"
	"ariga.io/atlas/sql/sqlite"
	_ "modernc.org/sqlite"

	"github.com/coremesh-labs/coremesh/pkg/sdk"
	"github.com/coremesh-labs/coremesh/pkg/sdk/module"
)

// testHost: Datenbank des Hosts (SQLite) und Rechte (ohne Eintrag: alles erlaubt).
type testHost struct {
	status string // Status des Vorgangs (leer = NEW)
	db     *sql.DB
	deny   map[string]bool // "Object.action" verboten

	mu      sync.Mutex
	calls   []sdk.Request
	planner []string         // Antworten des Planers (JSON), der Reihe nach
	local   []string         // Antworten des lokalen Modells (JSON), der Reihe nach
	sent    []map[string]any // Payloads an Ai.chat

	// extra: weitere Antworten eines Tests (vor den festen); modules: weitere Module der Registry
	extra   func(call string, p map[string]any) (any, bool, error)
	modules []any
}

func (h *testHost) Log(context.Context, sdk.LogLevel, string, map[string]string) error { return nil }

func (h *testHost) Query(ctx context.Context, _ string, q string, args ...any) (*sdk.QueryResult, error) {
	rows, err := h.db.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	cols, _ := rows.Columns()
	res := &sdk.QueryResult{Columns: cols}
	for rows.Next() {
		vals := make([]any, len(cols))
		ptrs := make([]any, len(cols))
		for i := range vals {
			ptrs[i] = &vals[i]
		}
		if err := rows.Scan(ptrs...); err != nil {
			return nil, err
		}
		for i, v := range vals {
			if b, ok := v.([]byte); ok {
				vals[i] = string(b)
			}
		}
		res.Rows = append(res.Rows, vals)
	}
	return res, rows.Err()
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

func (h *testHost) Handle(_ context.Context, req sdk.Request) (sdk.Response, error) {
	var p map[string]any
	_ = sdk.Decode(req.Payload, &p)
	h.mu.Lock()
	defer h.mu.Unlock()
	h.calls = append(h.calls, sdk.Request{Object: req.Object, Action: req.Action, Payload: p})
	if r, ok, err := h.fake(req.Object+"."+req.Action, p); ok {
		return r, err
	}
	switch req.Object + "." + req.Action {
	case "Account.Check":
		return sdk.Response{Payload: map[string]any{"allowed": !h.deny[fmt.Sprint(p["object"], ".", p["action"])]}}, nil
	case "Account.Granted":
		return sdk.Response{Payload: sdk.GrantSet{CompanyCodeGrant: sdk.CompanyCodeGrant{All: true}, Rules: []sdk.GrantRule{{CompanyCodes: []string{"*"}}}}}, nil
	}
	return sdk.Response{}, fmt.Errorf("%w: %s.%s", sdk.ErrUnimplemented, req.Object, req.Action)
}

func (h *testHost) Read(context.Context, sdk.Request, sdk.RowWriter) (sdk.ReadEnd, error) {
	return sdk.ReadEnd{}, sdk.ErrUnimplemented
}

type env struct {
	t   *testing.T
	m   *Module
	p   *module.Plugin
	h   *testHost
	db  *sql.DB
	ctx context.Context
}

func setup(t *testing.T, settings map[string]any) *env {
	t.Helper()
	ctx := context.Background()
	dir := t.TempDir()
	db, err := sql.Open("sqlite", "file:"+filepath.Join(dir, "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	db.SetMaxOpenConns(1)
	t.Cleanup(func() { db.Close() })
	h := &testHost{db: db, deny: map[string]bool{}}
	localRetry = []time.Duration{time.Millisecond}
	mod := New()
	p := module.NewPlugin(module.Info{Name: Name, Version: "test"}, mod)
	if err := p.Err(); err != nil {
		t.Fatal(err)
	}
	hctx := sdk.WithHost(ctx, h)
	s := map[string]any{"sync": true, "budget_month_eur": 20}
	maps.Copy(s, settings)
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
	for _, s := range init.Seed {
		for _, r := range s.Rows {
			cols := slices.Sorted(maps.Keys(r))
			args := make([]any, len(cols))
			for i, c := range cols {
				args[i] = r[c]
			}
			if _, err := db.Exec(`INSERT INTO `+s.Table+` (`+strings.Join(cols, ", ")+`) VALUES (`+strings.TrimSuffix(strings.Repeat("?, ", len(cols)), ", ")+`)`, args...); err != nil {
				t.Fatalf("Vorschlagswerte %s: %v", r["code"], err)
			}
		}
	}
	if err := p.Configure(hctx, sdk.Config{Host: h, Settings: map[string]any{"modules": map[string]any{Name: s}}}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { p.Shutdown(ctx) })
	return &env{t: t, m: mod, p: p, h: h, db: db, ctx: sdk.WithCall(hctx, sdk.CallContext{RequestID: "test", UserID: "tester"})}
}

func (e *env) call(object, action string, payload any) (map[string]any, error) {
	resp, err := e.p.Handle(e.ctx, sdk.Request{Object: object, Action: action, Payload: payload})
	if err != nil {
		return nil, err
	}
	var m map[string]any
	_ = sdk.Decode(resp.Payload, &m)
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

// find: Aufrufe an den Host (Payloads).
func (h *testHost) find(object, action string) []map[string]any {
	h.mu.Lock()
	defer h.mu.Unlock()
	var out []map[string]any
	for _, c := range h.calls {
		if c.Object == object && c.Action == action {
			out = append(out, c.Payload.(map[string]any))
		}
	}
	return out
}

// fake: Registry, Suche, Akten, lokales Modell und Planer.
func (h *testHost) fake(call string, p map[string]any) (sdk.Response, bool, error) {
	ok := func(v any) (sdk.Response, bool, error) { return sdk.Response{Payload: v}, true, nil }
	if h.extra != nil {
		if v, hit, err := h.extra(call, p); hit {
			return sdk.Response{Payload: v}, true, err
		}
	}
	switch call {
	case "Catalog.ListModules":
		return ok(map[string]any{"modules": append(slices.Clone(h.modules),
			map[string]any{"name": "dms", "title": "Dokumente", "description": "Ablage der Unterlagen", "available": true,
				"objects": []any{map[string]any{"object": "DmsDocument", "title": "Dokumente", "available": true},
					map[string]any{"object": "DmsFolder", "title": "Ablagen", "available": true, "menu": "settings"}}},
			map[string]any{"name": "process", "title": "Vorgänge", "available": true,
				"objects": []any{map[string]any{"object": "Process", "title": "Vorgänge", "available": true}}},
			map[string]any{"name": "iam", "title": "Benutzer", "available": true,
				"objects": []any{map[string]any{"object": "User", "title": "Benutzer", "available": true}}},
			map[string]any{"name": "ftss", "title": "Suche", "available": true,
				"objects": []any{map[string]any{"object": "FtssEntry", "title": "Suche", "available": true}}},
		)})
	case "FtssEntry.list":
		return ok(map[string]any{"items": []any{
			map[string]any{"_id": "11", "open_object": "DmsDocument", "entity_key": "D7", "title": "Schreiben SISKA Akonto", "doc_date": "2025-09-02", "excerpt": "Akonto-Periode ab Oktober"},
			map[string]any{"_id": "12", "open_object": "DmsDocument", "entity_key": "D8", "title": "Abrechnung 2024", "doc_date": "2025-03-01", "excerpt": "Abrechnung"},
		}})
	case "FtssEntry.get":
		return ok(map[string]any{"_id": p["id"], "open_object": "DmsDocument", "entity_key": "D7", "title": "Schreiben SISKA Akonto",
			"text": "SISKA teilt mit: die Akonto-Periode läuft ab 1. Oktober 2025 monatlich. IBAN steht unten."})
	case "DmsDocument.list":
		return ok(map[string]any{"items": []any{map[string]any{"_id": "D7", "_label": "Schreiben SISKA", "title": "Schreiben SISKA", "iban": "DE00 1234"}}})
	case "DmsDocument.get":
		return ok(map[string]any{"_id": "D7", "_label": "Schreiben SISKA", "title": "Schreiben SISKA", "iban": "DE00 1234", "doc_date": "2025-09-02"})
	case "Catalog.GetDefinition":
		if p["object"] == "Process" {
			return ok(map[string]any{"available": true, "ui_module": "process", "definition": map[string]any{"name": "Process", "title": "Vorgänge", "title_field": "subject", "fields": []any{
				map[string]any{"key": "status", "label": "Status", "type": "text", "editable": true,
					"lookup": map[string]any{"object": "ProcessStatus", "value_field": "code", "label_fields": []any{"name"}}},
				map[string]any{"key": "waiting_for", "label": "Wartet auf", "type": "text", "editable": true, "help": "Pflicht bei „wartet …“"},
				map[string]any{"key": "follow_up", "label": "Wiedervorlage", "type": "date", "editable": true},
				map[string]any{"key": "subject", "label": "Betreff", "type": "text", "editable": true},
				map[string]any{"key": "iban", "label": "IBAN", "type": "text", "editable": true},
			}}})
		}
		if p["object"] == "User" {
			return ok(map[string]any{"available": true, "ui_module": "iam", "definition": map[string]any{"name": "User", "title": "Benutzer"}})
		}
	case "ProcessStatus.list":
		return ok(map[string]any{"items": []any{
			map[string]any{"code": "NEW", "name": "neu"}, map[string]any{"code": "WAIT_PARTNER", "name": "wartet auf Rückmeldung"},
			map[string]any{"code": "WAIT_CRAFT", "name": "wartet auf Handwerker"}, map[string]any{"code": "NEW", "name": "neu"},
		}})
	case "Process.get":
		if p["id"] != "2000|AF-2026-0004" {
			return sdk.Response{}, true, fmt.Errorf("%w: Vorgang %v", sdk.ErrNotFound, p["id"])
		}
		return ok(map[string]any{"_id": "2000|AF-2026-0004", "subject": "Umstellung auf E-Rechnung", "status": firstOf(h.status, "NEW"), "follow_up": "2026-12-04", "iban": "DE99"})
	case "Process.update":
		d, _ := p["data"].(map[string]any)
		if strings.HasPrefix(fmt.Sprint(d["status"]), "WAIT") && fmt.Sprint(d["waiting_for"]) == "" {
			return sdk.Response{}, true, fmt.Errorf("%w: wartet ohne „wartet auf“", sdk.ErrInvalidArgument)
		}
		return ok(map[string]any{"_id": p["id"]})
	case "Llm.chat":
		if len(h.local) == 0 {
			return sdk.Response{}, true, fmt.Errorf("%w: keine Antwort mehr", sdk.ErrUnavailable)
		}
		a := h.local[0]
		h.local = h.local[1:]
		var v any
		_ = json.Unmarshal([]byte(a), &v)
		return ok(map[string]any{"text": a, "result": v, "model": "QWEN35_4B", "usage": map[string]any{"prompt_tokens": 50, "completion_tokens": 10}})
	case "Ai.chat":
		h.sent = append(h.sent, p)
		if len(h.planner) == 0 {
			return sdk.Response{}, true, fmt.Errorf("%w: Planer ohne Antwort", sdk.ErrUnavailable)
		}
		a := h.planner[0]
		h.planner = h.planner[1:]
		var v any
		_ = json.Unmarshal([]byte(a), &v)
		return ok(map[string]any{"text": a, "json": v, "provider": "ANTROPIC_01", "model": "claude-opus-5-5",
			"tokens_in": 1000, "tokens_out": 200, "cache_read": 3000, "cache_write": 0})
	}
	return sdk.Response{}, false, nil
}
