// Package mail ist der Posteingang (Konzept Posteingang_Konzept.txt, Stufen 1 und 2,
// Versand seit 0.3.0 – outgoing.go, rules.go, snippets.go, targets.go, partner.go):
//
//   - Postfach (MailMailbox) je Buchungskreis: Zugang über die Protokollschicht
//     pkg/mailbox (zuerst IMAP mit App-Passwort; das Passwort trägt der Anwender in
//     der Oberfläche ein, gespeichert verschlüsselt mit dem Hauptschlüssel des Moduls),
//     Ordner (Posteingang und Gesendet über die Kennzeichen des Servers), Größe des
//     Arbeitsfensters, Löschen erlaubt.
//   - „Postfach abrufen“ füllt das Fenster je Ordner auf etwa 100 offene Mails – die
//     neuesten noch nicht entschiedenen zuerst, dann ältere. Das Gedächtnis (MailSeen)
//     merkt sich jede Mail mit Entscheidung, ohne Inhalt.
//   - Sichtungsliste (MailMessage): Text mit Absätzen, Teile, weitergeleitete Mails als
//     eigene Einträge; Absender bzw. Empfänger ist ein Geschäftspartner → relevant.
//     Zuordnen zu einem Vorgang, ins Tagebuch des Mietverhältnisses, neuer Vorgang bzw.
//     nur ins DMS – die Mail kommt dann als .eml ins DMS, Anhänge wahlweise einzeln
//     mit eigenen Bezügen; irrelevant bzw. irrelevant und löschen.
//   - Löschen in zwei Schritten: vormerken, dann „Vorgemerkte im Postfach löschen“
//     (in den Papierkorb).
//
// Vorgänge, Verträge, technische Objekte und Partner sind optional (Private Edition):
// Aktionen nennen sie unter Requires, Felder ohne Modul blendet die Maske aus.
package mail

import (
	"context"
	"embed"
	"fmt"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/coremesh-labs/coremesh/pkg/sdk"
	"github.com/coremesh-labs/coremesh/pkg/sdk/crud"
	"github.com/coremesh-labs/coremesh/pkg/sdk/metamodel"
	"github.com/coremesh-labs/coremesh/pkg/sdk/module"

	"github.com/coremesh-labs/coremesh-erp/pkg/mailbox"
)

// Name ist der Namensraum des Moduls (/m/mail).
const Name = "mail"

const (
	mailboxObject = "MailMailbox"
	seenObject    = "MailSeen"
	noticeObject  = "MailNotice"
	messageObject = "MailMessage"
	partObject    = "MailPart"
	setupObject   = "MailSetup"
)

// Module: Posteingang.
type Module struct {
	db        module.DB
	services  module.Services
	log       *slog.Logger
	set       *crud.Set
	cfg       settings
	now       func() time.Time
	dial      func(ctx context.Context, a mailbox.Account) (mailbox.Session, error)
	smtp      func(ctx context.Context, s mailbox.Sender, from string, rcpts []string, raw []byte) error // Versand (Test: Testserver)
	mu        sync.Mutex                                                                                 // Abrufen und Löschen je Installation nacheinander
	keyMu     sync.Mutex
	masterKey []byte
	fillAt    map[string]time.Time // Zeitgeber: letzter Abruf je Postfach
	http      *http.Client         // OAuth: Token holen
	tokMu     sync.Mutex
	tokens    map[string]token // OAuth: Zugriffstoken je Postfach (nur im Speicher)
	stop      chan struct{}
	wg        sync.WaitGroup
}

type settings struct {
	// KeyFile: Hauptschlüssel für die Passwörter der Postfächer (außerhalb der DB sichern).
	KeyFile string `json:"key_file" yaml:"key_file"`
	// Timer: Zeitgeber für „abrufen alle … Minuten“ am Postfach (false = nur von Hand).
	Timer *bool `json:"timer" yaml:"timer"`
}

var (
	_ module.Module         = (*Module)(nil)
	_ module.SchemaProvider = (*Module)(nil)
	_ module.Translator     = (*Module)(nil)
)

// New erzeugt das Modul.
func New() *Module {
	m := &Module{now: time.Now, dial: mailbox.Dial, smtp: sendSMTP, fillAt: map[string]time.Time{}, http: &http.Client{Timeout: 30 * time.Second}, tokens: map[string]token{}}
	m.set = crud.NewSet(m.mailbox(), m.message(), m.notice(), m.outgoing(), m.part(), m.seen(), m.rule(), m.snippet(), m.target(), m.handling(), m.fileRule())
	return m
}

func sendSMTP(ctx context.Context, s mailbox.Sender, from string, rcpts []string, raw []byte) error {
	return s.Send(ctx, from, rcpts, raw)
}

func (m *Module) Descriptor() module.Descriptor {
	return module.Descriptor{Name: Name, Title: "Posteingang", Icon: "icon-mail",
		Description: "Mails sichten und zuordnen (Vorgang, Tagebuch, DMS), schreiben und senden, Postfach aufräumen"}
}

func (m *Module) RegisterRoutes(r *module.Router) {
	// Navigation (seit 2026-12): Positionen (Unter-Tabellen) unten, nicht als Einstieg
	r.Menu(metamodel.MenuPosition, "MailPart", "MailSeen")
	r.Menu(metamodel.MenuSettings, "MailRule", "MailHandling", "MailFileRule")
	m.set.Register(r, "Posteingang")
	r.Object(dashboardObject).Handle("status", m.dashboardAction)
	r.Dashboard(dashboardObject, "status")
	r.Object(setupObject).Customizing().Handle("tick", m.tickAction)
}

func (m *Module) Initialize(ctx context.Context, env module.Env) error {
	m.db, m.services, m.log = env.DB, env.Services, env.Log
	m.set.Bind(env.DB)
	if err := env.Config(&m.cfg); err != nil {
		return err
	}
	if m.cfg.Timer == nil || *m.cfg.Timer {
		m.startTimer()
	}
	m.log.InfoContext(ctx, "Modul bereit", "database", env.DB.Name())
	return nil
}

func (m *Module) Shutdown(context.Context) error {
	if m.stop != nil {
		close(m.stop)
		m.wg.Wait()
		m.stop = nil
	}
	return nil
}

func (m *Module) Schema() module.Schema { return module.Schema{HCL: schemaHCL} }

//go:embed i18n/*.json
var i18nFiles embed.FS

var translations = module.MustLoadTranslations(i18nFiles, "i18n")

func (m *Module) Translations() metamodel.Translations { return translations }

// --- Zeitgeber ---------------------------------------------------------------------

// startTimer: jede Minute prüfen, welche Postfächer mit Takt fällig sind; der Abruf
// läuft als eigene Systemanfrage (ingress) an MailSetup.tick.
func (m *Module) startTimer() {
	m.stop = make(chan struct{})
	m.wg.Add(1)
	go func() {
		defer m.wg.Done()
		tick := time.NewTicker(time.Minute)
		defer tick.Stop()
		for {
			select {
			case <-m.stop:
				return
			case <-tick.C:
				ctx := sdk.WithCall(context.Background(), sdk.CallContext{RequestID: "mail-timer-" + crud.NewID(), Metadata: map[string]string{"ingress": Name}})
				if _, err := m.services.Call(ctx, setupObject, "tick", map[string]any{}); err != nil {
					m.log.Warn("Zeitgeber des Posteingangs", "error", err)
				}
			}
		}
	}()
}

func (m *Module) tickAction(ctx context.Context, _ sdk.Request) (sdk.Response, error) {
	if userOf(ctx) != "" {
		return sdk.Response{}, fmt.Errorf("%w: MailSetup.tick ist dem Zeitgeber vorbehalten – „Postfach abrufen“ am Postfach", sdk.ErrPermissionDenied)
	}
	res, err := m.db.Query(ctx, "SELECT company_code, code, fill_minutes FROM mail__mailbox WHERE is_active = ? AND fill_minutes > 0", true)
	if err != nil {
		return sdk.Response{}, err
	}
	n := 0
	for _, r := range res.Rows {
		cc, code, every := crud.Str(r[0]), crud.Str(r[1]), toInt(r[2])
		k := cc + "|" + code
		if last, ok := m.fillAt[k]; ok && m.now().Sub(last) < time.Duration(every)*time.Minute-10*time.Second {
			continue
		}
		m.fillAt[k] = m.now()
		if _, err := m.fillAndMove(ctx, cc, code); err != nil {
			m.log.Warn("Postfach abrufen", "mailbox", k, "error", err)
		}
		n++
	}
	// Nachverfolgung (seit 0.5.0): Ereignisse je Postfach im eigenen Takt abholen
	var due [][2]string
	for _, bx := range m.trackBoxes(ctx) {
		b, err := m.loadBox(ctx, bx[0], bx[1], false)
		if err != nil {
			continue
		}
		every := b.TrackMinutes
		if every <= 0 {
			every = defaultTrackMinutes
		}
		k := "track|" + bx[0] + "|" + bx[1]
		if last, ok := m.fillAt[k]; ok && m.now().Sub(last) < time.Duration(every)*time.Minute-10*time.Second {
			continue
		}
		m.fillAt[k] = m.now()
		due = append(due, bx)
	}
	if len(due) > 0 {
		if _, _, errs := m.trackPoll(ctx, due); len(errs) > 0 {
			m.log.Warn("Bestätigungen abholen", "errors", strings.Join(errs, "; "))
		}
	}
	// seit 0.7.0: Lesebestätigungen per Mail (nach dem Abruf)
	if n > 0 {
		if k, err := m.scanMDN(ctx); err != nil {
			m.log.Warn("Lesebestätigungen zuordnen", "error", err)
		} else if k > 0 {
			m.log.Info(fmt.Sprintf("%d Lesebestätigung(en) per Mail zugeordnet", k))
		}
	}
	return sdk.Response{Payload: map[string]any{"message": fmt.Sprintf("%d Postfächer abgerufen", n)}}, nil
}

// --- Hilfsfunktionen ---------------------------------------------------------------

const (
	tText = metamodel.TypeText
	tNum  = metamodel.TypeNumber
	tDate = metamodel.TypeDate
	tBool = metamodel.TypeBoolean
	tArea = metamodel.TypeTextarea
	tSel  = metamodel.TypeSelect
	tPass = metamodel.TypePassword
)

var lookupCC = &metamodel.Lookup{Object: "CompanyCode", ValueField: "code", LabelFields: []string{"description"}}

var ccFilter = map[string]string{"company_code": "company_code"}

var (
	lookupPartner     = &metamodel.Lookup{Object: "BusinessPartner", ValueField: "id", LabelFields: []string{"name1", "name2"}}
	lookupContract    = &metamodel.Lookup{Object: "Contract", ValueField: "contract_id", LabelFields: []string{"designation"}, Filters: ccFilter}
	lookupTrackTarget = &metamodel.Lookup{Object: "ExportTarget", ValueField: "code", LabelFields: []string{"name"}, Filters: map[string]string{"company_code": "company_code", "kind": "=OBJECTSTORE"}}
	lookupProcess     = &metamodel.Lookup{Object: "Process", ValueField: "process_id", LabelFields: []string{"subject"}, Filters: ccFilter}
	lookupProcessType = &metamodel.Lookup{Object: "ProcessType", ValueField: "code", LabelFields: []string{"name"}, Filters: ccFilter}
	lookupEntryKind   = &metamodel.Lookup{Object: "ProcessEntryKind", ValueField: "code", LabelFields: []string{"name"}, Filters: ccFilter}
	lookupEquipment   = &metamodel.Lookup{Object: "TechObject", ValueField: "equipment_id", LabelFields: []string{"designation"}, Filters: ccFilter}
	lookupPoint       = &metamodel.Lookup{Object: "MeterPoint", ValueField: "point_id", LabelFields: []string{"designation"}, Filters: ccFilter}
	lookupAsset       = &metamodel.Lookup{Object: "Asset", ValueField: "asset_id", LabelFields: []string{"designation"}, Filters: ccFilter}
	lookupDocType     = &metamodel.Lookup{Object: "DmsDocType", ValueField: "code", LabelFields: []string{"name"}}
	lookupDmsInbox    = &metamodel.Lookup{Object: "DmsInbox", ValueField: "code", LabelFields: []string{"name"}, Filters: ccFilter}
	lookupMailbox     = &metamodel.Lookup{Object: mailboxObject, ValueField: "code", LabelFields: []string{"name"}, Filters: ccFilter}
)

// access: Lesen je Buchungskreis mit dem Recht MailMailbox.read.
func access() *crud.Access {
	return &crud.Access{Object: mailboxObject, Records: true, CompanyCode: "company_code"}
}

// requireWrite: Ändern im Buchungskreis (object.action); ohne Benutzer = Zeitgeber.
func requireWrite(ctx context.Context, object, action, cc string) error {
	if action == "get" || action == "list" || userOf(ctx) == "" {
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

func userOf(ctx context.Context) string { return sdk.CallFromContext(ctx).UserID }

func (m *Module) stamp() string { return m.now().UTC().Format(time.RFC3339) }

func nilIfEmpty(s string) any {
	if strings.TrimSpace(s) == "" {
		return nil
	}
	return s
}

func trimUpper(v any) string { return strings.ToUpper(strings.TrimSpace(crud.Str(v))) }

func toInt(v any) int {
	switch n := v.(type) {
	case int64:
		return int(n)
	case int:
		return n
	case float64:
		return int(n)
	case bool:
		if n {
			return 1
		}
		return 0
	case string:
		i, _ := strconv.Atoi(strings.TrimSpace(n))
		return i
	}
	return 0
}

func toBool(v any) bool {
	switch b := v.(type) {
	case bool:
		return b
	case int64:
		return b != 0
	case float64:
		return b != 0
	case string:
		s := strings.ToLower(strings.TrimSpace(b))
		return s == "true" || s == "1" || s == "ja"
	}
	return false
}

func firstNonEmpty(v ...string) string {
	for _, s := range v {
		if strings.TrimSpace(s) != "" {
			return strings.TrimSpace(s)
		}
	}
	return ""
}

// one: erste Zeile (nil ohne Treffer).
func (m *Module) one(ctx context.Context, q string, args ...any) ([]any, error) {
	res, err := m.db.Query(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	if len(res.Rows) == 0 {
		return nil, nil
	}
	return res.Rows[0], nil
}

type recordInput struct {
	ID   string         `json:"id"`
	Data map[string]any `json:"data"`
}

func splitKey(id, what string) (string, string, error) {
	cc, key, ok := strings.Cut(id, "|")
	if !ok || cc == "" || key == "" {
		return "", "", crud.Invalid("%s %q: Buchungskreis|Schlüssel erwartet", what, id)
	}
	return cc, key, nil
}

func germanSize(n int) string {
	switch {
	case n >= 1<<20:
		return strings.Replace(fmt.Sprintf("%.1f MB", float64(n)/(1<<20)), ".", ",", 1)
	case n >= 1<<10:
		return fmt.Sprintf("%d KB", n>>10)
	}
	return fmt.Sprintf("%d Byte", n)
}

func germanTime(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	return t.In(time.Local).Format("02.01.2006 15:04")
}

// available: Gibt es das Object (Modul installiert und erreichbar)? Für die Maske
// (Felder ausblenden) und die Private Edition.
func (m *Module) available(ctx context.Context, object string) bool {
	_, err := m.services.Call(ctx, object, "list", map[string]any{"limit": 1})
	return err == nil
}

// list: Einträge eines Objects eines anderen Moduls.
func (m *Module) list(ctx context.Context, object string, query map[string]any, limit int) ([]map[string]any, error) {
	resp, err := m.services.Call(ctx, object, "list", map[string]any{"query": query, "limit": limit})
	if err != nil {
		return nil, err
	}
	var out struct {
		Items []map[string]any `json:"items"`
	}
	if err := sdk.Decode(resp.Payload, &out); err != nil {
		return nil, err
	}
	return out.Items, nil
}
