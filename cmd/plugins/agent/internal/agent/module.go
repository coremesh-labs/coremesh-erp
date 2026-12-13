// Package agent ist das Modul „Agent“: Fragen an die Unterlagen in eigenen Worten.
//
//   - Einsatzstellen (AgentProfile): Planer (KI-Dienst des Moduls ai mit Modell und
//     Denktiefe), Ausführer (lokales Modell des Moduls llm), Module im Blick, was hinausgehen
//     darf (NUR_LOKAL, AUSZUEGE, VOLL), Grenzen.
//   - Freigaben (AgentRule): Module/Objects sperren, Felder, die nie hinausgehen.
//   - Preise (AgentPrice): je Dienst und Modell, für Kosten und Budget.
//   - Läufe (AgentRun mit AgentStep und AgentSource): Frage, Schritte, Ergebnis, Fundstellen,
//     Token und Kosten.
//   - Gespräche (AgentChat mit AgentMessage, seit 0.2.0): jede Nachricht der Person startet
//     eine Runde (ein Lauf); Schritte erscheinen als Zeilen im Verlauf, live über UiEvents
//     (Abschnitt „Verlauf“ der Weboberfläche). Der Planer bekommt den bisherigen Verlauf mit,
//     soweit die Stufe es erlaubt (AUSZUEGE: Antworten gekürzt auf excerpt_chars).
//
// Ablauf: Der Planer (gehostet) zerlegt die Frage in Etappen aus Schritten; jeder Schritt
// arbeitet in einem Modul. Das lokale Modell führt die Schritte mit wenigen festen Werkzeugen
// aus (suchen, liste, anzeigen, lesen, ansehen – Aktionen der Module über den Host, im Namen der
// fragenden Person). Hinaus geht nur, was die Stufe der Einsatzstelle erlaubt: bei AUSZUEGE
// Kurzfassungen, Fundstellen und Werte der Schritte, nie ganze Unterlagen. Mit NUR_LOKAL
// beantwortet ein fester Ablauf (suchen → lesen → antworten) die Frage ganz im Haus.
package agent

import (
	"context"
	"embed"
	"log/slog"
	"sync"

	"github.com/coremesh-labs/coremesh/pkg/sdk"
	"github.com/coremesh-labs/coremesh/pkg/sdk/crud"
	"github.com/coremesh-labs/coremesh/pkg/sdk/metamodel"
	"github.com/coremesh-labs/coremesh/pkg/sdk/module"
)

// Name ist der Namensraum des Moduls (/m/agent).
const Name = "agent"

const (
	profileObject = "AgentProfile"
	ruleObject    = "AgentRule"
	priceObject   = "AgentPrice"
	runObject     = "AgentRun"
	stepObject    = "AgentStep"
	sourceObject  = "AgentSource"

	// Dienste anderer Module
	aiObject   = "Ai"
	llmObject  = "Llm"
	ftssObject = "FtssEntry"
	catalog    = sdk.ObjectCatalog

	tText = metamodel.TypeText
	tNum  = metamodel.TypeNumber
	tBool = metamodel.TypeBoolean
	tSel  = metamodel.TypeSelect
	tArea = metamodel.TypeTextarea
	tMD   = metamodel.TypeMarkdown
)

// Stufen: was hinausgehen darf.
const (
	levelLocal    = "NUR_LOKAL"
	levelExcerpts = "AUSZUEGE"
	levelFull     = "VOLL"

	execLocal  = "LOKAL"  // Ausführer: Sprachmodell im Haus (Llm.chat)
	execHosted = "DIENST" // Ausführer: KI-Dienst (Ai.chat) – nur bei Stufe Voll
)

// Speicherdauer des festen Anfangs beim Anbieter (Ai.chat cache_ttl).
const (
	ttlShort = "5m"
	ttlHour  = "1h"
)

// Status eines Laufs.
const (
	stRunning  = "LAEUFT"
	stDone     = "FERTIG"
	stError    = "FEHLER"
	stCanceled = "ABGEBROCHEN"
)

// Arten des Ergebnisses.
const (
	kindAnswer  = "ANTWORT"
	kindSources = "FUNDSTELLEN"
	kindTable   = "TABELLE"
	kindPropose = "VORSCHLAG" // Änderungen, die die Person bestätigt
	kindAsk     = "FRAGE"     // Rückfrage an die Person (Gespräch: Antworten zum Anklicken)
)

// settings: settings.modules.agent der Plugin-Konfiguration.
type settings struct {
	// BudgetMonth: Kosten des Planers je Kalendermonat in Euro, alle Personen zusammen
	// (0 = ohne Grenze). Ist es erreicht, startet kein Lauf mit gehostetem Planer mehr.
	BudgetMonth float64 `json:"budget_month_eur"`
	// USDEUR: Umrechnung der Preise (Katalog in US-Dollar) in Euro.
	USDEUR float64 `json:"usd_eur"`
	// Profile: Einsatzstelle ohne Angabe beim Fragen.
	Profile string `json:"default_profile"`
	// GuideProfile: Einsatzstelle für „Vom Agenten vorbereiten“ (Vorgabe ABLAGE, sonst default_profile).
	GuideProfile string `json:"guide_profile"`
	// Sync (Tests): Lauf in der Anfrage statt im Hintergrund.
	Sync bool `json:"sync"`
}

// Module ist das Modul Agent.
type Module struct {
	db       module.DB
	services module.Services
	log      *slog.Logger
	cfg      settings
	set      *crud.Set

	mu       sync.Mutex
	cancels  map[int64]context.CancelFunc // laufende Läufe
	lastID   int64
	lastChat int64

	guideSlots chan struct{} // geführte Abläufe gleichzeitig

	stop chan struct{} // Zeitgeber (cleanup.go)
	wg   sync.WaitGroup
}

var (
	_ module.Module         = (*Module)(nil)
	_ module.SchemaProvider = (*Module)(nil)
	_ module.Translator     = (*Module)(nil)
)

// New erzeugt das Modul.
func New() *Module {
	m := &Module{cancels: map[int64]context.CancelFunc{}, guideSlots: make(chan struct{}, maxGuideRuns)}
	m.set = crud.NewSet(m.chatEntity(), m.runEntity(), m.stepEntity(), m.sourceEntity(), m.profileEntity(), m.ruleEntity(), m.priceEntity(), m.messageEntity())
	return m
}

func (m *Module) Descriptor() module.Descriptor {
	return module.Descriptor{Name: Name, Title: "Agent", Icon: "icon-message-circle",
		Description: "Fragen an die Unterlagen in eigenen Worten: gehostet geplant, lokal ausgeführt, mit Fundstellen"}
}

func (m *Module) RegisterRoutes(r *module.Router) {
	m.set.Register(r, "Agent")
	r.Menu(metamodel.MenuPosition, stepObject, sourceObject, messageObject)
	r.Menu(metamodel.MenuSettings, profileObject, ruleObject, priceObject)
	r.Object(setupObject).Customizing().Handle(cleanupAction, m.cleanupAction)
	r.Command(metamodel.CommandDefinition{Name: "cleanup", Object: setupObject, Action: cleanupAction,
		Description: "Alte Gespräche jetzt löschen (sonst alle 6 Stunden): ohne Haken „Aufbewahren“, Frist an der Einsatzstelle"})
	r.RecordAction(chatObject, startAction, "Agent fragen …")
}

func (m *Module) Initialize(ctx context.Context, env module.Env) error {
	m.db, m.services, m.log = env.DB, env.Services, env.Log
	if err := env.Config(&m.cfg); err != nil {
		return err
	}
	if m.cfg.USDEUR <= 0 {
		m.cfg.USDEUR = 0.86
	}
	if m.cfg.Profile == "" {
		m.cfg.Profile = "FRAGE"
	}
	if m.cfg.GuideProfile == "" {
		m.cfg.GuideProfile = "ABLAGE"
	}
	m.set.Bind(env.DB)
	// Läufe, die beim Beenden noch liefen, gelten als abgebrochen.
	if _, err := m.db.Exec(ctx, `UPDATE agent__run SET status = ?, message = ? WHERE status = ?`,
		stCanceled, "beim Neustart des Moduls abgebrochen", stRunning); err != nil {
		m.log.WarnContext(ctx, "offene Läufe nicht abgeschlossen", "err", err)
	}
	if _, err := m.db.Exec(ctx, `UPDATE agent__chat SET status = ?, current_run = NULL WHERE status = ?`, chatReady, chatBusy); err != nil {
		m.log.WarnContext(ctx, "offene Gespräche nicht freigegeben", "err", err)
	}
	m.startTimer()
	m.log.InfoContext(ctx, "Modul bereit", "budget_eur", m.cfg.BudgetMonth, "profil", m.cfg.Profile)
	return nil
}

func (m *Module) Shutdown(context.Context) error {
	m.stopTimer()
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, c := range m.cancels {
		c()
	}
	return nil
}

func (m *Module) Schema() module.Schema {
	return module.Schema{HCL: schemaHCL, Seed: []sdk.SchemaSeed{seedProfiles, seedRules, seedPrices}}
}

//go:embed i18n/*.json
var i18nFiles embed.FS

var translations = module.MustLoadTranslations(i18nFiles, "i18n")

func (m *Module) Translations() metamodel.Translations { return translations }

const schemaHCL = `
table "agent__profile" {
  schema = schema.main
  column "code"            { type = text }
  column "name"            { type = text }
  column "level"           { type = text }
  column "planner"         {
    type = text
    null = true
  }
  column "planner_model"   {
    type = text
    null = true
  }
  column "effort"          {
    type = text
    null = true
  }
  column "executor_model"  {
    type = text
    null = true
  }
  column "cache_ttl"       {
    type = text
    null = true
  }
  column "keep_days"       {
    type = integer
    null = true
  }
  column "executor_kind"   {
    type = text
    null = true
  }
  column "executor_provider" {
    type = text
    null = true
  }
  column "executor_effort" {
    type = text
    null = true
  }
  column "modules"         {
    type = text
    null = true
  }
  column "result_kind"     {
    type = text
    null = true
  }
  column "history_messages" {
    type = integer
    null = true
  }
  column "system_text"     {
    type = text
    null = true
  }
  column "max_stages"      {
    type = integer
    null = true
  }
  column "max_calls"       {
    type = integer
    null = true
  }
  column "timeout_seconds" {
    type = integer
    null = true
  }
  column "excerpt_chars"   {
    type = integer
    null = true
  }
  column "description"     {
    type = text
    null = true
  }
  column "is_active"       {
    type    = boolean
    default = true
  }
  primary_key { columns = [column.code] }
}

table "agent__rule" {
  schema = schema.main
  column "code"          { type = text }
  column "module"        {
    type = text
    null = true
  }
  column "object"        {
    type = text
    null = true
  }
  column "effect"        { type = text }
  column "hidden_fields" {
    type = text
    null = true
  }
  column "change_fields" {
    type = text
    null = true
  }
  column "hint"          {
    type = text
    null = true
  }
  column "is_active"     {
    type    = boolean
    default = true
  }
  primary_key { columns = [column.code] }
}

table "agent__price" {
  schema = schema.main
  column "code"         { type = text }
  column "provider"     {
    type = text
    null = true
  }
  column "model"        { type = text }
  column "input_usd"    {
    type = real
    null = true
  }
  column "output_usd"   {
    type = real
    null = true
  }
  column "cache_read_usd" {
    type = real
    null = true
  }
  column "cache_write_usd" {
    type = real
    null = true
  }
  column "cache_write_1h_usd" {
    type = real
    null = true
  }
  column "is_active"    {
    type    = boolean
    default = true
  }
  primary_key { columns = [column.code] }
}

table "agent__chat" {
  schema = schema.main
  column "id"          { type = integer }
  column "title"       { type = text }
  column "profile"     { type = text }
  column "user_id"     {
    type = text
    null = true
  }
  column "status"      { type = text }
  column "messages"    {
    type = integer
    null = true
  }
  column "cost_eur"    {
    type = real
    null = true
  }
  column "current_run" {
    type = integer
    null = true
  }
  column "keep"         {
    type    = boolean
    default = false
  }
  # seit 0.8.0: führt den Datensatz durch seinen Ablauf
  column "guided"       {
    type    = boolean
    default = false
  }
  column "about_object" {
    type = text
    null = true
  }
  column "about_id" {
    type = text
    null = true
  }
  column "about_label" {
    type = text
    null = true
  }
  column "created_at"  { type = text }
  column "updated_at"  { type = text }
  primary_key { columns = [column.id] }
}

table "agent__message" {
  schema = schema.main
  column "chat"       { type = integer }
  column "nr"         { type = integer }
  column "role"       { type = text }
  column "text"       { type = text }
  column "detail"     {
    type = text
    null = true
  }
  column "refs"       {
    type = text
    null = true
  }
  column "run"        {
    type = integer
    null = true
  }
  column "choices"    {
    type = text
    null = true
  }
  column "proposal"   {
    type = text
    null = true
  }
  column "proposal_state" {
    type = text
    null = true
  }
  column "created_at" { type = text }
  primary_key { columns = [column.chat, column.nr] }
}

table "agent__run" {
  schema = schema.main
  column "id"           { type = integer }
  column "profile"      { type = text }
  column "user_id"      {
    type = text
    null = true
  }
  column "question"     { type = text }
  column "status"       { type = text }
  column "level"        {
    type = text
    null = true
  }
  column "result_kind"  {
    type = text
    null = true
  }
  column "answer"       {
    type = text
    null = true
  }
  column "result_json"  {
    type = text
    null = true
  }
  column "message"      {
    type = text
    null = true
  }
  column "planner"      {
    type = text
    null = true
  }
  column "stages"       {
    type = integer
    null = true
  }
  column "tokens_in"    {
    type = integer
    null = true
  }
  column "tokens_out"   {
    type = integer
    null = true
  }
  column "tokens_local" {
    type = integer
    null = true
  }
  column "cost_eur"     {
    type = real
    null = true
  }
  column "started_at"   { type = text }
  column "finished_at"  {
    type = text
    null = true
  }
  column "duration_s"   {
    type = real
    null = true
  }
  primary_key { columns = [column.id] }
}

table "agent__step" {
  schema = schema.main
  column "run"        { type = integer }
  column "line_no"    { type = integer }
  column "stage"      {
    type = integer
    null = true
  }
  column "actor"      { type = text }
  column "kind"       { type = text }
  column "domain"     {
    type = text
    null = true
  }
  column "title"      {
    type = text
    null = true
  }
  column "input"      {
    type = text
    null = true
  }
  column "output"     {
    type = text
    null = true
  }
  column "sent_out"   {
    type = text
    null = true
  }
  column "tokens_in"  {
    type = integer
    null = true
  }
  column "tokens_out" {
    type = integer
    null = true
  }
  column "duration_ms" {
    type = integer
    null = true
  }
  column "created_at" { type = text }
  primary_key { columns = [column.run, column.line_no] }
}

table "agent__source" {
  schema = schema.main
  column "run"      { type = integer }
  column "line_no"  { type = integer }
  column "object"   { type = text }
  column "entry_id" { type = text }
  column "title"    {
    type = text
    null = true
  }
  column "note"     {
    type = text
    null = true
  }
  column "checked"  {
    type    = boolean
    default = false
  }
  primary_key { columns = [column.run, column.line_no] }
}
`

// seedProfiles: Vorschlagswerte. FRAGE plant mit Claude Opus 5.5 über den ersten aktiven
// KI-Dienst (Dienst leer) und gibt nur Auszüge hinaus; LOKAL bleibt ganz im Haus.
var seedProfiles = sdk.SchemaSeed{Table: "agent__profile", Rows: []map[string]any{
	{"code": "FRAGE", "name": "Fragen an die Unterlagen", "level": levelExcerpts, "planner": nil, "planner_model": "claude-opus-5-5",
		"effort": "high", "modules": "dms, mail, process, contract, partner, ftss", "result_kind": kindAnswer, "max_stages": 4, "max_calls": 5,
		"timeout_seconds": 900, "excerpt_chars": 300,
		"description": "Gehostet geplant (Claude Opus 5.5), lokal ausgeführt; hinaus gehen nur Kurzfassungen, Fundstellen und Werte der Schritte."},
	{"code": "ABLAGE", "name": "Dokumente zur Ablage vorbereiten", "level": levelFull, "planner": nil, "planner_model": "claude-opus-5-5",
		"effort": "medium", "modules": "dms, process, contract, partner, ftss", "result_kind": kindAnswer, "max_stages": 4, "max_calls": 6,
		"timeout_seconds": 900, "excerpt_chars": 300,
		"description": "Führt Dokumente im Eingang durch ihren Workflow; der Text des Dokuments geht an den KI-Dienst. Wirkt erst mit einer Freigabe „Ablauf führen“ für DmsDocument."},
	{"code": "LOKAL", "name": "Fragen nur im Haus", "level": levelLocal, "modules": "", "result_kind": kindAnswer, "max_calls": 3,
		"timeout_seconds": 600, "excerpt_chars": 2000,
		"description": "Ohne gehosteten Dienst: suchen, die besten Treffer lokal lesen, lokal antworten."},
}}

// seedRules: Vorschlagswerte – Verwaltungsmodule gesperrt, vertrauliche Felder nie hinaus.
var seedRules = sdk.SchemaSeed{Table: "agent__rule", Rows: []map[string]any{
	{"code": "FELDER", "effect": effectRead, "hidden_fields": "iban, bic, birth_date, tax_id, api_key, password, secret, token",
		"hint": "Vertrauliche Felder gehen nie hinaus und werden auch dem lokalen Modell nicht gezeigt."},
	{"code": "IAM", "module": "iam", "effect": effectBlocked, "hint": "Benutzer und Rollen"},
	{"code": "KI", "module": "ai", "effect": effectBlocked, "hint": "KI-Dienste und Schlüssel"},
	{"code": "AGENT", "module": "agent", "effect": effectBlocked},
	{"code": "SPRACHMODELL", "module": "llm", "effect": effectBlocked},
	{"code": "SICHERUNG", "module": "backup", "effect": effectBlocked},
}}

// seedPrices: Listenpreise je 1 Mio. Token in US-Dollar (Stand 11/2026) – pflegbar.
var seedPrices = sdk.SchemaSeed{Table: "agent__price", Rows: []map[string]any{
	{"code": "OPUS_5_5", "model": "claude-opus-5-5", "input_usd": 4.0, "output_usd": 20.0, "cache_read_usd": 0.20, "cache_write_usd": 5.0, "cache_write_1h_usd": 8.0},
	{"code": "SONNET_5_5", "model": "claude-sonnet-5-5", "input_usd": 2.0, "output_usd": 10.0, "cache_read_usd": 0.10, "cache_write_usd": 2.5, "cache_write_1h_usd": 4.0},
	{"code": "HAIKU_5_5", "model": "claude-haiku-5-5", "input_usd": 0.10, "output_usd": 0.50, "cache_read_usd": 0.01, "cache_write_usd": 0.125, "cache_write_1h_usd": 0.20},
}}
