package export

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"filippo.io/age"
	"github.com/coremesh-labs/coremesh-erp/pkg/cm1"
	"github.com/coremesh-labs/coremesh/pkg/sdk"
	"github.com/coremesh-labs/coremesh/pkg/sdk/crud"
	"github.com/coremesh-labs/coremesh/pkg/sdk/metamodel"
)

// Rückkanal (seit 0.10.0; PWA_Verteilung_Konzept.txt 4): Die App legt Nachrichten über den
// Worker unter r/<zeit>-<id> in die Ablage (cm1, Art message, verschlüsselt für srv-box,
// signiert mit dem Schlüssel des Geräts).
//
// Eingangsqueue (seit 0.11.0) in zwei Stufen:
//  1. Abholen (Zeitgeber im Takt des Ziels bzw. „Nachrichten abholen“): Datei lesen,
//     Gerät und Signatur prüfen, entschlüsseln, mit Inhalt in export__message ablegen
//     (wartet) und erst dann in der Ablage löschen. Ohne gültige Signatur: „ungültig“ –
//     sichtbar zur Kontrolle, wird nie verarbeitet.
//  2. Verarbeiten aus der Tabelle in der Reihenfolge des Zeitstempels im Dateinamen
//     (Millisekunden auf dem Gerät). Jedes Objekt (Bezug, z. B. VORGANG AF-2026-0001) ist
//     eine eigene logische Queue: scheitert eine Nachricht, warten die späteren desselben
//     Objekts; die übrigen Objekte laufen weiter. Wiederholung mit wachsendem Abstand,
//     nach der eingestellten Zahl Versuche „angehalten“ (Erneut verarbeiten / Abbrechen).
//
// Verarbeitete Nachrichten löscht der Zeitgeber nach den eingestellten Tagen.
//
// Nachricht (application/vnd.coremesh.message+json;v=1):
//   {id, art, erstellt, modul, bezug {art, id, dataset}, daten {…}}
// Aufruf des Fachmoduls: {company_code, object_id, data, author, partner_id, ref, erstellt}
// (erstellt seit 0.11.1: Zeitpunkt auf dem Gerät, für die Reihenfolge im Verlauf)

const (
	msgTypeObject = "ExportMessageType"
	messageObject = "ExportMessage"

	msgPrefix   = "r/"
	msgMaxSize  = 12 << 20 // 12 MB (seit 0.19.0: Bilder und PDFs aus dem Modul „Melden“; Worker MAX_MESSAGE gleich)
	msgSlimFrom = 64 << 10 // verarbeitete Nachrichten: lange Werte (Dateiinhalte) im Eingang kürzen
	msgMaxRun   = 200      // je Lauf und Ablage

	msgInvalid   = "INVALID"
	msgQueued    = "QUEUED"
	msgDone      = "DONE"
	msgRejected  = "REJECTED"
	msgError     = "ERROR"
	msgStopped   = "STOPPED"
	msgCancelled = "CANCELLED"

	// Vorgaben, wenn am Ziel nichts eingestellt ist
	msgDefaultMinutes = 5  // abholen alle … Minuten
	msgDefaultRetries = 5  // Versuche bis „angehalten“
	msgDefaultRetry   = 15 // erste Wiederholung nach … Minuten, dann doppelt
	msgDefaultKeep    = 30 // verarbeitete Nachrichten löschen nach … Tagen
	msgMaxDelay       = 24 * time.Hour
)

var msgStatus = []metamodel.Option{
	{Value: msgQueued, Label: "wartet", Tone: metamodel.ToneInfo},
	{Value: msgDone, Label: "verarbeitet", Tone: metamodel.ToneSuccess},
	{Value: msgRejected, Label: "abgewiesen", Tone: metamodel.ToneDanger},
	{Value: msgError, Label: "Fehler (wird wiederholt)", Tone: metamodel.ToneAttention},
	{Value: msgStopped, Label: "angehalten – bitte prüfen", Tone: metamodel.ToneDanger},
	{Value: msgCancelled, Label: "abgebrochen", Tone: metamodel.ToneMuted},
	{Value: msgInvalid, Label: "ungültig (nicht berücksichtigt)", Tone: metamodel.ToneDanger},
}

var (
	msgPathRe = regexp.MustCompile(`^r/[A-Za-z0-9_-]{16,64}$`)
	msgTimeRe = regexp.MustCompile(`^r/([0-9]{10,16})-`)
)

// msgTypeDefaults: Vorschlag des Katalogs Nachrichtenarten.
var msgTypeDefaults = []map[string]any{
	{"code": "VORGANG_ANMERKUNG", "name": "Anmerkung zu einem Vorgang", "handler": "Process.appNote", "ref_kind": "VORGANG", "follow_up": "Process.appFollowUp"},
	// seit 0.14.0: Push-Anmeldung des Geräts (Modul mit PUSH_ABO im Manifest, z. B. Aushang)
	{"code": "PUSH_ABO", "name": "Push-Anmeldung eines Geräts", "handler": "ExportDevice.pushSubscribe", "from_app": true},
	// seit 0.16.0: die App meldet die Einrichtung über eine Einladung
	{"code": "EINLADUNG", "name": "Einladung eingelöst (App eingerichtet)", "handler": "ExportInvitation.redeem", "from_app": true},
	// seit 0.18.0: die App meldet App-Dateien ohne gültige Signatur
	{"code": "ALARM", "name": "Sicherheitsmeldung der App", "handler": "ExportAlarm.fromApp", "from_app": true},
	// seit 0.19.0: Modul „Melden“ – Anliegen mit Kennung (GUID), Texte, Bilder, PDFs
	{"code": "MELDUNG", "name": "Meldung aus der App (Anliegen)", "handler": "ProcessReport.appReport", "follow_up": "ProcessReport.appFollowUp",
		"status_call": "ProcessReport.appStatus"},
	// seit 0.23.0: Modul „Ablesen“ – Zählerstände mit Fotos; der Stand ist die Zählerliste des Rundgangs
	{"code": "ABLESUNG", "name": "Zählerablesung aus der App", "handler": "MeterReading.appReading", "follow_up": "MeterReading.appFollowUp",
		"status_call": "MeterReading.appRound"},
	// seit 0.24.0: Modul „Übergabe“ – Protokoll erfassen (der Stand sind die offenen Protokolle), Fotos einzeln
	{"code": "UEBERGABE", "name": "Protokoll aus der App (Übergabe, Begehung)", "handler": "InspectionProtocol.appProtocol", "follow_up": "InspectionProtocol.appFollowUp",
		"status_call": "InspectionProtocol.appRound"},
	{"code": "UEBERGABE_FOTO", "name": "Foto zum Protokoll aus der App", "handler": "InspectionProtocol.appPhoto", "follow_up": "InspectionProtocol.appFollowUp"},
}

func (m *Module) messageType() *crud.Entity {
	return &crud.Entity{
		Object: msgTypeObject, Customizing: true, Title: "Nachrichtenarten der App", Icon: "icon-inbox", Table: "export__message_type", Section: "Einstellungen",
		Keys: []string{"company_code", "code"}, Order: "company_code, sort_order, code", StatusField: "is_active", TitleField: "name",
		Filters: []string{"company_code"}, Search: []string{"code", "name"},
		Fields: []crud.Field{
			{Key: "company_code", Label: "Buchungskreis", Short: "BuKr", Type: tText, Required: true, Listable: true, Immutable: true, Lookup: lookupCC},
			{Key: "code", Label: "Schlüssel", Help: "Wie im Manifest des Moduls, z. B. VORGANG_ANMERKUNG", Short: "Schlüssel", Type: tText, Required: true, Listable: true, Immutable: true},
			{Key: "name", Label: "Bezeichnung", Type: tText, Required: true, Listable: true},
			{Key: "handler", Label: "Verarbeitung", Help: "Systemaufruf Object.action, z. B. Process.appNote", Short: "Verarbeitung", Type: tText, Required: true, Listable: true},
			{Key: "follow_up", Label: "Verbleib", Short: "Verbleib", Type: tText, Listable: true,
				Help: "Systemaufruf Object.action, der sagt, was aus einer verarbeiteten Nachricht geworden ist, z. B. ProcessReport.appFollowUp – " +
					"der Eingang aus der App zeigt die Antwort in der Spalte Verbleib. Leer = Vorschlag der Art bzw. nur das Ergebnis der Verarbeitung; „-“ = keiner."},
			{Key: "status_call", Label: "Stand für die App", Short: "Stand", Type: tText,
				Help: "Systemaufruf Object.action, der beim Veröffentlichen je Teilnehmer den Stand seiner Nachrichten liefert, z. B. ProcessReport.appStatus – " +
					"das Modul der App zeigt ihn an und räumt Abgeschlossenes weg. Leer = Vorschlag der Art; „-“ = keiner."},
			{Key: "ref_kind", Label: "Bezug", Help: "Art des Objekts, z. B. VORGANG; der Teilnehmer muss es in einem Dataset sehen; leer = ohne Bezug", Short: "Bezug", Type: tText, Listable: true},
			{Key: "from_app", Label: "Von der App selbst", Short: "App", Type: tBool, Listable: true,
				Help: "Die Nachricht kommt von der App, nicht von einem Modul (z. B. PUSH_ABO: Anmeldung für Benachrichtigungen). " +
					"Dann prüft der Server nur Gerät und Teilnehmer, nicht das Manifest eines Moduls."},
			{Key: "note", Label: "Bemerkung", Type: tText},
			{Key: "sort_order", Label: "Reihenfolge in der Liste", Type: tNum},
			{Key: "is_active", Label: "Aktiv", Type: tBool, Listable: true, ReadOnly: true},
		},
		Access: catalogAccess(),
		CheckRecord: func(ctx context.Context, action string, rec crud.Record) error {
			return requireWrite(ctx, msgTypeObject, action, crud.Str(rec["company_code"]))
		},
		Validate: func(ctx context.Context, rec, old crud.Record) error {
			rec["handler"] = strings.TrimSpace(crud.Str(rec["handler"]))
			if o, a, ok := strings.Cut(crud.Str(rec["handler"]), "."); !ok || o == "" || a == "" {
				return crud.Invalid("Verarbeitung: Object.action erwartet (z. B. Process.appNote)")
			}
			rec["ref_kind"] = nilIfEmpty(strings.ToUpper(strings.TrimSpace(crud.Str(rec["ref_kind"]))))
			return codeCheck(rec, old)
		},
	}
}

func (m *Module) message() *crud.Entity {
	return &crud.Entity{
		Object: messageObject, Title: "Eingang aus der App", Icon: "icon-inbox", Table: "export__message", Section: "Sichten", ReadOnly: true,
		Keys: []string{"company_code", "path"}, Order: "company_code, queue_ts DESC, path DESC",
		Filters: []string{"company_code", "target", "status", "queue_key", "participant_id", "art"}, Search: []string{"queue_key", "content", "result"},
		// Status auch als Liste (seit 0.20.0, Dashboard), z. B. REJECTED,INVALID
		FilterExpr: map[string]func(any) (string, []any){"status": func(v any) (string, []any) {
			var args []any
			for _, x := range strings.Split(crud.Str(v), ",") {
				if x = strings.TrimSpace(x); x != "" {
					args = append(args, x)
				}
			}
			if len(args) == 0 {
				return "1 = 1", nil
			}
			return "status IN (" + strings.TrimSuffix(strings.Repeat("?, ", len(args)), ", ") + ")", args
		}},
		Fields: []crud.Field{
			{Key: "company_code", Label: "Buchungskreis", Short: "BuKr", Type: tText, Listable: true, ReadOnly: true, Lookup: lookupCC},
			{Key: "path", Label: "Datei in der Ablage", Type: tText, ReadOnly: true},
			{Key: "target", Label: "Ablage", Type: tText, ReadOnly: true, Lookup: lookupStoreTarget},
			{Key: "sent_at", Label: "Auf dem Gerät geschrieben am", Short: "Geschrieben", Type: tText, Listable: true, ReadOnly: true},
			{Key: "status", Label: "Status", Type: tSel, Listable: true, ReadOnly: true, Options: msgStatus},
			{Key: "queue_key", Label: "Objekt", Help: "Eigene Warteschlange, z. B. VORGANG AF-2026-0001", Short: "Objekt", Type: tText, Listable: true, ReadOnly: true},
			{Key: "participant_id", Label: "Teilnehmer", Type: tText, Listable: true, ReadOnly: true, Lookup: lookupParticipant},
			{Key: "device_no", Label: "Gerät", Type: tNum, ReadOnly: true},
			{Key: "art", Label: "Nachrichtenart", Short: "Art", Type: tText, Listable: true, ReadOnly: true, Lookup: catalogLookup(msgTypeObject)},
			{Key: "outcome", Label: "Verbleib", Type: tText, Listable: true, ReadOnly: true, Virtual: true, Wide: true,
				Help: "Was aus der Nachricht geworden ist – heutiger Stand: z. B. Meldung neu, im Vorgang (mit dessen Status) oder verworfen. " +
					"Bei Nachrichten, die nicht verarbeitet wurden, das Ergebnis der Verarbeitung."},
			{Key: "process_id", Label: "Vorgang", Type: tText, Listable: true, ReadOnly: true, Virtual: true, Lookup: lookupProcess},
			{Key: "result", Label: "Ergebnis der Verarbeitung", Short: "Ergebnis", Type: tText, ReadOnly: true, Wide: true},
			{Key: "content", Label: "Inhalt der Nachricht", Type: tArea, ReadOnly: true},
			{Key: "module_id", Label: "Modul der App", Short: "Modul", Type: tText, ReadOnly: true},
			{Key: "object_id", Label: "Bezug", Type: tText, ReadOnly: true},
			{Key: "received_at", Label: "Abgeholt am", Short: "Eingang", Type: tText, ReadOnly: true},
			{Key: "processed_at", Label: "Erledigt am", Type: tText, ReadOnly: true},
			{Key: "attempts", Label: "Fehlgeschlagene Versuche", Type: tNum, ReadOnly: true},
			{Key: "next_at", Label: "Nächster Versuch", Type: tText, ReadOnly: true},
			{Key: "signed_by", Label: "Signiert mit", Help: "Schlüssel des Geräts", Type: tText, ReadOnly: true},
			{Key: "message_id", Label: "Nachrichten-ID", Type: tText, ReadOnly: true},
			{Key: "queue_ts", Label: "Zeitstempel", Help: "Millisekunden; Reihenfolge der Verarbeitung", Type: tNum, ReadOnly: true},
			{Key: "size", Label: "Größe (Bytes)", Type: tNum, ReadOnly: true},
			{Key: "cancel_note", Label: "Grund", Help: "Steht im Ergebnis", Type: tArea, ActionOnly: true},
		},
		Actions: []crud.Action{
			{ActionConfig: metamodel.ActionConfig{Name: "retry", Label: "Erneut verarbeiten", Icon: "icon-refresh", Record: true, Bulk: true,
				Confirm: "Die Nachricht erneut verarbeiten? Spätere Nachrichten zum selben Objekt folgen danach."}, Handle: m.messageRetryAction},
			{ActionConfig: metamodel.ActionConfig{Name: "cancel", Label: "Abbrechen …", Icon: "icon-x", Record: true, Fields: []string{"cancel_note"}},
				Handle: m.messageCancelAction},
		},
		Access:   &crud.Access{Object: participantObject, Records: true, CompanyCode: "company_code"},
		Decorate: m.decorateMessage,
	}
}

// decorateMessage füllt „Verbleib“: bei verarbeiteten Nachrichten die Antwort des Fachmoduls
// (Nachrichtenart, Feld Verbleib), sonst das Ergebnis der Verarbeitung.
func (m *Module) decorateMessage(ctx context.Context, rec crud.Record) error {
	rec["outcome"] = rec["result"]
	if crud.Str(rec["status"]) != msgDone {
		return nil
	}
	cc := crud.Str(rec["company_code"])
	row, err := m.one(ctx, "SELECT COALESCE(follow_up, '') FROM export__message_type WHERE company_code = ? AND code = ?", cc, rec["art"])
	if err != nil || row == nil {
		return err
	}
	call := strings.TrimSpace(crud.Str(row[0]))
	if call == "" {
		// leer = Vorschlag der mitgelieferten Art (gilt so auch für Arten, die es schon vor 0.20.0 gab)
		for _, d := range msgTypeDefaults {
			if d["code"] == crud.Str(rec["art"]) {
				call = crud.Str(d["follow_up"])
			}
		}
	}
	obj, act, ok := strings.Cut(call, ".")
	if !ok || obj == "" || act == "" {
		return nil // kein Verbleib hinterlegt („-“ bzw. leer)
	}
	resp, err := m.services.Call(ctx, obj, act, map[string]any{"company_code": cc, "object_id": rec["object_id"], "ref": rec["message_id"]})
	if err != nil {
		return nil // Fachmodul nicht erreichbar oder kein Recht: es bleibt beim Ergebnis
	}
	var out struct {
		Text      string `json:"text"`
		ProcessID string `json:"process_id"`
	}
	if sdk.Decode(resp.Payload, &out) == nil && out.Text != "" {
		rec["outcome"] = out.Text
		if out.ProcessID != "" {
			rec["process_id"] = out.ProcessID
		}
	}
	return nil
}

func (m *Module) setupMessageTypes(ctx context.Context, cc string) (int, error) {
	n := 0
	for i, d := range msgTypeDefaults {
		row, err := m.one(ctx, "SELECT 1 FROM export__message_type WHERE company_code = ? AND code = ?", cc, d["code"])
		if err != nil {
			return 0, err
		}
		if row != nil {
			continue
		}
		fromApp, _ := d["from_app"].(bool)
		if _, err := m.db.Exec(ctx, "INSERT INTO export__message_type (company_code, code, name, handler, ref_kind, follow_up, status_call, from_app, sort_order, is_active) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)",
			cc, d["code"], d["name"], d["handler"], d["ref_kind"], d["follow_up"], d["status_call"], fromApp, (i+1)*10, true); err != nil {
			return 0, err
		}
		n++
	}
	return n, nil
}

// targetMessagesAction: ExportTarget.messages – Nachrichten jetzt abholen und verarbeiten.
func (m *Module) targetMessagesAction(ctx context.Context, req sdk.Request) (sdk.Response, error) {
	var in recordInput
	if err := sdk.Decode(req.Payload, &in); err != nil {
		return sdk.Response{}, err
	}
	cc, code, err := splitKey(in.ID, "Ziel")
	if err != nil {
		return sdk.Response{}, err
	}
	if err := requireWrite(ctx, targetObject, "publish", cc); err != nil {
		return sdk.Response{}, err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	r, err := m.runInbox(ctx, cc, code)
	if err != nil {
		return sdk.Response{}, err
	}
	return sdk.Response{Payload: map[string]any{"message": r.text(code)}}, nil
}

// inboxResult: Zahlen eines Laufs (Abholen und Verarbeiten).
type inboxResult struct{ fetched, invalid, done, rejected, failed, stopped, waiting, cleaned int }

func (r inboxResult) text(code string) string {
	var parts []string
	add := func(n int, f string) {
		if n > 0 {
			parts = append(parts, fmt.Sprintf(f, n))
		}
	}
	add(r.fetched, "%d abgeholt")
	add(r.invalid, "%d ungültig (nicht berücksichtigt)")
	add(r.done, "%d verarbeitet")
	add(r.rejected, "%d abgewiesen")
	add(r.failed, "%d mit Fehler (werden wiederholt)")
	add(r.stopped, "%d angehalten")
	add(r.waiting, "%d warten auf eine frühere Nachricht zum selben Objekt")
	add(r.cleaned, "%d verarbeitete gelöscht")
	if len(parts) == 0 {
		return fmt.Sprintf("Ablage %s: keine neuen Nachrichten", code)
	}
	return fmt.Sprintf("Ablage %s: %s", code, strings.Join(parts, ", "))
}

func (r inboxResult) any() bool { return r != inboxResult{} }

// inboxCfg: Einstellungen des Ziels (Gruppe Rückkanal).
type inboxCfg struct{ minutes, retries, retry, keep int }

func (m *Module) inboxSettings(ctx context.Context, cc, code string) (inboxCfg, error) {
	r, err := m.one(ctx, "SELECT msg_minutes, msg_retries, msg_retry_minutes, msg_keep_days FROM export__target WHERE company_code = ? AND code = ?", cc, code)
	if err != nil || r == nil {
		return inboxCfg{}, err
	}
	pos := func(v any, def int) int {
		if n := toInt(v); n > 0 {
			return n
		}
		return def
	}
	return inboxCfg{minutes: pos(r[0], msgDefaultMinutes), retries: pos(r[1], msgDefaultRetries), retry: pos(r[2], msgDefaultRetry), keep: pos(r[3], msgDefaultKeep)}, nil
}

// runInbox: abholen, verarbeiten, aufräumen. Aufrufer halten m.mu.
func (m *Module) runInbox(ctx context.Context, cc, code string) (inboxResult, error) {
	var res inboxResult
	m.inboxAt[cc+"|"+code] = m.now()
	cfg, err := m.inboxSettings(ctx, cc, code)
	if err != nil {
		return res, err
	}
	if err := m.fetchMessages(ctx, cc, code, &res); err != nil {
		return res, err
	}
	if err := m.processMessages(ctx, cc, code, cfg, &res); err != nil {
		return res, err
	}
	n, err := m.cleanInbox(ctx, cc, code, cfg.keep)
	res.cleaned = n
	return res, err
}

// inboxTick: Zeitgeber (jede Minute) – Ablagen, deren Takt fällig ist.
func (m *Module) inboxTick(ctx context.Context) {
	m.mu.Lock()
	defer m.mu.Unlock()
	res, err := m.db.Query(ctx, "SELECT company_code, code FROM export__target WHERE kind = ? AND is_active = ? ORDER BY company_code, code", targetStore, true)
	if err != nil {
		m.log.Warn("Ablagen nicht gelesen", "error", err)
		return
	}
	for _, r := range res.Rows {
		cc, code := crud.Str(r[0]), crud.Str(r[1])
		cfg, err := m.inboxSettings(ctx, cc, code)
		if err != nil {
			m.log.Warn("Rückkanal: Einstellungen nicht gelesen", "target", cc+"|"+code, "error", err)
			continue
		}
		if last, ok := m.inboxAt[cc+"|"+code]; ok && m.now().Sub(last) < time.Duration(cfg.minutes)*time.Minute-10*time.Second {
			continue
		}
		m.logInbox(ctx, cc, code)
	}
}

func (m *Module) logInbox(ctx context.Context, cc, code string) {
	if r, err := m.runInbox(ctx, cc, code); err != nil {
		m.log.Warn("Rückkanal: Nachrichten nicht abgeholt", "target", cc+"|"+code, "error", err)
	} else if r.any() {
		m.log.Info(r.text(code), "target", cc+"|"+code)
	}
}

// message: Inhalt einer Nachricht aus der App.
type appMessage struct {
	ID       string `json:"id"`
	Art      string `json:"art"`
	Erstellt string `json:"erstellt"`
	Modul    string `json:"modul"`
	Bezug    struct {
		Art     string `json:"art"`
		ID      string `json:"id"`
		Dataset string `json:"dataset"`
	} `json:"bezug"`
	Daten map[string]any `json:"daten"`
}

// pathTime: Zeitstempel aus dem Dateinamen (r/<Millisekunden>-<id>); 0 = ohne.
func pathTime(p string) int64 {
	if s := msgTimeRe.FindStringSubmatch(p); s != nil {
		n, _ := strconv.ParseInt(s[1], 10, 64)
		return n
	}
	return 0
}

// fetchMessages: Stufe 1 – Dateien der Ablage in den Eingang übernehmen und dort löschen.
func (m *Module) fetchMessages(ctx context.Context, cc, code string, res *inboxResult) error {
	t, err := m.storeTarget(ctx, cc, code)
	if err != nil {
		return err
	}
	w, err := t.writer()
	if err != nil {
		return err
	}
	paths, err := w.list(msgPrefix)
	if err != nil || len(paths) == 0 {
		return err
	}
	sort.SliceStable(paths, func(i, j int) bool {
		a, b := pathTime(paths[i]), pathTime(paths[j])
		return a < b || a == b && paths[i] < paths[j]
	})
	box, err := m.boxIdentities(ctx)
	if err != nil {
		return err
	}
	n := 0
	for _, p := range paths {
		prev, err := m.one(ctx, "SELECT status, COALESCE(content, '') FROM export__message WHERE company_code = ? AND path = ?", cc, p)
		if err != nil {
			return err
		}
		// vor 0.11.0 blieb eine Nachricht mit Fehler ohne Inhalt in der Ablage: jetzt übernehmen
		legacy := prev != nil && crud.Str(prev[0]) == msgError && crud.Str(prev[1]) == ""
		if prev != nil && !legacy {
			m.removeMessage(w, p) // schon im Eingang (Löschen war gescheitert bzw. erneut geschickt)
			continue
		}
		if n >= msgMaxRun {
			break
		}
		n++
		rec, err := m.receive(ctx, cc, w, p, box)
		if err != nil {
			m.log.Warn("Rückkanal: Nachricht nicht gelesen", "path", p, "error", err)
			continue // bleibt in der Ablage: nächster Lauf
		}
		rec["target"], rec["received_at"] = code, m.stamp()
		if err := m.saveMessage(ctx, rec, legacy); err != nil {
			return err
		}
		res.fetched++
		if rec["status"] == msgInvalid {
			res.invalid++
		}
		m.removeMessage(w, p)
	}
	return nil
}

func (m *Module) removeMessage(w storeWriter, p string) {
	if err := w.remove(p); err != nil {
		m.log.Warn("Rückkanal: Datei nicht gelöscht", "path", p, "error", err)
	}
}

// receive: Datei lesen, Gerät und Signatur prüfen, entschlüsseln. Ergebnis: Zeile des
// Eingangs (wartet bzw. ungültig); Fehler nur, wenn die Datei liegen bleiben soll.
func (m *Module) receive(ctx context.Context, cc string, w storeWriter, p string, box map[string]age.Identity) (map[string]any, error) {
	rec := map[string]any{"company_code": cc, "path": p, "status": msgInvalid, "attempts": 0, "queue_ts": pathTime(p),
		"result": nil, "processed_at": nil, "next_at": nil}
	invalid := func(why string) (map[string]any, error) {
		rec["result"], rec["processed_at"] = why, m.stamp()
		if rec["queue_ts"] == int64(0) {
			rec["queue_ts"] = m.now().UnixMilli()
		}
		return rec, nil
	}
	b, err := w.get(p)
	if err != nil {
		return nil, err
	}
	rec["size"] = len(b)
	if !msgPathRe.MatchString(p) {
		return invalid("Dateiname ungültig")
	}
	if len(b) > msgMaxSize {
		return invalid(fmt.Sprintf("zu groß (%d Bytes)", len(b)))
	}
	f, err := cm1.Parse(b)
	if err != nil {
		return invalid("kein cm1: " + err.Error())
	}
	rec["signed_by"] = nilIfEmpty(f.Header.SignedBy)
	d, err := m.one(ctx, `SELECT d.participant_id, d.device_no, COALESCE(k.public, ''), COALESCE(k.revoked_at, '') FROM export__device d
		JOIN export__key k ON k.key_name = d.sign_key WHERE d.company_code = ? AND d.sign_key = ?`, cc, f.Header.SignedBy)
	if err != nil {
		return nil, err
	}
	trusted := map[string]ed25519.PublicKey{}
	revoked := false
	if d != nil {
		rec["participant_id"], rec["device_no"] = crud.Str(d[0]), toInt(d[1])
		revoked = crud.Str(d[3]) != ""
		if pub, err := cm1.UnB64(crud.Str(d[2])); err == nil && len(pub) == ed25519.PublicKeySize && !revoked {
			trusted[f.Header.SignedBy] = pub
		}
	}
	h, data, err := cm1.Open(p, b, trusted, box)
	if err != nil {
		why := "nicht geöffnet: " + err.Error()
		switch {
		case d == nil:
			why = fmt.Sprintf("Signaturschlüssel %q unbekannt", f.Header.SignedBy)
		case revoked:
			why = "Schlüssel des Geräts widerrufen (Gerät gesperrt bzw. Schlüssel erneuert)"
		case errors.Is(err, cm1.ErrSig):
			why = "Signatur ungültig"
		}
		if _, raw, err := cm1.OpenUnverified(b, box); err == nil { // nur zur Kontrolle
			m.fillContent(rec, raw)
		}
		return invalid(why)
	}
	if h.Kind != cm1.KindMessage || h.ContentType != cm1.TypeMessage {
		return invalid(fmt.Sprintf("Dateiart %s/%s statt Nachricht", h.Kind, h.ContentType))
	}
	msg := m.fillContent(rec, data)
	if msg == nil {
		return invalid("Inhalt ist kein JSON einer Nachricht")
	}
	if msg.ID == "" || "r/"+msg.ID != p {
		return invalid("Nachrichten-ID passt nicht zum Dateinamen")
	}
	if rec["queue_ts"] == int64(0) {
		if t, err := time.Parse(time.RFC3339, msg.Erstellt); err == nil {
			rec["queue_ts"] = t.UnixMilli()
		} else {
			rec["queue_ts"] = m.now().UnixMilli()
		}
	}
	rec["status"] = msgQueued
	return rec, nil
}

// fillContent: Inhalt lesbar ablegen, Angaben der Nachricht und Warteschlange (Objekt).
func (m *Module) fillContent(rec map[string]any, data []byte) *appMessage {
	var buf bytes.Buffer
	if json.Indent(&buf, data, "", "  ") == nil {
		rec["content"] = buf.String()
	} else {
		rec["content"] = string(data)
	}
	var msg appMessage
	if json.Unmarshal(data, &msg) != nil {
		return nil
	}
	rec["message_id"], rec["art"], rec["module_id"], rec["object_id"], rec["sent_at"] = nilIfEmpty(msg.ID), nilIfEmpty(msg.Art), nilIfEmpty(msg.Modul),
		nilIfEmpty(msg.Bezug.ID), nilIfEmpty(msg.Erstellt)
	switch {
	case msg.Bezug.ID != "":
		rec["queue_key"] = strings.ToUpper(firstNonEmpty(msg.Bezug.Art, "Objekt")) + " " + msg.Bezug.ID
	case crud.Str(rec["participant_id"]) != "":
		rec["queue_key"] = "TEILNEHMER " + crud.Str(rec["participant_id"])
	}
	return &msg
}

// processMessages: Stufe 2 – wartende Nachrichten in der Reihenfolge des Zeitstempels;
// jedes Objekt eine eigene Warteschlange, die bei einem Fehler anhält.
func (m *Module) processMessages(ctx context.Context, cc, code string, cfg inboxCfg, res *inboxResult) error {
	rows, err := m.db.Query(ctx, `SELECT path, status, COALESCE(queue_key, ''), COALESCE(next_at, ''), COALESCE(attempts, 0), COALESCE(content, ''),
		COALESCE(participant_id, ''), COALESCE(device_no, 0) FROM export__message WHERE company_code = ? AND target = ? AND status IN (?, ?, ?)
		ORDER BY queue_ts, path`, cc, code, msgQueued, msgError, msgStopped)
	if err != nil || len(rows.Rows) == 0 {
		return err
	}
	if _, err := m.setupMessageTypes(ctx, cc); err != nil {
		return err
	}
	now := m.stamp()
	blocked := map[string]bool{}
	n := 0
	for _, r := range rows.Rows {
		p, st, q := crud.Str(r[0]), crud.Str(r[1]), crud.Str(r[2])
		if q == "" {
			q = "#" + p
		}
		if blocked[q] {
			res.waiting++
			continue
		}
		if st == msgStopped || st == msgError && crud.Str(r[3]) > now {
			blocked[q] = true
			continue
		}
		if n >= msgMaxRun {
			break
		}
		n++
		status, result := m.handleMessage(ctx, cc, crud.Str(r[5]), crud.Str(r[6]), toInt(r[7]))
		rec := map[string]any{"company_code": cc, "path": p, "status": status, "result": result, "next_at": nil}
		switch status {
		case msgDone:
			rec["processed_at"] = m.stamp()
			if c := crud.Str(r[5]); len(c) > msgSlimFrom {
				rec["content"] = slimContent(c) // die Datei liegt jetzt im Fachmodul (z. B. DMS)
			}
			res.done++
		case msgRejected:
			rec["processed_at"] = m.stamp()
			res.rejected++
		default:
			att := toInt(r[4]) + 1
			rec["attempts"] = att
			if att >= cfg.retries {
				rec["status"], rec["result"] = msgStopped, fmt.Sprintf("%s – nach %d Versuchen angehalten", result, att)
				res.stopped++
			} else {
				delay := time.Duration(cfg.retry) * time.Minute << (att - 1)
				if delay > msgMaxDelay || delay <= 0 {
					delay = msgMaxDelay
				}
				rec["next_at"] = m.now().Add(delay).UTC().Format(time.RFC3339)
				res.failed++
			}
			blocked[q] = true
		}
		if err := m.saveMessage(ctx, rec, true); err != nil {
			return err
		}
	}
	return nil
}

// slimContent: lange Zeichenketten (Base64 von Dateien) durch einen Hinweis ersetzen.
func slimContent(c string) string {
	var v any
	if json.Unmarshal([]byte(c), &v) != nil {
		return c[:msgSlimFrom] + "\n… (gekürzt)"
	}
	var walk func(any) any
	walk = func(x any) any {
		switch t := x.(type) {
		case map[string]any:
			for k, e := range t {
				t[k] = walk(e)
			}
		case []any:
			for i, e := range t {
				t[i] = walk(e)
			}
		case string:
			if len(t) > 2048 {
				return fmt.Sprintf("(%d Zeichen – verarbeitet, im Eingang gekürzt)", len(t))
			}
		}
		return x
	}
	b, err := json.MarshalIndent(walk(v), "", "  ")
	if err != nil {
		return c[:msgSlimFrom]
	}
	return string(b)
}

// cleanInbox: verarbeitete Nachrichten nach keep Tagen löschen.
func (m *Module) cleanInbox(ctx context.Context, cc, code string, keep int) (int, error) {
	cut := m.now().AddDate(0, 0, -keep).UTC().Format(time.RFC3339)
	r, err := m.db.Exec(ctx, "DELETE FROM export__message WHERE company_code = ? AND target = ? AND status = ? AND processed_at < ?", cc, code, msgDone, cut)
	return int(r.RowsAffected), err
}

func (m *Module) saveMessage(ctx context.Context, rec map[string]any, update bool) error {
	cols := []string{"target", "received_at", "status", "result", "processed_at", "message_id", "participant_id", "device_no", "art", "module_id",
		"object_id", "sent_at", "attempts", "size", "queue_key", "queue_ts", "next_at", "signed_by", "content"}
	var args []any
	if update {
		var set []string
		for _, c := range cols {
			if v, ok := rec[c]; ok {
				set = append(set, c+" = ?")
				args = append(args, v)
			}
		}
		args = append(args, rec["company_code"], rec["path"])
		_, err := m.db.Exec(ctx, "UPDATE export__message SET "+strings.Join(set, ", ")+" WHERE company_code = ? AND path = ?", args...)
		return err
	}
	names := []string{"company_code", "path"}
	args = []any{rec["company_code"], rec["path"]}
	for _, c := range cols {
		if v, ok := rec[c]; ok {
			names = append(names, c)
			args = append(args, v)
		}
	}
	_, err := m.db.Exec(ctx, "INSERT INTO export__message ("+strings.Join(names, ", ")+") VALUES ("+strings.TrimSuffix(strings.Repeat("?, ", len(names)), ", ")+")", args...)
	return err
}

// handleMessage: eine geprüfte Nachricht an das Fachmodul geben; liefert Status und Ergebnis.
func (m *Module) handleMessage(ctx context.Context, cc, content, pid string, devNo int) (string, string) {
	var msg appMessage
	if err := json.Unmarshal([]byte(content), &msg); err != nil {
		return msgRejected, "Inhalt: " + err.Error()
	}
	d, err := m.one(ctx, `SELECT d.status, p.status, p.name, COALESCE(p.partner_id, '') FROM export__device d
		JOIN export__participant p ON p.company_code = d.company_code AND p.participant_id = d.participant_id
		WHERE d.company_code = ? AND d.participant_id = ? AND d.device_no = ?`, cc, pid, devNo)
	if err != nil {
		return msgError, err.Error()
	}
	if d == nil {
		return msgRejected, fmt.Sprintf("Gerät %d des Teilnehmers %s unbekannt", devNo, pid)
	}
	name, partner := crud.Str(d[2]), crud.Str(d[3])
	if crud.Str(d[0]) != devActive || crud.Str(d[1]) != tnActive {
		return msgRejected, "Gerät bzw. Teilnehmer gesperrt"
	}
	// Nachrichtenart (Katalog) und Modul (Manifest: Rückkanal, Teilnehmer hat es)
	mt, err := m.one(ctx, "SELECT handler, COALESCE(ref_kind, ''), COALESCE(from_app, false) FROM export__message_type WHERE company_code = ? AND code = ? AND is_active = ?", cc, msg.Art, true)
	if err != nil {
		return msgError, err.Error()
	}
	if mt == nil {
		return msgRejected, fmt.Sprintf("Nachrichtenart %q nicht im Katalog (Einstellungen → Nachrichtenarten der App)", msg.Art)
	}
	if err := m.checkMessageModule(ctx, cc, pid, msg, crud.AsBool(mt[2])); err != nil {
		return msgRejected, err.Error()
	}
	// Bezug: der Teilnehmer sieht das Objekt in einem Dataset
	if kind := crud.Str(mt[1]); kind != "" {
		if !strings.EqualFold(msg.Bezug.Art, kind) || msg.Bezug.ID == "" {
			return msgRejected, fmt.Sprintf("Bezug %s erwartet", kind)
		}
		ok, err := m.one(ctx, `SELECT 1 FROM export__dataset ds JOIN export__access a ON a.company_code = ds.company_code AND a.dataset_id = ds.dataset_id
			WHERE ds.company_code = ? AND ds.store_id = ? AND COALESCE(ds.process_id, ds.key_value, '') = ? AND a.participant_id = ? AND a.until IS NULL`,
			cc, msg.Bezug.Dataset, msg.Bezug.ID, pid)
		if err != nil {
			return msgError, err.Error()
		}
		if ok == nil {
			return msgRejected, fmt.Sprintf("%s %s: der Teilnehmer sieht es nicht (mehr)", kind, msg.Bezug.ID)
		}
	}
	obj, act, _ := strings.Cut(crud.Str(mt[0]), ".")
	data := msg.Daten
	if data == nil {
		data = map[string]any{}
	}
	resp, err := m.services.Call(ctx, obj, act, map[string]any{"company_code": cc, "object_id": msg.Bezug.ID, "data": data,
		"author": name, "partner_id": partner, "ref": msg.ID, "erstellt": msg.Erstellt, "participant_id": pid, "device_no": devNo})
	if err != nil {
		if errors.Is(err, sdk.ErrInvalidArgument) {
			return msgRejected, err.Error()
		}
		return msgError, err.Error()
	}
	out := ""
	if r, ok := resp.Payload.(map[string]any); ok {
		out = crud.Str(r["message"])
	}
	return msgDone, firstNonEmpty(out, "verarbeitet")
}

// checkMessageModule: Nachricht eines Moduls nur, wenn der Teilnehmer das Modul hat und dessen
// Manifest die Art im Rückkanal nennt; Nachrichten der App selbst (from_app) ohne Modul.
func (m *Module) checkMessageModule(ctx context.Context, cc, pid string, msg appMessage, fromApp bool) error {
	if fromApp {
		return nil
	}
	mod, err := m.one(ctx, `SELECT COALESCE(mo.back_channel, '') FROM export__module mo JOIN export__module_access a ON a.company_code = mo.company_code AND a.module_id = mo.module_id
		WHERE mo.company_code = ? AND mo.module_id = ? AND a.participant_id = ? AND a.until IS NULL`, cc, msg.Modul, pid)
	if err != nil {
		return err
	}
	if mod == nil {
		return fmt.Errorf("Modul %q: der Teilnehmer hat es nicht", msg.Modul)
	}
	for _, a := range splitList(crud.Str(mod[0])) {
		if a == msg.Art {
			return nil
		}
	}
	return fmt.Errorf("Modul %s darf %s nicht senden (Manifest: Rückkanal)", msg.Modul, msg.Art)
}

// --- Aktionen an der Nachricht -------------------------------------------------------------

func (m *Module) messageRow(ctx context.Context, id string) (cc, p, status, target string, err error) {
	if cc, p, err = splitKey(id, "Nachricht"); err != nil {
		return
	}
	if err = requireWrite(ctx, participantObject, "update", cc); err != nil {
		return
	}
	r, err := m.one(ctx, "SELECT status, COALESCE(target, '') FROM export__message WHERE company_code = ? AND path = ?", cc, p)
	if err == nil && r == nil {
		err = fmt.Errorf("%w: Nachricht %s", sdk.ErrNotFound, p)
	}
	if err != nil {
		return
	}
	return cc, p, crud.Str(r[0]), crud.Str(r[1]), nil
}

func statusLabel(v string) string {
	for _, o := range msgStatus {
		if o.Value == v {
			return o.Label
		}
	}
	return v
}

// messageRetryAction: ExportMessage.retry – Fehler, angehalten bzw. abgewiesen erneut verarbeiten.
func (m *Module) messageRetryAction(ctx context.Context, req sdk.Request) (sdk.Response, error) {
	var in recordInput
	if err := sdk.Decode(req.Payload, &in); err != nil {
		return sdk.Response{}, err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	cc, p, st, target, err := m.messageRow(ctx, in.ID)
	if err != nil {
		return sdk.Response{}, err
	}
	if st != msgError && st != msgStopped && st != msgRejected {
		return sdk.Response{}, crud.Invalid("Nachricht %s ist %s – erneut verarbeiten nur bei Fehler, angehalten oder abgewiesen", p, statusLabel(st))
	}
	if _, err := m.db.Exec(ctx, "UPDATE export__message SET status = ?, attempts = 0, next_at = NULL, result = NULL, processed_at = NULL WHERE company_code = ? AND path = ?",
		msgQueued, cc, p); err != nil {
		return sdk.Response{}, err
	}
	return m.afterMessageAction(ctx, cc, p, target)
}

// messageCancelAction: ExportMessage.cancel – eine wartende bzw. angehaltene Nachricht abbrechen.
func (m *Module) messageCancelAction(ctx context.Context, req sdk.Request) (sdk.Response, error) {
	var in recordInput
	if err := sdk.Decode(req.Payload, &in); err != nil {
		return sdk.Response{}, err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	cc, p, st, target, err := m.messageRow(ctx, in.ID)
	if err != nil {
		return sdk.Response{}, err
	}
	if st != msgQueued && st != msgError && st != msgStopped {
		return sdk.Response{}, crud.Invalid("Nachricht %s ist %s – abbrechen nur, solange sie wartet, einen Fehler hat oder angehalten ist", p, statusLabel(st))
	}
	result := "abgebrochen"
	if u := userOf(ctx); u != "" {
		result += " von " + u
	}
	if note := strings.TrimSpace(crud.Str(in.Data["cancel_note"])); note != "" {
		result += ": " + note
	}
	if _, err := m.db.Exec(ctx, "UPDATE export__message SET status = ?, result = ?, processed_at = ?, next_at = NULL WHERE company_code = ? AND path = ?",
		msgCancelled, result, m.stamp(), cc, p); err != nil {
		return sdk.Response{}, err
	}
	return m.afterMessageAction(ctx, cc, p, target)
}

// afterMessageAction: die Warteschlangen gleich weiterlaufen lassen und Ergebnis melden.
func (m *Module) afterMessageAction(ctx context.Context, cc, p, target string) (sdk.Response, error) {
	var res inboxResult
	cfg, err := m.inboxSettings(ctx, cc, target)
	if err == nil {
		err = m.processMessages(ctx, cc, target, cfg, &res)
	}
	if err != nil {
		return sdk.Response{}, err
	}
	r, err := m.one(ctx, "SELECT status, COALESCE(result, '') FROM export__message WHERE company_code = ? AND path = ?", cc, p)
	if err != nil || r == nil {
		return sdk.Response{}, err
	}
	msg := "Nachricht: " + statusLabel(crud.Str(r[0]))
	if s := crud.Str(r[1]); s != "" {
		msg += " – " + s
	} else if crud.Str(r[0]) == msgQueued {
		msg += " auf eine frühere Nachricht zum selben Objekt"
	}
	if res.any() {
		msg += "; Warteschlangen: " + strings.TrimPrefix(res.text(target), "Ablage "+target+": ")
	}
	return sdk.Response{Payload: map[string]any{"message": msg}}, nil
}

// boxIdentities: Rückkanalschlüssel des Servers (alle nicht widerrufenen Fassungen).
func (m *Module) boxIdentities(ctx context.Context) (map[string]age.Identity, error) {
	res, err := m.db.Query(ctx, "SELECT key_name, COALESCE(secret, '') FROM export__key WHERE kind = ? AND revoked_at IS NULL", keySrvBox)
	if err != nil {
		return nil, err
	}
	out := map[string]age.Identity{}
	for _, r := range res.Rows {
		sec, err := m.unseal(ctx, crud.Str(r[1]))
		if err != nil {
			return nil, err
		}
		id, err := cm1.Identity(sec)
		if err != nil {
			return nil, fmt.Errorf("Rückkanalschlüssel %s beschädigt", crud.Str(r[0]))
		}
		out[crud.Str(r[0])] = id
	}
	return out, nil
}
