package ftss

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"hash/fnv"
	"maps"
	"math"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"unicode"
	"unicode/utf8"

	"ariga.io/atlas/sql/schema"
	"ariga.io/atlas/sql/sqlite"
	_ "modernc.org/sqlite"

	"github.com/coremesh-labs/coremesh/pkg/sdk"
	"github.com/coremesh-labs/coremesh/pkg/sdk/crud"
	"github.com/coremesh-labs/coremesh/pkg/sdk/module"
)

// testHost: Datenbank des Hosts (SQLite), ein Quell-Object „Doc“ mit erkanntem Text
// „DocText“ als Attrappe und Rechte je "Object.action" (ohne Eintrag: alles).
type testHost struct {
	db     *sql.DB
	docs   map[string]map[string]any
	texts  map[string]string
	rules  map[string][]sdk.GrantRule
	reads  int  // Aufrufe von Doc.get
	noLlm  bool // Modul Sprachmodell fehlt
	embeds int  // Aufrufe von Llm.embed
	maxLen int  // Llm.embed lehnt längere Texte ab (zu viele Tokens); 0 = keine Grenze
	chats  int  // Aufrufe von Llm.chat
}

// fakeVector: Vektor aus den Wörtern (je Wort eine Stelle; gleichbedeutende Wörter
// gleiche Stelle) – spielt das Sprachmodell.
func fakeVector(t string) []float64 {
	syn := map[string]string{"hausgeldabrechnung": "abrechnung", "jahresabrechnung": "abrechnung", "wohngeldabrechnung": "abrechnung"}
	v := make([]float64, 32)
	for _, w := range strings.FieldsFunc(crud.FoldText(t), func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsDigit(r) }) {
		if s, ok := syn[w]; ok {
			w = s
		}
		h := fnv.New32a()
		h.Write([]byte(w))
		v[h.Sum32()%32]++
	}
	return v
}

func (h *testHost) Log(context.Context, sdk.LogLevel, string, map[string]string) error { return nil }

func (h *testHost) Query(ctx context.Context, _ string, q string, args ...any) (*sdk.QueryResult, error) {
	return indexDB{ix: func() *index { return &index{db: h.db} }}.Query(ctx, q, args...)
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
		g := sdk.GrantSet{Rules: rules}
		for _, r := range rules {
			g.CompanyCodes = append(g.CompanyCodes, r.CompanyCodes...)
		}
		return g
	}
	return sdk.GrantSet{CompanyCodeGrant: sdk.CompanyCodeGrant{All: true}, Rules: []sdk.GrantRule{{CompanyCodes: []string{"*"}}}}
}

func (h *testHost) Handle(_ context.Context, req sdk.Request) (sdk.Response, error) {
	p, _ := req.Payload.(map[string]any)
	if p == nil {
		_ = sdk.Decode(req.Payload, &p)
	}
	id := fmt.Sprint(p["id"])
	switch req.Object + "." + req.Action {
	case "Doc.get":
		h.reads++
		d, ok := h.docs[id]
		if !ok {
			return sdk.Response{}, fmt.Errorf("%w: Doc %s", sdk.ErrNotFound, id)
		}
		out := maps.Clone(d)
		out["_labels"] = map[string]any{"partner": "Hexenküche, Valentin"}
		return sdk.Response{Payload: out}, nil
	case "Llm.chat":
		if h.noLlm {
			return sdk.Response{}, fmt.Errorf("%w: Llm.chat", sdk.ErrUnimplemented)
		}
		h.chats++
		return sdk.Response{Payload: map[string]any{"model": "FAKE", "text": "{}",
			"result": map[string]any{"begriffe": []any{"Gretchen", "Miteinander"}, "synonyme": []any{"gemeinsam"}}}}, nil
	case "Llm.embed":
		if h.noLlm {
			return sdk.Response{}, fmt.Errorf("%w: Llm.embed", sdk.ErrUnimplemented)
		}
		h.embeds++
		var vs [][]float32
		for _, t := range p["texts"].([]string) {
			if h.maxLen > 0 && utf8.RuneCountInString(t) > h.maxLen {
				return sdk.Response{}, fmt.Errorf("%w: request exceeds the available context size", sdk.ErrInvalidArgument)
			}
			f := fakeVector(t)
			var n float64
			for _, x := range f {
				n += x * x
			}
			v := make([]float32, len(f))
			for i, x := range f {
				if n > 0 {
					v[i] = float32(x / math.Sqrt(n))
				}
			}
			vs = append(vs, v)
		}
		return sdk.Response{Payload: map[string]any{"model": "FAKE", "vectors": vs}}, nil
	case "DocText.get":
		t, ok := h.texts[id]
		if !ok {
			return sdk.Response{}, sdk.ErrNotFound
		}
		return sdk.Response{Payload: map[string]any{"document_id": id, "text": t}}, nil
	case "Account.Check":
		attrs := sdk.Attrs{}
		if a, ok := p["attrs"].(map[string]string); ok {
			maps.Copy(attrs, a)
		}
		return sdk.Response{Payload: map[string]any{"allowed": h.grants(fmt.Sprint(p["object"]), fmt.Sprint(p["action"])).Allows(attrs)}}, nil
	case "Account.Granted":
		return sdk.Response{Payload: h.grants(fmt.Sprint(p["object"]), fmt.Sprint(p["action"]))}, nil
	}
	if req.Object == "SystemEvent" {
		return sdk.Response{Payload: map[string]any{}}, nil
	}
	return sdk.Response{}, fmt.Errorf("%w: %s.%s", sdk.ErrUnimplemented, req.Object, req.Action)
}

var docCols = []string{"id", "company_code", "title", "body", "partner", "doc_date"}

func (h *testHost) Read(_ context.Context, req sdk.Request, w sdk.RowWriter) (sdk.ReadEnd, error) {
	if req.Object+"."+req.Action != "Doc.list" {
		return sdk.ReadEnd{}, sdk.ErrUnimplemented
	}
	if err := w.Header(sdk.ReadHeader{Columns: docCols, Metadata: map[string]string{"object": "Doc", "keys": "id"}}); err != nil {
		return sdk.ReadEnd{}, err
	}
	var rows [][]any
	for _, k := range slices.Sorted(maps.Keys(h.docs)) {
		var row []any
		for _, c := range docCols {
			row = append(row, h.docs[k][c])
		}
		rows = append(rows, row)
	}
	return sdk.ReadEnd{Rows: int64(len(rows))}, w.Rows(rows)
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
	db, err := sql.Open("sqlite", "file:"+filepath.Join(dir, "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	db.SetMaxOpenConns(1)
	t.Cleanup(func() { db.Close() })
	h := &testHost{db: db, docs: map[string]map[string]any{}, texts: map[string]string{}, rules: map[string][]sdk.GrantRule{}}
	mod := New()
	p := module.NewPlugin(module.Info{Name: Name, Version: "test"}, mod)
	if err := p.Err(); err != nil {
		t.Fatal(err)
	}
	hctx := sdk.WithHost(ctx, h)
	cfg := sdk.Config{Host: h, Settings: map[string]any{"modules": map[string]any{Name: map[string]any{
		"sync": true, "index_file": filepath.Join(dir, "ftss", "index.db")}}}}
	if err := p.Configure(hctx, cfg); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { p.Shutdown(ctx) })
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
	// Vorschlagswerte wie der Host (hier nur prüfen, dass sie zur Tabelle passen) und eine Testquelle.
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
	db.Exec(`UPDATE ftss__source SET is_active = 0`)
	if _, err := db.Exec(`INSERT INTO ftss__source (code, name, object, title_fields, text_fields, extra_reads, date_field, company_field, sync_minutes, sort_order, is_active)
		VALUES ('DOC', 'Dokument', 'Doc', 'title', 'body, partner', 'DocText.get', 'doc_date', 'company_code', 60, 1, 1)`); err != nil {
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

// search: Titel der Treffer in Rangfolge (mit Auszug und Link des ersten).
func (e *env) search(q string) ([]string, map[string]any) {
	e.t.Helper()
	return e.searchMode(q, "")
}

// searchMode: Suche mit Art (Filter mode: "", modeWords, modeMeaning).
func (e *env) searchMode(q, mode string) ([]string, map[string]any) {
	e.t.Helper()
	res := e.must(entryObject, "list", map[string]any{"query": map[string]any{"q": q, "mode": mode}})
	var titles []string
	var first map[string]any
	for _, it := range res["items"].([]any) {
		r := it.(map[string]any)
		if first == nil {
			first = r
		}
		titles = append(titles, fmt.Sprint(r["title"]))
	}
	return titles, first
}

func (e *env) sync() {
	e.t.Helper()
	e.must(sourceObject, "rebuild", map[string]any{"id": "DOC"})
}

func (e *env) doc(id, cc, title, body, date string) {
	e.h.docs[id] = map[string]any{"id": id, "company_code": cc, "title": title, "body": body, "partner": "100093", "doc_date": date}
}

func TestSearchAfterSync(t *testing.T) {
	e := setup(t)
	e.doc("d1", "2000", "HV 0001 einfacher Umlaufbeschluss Jahresabrechnung 2022", "Sehr geehrte Eigentümer, anbei der Umlaufbeschluss.", "2026-12-07")
	e.doc("d2", "2000", "Protokoll Eigentümerversammlung 2026", "TOP 3: Beschluss über die Jahresabrechnung", "2026-10-12")
	e.doc("d3", "2000", "Wirtschaftsplan 2027", "Hausgeld je Einheit", "2026-10-12")
	e.h.texts["d3"] = "Erkannter Text: Straße der Einheit, Instandhaltungsrücklage"
	e.sync()

	if got, first := e.search("umlauf"); !slices.Equal(got, []string{e.h.docs["d1"]["title"].(string)}) {
		t.Fatalf("Präfix umlauf: %v", got)
	} else {
		if ex := fmt.Sprint(first["excerpt"]); !strings.Contains(ex, "«Umlauf") {
			t.Errorf("Auszug: %q", ex)
		}
		if l := first["_links"].(map[string]any)["title"]; l != "/open/Doc/d1" {
			t.Errorf("Link: %v", l)
		}
		if l := first["_labels"].(map[string]any)["source_code"]; l != "Dokument" {
			t.Errorf("Art: %v", l)
		}
	}
	// Wortteil: „beschluss“ in „Umlaufbeschluss“ (Trigramm) – Wort-Treffer (d2) zuerst.
	if got, _ := e.search("beschluss"); len(got) != 2 || !strings.HasPrefix(got[0], "Protokoll") {
		t.Fatalf("Wortteil: %v", got)
	}
	// Mehrere Begriffe: alle müssen passen.
	if got, _ := e.search("jahresabrechnung protokoll"); len(got) != 1 {
		t.Fatalf("zwei Begriffe: %v", got)
	}
	// Umlaute und ß in beide Richtungen, auch im erkannten Text (weitere Texte).
	for _, q := range []string{"Strasse", "straße", "instandhaltungsruecklage", "Rücklage"} {
		if got, _ := e.search(q); len(got) != 1 || got[0] != "Wirtschaftsplan 2027" {
			t.Errorf("%s: %v", q, got)
		}
	}
	// Bezeichnung eines Verweises (Partner) ist durchsuchbar.
	if got, _ := e.search("Hexenküche"); len(got) != 3 {
		t.Errorf("Partnername: %v", got)
	}
	if got, _ := e.search("nirgendwo"); len(got) != 0 {
		t.Errorf("ohne Treffer: %v", got)
	}
	// Ohne Suchbegriff: alle, neueste zuerst.
	if res := e.must(entryObject, "list", map[string]any{}); len(res["items"].([]any)) != 3 {
		t.Errorf("Übersicht: %v", res)
	}
	src := e.must(sourceObject, "get", map[string]any{"id": "DOC"})
	if src["entries"] != int64(3) || src["synced_at"] == "" {
		t.Errorf("Stand der Quelle: %v / %v", src["entries"], src["synced_at"])
	}
}

func TestSyncChangesAndDeletes(t *testing.T) {
	e := setup(t)
	e.doc("d1", "2000", "Alt", "Text", "2026-01-01")
	e.doc("d2", "2000", "Bleibt", "Text", "2026-01-01")
	e.sync()
	reads := e.h.reads
	// Abgleich ohne Änderung liest nichts neu.
	e.m.run(systemCtx(), job{Source: "DOC"})
	if e.h.reads != reads {
		t.Fatalf("unverändert neu gelesen: %d", e.h.reads-reads)
	}
	e.doc("d1", "2000", "Neu", "Text", "2026-01-01")
	delete(e.h.docs, "d2")
	e.m.run(systemCtx(), job{Source: "DOC"})
	if got, _ := e.search("alt"); len(got) != 0 {
		t.Errorf("alter Titel: %v", got)
	}
	if got, _ := e.search("neu"); len(got) != 1 {
		t.Errorf("neuer Titel: %v", got)
	}
	if got, _ := e.search("bleibt"); len(got) != 0 {
		t.Errorf("gelöscht: %v", got)
	}
}

func TestEventRefreshesRecord(t *testing.T) {
	e := setup(t)
	e.sync()
	e.doc("d9", "2000", "Rechnung Dachrinne", "", "2026-12-01")
	e.must(eventObject, "onEvent", map[string]any{"event": map[string]any{"object": "Doc", "action": "create", "entity_id": "d9", "source": "dms"}})
	if got, _ := e.search("dachrinne"); len(got) != 1 {
		t.Fatalf("nach Ereignis: %v", got)
	}
	delete(e.h.docs, "d9")
	e.must(eventObject, "onEvent", map[string]any{"event": map[string]any{"object": "Doc", "action": "delete", "entity_id": "d9", "source": "dms"}})
	if got, _ := e.search("dachrinne"); len(got) != 0 {
		t.Fatalf("nach Löschen: %v", got)
	}
	// Andere Objects lösen nichts aus.
	if res := e.must(eventObject, "onEvent", map[string]any{"event": map[string]any{"object": "Other", "action": "create", "entity_id": "x"}}); res["queued"] != 0 {
		t.Fatalf("fremdes Object: %v", res)
	}
}

func TestRightsFollowSourceObject(t *testing.T) {
	e := setup(t)
	e.doc("d1", "1000", "Vertrag Alpha", "", "2026-01-01")
	e.doc("d2", "2000", "Vertrag Beta", "", "2026-01-01")
	e.sync()
	e.h.rules["Doc.read"] = []sdk.GrantRule{{CompanyCodes: []string{"1000"}}}
	if got, _ := e.search("vertrag"); !slices.Equal(got, []string{"Vertrag Alpha"}) {
		t.Fatalf("nur 1000: %v", got)
	}
	res := e.must(entryObject, "list", map[string]any{})
	if n := len(res["items"].([]any)); n != 1 {
		t.Fatalf("Übersicht nur 1000: %d", n)
	}
	// Detail eines fremden Treffers: abgelehnt.
	var id any
	for _, it := range e.must(entryObject, "list", map[string]any{"query": map[string]any{"includeHistory": "true"}})["items"].([]any) {
		id = it.(map[string]any)["id"]
	}
	e.h.rules["Doc.read"] = []sdk.GrantRule{}
	if _, err := e.call(entryObject, "get", map[string]any{"id": id}); err == nil {
		t.Fatal("ohne Leserecht im Object der Quelle: Detail erlaubt")
	}
	if got, _ := e.search("vertrag"); len(got) != 0 {
		t.Fatalf("ohne Leserecht: %v", got)
	}
}

func TestIndexRecreatedOnNewSchema(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "x", "index.db")
	ix, err := openIndex(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	if err := ix.put(ctx, entry{Source: "S", Key: "1", Title: "Hallo"}, "now"); err != nil {
		t.Fatal(err)
	}
	ix.db.Exec(`UPDATE meta SET value = 'alt' WHERE key = 'schema'`)
	ix.close()
	ix, err = openIndex(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer ix.close()
	if ids, _ := ix.rank(ctx, "hallo", 10, 5, 10); len(ids) != 0 {
		t.Fatalf("alte Einträge nach neuem Aufbau: %v", ids)
	}
}

func TestSnippet(t *testing.T) {
	txt := "Vorwort. " + strings.Repeat("x ", 100) + "Die Straße und der Umlaufbeschluss stehen hier. " + strings.Repeat("y ", 100)
	s := snippet(txt, terms("strasse"), 60)
	if !strings.Contains(s, "«Straße»") || !strings.HasPrefix(s, "… ") || !strings.HasSuffix(s, " …") {
		t.Fatalf("%q", s)
	}
	if s := snippet("Hexenküche, Valentin", terms("hexenkueche"), 60); s != "«Hexenküche», Valentin" {
		t.Fatalf("%q", s)
	}
}

func TestNearAndPhraseRankFirst(t *testing.T) {
	e := setup(t)
	far := "Hausgeld " + strings.Repeat("Füllwort ", 60) + "Blocksberger " + strings.Repeat("Füllwort ", 60) + "2022"
	e.doc("d1", "2000", "Protokoll", far, "2026-01-01")
	e.doc("d2", "2000", "Schreiben", "Die Hausgeldabrechnung 2022 der WEG Blocksberger Str. 7", "2025-01-01")
	e.sync()
	got, first := e.search("Hausgeld Blocksberger 2022")
	if len(got) != 2 || got[0] != "Schreiben" {
		t.Fatalf("nah beieinander zuerst: %v", got)
	}
	if ex := fmt.Sprint(first["excerpt"]); !strings.Contains(ex, "«Hausgeld") || !strings.Contains(ex, "«2022»") || !strings.Contains(ex, "«Blocksberger»") {
		t.Errorf("Auszug mit allen Begriffen: %q", ex)
	}
	// Wortfolge in Anführungszeichen.
	if got, _ := e.search(`"Hausgeldabrechnung 2022"`); !slices.Equal(got, []string{"Schreiben"}) {
		t.Fatalf("Wortfolge: %v", got)
	}
	if got, _ := e.search("„2022 Hausgeldabrechnung“"); len(got) != 0 {
		t.Fatalf("Wortfolge umgekehrt: %v", got)
	}
}

func TestTermsWithQuotes(t *testing.T) {
	if got := terms(`Hausgeld "Blocksberger Straße 7" 2022`); !slices.Equal(got, []string{"hausgeld", "blocksberger strasse 7", "2022"}) {
		t.Fatalf("%q", got)
	}
}

func TestNumbersWholeFirst(t *testing.T) {
	e := setup(t)
	e.doc("d1", "2000", "Einladung", "Datei VV_20221120_Einladung Hausgeld", "2022-11-20")
	e.doc("d2", "2000", "Abrechnung", "Hausgeld 2022", "2023-01-01")
	e.doc("d3", "2000", "Zähler", "Zählernummer 98765431", "2023-01-01")
	e.sync()
	if got, _ := e.search("hausgeld 2022"); len(got) == 0 || got[0] != "Abrechnung" {
		t.Fatalf("ganze Zahl zuerst: %v", got)
	}
	if got, _ := e.search("9876543"); !slices.Equal(got, []string{"Zähler"}) {
		t.Fatalf("Teil einer Nummer: %v", got)
	}
}

func TestPlusMinus(t *testing.T) {
	e := setup(t)
	e.doc("d1", "2000", "WEG Einladung", "Hausgeld 2022 Blocksberger", "2022-11-20")
	e.doc("d2", "2000", "Abrechnung", "Hausgeld 2022 Blocksberger", "2023-01-01")
	e.doc("d3", "2000", "Einladungen", "Hausgeldabrechnung 2022 Blocksberger", "2023-02-01")
	e.sync()
	if got, _ := e.search("+Hausgeld +2022 +Blocksber -Einladung"); !slices.Equal(got, []string{"Abrechnung"}) {
		t.Fatalf("+/-: %v", got)
	}
	if got, _ := e.search(`hausgeld -"WEG Einladung"`); len(got) != 2 {
		t.Fatalf("Wortfolge ausschließen: %v", got)
	}
	if got, _ := e.search("-Einladung"); len(got) != 0 {
		t.Fatalf("nur Ausschluss: %v", got)
	}
	inc, exc := parseQuery(`+Hausgeld -"WEG  Einladung" „Str. 99“ x-y`)
	if !slices.Equal(inc, []string{"hausgeld", "str 99", "x", "y"}) || !slices.Equal(exc, []string{"weg einladung"}) {
		t.Fatalf("parseQuery: %q / %q", inc, exc)
	}
}

func TestVectors(t *testing.T) {
	e := setup(t)
	e.doc("d1", "2000", "Jahresabrechnung 2022", "Abrechnung der Kosten und Vorschüsse", "2023-11-27")
	e.doc("d2", "2000", "Einladung", "Tagesordnung der Versammlung", "2023-03-01")
	e.sync()
	if err := e.m.embedAll(e.ctx, nil); err != nil {
		t.Fatal(err)
	}
	// Volltext findet „Hausgeldabrechnung“ nicht – nach Bedeutung schon.
	got, first := e.search("Hausgeldabrechnung")
	if !slices.Equal(got, []string{"Jahresabrechnung 2022"}) {
		t.Fatalf("nach Bedeutung: %v", got)
	}
	if ex := fmt.Sprint(first["excerpt"]); !strings.Contains(ex, "Abrechnung der Kosten") {
		t.Errorf("Auszug: %q", ex)
	}
	if f := fmt.Sprint(first["found"]); !strings.HasPrefix(f, "≈ ") || strings.Contains(f, "Wort") {
		t.Errorf("Fund nach Bedeutung: %q", f)
	}
	if first["_link_target"] != "_blank" {
		t.Errorf("neuer Tab: %v", first["_link_target"])
	}
	// Art der Suche: Wort ohne Vektoren, Bedeutung ohne Volltext.
	if got, _ := e.searchMode("Hausgeldabrechnung", modeWords); len(got) != 0 {
		t.Errorf("nur Wort: %v", got)
	}
	if got, first := e.searchMode("Einladung", modeWords); !slices.Equal(got, []string{"Einladung"}) || first["found"] != "Wort" {
		t.Errorf("nur Wort: %v / %v", got, first["found"])
	}
	if got, first := e.searchMode("Hausgeldabrechnung", modeMeaning); len(got) == 0 || got[0] != "Jahresabrechnung 2022" ||
		!strings.HasPrefix(fmt.Sprint(first["found"]), "≈ ") {
		t.Errorf("nur Bedeutung: %v / %v", got, first)
	}
	if got, first := e.searchMode("Einladung", ""); len(got) == 0 || !strings.HasPrefix(fmt.Sprint(first["found"]), "Wort") {
		t.Errorf("Alle: %v / %v", got, first)
	}
	// Genaue Suche (+, -, "…"): ohne Vektoren.
	if got, _ := e.search("+Hausgeldabrechnung"); len(got) != 0 {
		t.Errorf("genaue Suche: %v", got)
	}
	// Stand an der Quelle.
	if v := e.must(sourceObject, "get", map[string]any{"id": "DOC"})["vectors"]; v != "2 / 2" {
		t.Errorf("Vektoren an der Quelle: %v", v)
	}
	// Geänderter Text: Abschnitte neu, nur dieser Eintrag wird neu gerechnet.
	n := e.h.embeds
	e.doc("d2", "2000", "Einladung", "Tagesordnung: Wohngeldabrechnung", "2023-03-01")
	e.sync()
	if err := e.m.embedAll(e.ctx, nil); err != nil {
		t.Fatal(err)
	}
	if e.h.embeds != n+1 {
		t.Errorf("Aufrufe für einen geänderten Eintrag: %d", e.h.embeds-n)
	}
	e.m.vec.mu.Lock()
	e.m.vec.cache = nil
	e.m.vec.mu.Unlock()
	if got, _ := e.search("Hausgeldabrechnung"); len(got) != 2 {
		t.Errorf("nach Änderung: %v", got)
	}
	// Andere Zerlegung (Einstellung geändert): alle Einträge werden nach und nach neu
	// zerlegt und gerechnet; der Stand zählt alte Abschnitte als offen.
	e.m.chunk = newChunker(150, 30, 1500, 3000, defaultAbbreviations)
	if v := e.must(sourceObject, "get", map[string]any{"id": "DOC"})["vectors"]; !strings.HasPrefix(fmt.Sprint(v), "0 / 2") {
		t.Errorf("vor dem Neuzerlegen: %v", v)
	}
	if err := e.m.embedAll(e.ctx, nil); err != nil {
		t.Fatal(err)
	}
	if v := e.must(sourceObject, "get", map[string]any{"id": "DOC"})["vectors"]; v != "2 / 2" {
		t.Errorf("nach dem Neuzerlegen: %v", v)
	}
	// Zu lang für das Modell: gekürzt statt ausgelassen.
	e.h.maxLen = 1000
	e.doc("d3", "2000", "Kontoauszug", strings.Repeat("12,50 ", 240)+"Hausgeld", "2023-04-01")
	e.sync()
	if err := e.m.embedAll(e.ctx, nil); err != nil {
		t.Fatal(err)
	}
	e.h.maxLen = 0
	var short int
	_ = e.m.index().db.QueryRow(`SELECT COUNT(*) FROM chunk c JOIN entry e ON e.id = c.entry_id WHERE e.title = 'Kontoauszug' AND c.v IS NOT NULL`).Scan(&short)
	if short == 0 {
		t.Errorf("gekürzter Abschnitt fehlt")
	}
	// Ohne Modul Sprachmodell: nur Volltext, ohne Fehler.
	e.h.noLlm = true
	if err := e.m.embedAll(e.ctx, nil); err != nil && !errors.Is(err, sdk.ErrUnimplemented) {
		t.Fatal(err)
	}
	if got, _ := e.search("Tagesordnung"); !slices.Equal(got, []string{"Einladung"}) {
		t.Errorf("ohne Sprachmodell: %v", got)
	}
}

func TestChunkSplit(t *testing.T) {
	c := newChunker(200, 40, 1500, 0, defaultAbbreviations)
	split := func(title, text string) []string { _, cs := c.split(title, text); return cs }
	text := strings.TrimSpace(strings.Repeat("wort ", 450))
	cs := split("Titel", text)
	if len(cs) != 3 || !strings.HasPrefix(cs[0], "Titel\nwort") {
		t.Fatalf("%d Abschnitte: %q", len(cs), cs[0][:20])
	}
	long := split("T", strings.Repeat("x", 5000)+" ende")
	for _, c := range long {
		if utf8.RuneCountInString(c) > 1500+2 {
			t.Errorf("Abschnitt %d Zeichen", utf8.RuneCountInString(c))
		}
	}
	if !strings.HasSuffix(long[len(long)-1], "ende") {
		t.Errorf("Ende fehlt")
	}
	if got := split("Nur Titel", ""); !slices.Equal(got, []string{"Nur Titel"}) {
		t.Errorf("ohne Text: %q", got)
	}
	if !exactQuery("23445095") || !exactQuery("a -b") || !exactQuery(`"x y"`) || exactQuery("Hausgeld 2022") {
		t.Error("exactQuery")
	}
}

func TestSnippetShortTermsAtWordStart(t *testing.T) {
	if s := snippet("Wasserschaden und Schimmel im Bad", []string{"im", "bad"}, 80); !strings.Contains(s, "Schimmel «im» «Bad»") {
		t.Errorf("%q", s)
	}
}

func TestStopWords(t *testing.T) {
	setStopWords(defaultStopWords)
	if got := terms("Wer kümmert sich um die Heizung"); !slices.Equal(got, []string{"kuemmert", "heizung"}) {
		t.Errorf("%q", got)
	}
	if got := terms("die"); !slices.Equal(got, []string{"die"}) {
		t.Errorf("nur Füllwort: %q", got)
	}
	if got := terms("+die Heizung"); !slices.Equal(got, []string{"die", "heizung"}) {
		t.Errorf("mit +: %q", got)
	}
	if got := terms(`"wer die Heizung"`); !slices.Equal(got, []string{"wer die heizung"}) {
		t.Errorf("Wortfolge: %q", got)
	}
}

func TestRewriteAndSomeTerms(t *testing.T) {
	e := setup(t)
	e.doc("d1", "2000", "Brief von Gretchen", "Ein gutes Miteinander ist uns wichtig.", "2026-11-06")
	e.doc("d2", "2000", "Einladung", "Tagesordnung der Versammlung", "2026-03-01")
	e.sync()
	q := "Mails in denen Gretchen auf das Miteinander eingeht"
	got, first := e.search(q)
	if len(got) == 0 || got[0] != "Brief von Gretchen" {
		t.Fatalf("mit Sprachmodell: %v", got)
	}
	if !strings.Contains(fmt.Sprint(first["excerpt"]), "«Miteinander»") {
		t.Errorf("Auszug: %v", first["excerpt"])
	}
	n := e.h.chats
	e.search(q) // gemerkt
	if e.h.chats != n || n != 1 {
		t.Errorf("Aufrufe Llm.chat: %d → %d", n, e.h.chats)
	}
	// Kurze Suche: kein Sprachmodell.
	e.search("Gretchen Miteinander")
	if e.h.chats != n {
		t.Error("kurze Suche fragt das Sprachmodell")
	}
	// Ohne Sprachmodell: Treffer mit einigen der Wörter.
	e.h.noLlm = true
	e.m.rw.mu.Lock()
	e.m.rw.cache = nil
	e.m.rw.mu.Unlock()
	if got, _ := e.search("Briefe in denen Gretchen das Miteinander lobt"); len(got) == 0 || got[0] != "Brief von Gretchen" {
		t.Errorf("ohne Sprachmodell: %v", got)
	}
	// Genaue Suche: alle Begriffe nötig.
	if got, _ := e.search("+Gretchen +Versammlung"); len(got) != 0 {
		t.Errorf("genaue Suche: %v", got)
	}
}

// TestChunkSentences (0.2.6): Schnitt am Satzende, Überlappung aus ganzen Sätzen,
// Abkürzungen und Zahlen sind kein Satzende.
func TestChunkSentences(t *testing.T) {
	c := newChunker(100, 20, 1500, 0, defaultAbbreviations)
	var sb strings.Builder
	for i := 0; i < 30; i++ {
		fmt.Fprintf(&sb, "Gretchen bringt am 1. Mai z. B. Blumen nach Ziff. 3 der Vereinbarung Nr. %d mit. ", i)
	}
	_, cs := c.split("Brief", sb.String())
	if len(cs) < 3 {
		t.Fatalf("%d Abschnitte", len(cs))
	}
	for i, ch := range cs {
		body := strings.TrimPrefix(ch, "Brief\n")
		if !strings.HasPrefix(body, "Gretchen bringt") || !strings.HasSuffix(body, "mit.") {
			t.Errorf("Abschnitt %d nicht an Satzgrenzen: %q", i, body)
		}
	}
	// Überlappung: der letzte Satz eines Abschnitts beginnt auch den nächsten.
	last := cs[0][strings.LastIndex(cs[0], "Gretchen"):]
	if !strings.HasPrefix(strings.TrimPrefix(cs[1], "Brief\n"), last) {
		t.Errorf("Überlappung fehlt:\n%q\n%q", cs[0], cs[1])
	}
	// Ohne Satzzeichen (Tabelle): nach Wörtern wie früher.
	_, cs = c.split("Auszug", strings.Repeat("12,50 EUR Lastschrift ", 140))
	if len(cs) < 3 {
		t.Errorf("Tabelle: %d Abschnitte", len(cs))
	}
}

// TestChunkHeadings (0.2.6): Weg der Überschriften vor dem Abschnitt; Abschnitt für das
// ganze Dokument bei mehreren Abschnitten.
func TestChunkHeadings(t *testing.T) {
	text := `MIETVERTRAG

§ 1
Mieträume

Zur Benutzung als Wohnraum wird die Wohnung im Haus am Brocken vermietet. Mephisto vermietet sie an Faust.

§ 3
Miete und Nebenkosten

3.1 Miete

Die Miete beträgt monatlich 480 Euro. Sie ist im Voraus zu zahlen.

3.2 Nebenkosten

Die Akontobeiträge werden jährlich vom 1. Juli bis 30. Juni abgerechnet. Nachforderungen sind innerhalb von 30 Tagen fällig.
Der Mieter kann die Belege einsehen. Wagner hilft beim Prüfen.`
	c := newChunker(14, 4, 1500, 3000, defaultAbbreviations)
	doc, cs := c.split("Mietvertrag Faust", text)
	var neben string
	for _, ch := range cs {
		if strings.Contains(ch, "Akontobeiträge") {
			neben = ch
		}
	}
	if !strings.HasPrefix(neben, "Mietvertrag Faust\n§ 3 Miete und Nebenkosten › 3.2 Nebenkosten\n") {
		t.Errorf("Überschriften fehlen: %q", neben)
	}
	if !strings.HasPrefix(cs[0], "Mietvertrag Faust\nMIETVERTRAG") {
		t.Errorf("erster Abschnitt: %q", cs[0])
	}
	if !strings.HasPrefix(doc, "Mietvertrag Faust\nMIETVERTRAG § 1 Mieträume") || !strings.Contains(doc, "Wagner hilft") {
		t.Errorf("ganzes Dokument: %q", doc)
	}
	// Datum am Zeilenanfang und reine Nummern sind keine Überschriften.
	for _, l := range []string{"1. Juli 2024 Beginn", "7.1.0", "2024. Jahr", "1.3.1 Die Nebenkosten werden jährlich separat abgerechnet und mit den Akonti verrechnet,"} {
		if _, h, _, ok := heading(l, ""); ok {
			t.Errorf("%q als Überschrift: %q", l, h)
		}
	}
	if _, h, _, ok := heading("1.3     Nebenkosten: Heizkosten", ""); !ok || h != "1.3 Nebenkosten: Heizkosten" {
		t.Errorf("1.3: %q %v", h, ok)
	}
	// nur ein Abschnitt: kein eigener für das ganze Dokument
	if doc, _ := c.split("Kurz", "Ein Satz."); doc != "" {
		t.Errorf("kurzer Text: %q", doc)
	}
}
