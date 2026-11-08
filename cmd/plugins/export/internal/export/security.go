package export

import (
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"sort"
	"strings"

	"github.com/coremesh-labs/coremesh-erp/pkg/cm1"
	"github.com/coremesh-labs/coremesh/pkg/sdk"
	"github.com/coremesh-labs/coremesh/pkg/sdk/crud"
	"github.com/coremesh-labs/coremesh/pkg/sdk/metamodel"
	"github.com/coremesh-labs/coremesh/pkg/sdk/module"
)

// Sicherheit der Übertragung (seit 0.18.0). Inhalte der Ablage sind verschlüsselt und signiert;
// ein Abfang-Proxy (Man in the Middle) sieht nur Verschlüsseltes. Dazu:
//
//   - Signierte Abrufe: die App signiert jeden Abruf (i/, o/, m/) mit dem Schlüssel ihres
//     Geräts (Kopf X-CM1-Signatur: <Schlüssel> <Zeit ms> <Signatur>, Text
//     "cm1-get\n<Schlüssel>\n<Pfad>\n<Zeit>"). Der Worker prüft gegen w/geraete.json (schreibt
//     der Server: aktive Geräte mit ihrem öffentlichen Schlüssel, dazu die Regeln des Ziels)
//     und lehnt Falsches ab.
//   - TLS-Merkmale: der Worker merkt sich je Gerät die angebotenen Verschlüsselungsverfahren
//     und meldet Änderungen (gleiche Browserkennung → Warnung, sonst Hinweis).
//   - Signierte App: beim Bereitstellen legt der Server app/shell.sig ab (SHA-256 jeder Datei,
//     signiert mit dem Signaturschlüssel des Servers). Der Service Worker der App übernimmt
//     eine neue Fassung nur mit gültiger Signatur und meldet sonst einen Alarm.
//   - Meldungen: der Worker legt sie unter s/ ab (der Server holt sie im Zeitgeber ab), die
//     App schickt sie über den Rückkanal (Nachrichtenart ALARM) → Sicherheitsmeldungen.

const (
	alarmObject = "ExportAlarm"
	alarmPrefix = "AL"

	secOff      = "OFF"
	secCheck    = "CHECK"
	secRequired = "REQUIRED"

	sevWarn = "WARN"
	sevInfo = "INFO"

	alarmNew     = "NEW"
	alarmChecked = "CHECKED"

	workerConfigPath = "w/geraete.json"
	workerAlarmDir   = "s/"
	appSigFile       = "shell.sig"

	defaultSecWindow = 300
)

var secSignatureOptions = []metamodel.Option{
	{Value: secCheck, Label: "prüfen (Abrufe ohne Signatur noch erlaubt)"},
	{Value: secRequired, Label: "Pflicht für Dateien und Module (o/, m/)"},
	{Value: secOff, Label: "aus"},
}

var alarmSeverity = []metamodel.Option{
	{Value: sevWarn, Label: "Warnung", Tone: metamodel.ToneDanger},
	{Value: sevInfo, Label: "Hinweis", Tone: metamodel.ToneInfo},
}

var alarmStatus = []metamodel.Option{
	{Value: alarmNew, Label: "neu", Tone: metamodel.ToneAttention},
	{Value: alarmChecked, Label: "geprüft", Tone: metamodel.ToneMuted},
}

var alarmSources = []metamodel.Option{
	{Value: "WORKER", Label: "Worker der Ablage"},
	{Value: "APP", Label: "App"},
}

// Arten der Meldungen (Worker bzw. App).
var alarmKinds = []metamodel.Option{
	{Value: "SIGNATURE", Label: "Signatur falsch"},
	{Value: "UNKNOWN_DEVICE", Label: "Gerät unbekannt oder gesperrt"},
	{Value: "TIME", Label: "Zeitstempel außerhalb des Zeitfensters"},
	{Value: "UNSIGNED", Label: "Abruf ohne Signatur"},
	{Value: "TLS", Label: "TLS-Merkmale geändert"},
	{Value: "APP_SIGNATURE", Label: "App-Dateien ohne gültige Signatur"},
	{Value: "APP_FILE", Label: "App-Datei passt nicht zur Signatur"},
}

func (m *Module) alarm() *crud.Entity {
	return &crud.Entity{
		Object: alarmObject, Title: "Sicherheitsmeldungen", Icon: "icon-alert", Table: "export__alarm", Section: "Sichten",
		Keys: []string{"company_code", "alarm_id"}, Order: "company_code, alarm_id DESC", TitleField: "alarm_id",
		Filters: []string{"company_code", "status", "severity", "kind", "participant_id"}, Search: []string{"alarm_id", "key_name", "details", "net"}, NoCreate: true,
		Fields: []crud.Field{
			{Key: "company_code", Label: "Buchungskreis", Short: "BuKr", Type: tText, Required: true, Listable: true, Immutable: true, Lookup: lookupCC},
			{Key: "alarm_id", Label: "Meldung", Short: "Nr.", Type: tText, Listable: true, ReadOnly: true},
			{Key: "occurred_at", Label: "Zeitpunkt", Type: tText, Listable: true, ReadOnly: true},
			{Key: "severity", Label: "Gewicht", Type: tSel, Listable: true, ReadOnly: true, Options: alarmSeverity},
			{Key: "kind", Label: "Art", Type: tSel, Listable: true, ReadOnly: true, Options: alarmKinds},
			{Key: "source", Label: "Gemeldet von", Short: "Von", Type: tSel, Listable: true, ReadOnly: true, Options: alarmSources},
			{Key: "participant_id", Label: "Teilnehmer", Type: tText, Listable: true, ReadOnly: true, Lookup: lookupParticipant},
			{Key: "device_no", Label: "Gerät", Help: "Nummer unter „Geräte“ am Teilnehmer", Type: tNum, Listable: true, ReadOnly: true},
			{Key: "status", Label: "Status", Type: tSel, Listable: true, ReadOnly: true, Options: alarmStatus},
			{Key: "details", Label: "Einzelheiten", Type: tArea, ReadOnly: true, Wide: true},
			{Key: "path", Label: "Abgerufene Datei", Type: tText, ReadOnly: true},
			{Key: "key_name", Label: "Schlüssel des Geräts", Type: tText, ReadOnly: true},
			{Key: "agent", Label: "Browserkennung", Type: tText, ReadOnly: true, Wide: true},
			{Key: "net", Label: "Netzbetreiber", Help: "Laut Cloudflare (keine IP-Adresse)", Type: tText, ReadOnly: true},
			{Key: "country", Label: "Land", Type: tText, ReadOnly: true},
			{Key: "target", Label: "Ziel", Type: tText, ReadOnly: true, Lookup: lookupStoreTarget},
			{Key: "checked_at", Label: "Geprüft am", Type: tText, ReadOnly: true},
			{Key: "checked_by", Label: "Geprüft von", Type: tText, ReadOnly: true, Lookup: crud.LookupUser},
			{Key: "note", Label: "Bemerkung", Help: "Was geprüft wurde. War es ein Angriff: am Teilnehmer das Gerät sperren und neu einladen.", Type: tArea, Wide: true},
		},
		Actions: []crud.Action{
			// Geprüft: die Meldung ist angesehen. War es ein Angriff: am Teilnehmer das Gerät sperren und neu einladen.
			{ActionConfig: metamodel.ActionConfig{Name: "check", Label: "Geprüft", Icon: "icon-check", Record: true, Bulk: true}, Handle: m.alarmCheckAction},
		},
		Routes: map[string]module.HandlerFunc{"fromApp": m.alarmFromAppAction},
		Decorate: func(ctx context.Context, rec crud.Record) error {
			if crud.Str(rec["status"]) != alarmNew {
				rec["_hidden_actions"] = []any{"check"}
			}
			return nil
		},
		Access: &crud.Access{Object: participantObject, Records: true, CompanyCode: "company_code"},
		CheckRecord: func(ctx context.Context, action string, rec crud.Record) error {
			if action == "delete" {
				return crud.Invalid("Sicherheitsmeldungen werden nicht gelöscht")
			}
			return requireWrite(ctx, participantObject, action, crud.Str(rec["company_code"]))
		},
		Validate: func(ctx context.Context, rec, old crud.Record) error {
			if old == nil {
				return crud.Invalid("Sicherheitsmeldungen legen Worker und App an")
			}
			for k := range rec { // nur die Bemerkung ist änderbar
				if k != "note" && k != "company_code" && k != "alarm_id" {
					rec[k] = old[k]
				}
			}
			return nil
		},
	}
}

// alarmIn: eine Meldung (Worker: JSON aus s/, App: Daten der Nachricht ALARM).
type alarmIn struct {
	Art     string `json:"art"`
	Gewicht string `json:"gewicht"`
	Grund   string `json:"grund"`
	Key     string `json:"key"`
	Pfad    string `json:"pfad"`
	Zeit    string `json:"zeit"`
	Agent   string `json:"agent"`
	Netz    string `json:"netz"`
	Land    string `json:"land"`
	Mehr    any    `json:"mehr,omitempty"`
}

func clip(s string, n int) string {
	if len(s) > n {
		return s[:n]
	}
	return s
}

func (m *Module) addAlarm(ctx context.Context, cc, target, source string, a alarmIn, pid string, devNo int) (string, error) {
	kind := strings.ToUpper(clip(a.Art, 32))
	if !validOption(alarmKinds, kind) {
		kind = "SIGNATURE"
	}
	sev := strings.ToUpper(a.Gewicht)
	if sev != sevInfo {
		sev = sevWarn
	}
	if pid == "" && a.Key != "" {
		if d, err := m.one(ctx, "SELECT participant_id, device_no FROM export__device WHERE company_code = ? AND sign_key = ?", cc, a.Key); err == nil && d != nil {
			pid, devNo = crud.Str(d[0]), toInt(d[1])
		}
	}
	details := clip(a.Grund, 2000)
	if a.Mehr != nil {
		if b, err := json.Marshal(a.Mehr); err == nil {
			details += "\n" + clip(string(b), 2000)
		}
	}
	id, err := m.nextNumber(ctx, "export__alarm", "alarm_id", cc, alarmPrefix, m.today()[:4])
	if err != nil {
		return "", err
	}
	at := firstNonEmpty(clip(a.Zeit, 40), m.stamp())
	var dev any
	if devNo > 0 {
		dev = devNo
	}
	if _, err := m.db.Exec(ctx, `INSERT INTO export__alarm (company_code, alarm_id, status, target, source, kind, severity, key_name, participant_id, device_no,
		occurred_at, agent, net, country, path, details, created_at) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		cc, id, alarmNew, nilIfEmpty(target), source, kind, sev, nilIfEmpty(clip(a.Key, 120)), nilIfEmpty(pid), dev, at, nilIfEmpty(clip(a.Agent, 300)),
		nilIfEmpty(clip(a.Netz, 120)), nilIfEmpty(clip(a.Land, 8)), nilIfEmpty(clip(a.Pfad, 200)), nilIfEmpty(details), m.stamp()); err != nil {
		return "", err
	}
	if pid != "" {
		m.participantLog(ctx, cc, pid, fmt.Sprintf("Sicherheitsmeldung %s (%s, %s): %s", id, optionLabel(alarmSeverity, sev), optionLabel(alarmKinds, kind), clip(a.Grund, 200)))
	}
	if sev == sevWarn {
		m.log.Warn("Sicherheitsmeldung", "alarm", cc+"|"+id, "kind", kind, "participant", pid, "reason", clip(a.Grund, 200))
	}
	return id, nil
}

// alarmFromAppAction: ExportAlarm.fromApp – Nachricht ALARM der App (Rückkanal).
func (m *Module) alarmFromAppAction(ctx context.Context, req sdk.Request) (sdk.Response, error) {
	var in struct {
		CompanyCode   string  `json:"company_code"`
		ParticipantID string  `json:"participant_id"`
		DeviceNo      int     `json:"device_no"`
		Erstellt      string  `json:"erstellt"`
		Data          alarmIn `json:"data"`
	}
	if err := sdk.Decode(req.Payload, &in); err != nil {
		return sdk.Response{}, err
	}
	in.Data.Zeit = firstNonEmpty(in.Data.Zeit, in.Erstellt)
	id, err := m.addAlarm(ctx, in.CompanyCode, "", "APP", in.Data, in.ParticipantID, in.DeviceNo)
	if err != nil {
		return sdk.Response{}, err
	}
	return sdk.Response{Payload: map[string]any{"message": "Sicherheitsmeldung " + id}}, nil
}

func (m *Module) alarmCheckAction(ctx context.Context, req sdk.Request) (sdk.Response, error) {
	var in recordInput
	if err := sdk.Decode(req.Payload, &in); err != nil {
		return sdk.Response{}, err
	}
	cc, id, err := splitKey(in.ID, "Meldung")
	if err != nil {
		return sdk.Response{}, err
	}
	if err := requireWrite(ctx, participantObject, "update", cc); err != nil {
		return sdk.Response{}, err
	}
	if _, err := m.db.Exec(ctx, "UPDATE export__alarm SET status = ?, checked_at = ?, checked_by = ? WHERE company_code = ? AND alarm_id = ? AND status = ?",
		alarmChecked, m.stamp(), nilIfEmpty(userOf(ctx)), cc, id, alarmNew); err != nil {
		return sdk.Response{}, err
	}
	return sdk.Response{Payload: map[string]any{"message": "Meldung " + id + " geprüft"}}, nil
}

// fetchAlarms: Meldungen des Workers (s/…) abholen, anlegen, in der Ablage löschen.
func (m *Module) fetchAlarms(ctx context.Context, cc, code string, w storeWriter) (int, error) {
	paths, err := w.list(workerAlarmDir)
	if err != nil {
		return 0, err
	}
	sort.Strings(paths)
	n := 0
	for _, p := range paths {
		if n >= 200 {
			break
		}
		b, err := w.get(p)
		if err != nil {
			continue
		}
		var a alarmIn
		if json.Unmarshal(b, &a) != nil {
			a = alarmIn{Art: "SIGNATURE", Grund: "Meldung des Workers unlesbar: " + clip(string(b), 200)}
		}
		if _, err := m.addAlarm(ctx, cc, code, "WORKER", a, "", 0); err != nil {
			return n, err
		}
		if err := w.remove(p); err != nil {
			return n, err
		}
		n++
	}
	return n, nil
}

// workerConfig: Geräteliste und Regeln für den Worker (w/geraete.json); geschrieben, wenn
// sie sich ändert.
func (m *Module) publishWorkerConfig(ctx context.Context, t *storeTgt, w storeWriter) (bool, error) {
	r, err := m.one(ctx, "SELECT COALESCE(sec_signature, ''), COALESCE(sec_window, 0), COALESCE(sec_tls, true), COALESCE(worker_hash, '') FROM export__target WHERE company_code = ? AND code = ?",
		t.cc, t.code)
	if err != nil || r == nil {
		return false, err
	}
	mode := firstNonEmpty(crud.Str(r[0]), secCheck)
	window := toInt(r[1])
	if window <= 0 {
		window = defaultSecWindow
	}
	res, err := m.db.Query(ctx, `SELECT k.key_name, k.public FROM export__device d JOIN export__participant p ON p.company_code = d.company_code AND p.participant_id = d.participant_id
		JOIN export__key k ON k.key_name = d.sign_key
		WHERE d.company_code = ? AND p.target = ? AND d.status = ? AND p.status = ? AND k.revoked_at IS NULL ORDER BY k.key_name`, t.cc, t.code, devActive, tnActive)
	if err != nil {
		return false, err
	}
	devs := map[string]string{}
	for _, x := range res.Rows {
		devs[crud.Str(x[0])] = crud.Str(x[1])
	}
	cfg := map[string]any{"v": 1, "regeln": map[string]any{"signatur": mode, "fenster_s": window, "tls": crud.AsBool(r[2])}, "geraete": devs}
	b, _ := json.Marshal(cfg)
	h := sha256.Sum256(b)
	hash := hex.EncodeToString(h[:])
	if hash == crud.Str(r[3]) {
		return false, nil
	}
	if err := w.put(workerConfigPath, b); err != nil {
		return false, err
	}
	_, err = m.db.Exec(ctx, "UPDATE export__target SET worker_hash = ? WHERE company_code = ? AND code = ?", hash, t.cc, t.code)
	return err == nil, err
}

// appSigText: Text, über den der Server die Dateien der App signiert (Service Worker baut ihn nach).
func appSigText(files map[string]string) []byte {
	names := make([]string, 0, len(files))
	for n := range files {
		names = append(names, n)
	}
	sort.Strings(names)
	var b strings.Builder
	b.WriteString("cm1-app\n")
	for _, n := range names {
		b.WriteString(n + " " + files[n] + "\n")
	}
	return []byte(b.String())
}

// appSignature: Inhalt von app/shell.sig.
func appSignature(files map[string]string, signer *cm1.Signer, created string) ([]byte, error) {
	if signer == nil {
		return nil, fmt.Errorf("kein Signaturschlüssel des Servers")
	}
	sig := ed25519.Sign(signer.Key, appSigText(files))
	return json.MarshalIndent(map[string]any{"v": 1, "erstellt": created, "key": signer.Name, "dateien": files, "signatur": cm1.B64(sig)}, "", " ")
}
