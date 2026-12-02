// Package legal ist das Modul „Recht“: die Beschlusssammlung der
// Wohnungseigentümergemeinschaften (§ 24 Abs. 7 WEG).
//
//   - Beschlusssammlung (LegalCollection): je WEG eine – verknüpft mit der
//     Wirtschaftseinheit (Immobilien) oder, wenn die WEG nur Geschäftspartner ist, mit diesem.
//   - Versammlung (LegalMeeting) mit Art aus dem Katalog (ordentlich, außerordentlich,
//     Umlaufverfahren …).
//   - Beschluss (LegalResolution): jeder einzeln, mit Versammlung, Beschlussart (in der
//     Versammlung, Umlauf), Datum, Wortlaut, Stimmverhältnis, Abstimmung (mehrere Beschlüsse
//     als Teile einer Abstimmung), Ergebnis und Status. Ein Entwurf ist änderbar;
//     „Eintragen“ vergibt die laufende Nummer und macht ihn unveränderlich. Danach gibt es
//     nur „Berichtigen …“ (falsch gespeichert – mit Grund, der alte Stand bleibt im
//     Protokoll) und „Vermerk …“ (z. B. angefochten, aufgehoben).
//   - Beschlussvorschlag (LegalProposal): eine Idee Schritt für Schritt aufbauen – Anlass,
//     Ziel, Entwurf des Wortlauts, Begründung, Kosten, Mehrheit, offene Punkte – und als
//     Beschluss (Entwurf) übernehmen.
//   - KI-Gespräch (LegalChat): Frage in freiem Text an einen der eingerichteten KI-Dienste;
//     alle Beschlüsse der gewählten WEG gehen mit. Frage und Antwort werden protokolliert;
//     der Benutzer kann sie löschen.
//   - Rechtsquelle (LegalSource): Gesetze, Urteile, Kommentare mit Fundstelle, Kernaussage und
//     Stand; verknüpft (LegalSourceLink) mit Beschlüssen, Vorschlägen und Vorgängen.
//
// Was ein Status bedeutet, welche Arten und Mehrheiten es gibt, steht in Katalogen je
// Buchungskreis. Alle Daten sind je Buchungskreis sichtbar (Recht LegalCollection.read).
package legal

import (
	"context"
	"embed"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/coremesh-labs/coremesh/pkg/sdk"
	"github.com/coremesh-labs/coremesh/pkg/sdk/crud"
	"github.com/coremesh-labs/coremesh/pkg/sdk/metamodel"
	"github.com/coremesh-labs/coremesh/pkg/sdk/module"
)

// Name ist der Namensraum des Moduls (/m/legal, console legal:…).
const Name = "legal"

const (
	setupObject      = "LegalSetup"
	collectionObject = "LegalCollection"
	meetingObject    = "LegalMeeting"
	resolutionObject = "LegalResolution"
	changeObject     = "LegalResolutionChange"
	proposalObject   = "LegalProposal"
	chatObject       = "LegalChat"
	settingObject    = "LegalSetting"

	secCollection = "Beschlusssammlung"
	secSettings   = "Einstellungen"
)

// Module ist das Modul Recht.
type Module struct {
	db       module.DB
	services module.Services
	log      *slog.Logger
	set      *crud.Set
	now      func() time.Time
}

var (
	_ module.Module         = (*Module)(nil)
	_ module.SchemaProvider = (*Module)(nil)
	_ module.Translator     = (*Module)(nil)
)

// New erzeugt das Modul.
func New() *Module {
	m := &Module{now: time.Now}
	m.set = crud.NewSet(m.entities()...)
	return m
}

func (m *Module) entities() []*crud.Entity {
	es := []*crud.Entity{m.collection(), m.resolution(), m.meeting(), m.proposal(), m.chat(), m.change(), m.source(), m.sourceLink(), m.setting()}
	for _, e := range es {
		m.withCatalogLabels(e)
	}
	return append(es, m.catalogEntities()...)
}

func (m *Module) Descriptor() module.Descriptor {
	return module.Descriptor{Name: Name, Title: "Recht", Icon: "icon-book",
		Description: "Beschlusssammlung der WEG: Versammlungen, Beschlüsse, Beschlussvorschläge und KI-Gespräche; Rechtsquellen"}
}

func (m *Module) RegisterRoutes(r *module.Router) {
	// Navigation (seit 2026-12): Positionen (Unter-Tabellen) unten, nicht als Einstieg
	r.Menu(metamodel.MenuPosition, "LegalResolutionChange")
	m.set.Register(r, secCollection)
	r.Object(dashboardObject).Handle("status", m.dashboardAction)
	r.Dashboard(dashboardObject, "status")
	r.Object(setupObject).Customizing().Handle("setupCompany", m.setupCompanyAction)
	r.Command(metamodel.CommandDefinition{Name: "setup-company", Object: setupObject, Action: "setupCompany",
		Description: "Kataloge und Einstellungen des Moduls Recht für einen Buchungskreis mit Vorschlagswerten anlegen (fehlende Einträge)",
		Params:      []metamodel.CommandParam{{Name: "company", Required: true}}})
}

func (m *Module) Initialize(ctx context.Context, env module.Env) error {
	m.db, m.services, m.log = env.DB, env.Services, env.Log
	m.set.Bind(env.DB)
	m.set.Events(env.Services, Name)
	m.log.InfoContext(ctx, "Modul bereit", "database", env.DB.Name())
	return nil
}

func (m *Module) Shutdown(context.Context) error { return nil }

func (m *Module) Schema() module.Schema { return module.Schema{HCL: schemaHCL} }

//go:embed i18n/*.json
var i18nFiles embed.FS

var translations = module.MustLoadTranslations(i18nFiles, "i18n")

func (m *Module) Translations() metamodel.Translations { return translations }

// --- gemeinsame Hilfsfunktionen ----------------------------------------------------

const (
	tText = metamodel.TypeText
	tNum  = metamodel.TypeNumber
	tDate = metamodel.TypeDate
	tBool = metamodel.TypeBoolean
	tArea = metamodel.TypeTextarea
	tSel  = metamodel.TypeSelect
	tMD   = metamodel.TypeMarkdown
)

var (
	lookupCC = &metamodel.Lookup{Object: "CompanyCode", ValueField: "code", LabelFields: []string{"description"}}
	ccFilter = map[string]string{"company_code": "company_code"}
	// Auswahl einer Beschlusssammlung des Buchungskreises
	lookupCollection = &metamodel.Lookup{Object: collectionObject, ValueField: "collection_id", LabelFields: []string{"designation"}, Filters: ccFilter}
	// Auswahl einer Versammlung derselben Sammlung
	lookupMeeting = &metamodel.Lookup{Object: meetingObject, ValueField: "meeting_no", LabelFields: []string{"meeting_date", "title"},
		Filters: map[string]string{"company_code": "company_code", "collection_id": "collection_id"}}
	lookupEntity  = &metamodel.Lookup{Object: "BusinessEntity", ValueField: "entity_id", LabelFields: []string{"designation"}, Filters: ccFilter}
	lookupPartner = &metamodel.Lookup{Object: "BusinessPartner", ValueField: "id", LabelFields: []string{"search_term", "name1"}}
	lookupProcess = &metamodel.Lookup{Object: "Process", ValueField: "process_id", LabelFields: []string{"short_name", "subject"}, Filters: ccFilter}
)

// catalogLookup: Auswahl aus einem Katalog des Buchungskreises.
func catalogLookup(object string) *metamodel.Lookup {
	return &metamodel.Lookup{Object: object, ValueField: "code", LabelFields: []string{"name"}, Filters: ccFilter}
}

// access: Lesen je Buchungskreis (Recht LegalCollection.read).
func access() *crud.Access {
	return &crud.Access{Object: collectionObject, Records: true, CompanyCode: "company_code"}
}

// requireWrite: Ändern im Buchungskreis (object.action); Lesen prüft crud.
func requireWrite(ctx context.Context, object, action, cc string) error {
	if action == "get" || action == "list" {
		return nil
	}
	ok, err := sdk.CheckAccess(ctx, object, action, cc)
	if err != nil {
		return err
	}
	if !ok {
		return fmt.Errorf("%w: keine Berechtigung für %s.%s im Buchungskreis %s", sdk.ErrPermissionDenied, object, action, cc)
	}
	return nil
}

// checkWrite: CheckRecord für Objekte unter der Beschlusssammlung.
func checkWrite(object string) func(ctx context.Context, action string, rec crud.Record) error {
	return func(ctx context.Context, action string, rec crud.Record) error {
		return requireWrite(ctx, object, action, crud.Str(rec["company_code"]))
	}
}

// recordInput: Payload einer Aktion an einem Datensatz.
type recordInput struct {
	ID   string         `json:"id"`
	Data map[string]any `json:"data"`
}

func (m *Module) stamp() string { return m.now().UTC().Format(time.RFC3339) }

func userOf(ctx context.Context) string { return sdk.CallFromContext(ctx).UserID }

func nilIfEmpty(s string) any {
	if strings.TrimSpace(s) == "" {
		return nil
	}
	return strings.TrimSpace(s)
}

func trimUpper(v any) string { return strings.ToUpper(strings.TrimSpace(crud.Str(v))) }

func toInt(v any) int64 {
	switch n := v.(type) {
	case int64:
		return n
	case int:
		return int64(n)
	case float64:
		return int64(n)
	case string:
		var i int64
		fmt.Sscan(strings.TrimSpace(n), &i)
		return i
	}
	return 0
}

// one: erste Zeile einer Abfrage oder nil.
func (m *Module) one(ctx context.Context, q string, args ...any) ([]any, error) {
	res, err := m.db.Query(ctx, q, args...)
	if err != nil || len(res.Rows) == 0 {
		return nil, err
	}
	return res.Rows[0], nil
}

// nextNo: nächste Nummer in einer Sammlung (in der Transaktion des Anlegens).
func (m *Module) nextNo(ctx context.Context, table, column, cc, collection string) (int64, error) {
	row, err := m.one(ctx, "SELECT COALESCE(MAX("+column+"), 0) + 1 FROM "+table+" WHERE company_code = ? AND collection_id = ?", cc, collection)
	if err != nil {
		return 0, err
	}
	return toInt(row[0]), nil
}

// requireCollection: die Beschlusssammlung gibt es und sie ist aktiv.
func (m *Module) requireCollection(ctx context.Context, cc, id string) error {
	row, err := m.one(ctx, "SELECT is_active FROM legal__collection WHERE company_code = ? AND collection_id = ?", cc, id)
	if err != nil {
		return err
	}
	if row == nil {
		return crud.Invalid("Beschlusssammlung %s gibt es im Buchungskreis %s nicht", id, cc)
	}
	if !crud.AsBool(row[0]) {
		return crud.Invalid("Beschlusssammlung %s ist nicht mehr aktiv", id)
	}
	return nil
}

// match: Abschnitt mit Unter-Objekten derselben Sammlung.
func match(extra ...string) map[string]string {
	out := map[string]string{"company_code": "company_code", "collection_id": "collection_id"}
	for i := 0; i+1 < len(extra); i += 2 {
		out[extra[i]] = extra[i+1]
	}
	return out
}

// germanDate: 2026-11-12 → 12.11.2026.
func germanDate(s string) string {
	if t, err := time.Parse(time.DateOnly, s); err == nil {
		return t.Format("02.01.2006")
	}
	return s
}

// dateOf: Datum einer Spalte als JJJJ-MM-TT.
func dateOf(v any) string {
	if t, ok := v.(time.Time); ok {
		return t.Format(time.DateOnly)
	}
	s := crud.Str(v)
	if len(s) >= 10 {
		return s[:10]
	}
	return s
}

// localStamp: Zeitstempel (RFC 3339, UTC) als TT.MM.JJJJ HH:MM in Ortszeit.
func localStamp(s string) string {
	t, err := time.Parse(time.RFC3339, s)
	if err != nil {
		return s
	}
	return t.Local().Format("02.01.2006 15:04")
}
