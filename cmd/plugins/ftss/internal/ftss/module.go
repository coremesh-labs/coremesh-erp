// Package ftss ist das Modul „Suche“: Volltextsuche über die Inhalte anderer Module.
//
//   - Suchquellen (FtssSource, Einstellung): je Object die Felder für Titel, Text,
//     Datum und Buchungskreis, weitere Texte (z. B. erkannter Text eines Dokuments)
//     und der Takt des Abgleichs.
//   - Treffer (FtssEntry): die Übersicht mit Suchfeld; ?q= sucht im Index (Wörter mit
//     Präfix, dann Wortteile), Rangfolge nach Relevanz, Auszug um den Treffer, Titel
//     als Link auf den Datensatz. Gezeigt wird nur, was der Benutzer im Object der
//     Quelle lesen darf (Buchungskreis).
//
// Aktuell hält sich der Index über Ereignisse (jede Änderung eines Objects einer
// Quelle) und den Abgleich je Quelle (alle Datensätze lesen, Änderungen übernehmen,
// Gelöschtes entfernen). Er liegt in einer eigenen SQLite-Datei (settings.index_file),
// nicht in der Datenbank des Hosts; siehe index.go.
//
// Das Modul ist so geschnitten, dass ein anderes Suchverfahren (z. B. Vektorsuche mit
// Qdrant) es ersetzen kann: Quellen-Katalog und Treffer-Object bleiben, nur index.go
// wechselt.
package ftss

import (
	"context"
	"embed"
	"errors"
	"fmt"
	"log/slog"
	"net/url"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/coremesh-labs/coremesh/pkg/sdk"
	"github.com/coremesh-labs/coremesh/pkg/sdk/crud"
	"github.com/coremesh-labs/coremesh/pkg/sdk/events"
	"github.com/coremesh-labs/coremesh/pkg/sdk/metamodel"
	"github.com/coremesh-labs/coremesh/pkg/sdk/module"
)

// Name ist der Namensraum des Moduls (/m/ftss).
const Name = "ftss"

const (
	sourceObject = "FtssSource"
	entryObject  = "FtssEntry"
	eventObject  = "FtssEvents"

	secSearch   = "Suche"
	secSettings = "Einstellungen"

	tText = metamodel.TypeText
	tNum  = metamodel.TypeNumber
	tDate = metamodel.TypeDate
	tBool = metamodel.TypeBoolean
	tArea = metamodel.TypeTextarea
)

// settings: settings.modules.ftss der Plugin-Konfiguration.
type settings struct {
	// IndexFile: Datei des Suchindex (relativ zum Arbeitsverzeichnis des Hosts).
	IndexFile string `json:"index_file"`
	// MaxHits: so viele Treffer zeigt eine Suche höchstens.
	MaxHits int `json:"max_hits"`
	// TitleWeight: so viel zählt ein Treffer im Titel mehr als im Text.
	TitleWeight float64 `json:"title_weight"`
	// Near: höchster Abstand (Wörter) zwischen den Begriffen, damit ein Treffer in die
	// erste Stufe kommt („nah beieinander“); 0 = ohne diese Stufe.
	Near *int `json:"near"`
	// Sync: Ereignisse und Abgleich im Aufruf statt im Hintergrund (Tests).
	Sync bool `json:"sync"`

	// Suche nach Bedeutung (seit 0.2.0, vector.go).
	// Vectors: Abschnitte über das Modul Sprachmodell in Vektoren umrechnen und mitsuchen.
	Vectors *bool `json:"vectors"`
	// EmbedModel: Modell (Schlüssel im Katalog des Moduls Sprachmodell); leer = erstes aktives.
	EmbedModel string `json:"embed_model"`
	// ChunkWords, ChunkOverlap: Größe der Abschnitte und Überlappung (Wörter).
	ChunkWords   int `json:"chunk_words"`
	ChunkOverlap int `json:"chunk_overlap"`
	// ChunkChars: höchstens so viele Zeichen je Abschnitt (passt sicher ins Modell).
	ChunkChars int `json:"chunk_chars"`
	// DocChars: Abschnitt für das ganze Dokument aus Titel und so vielen Zeichen vom
	// Anfang des Texts (bei Einträgen mit mehreren Abschnitten); negativ = keiner.
	DocChars int `json:"doc_chars"`
	// Abbreviations: Abkürzungen mit Punkt, die kein Satzende sind (mit Leerzeichen
	// getrennt, ohne Punkt); leer = deutsche Vorgabe.
	Abbreviations *string `json:"abbreviations"`
	// MinSimilarity: so ähnlich (0–1) muss ein Abschnitt der Anfrage mindestens sein.
	MinSimilarity float64 `json:"min_similarity"`
	// VectorHits: so viele Treffer nach Bedeutung höchstens; VectorWeight: ihr Gewicht
	// gegenüber dem Volltext beim Zusammenführen.
	VectorHits   int     `json:"vector_hits"`
	VectorWeight float64 `json:"vector_weight"`
	// EmbedBatch: so viele Abschnitte je Aufruf des Sprachmodells.
	EmbedBatch int `json:"embed_batch"`
	// StopWords: Füllwörter, mit Leerzeichen getrennt (nicht gesucht, solange andere
	// Begriffe bleiben); leer = deutsche Vorgabe.
	StopWords *string `json:"stop_words"`

	// Fragen in natürlicher Sprache (seit 0.2.4, rewrite.go): ab rewrite_min_terms
	// Begriffen fragt die Suche das Sprachmodell (Llm.chat) nach Suchbegriffen und
	// gleichbedeutenden Fachbegriffen. Rewrite: an/aus; RewriteModel: Modell (leer =
	// erstes aktive Chat-Modell); RewritePrompt: Anweisung (leer = Vorgabe);
	// RewriteWeight: Gewicht dieser Treffer beim Zusammenführen.
	Rewrite         *bool   `json:"rewrite"`
	RewriteModel    string  `json:"rewrite_model"`
	RewriteMinTerms int     `json:"rewrite_min_terms"`
	RewritePrompt   string  `json:"rewrite_prompt"`
	RewriteWeight   float64 `json:"rewrite_weight"`
	RewriteSeconds  int     `json:"rewrite_seconds"`

	// Anzeige der Treffer (seit 0.3.0). OpenNewTab: Titel öffnet den Datensatz in einem
	// neuen Tab (Vorgabe ja); ExcerptChars: Länge des Auszugs in Zeichen.
	OpenNewTab   *bool `json:"open_new_tab"`
	ExcerptChars int   `json:"excerpt_chars"`
}

// Suche nach (Filter mode, seit 0.3.0): leer = Wörter und Bedeutung zusammen.
const (
	modeWords   = "Wort"
	modeMeaning = "Bedeutung"
)

// Module ist das Modul Suche.
type Module struct {
	db       module.DB
	services module.Services
	log      *slog.Logger
	cfg      settings
	now      func() time.Time

	cfgSet *crud.Set // Suchquellen (Datenbank des Hosts)
	ixSet  *crud.Set // Treffer (Indexdatei)

	mu    sync.RWMutex
	ix    *index
	names map[string]string // Quelle → Bezeichnung (Anzeige der Art)

	jobs chan job
	stop chan struct{}
	wg   sync.WaitGroup
	last map[string]time.Time // letzter Abgleich je Quelle (Takt)

	vec   vecState // Suche nach Bedeutung
	rw    rwState  // Suchbegriffe vom Sprachmodell
	chunk *chunker // Zerlegung in Abschnitte
}

// job: ein Datensatz neu einlesen (Key) oder eine Quelle abgleichen (Key leer).
type job struct {
	Source, Key string
	Force       bool
}

var (
	_ module.Module         = (*Module)(nil)
	_ module.SchemaProvider = (*Module)(nil)
	_ module.Translator     = (*Module)(nil)
)

// New erzeugt das Modul.
func New() *Module {
	m := &Module{now: time.Now, names: map[string]string{}, last: map[string]time.Time{}}
	m.cfgSet = crud.NewSet(m.sourceEntity())
	m.ixSet = crud.NewSet(m.entryEntity())
	return m
}

func (m *Module) Descriptor() module.Descriptor {
	return module.Descriptor{Name: Name, Title: "Suche", Icon: "icon-search",
		Description: "Volltextsuche über Dokumente, Mails, Vorgänge, Beschlüsse, Verträge und Geschäftspartner"}
}

func (m *Module) RegisterRoutes(r *module.Router) {
	m.ixSet.Register(r, secSearch)
	m.cfgSet.Register(r, secSettings)
	r.Menu(metamodel.MenuSettings, sourceObject)
	r.Object(eventObject).Handle(events.CallbackAction, m.onEvent)
}

func (m *Module) Initialize(ctx context.Context, env module.Env) error {
	m.db, m.services, m.log = env.DB, env.Services, env.Log
	if err := env.Config(&m.cfg); err != nil {
		return err
	}
	if m.cfg.IndexFile == "" {
		m.cfg.IndexFile = filepath.Join("data", "ftss", "index.db")
	}
	if abs, err := filepath.Abs(m.cfg.IndexFile); err == nil {
		m.cfg.IndexFile = abs
	}
	if m.cfg.MaxHits <= 0 {
		m.cfg.MaxHits = 200
	}
	if m.cfg.TitleWeight <= 0 {
		m.cfg.TitleWeight = 5
	}
	if m.cfg.Near == nil {
		n := 10
		m.cfg.Near = &n
	}
	if m.cfg.ChunkWords <= 0 {
		m.cfg.ChunkWords = 200
	}
	if m.cfg.ChunkChars <= 0 {
		m.cfg.ChunkChars = 1500
	}
	if m.cfg.ChunkOverlap <= 0 {
		m.cfg.ChunkOverlap = 40
	}
	if m.cfg.DocChars == 0 {
		m.cfg.DocChars = 3000
	}
	abbr := defaultAbbreviations
	if m.cfg.Abbreviations != nil {
		abbr = *m.cfg.Abbreviations
	}
	m.chunk = newChunker(m.cfg.ChunkWords, m.cfg.ChunkOverlap, m.cfg.ChunkChars, m.cfg.DocChars, abbr)
	if m.cfg.MinSimilarity <= 0 {
		m.cfg.MinSimilarity = 0.5
	}
	if m.cfg.VectorHits <= 0 {
		m.cfg.VectorHits = 50
	}
	if m.cfg.VectorWeight <= 0 {
		m.cfg.VectorWeight = 1
	}
	if m.cfg.StopWords == nil {
		setStopWords(defaultStopWords)
	} else {
		setStopWords(*m.cfg.StopWords)
	}
	if m.cfg.RewriteMinTerms <= 0 {
		m.cfg.RewriteMinTerms = 4
	}
	if m.cfg.RewriteWeight <= 0 {
		m.cfg.RewriteWeight = 1
	}
	if m.cfg.RewriteSeconds <= 0 {
		m.cfg.RewriteSeconds = 30
	}
	if strings.TrimSpace(m.cfg.RewritePrompt) == "" {
		m.cfg.RewritePrompt = defaultRewritePrompt
	}
	if m.cfg.ExcerptChars <= 0 {
		m.cfg.ExcerptChars = 160
	}
	if m.cfg.EmbedBatch <= 0 {
		m.cfg.EmbedBatch = 4 // klein: Suchanfragen warten nicht lange hinter dem Hintergrund
	}
	ix, err := openIndex(ctx, m.cfg.IndexFile)
	if err != nil {
		return err
	}
	m.mu.Lock()
	m.ix = ix
	m.mu.Unlock()
	m.cfgSet.Bind(env.DB)
	m.ixSet.Bind(indexDB{ix: m.index})
	if err := events.Register(ctx, m.services, events.Subscription{Object: events.All, Action: events.All, CompanyCode: events.All,
		Callback: eventObject}); err != nil {
		m.log.WarnContext(ctx, "Suche: Ereignisse nicht abonniert", "err", err.Error())
	}
	if !m.cfg.Sync {
		m.start()
	}
	m.log.InfoContext(ctx, "Modul bereit", "index", m.cfg.IndexFile)
	return nil
}

func (m *Module) Shutdown(context.Context) error {
	if m.stop != nil {
		close(m.stop)
		m.wg.Wait()
		m.stop = nil
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	err := m.ix.close()
	m.ix = nil
	return err
}

func (m *Module) index() *index {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.ix
}

func (m *Module) Schema() module.Schema {
	return module.Schema{HCL: schemaHCL, Seed: []sdk.SchemaSeed{seedSources}}
}

const schemaHCL = `
table "ftss__source" {
  schema = schema.main
  column "code"          { type = text }
  column "name"          { type = text }
  column "object"        { type = text }
  column "read_action"   {
    type = text
    null = true
  }
  column "open_object"   {
    type = text
    null = true
  }
  column "title_fields"  { type = text }
  column "text_fields"   {
    type = text
    null = true
  }
  column "extra_reads"   {
    type = text
    null = true
  }
  column "date_field"    {
    type = text
    null = true
  }
  column "company_field" {
    type = text
    null = true
  }
  column "sync_minutes"  {
    type = integer
    null = true
  }
  column "text_max"      {
    type = integer
    null = true
  }
  column "sort_order"    {
    type = integer
    null = true
  }
  column "is_active"     {
    type    = boolean
    default = true
  }
  primary_key { columns = [column.code] }
}
`

//go:embed i18n/*.json
var i18nFiles embed.FS

var translations = module.MustLoadTranslations(i18nFiles, "i18n")

func (m *Module) Translations() metamodel.Translations { return translations }

// --- Treffer ---------------------------------------------------------------------------

func (m *Module) entryEntity() *crud.Entity {
	return &crud.Entity{
		Object: entryObject, Title: "Suche", Icon: "icon-search", Table: "entry", Section: secSearch,
		Keys: []string{"id"}, Order: "doc_date DESC, id DESC", ReadOnly: true, TitleField: "title",
		Filters: []string{"mode", "source_code", "company_code"},
		// mode wählt nur die Art der Suche (SearchRank liest es mit crud.SearchParam).
		FilterCtx:  map[string]func(context.Context, any) (string, []any, error){"mode": func(context.Context, any) (string, []any, error) { return "1 = 1", nil, nil }},
		SearchRank: m.searchRank,
		Fields: []crud.Field{
			{Key: "id", Label: "Nummer", Type: tNum, ReadOnly: true},
			{Key: "source_code", Label: "Art", Type: tText, Listable: true, ReadOnly: true,
				Lookup: &metamodel.Lookup{Object: sourceObject, ValueField: "code", LabelFields: []string{"name"}}},
			{Key: "mode", Label: "Suche nach", Type: metamodel.TypeSelect, Virtual: true, FilterOnly: true,
				Options: []metamodel.Option{{Value: modeWords, Label: modeWords}, {Value: modeMeaning, Label: modeMeaning}},
				Help:    "Alle: Wörter und Bedeutung zusammen – für die meisten Fragen.\nWort: nur Treffer, in denen die Begriffe stehen – für Rechnungsnummern, Namen, IBAN, Aktenzeichen; antwortet sofort.\nBedeutung: nur Treffer, die inhaltlich passen, auch mit anderen Wörtern (Modul Sprachmodell) – wenn man nicht weiß, wie es im Dokument heißt."},
			{Key: "title", Label: "Titel", Type: tText, Listable: true, ReadOnly: true, Wide: true, Wrap: true,
				Help: "Ein Klick öffnet den Datensatz in seinem Modul."},
			{Key: "found", Label: "Fund", Type: tText, Listable: true, ReadOnly: true, Virtual: true,
				Help: "Warum der Treffer in der Liste steht. Wort: die gesuchten Begriffe stehen im Titel oder Text. ≈ NN %: passt nach Bedeutung (Modul Sprachmodell), mit der Ähnlichkeit in Prozent. Beides möglich."},
			{Key: "excerpt", Label: "Auszug", Type: tText, Listable: true, ReadOnly: true, Virtual: true, Wide: true, Wrap: true,
				Help: "Stelle, an der die gesuchten Begriffe beieinander stehen; gefundene Begriffe in « ». Bei mehreren Begriffen müssen alle vorkommen; Treffer mit den Begriffen nah beieinander stehen oben. Text in Anführungszeichen sucht genau diese Wortfolge; -Begriff schließt Treffer mit diesem Begriff aus (+Begriff ist erlaubt). Treffer nur nach Bedeutung zeigen den passenden Abschnitt."},
			{Key: "doc_date", Label: "Datum", Type: tDate, Listable: true, ReadOnly: true},
			{Key: "company_code", Label: "Buchungskreis", Short: "BuKr", Type: tText, Listable: true, ReadOnly: true},
			{Key: "open_object", Label: "Object", Type: tText, ReadOnly: true},
			{Key: "entity_key", Label: "Schlüssel", Type: tText, ReadOnly: true},
			{Key: "text", Label: "Durchsuchter Text", Type: tArea, ReadOnly: true, Wide: true},
			{Key: "indexed_at", Label: "Eingelesen am", Type: tText, ReadOnly: true},
		},
		Sections: []metamodel.SectionDefinition{
			{Key: "treffer", Title: "Treffer", Fields: []string{"source_code", "title", "doc_date", "company_code", "open_object", "entity_key", "indexed_at"}},
			{Key: "text", Title: "Durchsuchter Text", Collapsed: true, Fields: []string{"text"}},
		},
		ListScope:   m.readScope,
		CheckRecord: m.checkEntry,
		Decorate:    m.decorateEntry,
	}
}

func (m *Module) searchRank(ctx context.Context, q string) ([]any, error) {
	ix := m.index()
	if ix == nil {
		return nil, fmt.Errorf("%w: Suchindex nicht geöffnet", sdk.ErrUnavailable)
	}
	mode := crud.SearchParam(ctx, "mode")
	if mode == modeMeaning {
		v := m.vecRankOpt(ctx, ix, q, true)
		m.rememberWords(q, mode, nil)
		return idsAny(v), nil
	}
	if mode == modeWords {
		// genau: alle Begriffe, ohne Sprachmodell und ohne ODER-Stufe
		ft, err := ix.rankOpt(ctx, q, m.cfg.MaxHits, m.cfg.TitleWeight, *m.cfg.Near, false)
		if err != nil {
			return nil, err
		}
		m.rememberWords(q, mode, ft)
		return ft, nil
	}
	// Frage in natürlicher Sprache: Suchbegriffe vom Sprachmodell (rewrite.go). Liegen
	// sie vor, zählt die Frage selbst im Volltext nur, wenn alle Wörter vorkommen (sonst
	// brächten Wörter wie „Frau“ viele Treffer ohne Bezug).
	rw := m.rewrite(ctx, q)
	ft, err := ix.rankOpt(ctx, q, m.cfg.MaxHits, m.cfg.TitleWeight, *m.cfg.Near, rw == nil && !exactQuery(q))
	if err != nil {
		return nil, err
	}
	lists, weights := [][]any{ft}, []float64{1}
	words := append([]any{}, ft...)
	defer func() { m.rememberWords(q, mode, words) }()
	if rw != nil {
		if l, err := ix.rankOpt(ctx, strings.Join(rw.Terms, " "), m.cfg.MaxHits, m.cfg.TitleWeight, *m.cfg.Near, true); err == nil {
			lists, weights = append(lists, l), append(weights, m.cfg.RewriteWeight)
			words = append(words, l...)
		}
		if len(rw.Synonyms) > 0 {
			all := append(append([]string{}, rw.Terms...), rw.Synonyms...)
			if l, err := ix.rankOpt(ctx, strings.Join(all, " "), m.cfg.MaxHits, m.cfg.TitleWeight, *m.cfg.Near, true); err == nil {
				lists, weights = append(lists, l), append(weights, m.cfg.RewriteWeight/2)
				words = append(words, l...)
			}
		}
	}
	if v := m.vecRank(ctx, ix, q); len(v) > 0 {
		lists, weights = append(lists, idsAny(v)), append(weights, m.cfg.VectorWeight)
	}
	return fuse(lists, weights, m.cfg.MaxHits), nil
}

func (m *Module) decorateEntry(ctx context.Context, rec crud.Record) error {
	txt := crud.Str(rec["text"])
	if q := crud.SearchQuery(ctx); q != "" {
		ts := terms(q)
		if rw := m.rewriteOf(q); rw != nil {
			ts = nil // Begriffe des Sprachmodells statt der Wörter der Frage
			for _, t := range append(append([]string{}, rw.Terms...), rw.Synonyms...) {
				ts = append(ts, terms(t)...)
			}
		}
		mode := crud.SearchParam(ctx, "mode")
		id := toInt64(rec["id"])
		word := m.wordHit(q, mode, id)
		h, vec := m.vecHitOf(q, id)
		// gemerkte Vektortreffer derselben Anfrage aus einer anderen Art der Suche zählen nicht
		vec = vec && mode != modeWords && (mode == modeMeaning || !exactQuery(q))
		var found []string
		if word {
			found = append(found, "Wort")
		}
		if vec {
			found = append(found, fmt.Sprintf("≈ %.0f %%", h.sim*100))
		}
		rec["found"] = strings.Join(found, " · ")
		rec["excerpt"] = snippet(txt, ts, m.cfg.ExcerptChars)
		// Treffer nach Bedeutung ohne die Wörter der Suche: Auszug aus dem passenden Abschnitt.
		if vec && (!word || !strings.Contains(crud.Str(rec["excerpt"]), "«")) {
			t := h.text
			if _, rest, ok := strings.Cut(t, "\n"); ok {
				t = strings.ReplaceAll(rest, "\n", " · ") // ohne den Titel davor; Überschriften · Text
			}
			rec["excerpt"] = clip(t, 0, m.cfg.ExcerptChars)
		}
	} else {
		rec["excerpt"] = clip(txt, 0, m.cfg.ExcerptChars)
	}
	if m.cfg.OpenNewTab == nil || *m.cfg.OpenNewTab {
		rec["_link_target"] = "_blank"
	}
	if o, k := crud.Str(rec["open_object"]), crud.Str(rec["entity_key"]); o != "" && k != "" {
		rec["_links"] = map[string]any{"title": "/open/" + url.PathEscape(o) + "/" + url.PathEscape(k)}
	}
	m.mu.RLock()
	name := m.names[crud.Str(rec["source_code"])]
	m.mu.RUnlock()
	if name != "" {
		labels, _ := rec["_labels"].(map[string]any)
		if labels == nil {
			labels = map[string]any{}
		}
		labels["source_code"] = name
		rec["_labels"] = labels
	}
	return nil
}

// --- Rechte: lesen darf, wer das Object der Quelle im Buchungskreis lesen darf ---------

type grant struct {
	all   bool
	codes []string
}

// grants: je aktiver Quelle die Buchungskreise, in denen der Benutzer ihr Object liest.
func (m *Module) grants(ctx context.Context) (map[string]grant, error) {
	srcs, err := m.activeSources(ctx)
	if err != nil {
		return nil, err
	}
	m.remember(srcs)
	out := map[string]grant{}
	for _, s := range srcs {
		g, err := sdk.GrantedCompanyCodes(ctx, s.Object, metamodel.ActionRead)
		if err != nil {
			if errors.Is(err, sdk.ErrNotFound) || errors.Is(err, sdk.ErrUnimplemented) {
				continue
			}
			return nil, err
		}
		if g.None() {
			continue
		}
		out[s.Code] = grant{all: g.All, codes: g.CompanyCodes}
	}
	return out, nil
}

func (m *Module) readScope(ctx context.Context) (string, []any, bool, error) {
	gs, err := m.grants(ctx)
	if err != nil {
		return "", nil, false, err
	}
	if len(gs) == 0 {
		return "", nil, true, nil
	}
	var ors []string
	var args []any
	for code, g := range gs {
		if g.all {
			ors, args = append(ors, "source_code = ?"), append(args, code)
			continue
		}
		in := strings.TrimSuffix(strings.Repeat("?, ", len(g.codes)+1), ", ")
		ors = append(ors, "(source_code = ? AND company_code IN ("+in+"))")
		args = append(args, code, "") // ohne Buchungskreis (z. B. Partner): sichtbar mit Leserecht
		for _, c := range g.codes {
			args = append(args, c)
		}
	}
	return "(" + strings.Join(ors, " OR ") + ")", args, false, nil
}

func (m *Module) checkEntry(ctx context.Context, _ string, rec crud.Record) error {
	gs, err := m.grants(ctx)
	if err != nil {
		return err
	}
	g, ok := gs[crud.Str(rec["source_code"])]
	cc := crud.Str(rec["company_code"])
	if ok && (g.all || cc == "" || containsStr(g.codes, cc)) {
		return nil
	}
	return fmt.Errorf("%w: Treffer %v", sdk.ErrPermissionDenied, rec["id"])
}

func toInt64(v any) int64 {
	switch x := v.(type) {
	case int64:
		return x
	case int:
		return int64(x)
	case float64:
		return int64(x)
	}
	var n int64
	_, _ = fmt.Sscan(crud.Str(v), &n)
	return n
}

func containsStr(xs []string, s string) bool {
	for _, x := range xs {
		if x == s {
			return true
		}
	}
	return false
}

// remember merkt die Bezeichnungen der Quellen (Anzeige der Art).
func (m *Module) remember(srcs []source) {
	names := make(map[string]string, len(srcs))
	for _, s := range srcs {
		names[s.Code] = s.Name
	}
	m.mu.Lock()
	m.names = names
	m.mu.Unlock()
}

// --- Ereignisse und Abgleich ----------------------------------------------------------

// onEvent: Änderung eines Objects – passende Quellen lesen den Datensatz neu
// (im Hintergrund; die Zustellung des Ereignisses wartet nicht darauf).
func (m *Module) onEvent(ctx context.Context, req sdk.Request) (sdk.Response, error) {
	ev, err := events.Decode(req.Payload)
	if err != nil || ev.EntityID == "" || ev.Source == Name {
		return sdk.Response{}, err
	}
	srcs, err := m.activeSources(ctx)
	if err != nil {
		return sdk.Response{}, err
	}
	n := 0
	for _, s := range srcs {
		if s.Object == ev.Object {
			m.enqueue(job{Source: s.Code, Key: ev.EntityID})
			n++
		}
	}
	return sdk.Response{Payload: map[string]any{"queued": n}}, nil
}

// kick: Quelle abgleichen (force: alle Datensätze neu lesen).
func (m *Module) kick(code string, force bool) { m.enqueue(job{Source: code, Force: force}) }

func (m *Module) enqueue(j job) {
	if m.cfg.Sync || m.jobs == nil {
		m.run(systemCtx(), j)
		return
	}
	select {
	case m.jobs <- j:
	default:
		// Warteschlange voll: der nächste Abgleich holt es nach.
		m.log.Warn("Suche: Warteschlange voll", "source", j.Source, "key", j.Key)
	}
}

func systemCtx() context.Context {
	return sdk.WithCall(context.Background(), sdk.CallContext{RequestID: "ftss-" + crud.NewID(), Metadata: map[string]string{"ingress": Name}})
}

// start: eine Goroutine arbeitet die Warteschlange ab und gleicht jede Minute die
// fälligen Quellen ab.
func (m *Module) start() {
	m.jobs = make(chan job, 10000)
	m.stop = make(chan struct{})
	m.startVectors()
	m.wg.Add(1)
	go func() {
		defer m.wg.Done()
		tick := time.NewTicker(time.Minute)
		defer tick.Stop()
		first := time.After(5 * time.Second) // nach dem Start: was noch nie abgeglichen wurde
		for {
			select {
			case <-m.stop:
				return
			case j := <-m.jobs:
				m.run(systemCtx(), j)
			case <-first:
				m.due(systemCtx())
			case <-tick.C:
				m.due(systemCtx())
			}
		}
	}()
}

// due gleicht die Quellen ab, deren Takt abgelaufen ist (ohne Stand: sofort).
func (m *Module) due(ctx context.Context) {
	srcs, err := m.activeSources(ctx)
	if err != nil {
		m.log.WarnContext(ctx, "Suche: Quellen nicht lesbar", "err", err.Error())
		return
	}
	m.remember(srcs)
	ix := m.index()
	for _, s := range srcs {
		last, ok := m.last[s.Code]
		if !ok {
			if at, _, _ := ix.state(ctx, s.Code); at != "" {
				if t, err := time.Parse(time.RFC3339, at); err == nil {
					last, ok = t, true
				}
			}
		}
		if ok && (s.SyncMinutes <= 0 || m.now().Sub(last) < time.Duration(s.SyncMinutes)*time.Minute) {
			continue
		}
		m.run(ctx, job{Source: s.Code})
		select {
		case <-m.stop:
			return
		default:
		}
	}
}

func (m *Module) run(ctx context.Context, j job) {
	ix := m.index()
	if ix == nil {
		return
	}
	src, ok, err := m.sourceByCode(ctx, j.Source)
	if err != nil {
		m.log.WarnContext(ctx, "Suche: Quelle nicht lesbar", "source", j.Source, "err", err.Error())
		return
	}
	if !ok || !src.Active {
		if err := ix.clearSource(ctx, j.Source); err != nil {
			m.log.WarnContext(ctx, "Suche: Einträge nicht entfernt", "source", j.Source, "err", err.Error())
		}
		return
	}
	if j.Key != "" {
		if err := m.refresh(ctx, ix, src, j.Key, ""); err != nil {
			m.log.WarnContext(ctx, "Suche: Datensatz nicht eingelesen", "source", src.Code, "key", j.Key, "err", err.Error())
		}
		return
	}
	if j.Force {
		if err := ix.forget(ctx, src.Code); err != nil {
			m.log.WarnContext(ctx, "Suche: Neuaufbau", "source", src.Code, "err", err.Error())
		}
	}
	n, err := m.syncSource(ctx, ix, src)
	m.last[src.Code] = m.now()
	errText := ""
	if errors.Is(err, errNoObject) {
		errText = fmt.Sprintf("Object %s ist in dieser Installation nicht vorhanden", src.Object)
	} else if err != nil {
		errText = err.Error()
		m.log.WarnContext(ctx, "Suche: Abgleich", "source", src.Code, "err", errText)
	} else if n > 0 {
		m.log.InfoContext(ctx, "Suche: Abgleich", "source", src.Code, "eingelesen", n)
	}
	if err := ix.setState(ctx, src.Code, m.now().UTC().Format(time.RFC3339), errText); err != nil {
		m.log.WarnContext(ctx, "Suche: Stand nicht gespeichert", "source", src.Code, "err", err.Error())
	}
}

func (m *Module) sourceByCode(ctx context.Context, code string) (source, bool, error) {
	res, err := m.db.Query(ctx, `SELECT code, name, object, open_object, read_action, title_fields, text_fields, extra_reads,
		date_field, company_field, sync_minutes, text_max, sort_order, is_active FROM ftss__source WHERE code = ?`, code)
	if err != nil || len(res.Rows) == 0 {
		return source{}, false, err
	}
	rec := crud.Record{}
	for i, c := range res.Columns {
		rec[c] = res.Rows[0][i]
	}
	return sourceOf(rec), true, nil
}

// refresh liest einen Datensatz neu (rowHash: Stand der Zeile aus dem Abgleich).
func (m *Module) refresh(ctx context.Context, ix *index, s source, key, rowHash string) error {
	e, err := m.build(ctx, s, key)
	if errors.Is(err, sdk.ErrNotFound) {
		return ix.remove(ctx, s.Code, key)
	}
	if err != nil {
		return err
	}
	e.RowHash = rowHash
	return ix.put(ctx, e, m.now().UTC().Format(time.RFC3339))
}

// rows sammelt Schlüssel und Zeilenstand eines Datenstroms.
type rows struct {
	keys []string
	cols []string
	out  [][2]string // Schlüssel, Zeilenstand
}

func (r *rows) Header(h sdk.ReadHeader) error {
	r.cols = h.Columns
	r.keys = splitList(strings.ReplaceAll(h.Metadata["keys"], ",", " "))
	return nil
}

func (r *rows) Rows(block [][]any) error {
	for _, row := range block {
		rec := make(map[string]any, len(r.cols))
		parts := make([]string, len(row))
		for i, c := range r.cols {
			rec[c] = row[i]
			parts[i] = crud.Str(row[i])
		}
		r.out = append(r.out, [2]string{keyOf(r.keys, rec), hashOf(parts...)})
	}
	return nil
}

// syncSource: alle Datensätze der Quelle lesen (Übersicht als Datenstrom); geänderte
// neu einlesen, nicht mehr vorhandene entfernen. Liefert die Zahl der eingelesenen.
func (m *Module) syncSource(ctx context.Context, ix *index, s source) (int, error) {
	var r rows
	if _, err := m.services.Read(ctx, s.Object, "list", map[string]any{"query": map[string]any{}}, &r); err != nil {
		if errors.Is(err, sdk.ErrUnimplemented) {
			// Object gibt es in dieser Installation nicht (z. B. Recht in der Privat-Ausprägung).
			return 0, errNoObject
		}
		return 0, fmt.Errorf("%s.list: %w", s.Object, err)
	}
	if len(r.keys) == 0 {
		return 0, fmt.Errorf("%s.list: Datenstrom ohne Schlüssel", s.Object)
	}
	have, err := ix.hashes(ctx, s.Code)
	if err != nil {
		return 0, err
	}
	n := 0
	var errs []error
	seen := make(map[string]bool, len(r.out))
	for _, kr := range r.out {
		key, rh := kr[0], kr[1]
		seen[key] = true
		if old, ok := have[key]; ok && old[0] == rh {
			continue
		}
		if err := m.refresh(ctx, ix, s, key, rh); err != nil {
			if len(errs) < 5 {
				errs = append(errs, fmt.Errorf("%s: %w", key, err))
			}
			continue
		}
		n++
		select {
		case <-m.stop:
			return n, errors.New("abgebrochen (Modul beendet)")
		default:
		}
	}
	for key := range have {
		if !seen[key] {
			if err := ix.remove(ctx, s.Code, key); err != nil {
				return n, err
			}
		}
	}
	return n, errors.Join(errs...)
}

// errNoObject: Object der Quelle fehlt (Modul nicht installiert) – kein Fehler im Protokoll.
var errNoObject = errors.New("Object nicht vorhanden")

// rebuildAction: „Neu aufbauen“ an einer Quelle.
func (m *Module) rebuildAction(ctx context.Context, req sdk.Request) (sdk.Response, error) {
	var in struct {
		ID string `json:"id"`
	}
	if err := sdk.Decode(req.Payload, &in); err != nil || in.ID == "" {
		return sdk.Response{}, fmt.Errorf("%w: id fehlt", sdk.ErrInvalidArgument)
	}
	m.kick(in.ID, true)
	msg := fmt.Sprintf("Quelle %s: Neuaufbau gestartet", in.ID)
	if m.cfg.Sync {
		msg = fmt.Sprintf("Quelle %s neu aufgebaut", in.ID)
	}
	return sdk.Response{Payload: map[string]any{"message": msg}}, nil
}
