package export

import (
	"context"
	"database/sql"
	"encoding/base64"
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
	"github.com/coremesh-labs/coremesh/pkg/sdk/metamodel"
	"github.com/coremesh-labs/coremesh/pkg/sdk/module"
)

// testHost: SQLite (Fremdschlüssel an), Rechte als Attrappe (rules je
// "Object.action"; ohne Eintrag ist alles erlaubt) und ein DMS als Attrappe.
type testHost struct {
	db       *sql.DB
	openTx   int // laufende Transaktionen (outsideTx)
	rules    map[string][]sdk.GrantRule
	partners map[string]string
	docs     []map[string]any           // DmsDocument (abgelegt)
	content  map[string][]byte          // Inhalt je Dokument
	refs     map[string]map[string]bool // Dokument → "Object|Schlüssel"
	hidden   map[string]bool            // Dokumente ohne Leserecht
	// seit 0.3.0: Vorgänge (Ereignisjournal, Abschluss, Druck ins DMS) und Eingangsrechnungen
	events    []map[string]any
	processes map[string]map[string]any
	tenants   []map[string]any // seit 0.8.0: Contract.tenantKeys (Schlüssel je Fachobjekt)
	buildings []map[string]any // seit 0.13.0: Contract.tenantBuildings
	notices   []string         // seit 0.13.0: Process.exportNotices (Titel der Aushänge)
	noticeDoc []string         // seit 0.13.0: Process.noticeDocuments (Dokumente der Aushänge)
	rent      string           // Kaltmiete im Abbild mieter.json
	invoices  []map[string]any
	sheets    int
	exports   int
	appNotes  []map[string]any // seit 0.10.0: Process.appNote (Rückkanal)
	status    map[string]any   // seit 0.22.0: ProcessReport.appStatus (nil = antwortet nicht)
	statusIn  map[string]any
	reports   []map[string]any // seit 0.19.0: ProcessReport.appReport (Modul „Melden“)
	appDown   map[string]bool  // seit 0.11.0: Vorgänge, deren Verarbeitung scheitert (Fehler, kein Abweisen)
	self      *module.Plugin   // seit 0.14.0: Aufrufe an das eigene Modul
	payments  map[string][]any // seit 0.15.0: BankTransaction.documentPayments je Bezug
	// seit 0.16.0: Einladung – Anschrift und Mail der Partner, Vorlage, DMS, Postausgang
	emails   map[string]string
	renders  []map[string]any
	stored   []map[string]any
	mails    []map[string]any
	noMail   bool
	noRender bool
}

func (h *testHost) Log(context.Context, sdk.LogLevel, string, map[string]string) error { return nil }

// outsideTx: wie im Host (eine Verbindung je Transaktion) – ein Zugriff ohne den ctx der
// laufenden Transaktion wartet dort auf sie und bricht mit SQLITE_BUSY ab.
func (h *testHost) outsideTx(ctx context.Context, database, q string) error {
	if h.openTx > 0 && !sdk.InTransaction(ctx, database) {
		return fmt.Errorf("Zugriff außerhalb der laufenden Transaktion: %s", q)
	}
	return nil
}

func (h *testHost) Query(ctx context.Context, database string, q string, args ...any) (*sdk.QueryResult, error) {
	if err := h.outsideTx(ctx, database, q); err != nil {
		return nil, err
	}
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

func (h *testHost) Exec(ctx context.Context, database string, q string, args ...any) (sdk.ExecResult, error) {
	if err := h.outsideTx(ctx, database, q); err != nil {
		return sdk.ExecResult{}, err
	}
	res, err := h.db.ExecContext(ctx, q, args...)
	if err != nil {
		return sdk.ExecResult{}, err
	}
	n, _ := res.RowsAffected()
	return sdk.ExecResult{RowsAffected: n}, nil
}

func (h *testHost) BeginTx(context.Context, string, sql.TxOptions) (string, error) {
	h.openTx++
	return "tx", nil
}
func (h *testHost) CommitTx(context.Context, string) error   { h.openTx--; return nil }
func (h *testHost) RollbackTx(context.Context, string) error { h.openTx--; return nil }

func (h *testHost) grants(object, action string) sdk.GrantSet {
	if rules, ok := h.rules[object+"."+action]; ok {
		return sdk.GrantSet{Rules: rules}
	}
	return sdk.GrantSet{CompanyCodeGrant: sdk.CompanyCodeGrant{All: true}, Rules: []sdk.GrantRule{{CompanyCodes: []string{"*"}}}}
}

func (h *testHost) Handle(ctx context.Context, req sdk.Request) (sdk.Response, error) {
	p, _ := req.Payload.(map[string]any)
	if p == nil {
		_ = sdk.Decode(req.Payload, &p)
	}
	switch req.Object + "." + req.Action {
	case "DmsDocument.list":
		q, _ := p["query"].(map[string]any)
		var out []any
		for _, d := range h.docs {
			if h.hidden[fmt.Sprint(d["id"])] || !docMatches(d, q, h.refs[fmt.Sprint(d["id"])]) {
				continue
			}
			out = append(out, maps.Clone(d))
		}
		return sdk.Response{Payload: map[string]any{"items": out}}, nil
	case "DmsDocument.get", "DmsDocument.content":
		for _, d := range h.docs {
			if d["id"] == p["id"] && !h.hidden[fmt.Sprint(d["id"])] {
				if req.Action == "get" {
					return sdk.Response{Payload: maps.Clone(d)}, nil
				}
				return sdk.Response{Payload: metamodel.Content{Content: base64.StdEncoding.EncodeToString(h.content[fmt.Sprint(d["id"])]),
					ContentType: "application/pdf", FileName: fmt.Sprint(d["file_name"])}}, nil
			}
		}
		return sdk.Response{}, fmt.Errorf("%w: Dokument %v", sdk.ErrNotFound, p["id"])
	case "ProcessEvent.list":
		q, _ := p["query"].(map[string]any)
		since := toInt(q["since"])
		var out []any
		for _, ev := range h.events {
			if toInt(ev["seq"]) > since {
				out = append(out, maps.Clone(ev))
			}
		}
		return sdk.Response{Payload: map[string]any{"items": out}}, nil
	case "Process.get":
		if pr, ok := h.processes[fmt.Sprint(p["id"])]; ok {
			return sdk.Response{Payload: maps.Clone(pr)}, nil
		}
		return sdk.Response{}, sdk.ErrNotFound
	case "Process.exportData":
		// Objektdaten wie process: Stand = changed_at, Dokumente mit Verweis
		h.exports++
		key := fmt.Sprint(p["id"])
		_, pid, _ := strings.Cut(key, "|")
		pr, ok := h.processes[key]
		if !ok {
			return sdk.Response{}, sdk.ErrNotFound
		}
		stand := fmt.Sprint(pr["changed_at"])
		if pr["changed_at"] == nil {
			stand = "2026-11-06T09:00:00Z"
		}
		var docs []any
		ds, _ := p["dokumente"].([]any)
		for _, d := range ds {
			d := d.(map[string]any)
			docs = append(docs, map[string]any{"ref": d["ref"], "titel": d["titel"]})
		}
		um, _ := p["umfang"].(map[string]any)
		v := map[string]any{"nummer": pid, "betreff": pr["subject"]}
		if more, ok := pr["vorgang"].(map[string]any); ok { // ausführliches Abbild (Prüfablage)
			maps.Copy(v, more)
		}
		if len(docs) > 0 {
			v["dokumente"] = docs
		}
		data := map[string]any{"schema": "process/1", "stand": stand, "umfang": map[string]any{"code": um["code"]}, "vorgang": v}
		return sdk.Response{Payload: map[string]any{"content_type": "application/vnd.coremesh.process+json;v=1", "name": "vorgang.json", "titel": "Vorgang " + pid,
			"datum": stand[:10], "stand": stand, "partner": pr["partner_id"], "art": map[string]any{"code": "VORGANG", "name": "Vorgang"}, "data": data}}, nil
	case "Contract.tenantKeys":
		items := []any{}
		for _, t := range h.tenants {
			items = append(items, t)
		}
		return sdk.Response{Payload: map[string]any{"items": items}}, nil
	case "Contract.tenantBuildings":
		items := []any{}
		for _, b := range h.buildings {
			items = append(items, b)
		}
		return sdk.Response{Payload: map[string]any{"items": items}}, nil
	case "Contract.buildingTenants":
		return sdk.Response{Payload: map[string]any{"items": []any{map[string]any{"rolle": "TENANT", "partner_id": "4712"}}}}, nil
	case "Process.noticeDocuments":
		var out []any
		for _, d := range h.docs {
			for _, id := range h.noticeDoc {
				if d["id"] == id {
					out = append(out, maps.Clone(d))
				}
			}
		}
		return sdk.Response{Payload: map[string]any{"items": out}}, nil
	case "Process.exportNotices":
		var docs []any
		for _, d := range p["dokumente"].([]any) {
			dm := d.(map[string]any)
			docs = append(docs, map[string]any{"ref": dm["ref"], "titel": dm["titel"]})
		}
		var ns, msgs []any
		for _, t := range h.notices {
			ns = append(ns, map[string]any{"id": "AH-" + t, "titel": t, "dokumente": docs})
			msgs = append(msgs, map[string]any{"id": "AH-" + t, "titel": "Neuer Aushang: " + t, "text": "Auerbachs Keller"})
		}
		data := map[string]any{"schema": "notices/1", "stand": "2026-11-06T00:00:00Z", "aushaenge": ns}
		return sdk.Response{Payload: map[string]any{"content_type": "application/vnd.coremesh.notices+json;v=1", "name": "aushang.json",
			"titel": "Aushänge", "datum": "2026-11-06", "stand": "2026-11-06T00:00:00Z", "data": data, "meldungen": msgs}}, nil
	case "Contract.exportTenant":
		h.exports++
		_, id, _ := strings.Cut(fmt.Sprint(p["id"]), "|")
		data := map[string]any{"schema": "tenant/1", "stand": "2026-07-01T00:00:00Z", "vertrag": map[string]any{"nummer": id},
			"konditionen": map[string]any{"positionen": []any{map[string]any{"art": map[string]any{"code": "KM"}, "betrag": h.rent}}}}
		return sdk.Response{Payload: map[string]any{"content_type": "application/vnd.coremesh.tenant+json;v=1", "name": "mieter.json",
			"titel": "Mietverhältnis " + id, "datum": "2026-07-01", "stand": "2026-07-01T00:00:00Z", "partner": "4712", "data": data}}, nil
	case "Contract.participants":
		return sdk.Response{Payload: map[string]any{"items": []any{map[string]any{"rolle": "TENANT", "partner_id": "4712"}}, "partner_id": "4712"}}, nil
	case "Process.participants":
		pr, ok := h.processes[fmt.Sprint(p["id"])]
		if !ok {
			return sdk.Response{}, sdk.ErrNotFound
		}
		items, _ := pr["participants"].([]any)
		if items == nil {
			items = []any{}
		}
		return sdk.Response{Payload: map[string]any{"items": items, "partner_id": pr["partner_id"]}}, nil
	case "ProcessReport.appStatus":
		h.statusIn = maps.Clone(p)
		if h.status == nil {
			return sdk.Response{}, sdk.ErrUnavailable
		}
		return sdk.Response{Payload: h.status}, nil
	case "ProcessReport.appReport":
		h.reports = append(h.reports, maps.Clone(p))
		return sdk.Response{Payload: map[string]any{"message": "Meldung: Eintrag"}}, nil
	case "Process.appNote":
		if fmt.Sprint(p["object_id"]) == "SM-2026-0099" {
			return sdk.Response{}, fmt.Errorf("%w: Vorgang SM-2026-0099 gibt es nicht", sdk.ErrInvalidArgument)
		}
		if h.appDown[fmt.Sprint(p["object_id"])] {
			return sdk.Response{}, fmt.Errorf("Vorgang %v gerade gesperrt", p["object_id"])
		}
		h.appNotes = append(h.appNotes, maps.Clone(p))
		return sdk.Response{Payload: map[string]any{"message": "Anmerkung im Verlauf"}}, nil
	case "Process.storeSheet":
		// Vorgang als PDF ins DMS (wie process: gleiche Datei, neues Dokument)
		h.sheets++
		key := fmt.Sprint(p["id"])
		_, pid, _ := strings.Cut(key, "|")
		id := fmt.Sprintf("S%d", h.sheets)
		h.docs = append(h.docs, map[string]any{"id": id, "company_code": "1000", "status": "FILED", "doc_type": "REPORT", "doc_date": "2026-11-06",
			"title": "Vorgang " + pid, "file_name": "Vorgang_" + pid + ".pdf", "name": "VG_" + id, "size": float64(10), "sha256": "",
			"filed_at": fmt.Sprintf("2026-11-06T12:%02d:00Z", h.sheets)})
		h.content[id] = []byte("%PDF-1.4 " + id)
		h.refs[id] = map[string]bool{"Process|" + key: true}
		return sdk.Response{Payload: map[string]any{"id": id}}, nil
	case "SupplierInvoice.list":
		q, _ := p["query"].(map[string]any)
		var out []any
		for _, inv := range h.invoices {
			if fmt.Sprint(inv["status"]) == fmt.Sprint(q["status"]) {
				out = append(out, maps.Clone(inv))
			}
		}
		return sdk.Response{Payload: map[string]any{"items": out}}, nil
	case "DmsDocType.get":
		names := map[string]string{"INVOICE": "Rechnung", "BANK": "Kontoauszug", "CONTRACT": "Vertrag", "NOTICE": "Bescheid / Festsetzung"}
		if n, ok := names[fmt.Sprint(p["id"])]; ok {
			return sdk.Response{Payload: map[string]any{"code": p["id"], "name": n}}, nil
		}
		return sdk.Response{}, sdk.ErrNotFound
	case "DmsDocCategory.get":
		return sdk.Response{}, sdk.ErrNotFound
	case "BusinessPartner.get":
		name, ok := h.partners[fmt.Sprint(p["id"])]
		if !ok {
			return sdk.Response{}, sdk.ErrNotFound
		}
		return sdk.Response{Payload: map[string]any{"id": p["id"], "name1": name}}, nil
	case "PartnerAddress.list":
		if _, ok := h.partners[fmt.Sprint(p["query"].(map[string]any)["bp_id"])]; ok {
			return sdk.Response{Payload: map[string]any{"items": []any{map[string]any{"address_id": "A-" + fmt.Sprint(p["query"].(map[string]any)["bp_id"]), "address_role_code": "MAIN"}}}}, nil
		}
		return sdk.Response{Payload: map[string]any{"items": []any{}}}, nil
	case "PartnerAddressData.get":
		return sdk.Response{Payload: map[string]any{"street": "Auerbachs Hof", "house_no": "1", "zip_code": "04109", "city": "Leipzig"}}, nil
	case "PartnerContact.list":
		var items []any
		if e := h.emails[fmt.Sprint(p["query"].(map[string]any)["bp_id"])]; e != "" {
			items = append(items, map[string]any{"comm_type_code": "EMAIL", "value": e})
		}
		return sdk.Response{Payload: map[string]any{"items": items}}, nil
	case "PartnerCommType.get":
		return sdk.Response{Payload: map[string]any{"category_code": p["id"]}}, nil
	case "TemplateDefinition.list":
		return sdk.Response{Payload: map[string]any{"items": []any{map[string]any{"code": "APP_INVITATION", "language": "de", "name": "Einladung", "target": "PDF"}}}}, nil
	case "Template.render":
		if h.noRender {
			return sdk.Response{}, fmt.Errorf("%w: Vorlage kaputt", sdk.ErrInvalidArgument)
		}
		h.renders = append(h.renders, p)
		return sdk.Response{Payload: map[string]any{"job_number": fmt.Sprintf("1000-2026-%06d", len(h.renders))}}, nil
	case "Template.get":
		return sdk.Response{Payload: map[string]any{"status": "DONE", "content_type": "application/pdf", "file_name": "Einladung.pdf",
			"content": base64.StdEncoding.EncodeToString([]byte("%PDF-1.7 " + fmt.Sprint(p["job_number"])))}}, nil
	case "DmsDocument.store":
		h.stored = append(h.stored, p)
		return sdk.Response{Payload: map[string]any{"id": fmt.Sprintf("D%d", len(h.stored)), "name": "7.1.2:Einladung"}}, nil
	case "MailOutgoing.compose":
		if h.noMail {
			return sdk.Response{}, fmt.Errorf("%w: MailOutgoing.compose", sdk.ErrUnimplemented)
		}
		h.mails = append(h.mails, p)
		st := "SENT"
		if send, _ := p["send"].(bool); !send {
			st = "DRAFT"
		}
		return sdk.Response{Payload: map[string]any{"out_id": fmt.Sprintf("PA-2026-%04d", len(h.mails)), "status": st, "message": "Entwurf im Postausgang"}}, nil
	case "CompanyCode.get":
		if fmt.Sprint(p["id"]) == "1000" {
			return sdk.Response{Payload: map[string]any{"code": "1000"}}, nil
		}
		return sdk.Response{}, fmt.Errorf("%w: Buchungskreis %v", sdk.ErrNotFound, p["id"])
	case "Account.Check":
		attrs := sdk.Attrs{}
		if a, ok := p["attrs"].(map[string]string); ok {
			maps.Copy(attrs, a)
		}
		return sdk.Response{Payload: map[string]any{"allowed": h.grants(fmt.Sprint(p["object"]), fmt.Sprint(p["action"])).Allows(attrs)}}, nil
	case "DmsDocumentRef.list":
		var items []any
		for id, rs := range h.refs {
			for r := range rs {
				obj, key, _ := strings.Cut(r, "|")
				items = append(items, map[string]any{"document_id": id, "object": obj, "object_key": key, "is_active": true})
			}
		}
		return sdk.Response{Payload: map[string]any{"items": items}}, nil
	case "BankTransaction.documentPayments":
		out := map[string]any{}
		for _, d := range p["dokumente"].([]any) {
			dm := d.(map[string]any)
			for _, r := range dm["refs"].([]string) {
				if l := h.payments[r]; l != nil {
					out[dm["id"].(string)] = l
				}
			}
		}
		return sdk.Response{Payload: map[string]any{"items": out}}, nil
	case "Account.Granted":
		return sdk.Response{Payload: h.grants(fmt.Sprint(p["object"]), fmt.Sprint(p["action"]))}, nil
	}
	if h.self != nil && strings.HasPrefix(req.Object, "Export") { // eigene Objekte (z. B. ExportDevice.pushSubscribe aus dem Rückkanal)
		return h.self.Handle(ctx, req)
	}
	return sdk.Response{}, fmt.Errorf("%w: %s.%s", sdk.ErrUnimplemented, req.Object, req.Action)
}

// docMatches: Filter von DmsDocument.list (wie dms: Gleichheit, ref, date_from/to).
func docMatches(d, q map[string]any, refs map[string]bool) bool {
	for k, v := range q {
		s := fmt.Sprint(v)
		switch k {
		case "ref":
			if !refs[s] {
				return false
			}
		case "date_from":
			if fmt.Sprint(d["doc_date"]) < s {
				return false
			}
		case "date_to":
			if fmt.Sprint(d["doc_date"]) > s {
				return false
			}
		case "filed_since":
			if fmt.Sprint(d["filed_at"]) < s {
				return false
			}
		case "changed_since":
			at := fmt.Sprint(d["filed_at"])
			if r, ok := d["removed_at"]; ok && r != nil {
				at = fmt.Sprint(r)
			}
			if at < s {
				return false
			}
		default:
			if fmt.Sprint(d[k]) != s {
				return false
			}
		}
	}
	return true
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
	h := &testHost{db: db, rules: map[string][]sdk.GrantRule{}, partners: map[string]string{}, emails: map[string]string{}, content: map[string][]byte{},
		refs: map[string]map[string]bool{}, hidden: map[string]bool{}, processes: map[string]map[string]any{}}
	mod := New()
	p := module.NewPlugin(module.Info{Name: Name, Version: "test"}, mod)
	if err := p.Err(); err != nil {
		t.Fatal(err)
	}
	h.self = p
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
	return &env{t: t, m: mod, p: p, h: h, ctx: sdk.WithCall(hctx, sdk.CallContext{RequestID: "test", UserID: "wagner"})}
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
