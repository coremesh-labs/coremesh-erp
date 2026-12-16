package mail

import (
	"context"
	"database/sql"
	"encoding/base64"
	"errors"
	"fmt"
	"maps"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"ariga.io/atlas/sql/schema"
	"ariga.io/atlas/sql/sqlite"
	_ "modernc.org/sqlite"

	"github.com/coremesh-labs/coremesh/pkg/sdk"
	"github.com/coremesh-labs/coremesh/pkg/sdk/metamodel"
	"github.com/coremesh-labs/coremesh/pkg/sdk/module"
)

// testHost: SQLite, Rechte als Attrappe und die Dienste der anderen Module (Partner,
// DMS, Vorgänge, Verträge) als Attrappe mit Protokoll der Aufrufe.
type testHost struct {
	seenProcs []string // Process.seen
	db        *sql.DB
	rules     map[string][]sdk.GrantRule
	missing   map[string]bool // Objects ohne Modul (Private Edition)
	// Protokoll
	results                                  []map[string]any // MeterReading.mailResult
	stored, uploaded, refs, entries, created []map[string]any
	needAccount                              bool              // seit 0.7.0: DMS findet ohne Angabe keine Ablage
	notes                                    map[string]string // seit 0.7.0: DmsDocument.update (Notiz)
	processes                                []map[string]any  // für Process.list
	contacts, partners                       []map[string]any  // angelegte Kommunikation bzw. Partner
	docNo                                    int
	dmsDocs                                  []map[string]any // seit 0.19.0: abgelegte Dokumente (id, name, title, refs, partner_id, data)
	// Nachverfolgung: Ablage (Pfad → Inhalt) und wartende Ereignisse
	trackStore  map[string]string
	trackEvents []string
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
	if h.missing[req.Object] {
		return sdk.Response{}, fmt.Errorf("%w: %s", sdk.ErrUnimplemented, req.Object)
	}
	data, _ := p["data"].(map[string]any)
	switch req.Object + "." + req.Action {
	case "SystemEvent.Push":
		return sdk.Response{Payload: map[string]any{"subscribers": 0}}, nil
	case "PartnerCommType.list":
		return sdk.Response{Payload: map[string]any{"items": []any{
			map[string]any{"code": "EMAIL_WORK", "category_code": "EMAIL"}, map[string]any{"code": "PHONE", "category_code": "PHONE"}}}}, nil
	case "PartnerContact.list":
		q, _ := p["query"].(map[string]any)
		var items []any
		all := append([]map[string]any{{"bp_id": "BP-MARTHE", "comm_type_code": "EMAIL_WORK", "value": "Marthe@Example.org"},
			{"bp_id": "BP-WAGNER", "comm_type_code": "EMAIL_WORK", "value": "wagner@example.org"}}, h.contacts...)
		for _, c := range all {
			if (q["comm_type_code"] == nil || q["comm_type_code"] == c["comm_type_code"]) && (q["bp_id"] == nil || q["bp_id"] == c["bp_id"]) {
				items = append(items, c)
			}
		}
		return sdk.Response{Payload: map[string]any{"items": items}}, nil
	case "PartnerCommType.get":
		if p["id"] == "EMAIL_WORK" {
			return sdk.Response{Payload: map[string]any{"code": "EMAIL_WORK", "category_code": "EMAIL"}}, nil
		}
		return sdk.Response{}, sdk.ErrNotFound
	case "PartnerContact.create":
		h.contacts = append(h.contacts, data)
		return sdk.Response{Payload: data}, nil
	case "BusinessPartner.get":
		switch p["id"] {
		case "BP-MARTHE":
			return sdk.Response{Payload: map[string]any{"id": "BP-MARTHE", "type": "PERSON", "name1": "Schwerdtlein", "name2": "Marthe",
				"letter_salutation": "Sehr geehrte Frau Schwerdtlein"}}, nil
		}
		for _, bp := range h.partners {
			if bp["id"] == p["id"] {
				return sdk.Response{Payload: bp}, nil
			}
		}
		return sdk.Response{}, sdk.ErrNotFound
	case "BusinessPartner.create":
		rec := maps.Clone(data)
		rec["id"] = fmt.Sprintf("BP-%d", 100+len(h.partners))
		h.partners = append(h.partners, rec)
		return sdk.Response{Payload: rec}, nil
	case "PartnerAddress.list":
		q, _ := p["query"].(map[string]any)
		if q["bp_id"] == "BP-MARTHE" {
			return sdk.Response{Payload: map[string]any{"items": []any{map[string]any{"address_id": "A1", "address_role_code": "MAIN", "is_default": true}}}}, nil
		}
		return sdk.Response{Payload: map[string]any{"items": []any{}}}, nil
	case "PartnerAddressData.get":
		return sdk.Response{Payload: map[string]any{"street": "Am Brunnen", "house_no": "3", "zip_code": "04109", "city": "Leipzig", "country": "DE"}}, nil
	case "DmsDocument.update":
		if h.notes == nil {
			h.notes = map[string]string{}
		}
		h.notes[fmt.Sprint(p["id"])] = fmt.Sprint(data["note"])
		return sdk.Response{Payload: data}, nil
	case "PartnerRoleType.list":
		return sdk.Response{Payload: map[string]any{"items": []any{map[string]any{"code": "CREDITOR", "description": "Kreditor", "valid_to": "9999-12-31"},
			map[string]any{"code": "OLD", "description": "Beendet", "valid_to": "2020-12-31"}}}}, nil
	case "DmsDocument.storeAccount":
		if fa, _ := p["file_account"].(string); fa != "" {
			name := "Allgemeiner Schriftwechsel"
			if fa == "9.9.9" {
				name = ""
			}
			return sdk.Response{Payload: map[string]any{"account": fa, "name": name}}, nil
		}
		if h.needAccount {
			return sdk.Response{Payload: map[string]any{"account": "", "name": ""}}, nil
		}
		return sdk.Response{Payload: map[string]any{"account": "7.1.2", "name": "Schriftverkehr"}}, nil
	case "DmsDocument.store":
		if h.needAccount && fmt.Sprint(p["file_account"]) == "" {
			return sdk.Response{}, fmt.Errorf("%w: Ablage für Dokumentart LETTER nicht ermittelt", sdk.ErrInvalidArgument)
		}
		h.docNo++
		p["_doc_id"] = fmt.Sprintf("D%d", h.docNo)
		h.stored = append(h.stored, p)
		return sdk.Response{Payload: map[string]any{"id": fmt.Sprintf("D%d", h.docNo), "name": fmt.Sprintf("2000-SV-%04d", h.docNo)}}, nil
	case "DmsDocument.list":
		q, _ := p["query"].(map[string]any)
		var items []any
		for _, d := range h.dmsDocs {
			refs, _ := d["refs"].([]string)
			if (q["ref"] != nil && slices.Contains(refs, fmt.Sprint(q["ref"]))) || (q["partner_id"] != nil && d["partner_id"] == q["partner_id"]) {
				items = append(items, d)
			}
		}
		return sdk.Response{Payload: map[string]any{"items": items}}, nil
	case "DmsDocument.content":
		for _, d := range h.dmsDocs {
			if d["id"] == p["id"] {
				return sdk.Response{Payload: map[string]any{"content": base64.StdEncoding.EncodeToString([]byte(fmt.Sprint(d["data"]))), "content_type": "application/pdf",
					"file_name": d["name"]}}, nil
			}
		}
		return sdk.Response{}, sdk.ErrNotFound
	case "DmsDocument.get":
		for _, d := range h.dmsDocs {
			if d["id"] == p["id"] {
				return sdk.Response{Payload: d}, nil
			}
		}
		for _, st := range h.stored {
			if st["_doc_id"] == fmt.Sprint(p["id"]) {
				return sdk.Response{Payload: map[string]any{"id": p["id"], "file_account": st["file_account"]}}, nil
			}
		}
		return sdk.Response{}, sdk.ErrNotFound
	case "DmsInbox.upload":
		h.docNo++
		h.uploaded = append(h.uploaded, p)
		return sdk.Response{Payload: map[string]any{"id": fmt.Sprintf("D%d", h.docNo)}}, nil
	case "DmsDocumentRef.create":
		h.refs = append(h.refs, data)
		return sdk.Response{Payload: data}, nil
	case "MeterReading.mailResult":
		h.results = append(h.results, p)
		return sdk.Response{Payload: map[string]any{}}, nil
	case "Process.mailEntry":
		h.entries = append(h.entries, p)
		return sdk.Response{Payload: map[string]any{"entry_no": len(h.entries), "message": "Vorgang " + fmt.Sprint(p["object_id"]) + ": Mail im Verlauf"}}, nil
	case "Process.seen":
		h.seenProcs = append(h.seenProcs, fmt.Sprint(p["id"]))
		return sdk.Response{Payload: map[string]any{"message": "zur Kenntnis"}}, nil
	case "Process.create":
		h.created = append(h.created, data)
		id := fmt.Sprintf("TB-2026-%04d", len(h.created))
		rec := maps.Clone(data)
		rec["process_id"] = id
		h.processes = append(h.processes, rec)
		return sdk.Response{Payload: rec}, nil
	case "Process.get":
		for _, pr := range h.processes {
			if "2000|"+fmt.Sprint(pr["process_id"]) == fmt.Sprint(p["id"]) {
				return sdk.Response{Payload: pr}, nil
			}
		}
		return sdk.Response{}, sdk.ErrNotFound
	case "Process.list":
		q, _ := p["query"].(map[string]any)
		var items []any
		for _, pr := range h.processes {
			if q == nil || (pr["process_type"] == q["process_type"] && pr["contract_id"] == q["contract_id"]) {
				items = append(items, pr)
			}
		}
		return sdk.Response{Payload: map[string]any{"items": items}}, nil
	case "ExportTarget.trackPut":
		if p["code"] != "CFFAUST" {
			return sdk.Response{}, fmt.Errorf("%w: Ablage %v gibt es nicht", sdk.ErrInvalidArgument, p["code"])
		}
		if h.trackStore == nil {
			h.trackStore = map[string]string{}
		}
		h.trackStore[fmt.Sprint(p["path"])] = fmt.Sprint(p["content"])
		return sdk.Response{Payload: map[string]any{"public_url": "https://faust.example/"}}, nil
	case "ExportTarget.trackEvents":
		var items []any
		for _, e := range h.trackEvents {
			path, body, ok := strings.Cut(e, " ") // „Pfad Inhalt“
			if !ok {
				body = "{}"
			}
			items = append(items, map[string]any{"path": path, "body": body})
		}
		h.trackEvents = nil
		return sdk.Response{Payload: map[string]any{"items": items, "public_url": "https://faust.example/"}}, nil
	case "Contract.get":
		return sdk.Response{Payload: map[string]any{"contract_id": "MV-0003", "designation": "Wohnung 3 Schwerdtlein", "partner_id": "4712"}}, nil
	case "Contract.list", "TechObject.list", "MeterPoint.list", "Asset.list", "BusinessPartner.list", "DmsDocType.list":
		return sdk.Response{Payload: map[string]any{"items": []any{}}}, nil
	case "DmsDocType.get", "ProcessType.get", "ProcessEntryKind.get":
		return sdk.Response{Payload: map[string]any{"code": "x"}}, nil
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

func (h *testHost) Read(_ context.Context, req sdk.Request, _ sdk.RowWriter) (sdk.ReadEnd, error) {
	return sdk.ReadEnd{}, fmt.Errorf("%w: %s.%s", sdk.ErrUnimplemented, req.Object, req.Action)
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
	dir := t.TempDir()
	db, err := sql.Open("sqlite", "file:"+filepath.Join(dir, "t.db")+"?_pragma=foreign_keys(1)")
	if err != nil {
		t.Fatal(err)
	}
	db.SetMaxOpenConns(1)
	t.Cleanup(func() { db.Close() })
	h := &testHost{db: db, rules: map[string][]sdk.GrantRule{}, missing: map[string]bool{}}
	mod := New()
	p := module.NewPlugin(module.Info{Name: Name, Version: "test"}, mod)
	if err := p.Err(); err != nil {
		t.Fatal(err)
	}
	hctx := sdk.WithHost(ctx, h)
	off := false
	if err := p.Configure(hctx, sdk.Config{Host: h, Settings: map[string]any{"timer": false}}); err != nil {
		t.Fatal(err)
	}
	mod.cfg.KeyFile = filepath.Join(dir, "keys", "mail-master.key")
	mod.cfg.Timer = &off
	mod.Shutdown(ctx)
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
	return &env{t: t, m: mod, p: p, h: h, ctx: sdk.WithCall(hctx, sdk.CallContext{RequestID: "test", UserID: "faust"})}
}

func (e *env) call(object, action string, payload any) (map[string]any, error) {
	resp, err := e.p.Handle(e.ctx, sdk.Request{Object: object, Action: action, Payload: payload})
	if err != nil {
		return nil, err
	}
	m, _ := resp.Payload.(map[string]any)
	if m == nil {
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

func (e *env) count(q string, args ...any) int {
	e.t.Helper()
	var n int
	if err := e.h.db.QueryRow(q, args...).Scan(&n); err != nil {
		e.t.Fatal(err)
	}
	return n
}

func (e *env) str(q string, args ...any) string {
	e.t.Helper()
	var s sql.NullString
	if err := e.h.db.QueryRow(q, args...).Scan(&s); err != nil {
		e.t.Fatalf("%s: %v", q, err)
	}
	return s.String
}

func expect(t *testing.T, err error, target error, what string) {
	t.Helper()
	if !errors.Is(err, target) {
		t.Fatalf("%s: erwartet %v, bekommen %v", what, target, err)
	}
}

func metaReq(mode string, values map[string]string) metamodel.FormStateRequest {
	return metamodel.FormStateRequest{Mode: mode, Values: values}
}

// plan: Ablage vormerken und gleich ablegen (seit 0.6.0 zwei Schritte).
func (e *env) plan(action string, payload map[string]any) (map[string]any, error) {
	if _, err := e.call(messageObject, action, payload); err != nil {
		return nil, err
	}
	return e.call(messageObject, "file", map[string]any{"id": payload["id"]})
}

func (e *env) mustPlan(action string, payload map[string]any) map[string]any {
	e.t.Helper()
	m, err := e.plan(action, payload)
	if err != nil {
		e.t.Fatalf("%s + Ablegen: %v", action, err)
	}
	return m
}
