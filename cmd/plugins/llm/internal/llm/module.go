// Package llm ist das Modul „Sprachmodell“: lokale Sprachmodelle für andere Module.
//
//   - Modelle (LlmModel, Einstellung): je Modell Zweck (Vektoren oder Antworten), Datei
//     mit Herkunft und Prüfsumme, Kontextlänge, Threads, weitere Startparameter. Jedes
//     aktive Modell läuft in einem eigenen llama-server (Unterprozess auf 127.0.0.1,
//     freier Port, zufälliger Schlüssel je Start), den das Modul startet, überwacht,
//     bei Absturz neu startet und beim Herunterfahren beendet.
//   - Schnittstelle (Llm): embed (Texte → Vektoren), chat (Nachrichten → Antwort),
//     status (Zustand der Modelle). Andere Module rufen sie über den Host; nur dieses
//     Modul kennt Port und Schlüssel der Server.
//
// llama.cpp ist je Plattform eingebettet (internal/llamacpp, nur das Archiv der eigenen
// Plattform) und wird nach data/llm ausgepackt. Die Modelldateien sind nicht eingebettet:
// Das Modul lädt sie einmal nach data/models (Prüfsumme) und nutzt sie über alle
// Stände hinweg.
package llm

import (
	"context"
	"embed"
	"fmt"
	"log/slog"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"sync"

	"github.com/coremesh-labs/coremesh/pkg/sdk"
	"github.com/coremesh-labs/coremesh/pkg/sdk/crud"
	"github.com/coremesh-labs/coremesh/pkg/sdk/metamodel"
	"github.com/coremesh-labs/coremesh/pkg/sdk/module"
)

// Name ist der Namensraum des Moduls (/m/llm).
const Name = "llm"

const (
	modelObject     = "LlmModel"
	serviceObject   = "Llm"
	dashboardObject = "LlmDashboard"

	purposeEmbed = "EMBEDDING"
	purposeChat  = "CHAT"

	tText = metamodel.TypeText
	tNum  = metamodel.TypeNumber
	tBool = metamodel.TypeBoolean
	tSel  = metamodel.TypeSelect
	tArea = metamodel.TypeTextarea
)

// settings: settings.modules.llm der Plugin-Konfiguration.
type settings struct {
	// Dir: Arbeitsverzeichnis (ausgepacktes llama.cpp, PID-Dateien), relativ zum Host.
	Dir string `json:"dir"`
	// ModelsDir: Ablage der Modelldateien (überlebt Updates), relativ zum Host.
	ModelsDir string `json:"models_dir"`
	// ServerPath: eigener llama-server statt des eingebetteten (leer = eingebettet).
	ServerPath string `json:"server_path"`
	// Threads: Standard für Modelle ohne eigene Angabe (0 = Hälfte der Prozessorkerne).
	Threads int `json:"threads"`
	// Download: Modelldateien selbst laden (sonst nur vorhandene Dateien nutzen).
	Download *bool `json:"download"`
	// Autostart: aktive Modelle beim Start des Moduls starten (Tests: aus).
	Autostart *bool `json:"autostart"`
	// Shared: gemeinsamer Dienst aller Installationen des Rechners (Standard); false = eigene
	// Server je Modell.
	Shared *bool `json:"shared"`
	// SharedDir: Verzeichnis des gemeinsamen Dienstes (leer = ~/.local/share/coremesh/llm o. ä.).
	SharedDir string `json:"shared_dir"`
	// ModelsMax: gemeinsamer Dienst – höchstens so viele Modelle zugleich geladen (Standard 3).
	ModelsMax *int `json:"models_max"`
	// MemoryMarginMB: gemeinsamer Dienst – so viel Grafikspeicher (MiB) bleibt frei; reicht er
	// nicht, entlädt der Dienst das am längsten unbenutzte Modell (Standard 1024, 0 = aus).
	MemoryMarginMB *int `json:"memory_margin_mb"`
}

func (c settings) modelsMax() int {
	if c.ModelsMax == nil || *c.ModelsMax < 0 {
		return 3
	}
	return *c.ModelsMax
}

func (c settings) memoryMargin() int {
	if c.MemoryMarginMB == nil || *c.MemoryMarginMB < 0 {
		return 1024
	}
	return *c.MemoryMarginMB
}

// Module ist das Modul Sprachmodell.
type Module struct {
	db  module.DB
	log *slog.Logger
	cfg settings
	set *crud.Set

	mu      sync.Mutex
	runners map[string]*runner // je Modell
	server  string             // Pfad des llama-server ("" = noch nicht ausgepackt)
	devices []string           // Grafik, die llama.cpp erkennt (--list-devices), z. B. „AMD Radeon 780M Graphics“
	srvErr  error
	closed  bool
	shared  *sharedSvc // gemeinsamer Dienst (nil = eigene Server)
}

var (
	_ module.Module         = (*Module)(nil)
	_ module.SchemaProvider = (*Module)(nil)
	_ module.Translator     = (*Module)(nil)
)

// New erzeugt das Modul.
func New() *Module {
	m := &Module{runners: map[string]*runner{}}
	m.set = crud.NewSet(m.modelEntity())
	return m
}

func (m *Module) Descriptor() module.Descriptor {
	return module.Descriptor{Name: Name, Title: "Sprachmodell", Icon: "icon-cpu",
		Description: "Lokale Sprachmodelle (llama.cpp) für Vektoren und Antworten anderer Module"}
}

func (m *Module) RegisterRoutes(r *module.Router) {
	m.set.Register(r, "Einstellungen")
	r.Menu(metamodel.MenuSettings, modelObject)
	r.Object(serviceObject).
		Handle("embed", m.embedAction).
		Handle("chat", m.chatAction).
		Handle("status", m.statusAction)
	r.Object(dashboardObject).Handle("status", m.dashboardAction)
	r.Dashboard(dashboardObject, "status")
}

func (m *Module) Initialize(ctx context.Context, env module.Env) error {
	m.db, m.log = env.DB, env.Log
	if err := env.Config(&m.cfg); err != nil {
		return err
	}
	if m.cfg.Dir == "" {
		m.cfg.Dir = filepath.Join("data", "llm")
	}
	if m.cfg.ModelsDir == "" {
		m.cfg.ModelsDir = filepath.Join("data", "models")
	}
	for _, p := range []*string{&m.cfg.Dir, &m.cfg.ModelsDir, &m.cfg.ServerPath} {
		if *p != "" {
			if abs, err := filepath.Abs(*p); err == nil {
				*p = abs
			}
		}
	}
	if m.cfg.Threads <= 0 {
		m.cfg.Threads = max(1, runtime.NumCPU()/2)
	}
	m.set.Bind(env.DB)
	if on(m.cfg.Shared, true) {
		dir := m.cfg.SharedDir
		if dir == "" {
			dir = defaultSharedDir()
		}
		if dir == "" {
			m.log.WarnContext(ctx, "Sprachmodell: Heimverzeichnis unbekannt – kein gemeinsamer Dienst, eigene Server (Einstellung shared_dir setzen)")
		} else {
			if abs, err := filepath.Abs(dir); err == nil {
				dir = abs
			}
			m.shared = newShared(m, dir)
		}
	}
	if on(m.cfg.Autostart, true) {
		if m.shared != nil {
			m.shared.start()
		}
		go m.reconcile()
	}
	if m.shared != nil {
		m.log.InfoContext(ctx, "Modul bereit", "dir", m.cfg.Dir, "gemeinsam", m.shared.dir)
	} else {
		m.log.InfoContext(ctx, "Modul bereit", "dir", m.cfg.Dir, "models", m.cfg.ModelsDir)
	}
	return nil
}

func (m *Module) Shutdown(ctx context.Context) error {
	m.mu.Lock()
	m.closed = true
	rs := m.runners
	m.runners = map[string]*runner{}
	m.mu.Unlock()
	if m.shared != nil {
		m.shared.close()
	}
	var wg sync.WaitGroup
	for _, r := range rs {
		wg.Add(1)
		go func() { defer wg.Done(); r.stop() }()
	}
	wg.Wait()
	return nil
}

func (m *Module) Schema() module.Schema {
	return module.Schema{HCL: schemaHCL, Seed: []sdk.SchemaSeed{seedModels}}
}

//go:embed i18n/*.json
var i18nFiles embed.FS

var translations = module.MustLoadTranslations(i18nFiles, "i18n")

func (m *Module) Translations() metamodel.Translations { return translations }

func on(b *bool, def bool) bool {
	if b == nil {
		return def
	}
	return *b
}

// --- Katalog Modelle --------------------------------------------------------------------

const schemaHCL = `
table "llm__model" {
  schema = schema.main
  column "code"         { type = text }
  column "name"         { type = text }
  column "purpose"      { type = text }
  column "url"          {
    type = text
    null = true
  }
  column "sha256"       {
    type = text
    null = true
  }
  column "file_name"    { type = text }
  column "mmproj_file"  {
    type = text
    null = true
  }
  column "mmproj_url"   {
    type = text
    null = true
  }
  column "mmproj_sha256" {
    type = text
    null = true
  }
  column "size_mb"      {
    type = integer
    null = true
  }
  column "ctx_size"     {
    type = integer
    null = true
  }
  column "threads"      {
    type = integer
    null = true
  }
  column "parallel"     {
    type = integer
    null = true
  }
  column "pooling"      {
    type = text
    null = true
  }
  column "query_prefix" {
    type = text
    null = true
  }
  column "extra_args"   {
    type = text
    null = true
  }
  column "gpu"          {
    type = text
    null = true
  }
  column "idle_minutes" {
    type = integer
    null = true
  }
  column "license"      {
    type = text
    null = true
  }
  column "sort_order"   {
    type = integer
    null = true
  }
  column "is_active"    {
    type    = boolean
    default = true
  }
  primary_key { columns = [column.code] }
}
`

var purposes = []metamodel.Option{
	{Value: purposeEmbed, Label: "Vektoren (Suche nach Bedeutung)"},
	{Value: purposeChat, Label: "Antworten"},
}

const (
	gpuAuto = "AUTO"
	gpuOff  = "OFF"
)

var gpuModes = []metamodel.Option{
	{Value: gpuAuto, Label: "Grafik, wenn vorhanden"},
	{Value: gpuOff, Label: "nur Prozessor"},
}

var codeRe = regexp.MustCompile(`^[A-Z][A-Z0-9_]{0,31}$`)
var shaRe = regexp.MustCompile(`^[0-9a-f]{64}$`)
var fileRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]*\.gguf$`)

func (m *Module) modelEntity() *crud.Entity {
	return &crud.Entity{
		Object: modelObject, Title: "Modelle", Icon: "icon-cpu", Table: "llm__model", Section: "Einstellungen", Customizing: true,
		Keys: []string{"code"}, Order: "sort_order, code", StatusField: "is_active", TitleField: "name",
		Search: []string{"code", "name", "file_name"},
		Fields: []crud.Field{
			{Key: "code", Label: "Schlüssel", Type: tText, Required: true, Listable: true, Immutable: true,
				Help: "Großbuchstaben, Ziffern und _, z. B. QWEN3_4B. Andere Module nennen das Modell mit diesem Schlüssel."},
			{Key: "name", Label: "Bezeichnung", Type: tText, Required: true, Listable: true},
			{Key: "purpose", Label: "Zweck", Type: tSel, Required: true, Listable: true, Options: purposes,
				Help: "Vektoren: macht aus Text Zahlenreihen für die Suche nach Bedeutung. Antworten: schreibt Text (Zusammenfassungen, Vorschläge, Antworten aus Unterlagen). Ohne Angabe eines Modells nimmt ein Aufruf das erste aktive Modell des Zwecks."},
			{Key: "file_name", Label: "Datei", Type: tText, Required: true, Wide: true,
				Help: "Name der Modelldatei (GGUF) in der Ablage der Modelle (Einstellung models_dir, Standard data/models)."},
			{Key: "url", Label: "Herkunft (URL)", Type: tText, Wide: true,
				Help: "Fehlt die Datei, lädt das Modul sie einmal von hier. Leer = die Datei muss schon in der Ablage liegen."},
			{Key: "sha256", Label: "Prüfsumme (SHA-256)", Type: tText, Wide: true,
				Help: "Die geladene Datei muss diese Prüfsumme haben, sonst wird sie verworfen. Leer = keine Prüfung (nicht empfohlen)."},
			{Key: "mmproj_file", Label: "Bilddatei (mmproj)", Type: tText, Wide: true,
				Help: "Nur für Modelle, die Bilder lesen (z. B. Qwen3.5, Qwen3-VL): Name der Zusatzdatei für Bilder (GGUF) in der Ablage der Modelle. Leer = das Modell liest nur Text."},
			{Key: "mmproj_url", Label: "Herkunft Bilddatei (URL)", Type: tText, Wide: true, Help: "Fehlt die Bilddatei, lädt das Modul sie einmal von hier."},
			{Key: "mmproj_sha256", Label: "Prüfsumme Bilddatei (SHA-256)", Type: tText, Wide: true},
			{Key: "size_mb", Label: "Größe (MB)", Type: tNum, Listable: true, Help: "Nur zur Information: so viel Speicherplatz und etwa so viel Arbeitsspeicher braucht das Modell."},
			{Key: "license", Label: "Lizenz", Type: tText, Listable: true},
			{Key: "ctx_size", Label: "Kontextlänge (Tokens)", Type: tNum,
				Help: "So viel Text (Frage, Unterlagen und Antwort zusammen) verarbeitet das Modell auf einmal. Mehr braucht mehr Arbeitsspeicher. Leer = 8192."},
			{Key: "threads", Label: "Threads", Type: tNum,
				Help: "So viele Prozessorkerne rechnen für dieses Modell. Leer = Einstellung threads (Standard: die Hälfte der Kerne), damit die übrige Anwendung flüssig bleibt."},
			{Key: "parallel", Label: "Gleichzeitige Anfragen", Type: tNum, Help: "So viele Anfragen bearbeitet der Server zugleich; weitere warten. Leer = 1."},
			{Key: "pooling", Label: "Zusammenfassung der Vektoren", Type: tText,
				Help: "Nur für Vektoren: wie aus den Wortstücken ein Vektor wird (mean, cls, last). Qwen3-Embedding braucht last. Leer = Vorgabe des Modells."},
			{Key: "query_prefix", Label: "Anweisung vor Suchanfragen", Type: tArea, Wide: true,
				Help: "Nur für Vektoren: Text, der vor eine Suchanfrage gesetzt wird (nicht vor die Unterlagen). Manche Modelle (z. B. Qwen3-Embedding) finden damit besser."},
			{Key: "gpu", Label: "Grafik", Type: tSel, Options: gpuModes,
				Help: "Grafik, wenn vorhanden: das Modell rechnet auf der Grafik (Vulkan, z. B. die im Prozessor eingebaute Radeon), sonst auf dem Prozessor. Das ist meist schneller und hält den Prozessor für die übrige Anwendung frei. Nur Prozessor: wenn die Grafik Fehler macht oder für anderes gebraucht wird. Leer = Grafik, wenn vorhanden. Welche Grafik erkannt wurde, steht unter Zustand."},
			{Key: "idle_minutes", Label: "Entladen nach Ruhezeit (Minuten)", Type: tNum,
				Help: "Braucht niemand das Modell so viele Minuten, gibt es den Arbeitsspeicher frei; die nächste Anfrage lädt es wieder (einige Sekunden). Sinnvoll für Antworten, die selten gebraucht werden. Leer = bleibt geladen."},
			{Key: "extra_args", Label: "Weitere Startparameter", Type: tText, Wide: true,
				Help: "Weitere Parameter für llama-server, mit Leerzeichen getrennt, z. B. -ub 2048. Host, Port, Schlüssel und Modell setzt das Modul selbst."},
			{Key: "sort_order", Label: "Reihenfolge", Type: tNum},
			{Key: "is_active", Label: "Aktiv", Type: tBool, Listable: true, ReadOnly: true,
				Help: "Aktive Modelle lädt und startet das Modul; inaktive werden beendet."},
			{Key: "state", Label: "Zustand", Type: tText, Listable: true, ReadOnly: true, Virtual: true},
			{Key: "state_text", Label: "Meldung", Type: tText, ReadOnly: true, Virtual: true, Wide: true},
		},
		Sections: []metamodel.SectionDefinition{
			{Key: "modell", Title: "Modell", Fields: []string{"code", "name", "purpose", "license", "sort_order", "is_active"}},
			{Key: "datei", Title: "Datei", Fields: []string{"file_name", "url", "sha256", "size_mb", "mmproj_file", "mmproj_url", "mmproj_sha256"}},
			{Key: "betrieb", Title: "Betrieb", Fields: []string{"ctx_size", "threads", "parallel", "pooling", "query_prefix", "gpu", "idle_minutes", "extra_args"}},
			{Key: "zustand", Title: "Zustand", Fields: []string{"state", "state_text"}},
		},
		Actions: []crud.Action{
			{ActionConfig: metamodel.ActionConfig{Name: "restart", Kind: metamodel.KindCustom, Label: "Neu starten", Record: true},
				Handle: m.restartAction},
		},
		Validate: func(_ context.Context, rec, _ crud.Record) error {
			if !codeRe.MatchString(crud.Str(rec["code"])) {
				return fmt.Errorf("%w: Schlüssel %q: Großbuchstaben, Ziffern und _", sdk.ErrInvalidArgument, rec["code"])
			}
			if g := crud.Str(rec["gpu"]); g != "" && g != gpuAuto && g != gpuOff {
				return fmt.Errorf("%w: Grafik %q unbekannt", sdk.ErrInvalidArgument, g)
			}
			if p := crud.Str(rec["purpose"]); p != purposeEmbed && p != purposeChat {
				return fmt.Errorf("%w: Zweck %q unbekannt", sdk.ErrInvalidArgument, p)
			}
			if !fileRe.MatchString(crud.Str(rec["file_name"])) {
				return fmt.Errorf("%w: Datei %q: nur Name einer .gguf-Datei, ohne Verzeichnis", sdk.ErrInvalidArgument, rec["file_name"])
			}
			if f := crud.Str(rec["mmproj_file"]); f != "" && !fileRe.MatchString(f) {
				return fmt.Errorf("%w: Bilddatei %q: nur Name einer .gguf-Datei, ohne Verzeichnis", sdk.ErrInvalidArgument, f)
			}
			for _, k := range []string{"sha256", "mmproj_sha256"} {
				if s := strings.ToLower(strings.TrimSpace(crud.Str(rec[k]))); s != "" && !shaRe.MatchString(s) {
					return fmt.Errorf("%w: Prüfsumme: 64 Zeichen 0–9, a–f", sdk.ErrInvalidArgument)
				}
			}
			for _, k := range []string{"url", "mmproj_url"} {
				if u := crud.Str(rec[k]); u != "" && !strings.HasPrefix(u, "https://") {
					return fmt.Errorf("%w: Herkunft: nur https://", sdk.ErrInvalidArgument)
				}
			}
			for _, a := range strings.Fields(crud.Str(rec["extra_args"])) {
				if reserved[a] {
					return fmt.Errorf("%w: Startparameter %s setzt das Modul selbst", sdk.ErrInvalidArgument, a)
				}
			}
			return nil
		},
		AfterCreate: func(ctx context.Context, _ crud.Record) error { m.kick(ctx); return nil },
		AfterUpdate: func(ctx context.Context, _ crud.Record) error { m.kick(ctx); return nil },
		Decorate: func(_ context.Context, rec crud.Record) error {
			st, msg := m.stateOf(crud.Str(rec["code"]), toBool(rec["is_active"]))
			rec["state"], rec["state_text"] = st, msg
			return nil
		},
	}
}

// reserved: Startparameter, die das Modul selbst setzt.
var reserved = map[string]bool{"-m": true, "--model": true, "--host": true, "--port": true, "--api-key": true,
	"--api-key-file": true, "--mmproj": true, "-mm": true, "-hf": true, "--hf-repo": true, "-mu": true, "--model-url": true}

// seedModels: Vorschlagswerte (nur fehlende Einträge). Qwen von Alibaba, Apache 2.0:
// Vektoren mit Qwen3-Embedding 0.6B (Q8_0, offizielle Datei von Qwen), Antworten mit
// Qwen3.5 4B (Q4_K_M, liest auch Bilder; GGUF von unsloth, da Qwen selbst keins anbietet)
// – passt auf Rechner mit 8–16 GB Arbeitsspeicher ohne Grafikkarte.
var seedModels = sdk.SchemaSeed{Table: "llm__model", Rows: []map[string]any{
	{"code": "QWEN3_EMBED_06B", "name": "Qwen3-Embedding 0.6B", "purpose": purposeEmbed, "file_name": "Qwen3-Embedding-0.6B-Q8_0.gguf",
		"url":    "https://huggingface.co/Qwen/Qwen3-Embedding-0.6B-GGUF/resolve/main/Qwen3-Embedding-0.6B-Q8_0.gguf",
		"sha256": "06507c7b42688469c4e7298b0a1e16deff06caf291cf0a5b278c308249c3e439", "size_mb": 610, "license": "Apache-2.0",
		"ctx_size": 4096, "parallel": 2, "pooling": "last", "extra_args": "-ub 2048 -b 2048", "gpu": gpuAuto,
		"query_prefix": "Instruct: Given a search query, retrieve relevant passages that answer the query\nQuery: ",
		"sort_order":   10, "is_active": true},
	{"code": "QWEN35_4B", "name": "Qwen3.5 4B", "purpose": purposeChat, "file_name": "Qwen3.5-4B-Q4_K_M.gguf",
		"url":    "https://huggingface.co/unsloth/Qwen3.5-4B-GGUF/resolve/main/Qwen3.5-4B-Q4_K_M.gguf",
		"sha256": "00fe7986ff5f6b463e62455821146049db6f9313603938a70800d1fb69ef11a4", "size_mb": 3256, "license": "Apache-2.0",
		"mmproj_file": "mmproj-Qwen3.5-4B-F16.gguf", "mmproj_url": "https://huggingface.co/unsloth/Qwen3.5-4B-GGUF/resolve/main/mmproj-F16.gguf",
		"mmproj_sha256": "cd88edcf8d031894960bb0c9c5b9b7e1fea6ebee02b9f7ce925a00d12891f864",
		"ctx_size":      8192, "parallel": 1, "idle_minutes": 10, "sort_order": 20, "is_active": true, "gpu": gpuAuto},
}}

// model: ein Eintrag des Katalogs.
type model struct {
	Code, Name, Purpose, URL, SHA, File, Pooling, Prefix, Extra string
	MMFile, MMURL, MMSHA                                        string // Bilddatei (mmproj)
	GPU                                                         string // AUTO (auch leer) oder OFF
	Ctx, Threads, Parallel                                      int
	Idle                                                        int // Minuten bis zum Entladen (0 = bleibt geladen)
	Active                                                      bool
}

// key: alles, was einen Neustart des Servers verlangt.
func (x model) key() string {
	return strings.Join([]string{x.Purpose, x.URL, x.SHA, x.File, x.Pooling, x.Extra, x.MMFile, x.MMURL, x.MMSHA, x.GPU,
		fmt.Sprint(x.Ctx, " ", x.Threads, " ", x.Parallel, " ", x.Idle)}, "\x00")
}

func (m *Module) models(ctx context.Context) ([]model, error) {
	res, err := m.db.Query(ctx, `SELECT code, name, purpose, url, sha256, file_name, pooling, query_prefix, extra_args,
		ctx_size, threads, parallel, is_active, mmproj_file, mmproj_url, mmproj_sha256, gpu, idle_minutes FROM llm__model ORDER BY sort_order, code`)
	if err != nil {
		return nil, err
	}
	out := make([]model, 0, len(res.Rows))
	for _, r := range res.Rows {
		x := model{Code: crud.Str(r[0]), Name: crud.Str(r[1]), Purpose: crud.Str(r[2]), URL: crud.Str(r[3]),
			SHA: strings.ToLower(strings.TrimSpace(crud.Str(r[4]))), File: crud.Str(r[5]), Pooling: crud.Str(r[6]),
			Prefix: crud.Str(r[7]), Extra: crud.Str(r[8]), Ctx: toInt(r[9]), Threads: toInt(r[10]), Parallel: toInt(r[11]),
			Active: toBool(r[12]), MMFile: crud.Str(r[13]), MMURL: crud.Str(r[14]), MMSHA: strings.ToLower(strings.TrimSpace(crud.Str(r[15]))), GPU: crud.Str(r[16]), Idle: max(0, toInt(r[17]))}
		if x.GPU != gpuOff {
			x.GPU = gpuAuto
		}
		if x.Ctx <= 0 {
			x.Ctx = 8192
		}
		if x.Threads <= 0 {
			x.Threads = m.cfg.Threads
		}
		if x.Parallel <= 0 {
			x.Parallel = 1
		}
		out = append(out, x)
	}
	return out, nil
}

func toInt(v any) int {
	switch x := v.(type) {
	case int64:
		return int(x)
	case int:
		return x
	case float64:
		return int(x)
	case nil:
		return 0
	}
	var n int
	_, _ = fmt.Sscan(crud.Str(v), &n)
	return n
}

func toBool(v any) bool {
	switch x := v.(type) {
	case bool:
		return x
	case int64:
		return x != 0
	case int:
		return x != 0
	}
	s := strings.ToLower(crud.Str(v))
	return s == "true" || s == "1" || s == "t"
}
