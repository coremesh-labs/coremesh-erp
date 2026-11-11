package export

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"fmt"
	"strconv"
	"strings"

	"github.com/coremesh-labs/coremesh-erp/pkg/cm1"
	"github.com/coremesh-labs/coremesh/pkg/sdk"
	"github.com/coremesh-labs/coremesh/pkg/sdk/crud"
	"github.com/coremesh-labs/coremesh/pkg/sdk/metamodel"
	"github.com/coremesh-labs/coremesh/pkg/sdk/module"
)

// Geräte eines Teilnehmers (seit 0.9.0): Jedes Gerät (Handy, Tablet, Rechner) hat einen
// eigenen Benutzerschlüssel und eine eigene Startdatei mit demselben Inhalt. Ein neues
// Gerät lässt die übrigen unberührt; „Schlüssel erneuern“ (neuer QR-Code) ersetzt nur dieses Gerät
// (der alte Schlüssel sieht danach nichts mehr); „Sperren“ sperrt nur dieses Gerät und erneuert die Schlüssel der
// Datasets und Module, die es kannte. Der Teilnehmer bleibt die Einheit für Rollen,
// Freigaben und Zugriffe.

const (
	deviceObject = "ExportDevice"

	devActive = "ACTIVE"
	devLocked = "LOCKED"
)

var deviceStatus = []metamodel.Option{
	{Value: devActive, Label: "aktiv", Tone: metamodel.ToneSuccess},
	{Value: devLocked, Label: "gesperrt", Tone: metamodel.ToneMuted},
}

func (m *Module) device() *crud.Entity {
	return &crud.Entity{
		Object: deviceObject, Title: "Geräte der Teilnehmer", Icon: "icon-smartphone", Table: "export__device", Section: "Sichten",
		Keys: []string{"company_code", "participant_id", "device_no"}, Order: "company_code, participant_id, device_no",
		Filters: []string{"company_code", "participant_id", "status"}, NoCreate: true,
		Fields: []crud.Field{
			{Key: "company_code", Label: "Buchungskreis", Short: "BuKr", Type: tText, Required: true, Listable: true, Immutable: true, Lookup: lookupCC},
			{Key: "participant_id", Label: "Teilnehmer", Type: tText, Required: true, Listable: true, Immutable: true, Lookup: lookupParticipant},
			{Key: "device_no", Label: "Nr.", Type: tNum, Required: true, Listable: true, Immutable: true},
			{Key: "name", Label: "Bezeichnung", Help: "Z. B. Handy, Tablet, Büro", Short: "Gerät", Type: tText, Required: true, Listable: true},
			{Key: "status", Label: "Status", Type: tSel, Listable: true, ReadOnly: true, Options: deviceStatus},
			{Key: "setup_at", Label: "Eingerichtet am", Type: tText, Listable: true, ReadOnly: true},
			{Key: "setup_by", Label: "Eingerichtet von", Type: tText, ReadOnly: true, Lookup: crud.LookupUser},
			{Key: "key_no", Label: "Fassung des Benutzerschlüssels", Type: tNum, ReadOnly: true},
			{Key: "user_key", Label: "Benutzerschlüssel", Type: tText, ReadOnly: true},
			{Key: "start_version", Label: "Fassung der Startdatei", Type: tNum, ReadOnly: true},
			{Key: "start_at", Label: "Startdatei geschrieben am", Short: "Startdatei", Type: tText, Listable: true, ReadOnly: true},
			{Key: "locked_at", Label: "Gesperrt am", Type: tText, ReadOnly: true},
			{Key: "push_at", Label: "Benachrichtigungen erlaubt am", Short: "Push", Type: tText, Listable: true, ReadOnly: true,
				Help: "Die App hat sich für Push-Benachrichtigungen angemeldet (Nachricht PUSH_ABO). Leer: keine Anmeldung, abgemeldet oder vom Push-Dienst erloschen."},
			{Key: "note", Label: "Bemerkung", Type: tText},
		},
		// seit 0.14.0: Push-Anmeldung aus der App (Nachrichtenart PUSH_ABO, webpush.go)
		Routes: map[string]module.HandlerFunc{"pushSubscribe": m.pushSubscribeAction},
		Actions: []crud.Action{
			{ActionConfig: metamodel.ActionConfig{Name: "setup", Label: "Schlüssel erneuern …", Icon: "icon-key", Record: true,
				Confirm: "Neuen Schlüssel für dieses Gerät erzeugen? Es gibt einen neuen QR-Code bzw. Link, den das Gerät öffnen muss; bis dahin sieht es nichts mehr. Die übrigen Geräte bleiben."},
				Handle: m.deviceSetupAction},
			// seit 0.17.0: neuer Schlüssel per Einladung statt QR-Code
			{ActionConfig: metamodel.ActionConfig{Name: "invite", Label: "Neu einladen …", Icon: "icon-mail", Record: true,
				Confirm: "Neuen Schlüssel für dieses Gerät per Einladung (Link per Mail, Code per Brief)? Bis zum Einlösen sieht das Gerät nichts mehr; offene Einladungen des Geräts werden ungültig."},
				Handle: m.deviceInviteAction},
			{ActionConfig: metamodel.ActionConfig{Name: "lock", Label: "Sperren", Icon: "icon-lock", Record: true,
				Confirm: "Gerät sperren (z. B. verloren)? Die App löscht dort beim nächsten Öffnen alle Daten; die übrigen Geräte bekommen neue Schlüssel."},
				Handle: m.deviceLockAction},
		},
		Access: &crud.Access{Object: participantObject, Records: true, CompanyCode: "company_code"},
		CheckRecord: func(ctx context.Context, action string, rec crud.Record) error {
			if action == "delete" {
				return crud.Invalid("Geräte werden gesperrt, nicht gelöscht")
			}
			return requireWrite(ctx, participantObject, action, crud.Str(rec["company_code"]))
		},
		Validate: func(ctx context.Context, rec, old crud.Record) error {
			rec["name"] = strings.TrimSpace(crud.Str(rec["name"]))
			rec["note"] = nilIfEmpty(strings.TrimSpace(crud.Str(rec["note"])))
			return nil
		},
	}
}

// devRow: ein eingerichtetes Gerät (für die Startdateien).
type devRow struct {
	no                         int
	status, key, public, start string
	hash, name, signKey        string
	version, keyNo             int
}

func (m *Module) devicesOf(ctx context.Context, cc, pid string) ([]*devRow, error) {
	res, err := m.db.Query(ctx, `SELECT device_no, status, COALESCE(user_key, ''), COALESCE(user_public, ''), COALESCE(start_id, ''), COALESCE(start_hash, ''),
		COALESCE(start_version, 0), name, COALESCE(sign_key, ''), COALESCE(key_no, 0) FROM export__device WHERE company_code = ? AND participant_id = ? ORDER BY device_no`, cc, pid)
	if err != nil {
		return nil, err
	}
	var out []*devRow
	for _, r := range res.Rows {
		out = append(out, &devRow{no: toInt(r[0]), status: crud.Str(r[1]), key: crud.Str(r[2]), public: crud.Str(r[3]), start: crud.Str(r[4]),
			hash: crud.Str(r[5]), version: toInt(r[6]), name: crud.Str(r[7]), signKey: crud.Str(r[8]), keyNo: toInt(r[9])})
	}
	return out, nil
}

// migrateDevices: Einrichtung aus der Zeit vor 0.9.0 (Schlüssel und Startdatei am
// Teilnehmer) wird Gerät 1. Läuft vor jeder Veröffentlichung und Einrichtung; nur
// Teilnehmer ohne Geräte.
func (m *Module) migrateDevices(ctx context.Context, cc string) error {
	res, err := m.db.Query(ctx, `SELECT p.participant_id, p.status, p.user_key, COALESCE(p.user_public, ''), p.start_id, COALESCE(p.start_hash, ''),
		COALESCE(p.start_at, ''), COALESCE(p.setup_at, ''), COALESCE(p.setup_by, ''), COALESCE(p.locked_at, ''), COALESCE(p.key_no, 0), COALESCE(p.start_version, 0)
		FROM export__participant p WHERE p.company_code = ? AND p.start_id IS NOT NULL AND p.user_key IS NOT NULL
		AND NOT EXISTS (SELECT 1 FROM export__device d WHERE d.company_code = p.company_code AND d.participant_id = p.participant_id)`, cc)
	if err != nil {
		return err
	}
	for _, r := range res.Rows {
		status := devActive
		if crud.Str(r[1]) == tnLocked {
			status = devLocked
		}
		if _, err := m.db.Exec(ctx, `INSERT INTO export__device (company_code, participant_id, device_no, name, status, user_key, user_public, start_id, start_hash,
			start_at, setup_at, setup_by, locked_at, key_no, start_version) VALUES (?, ?, 1, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			cc, r[0], "Gerät 1", status, r[2], r[3], r[4], nilIfEmpty(crud.Str(r[5])), nilIfEmpty(crud.Str(r[6])), nilIfEmpty(crud.Str(r[7])),
			nilIfEmpty(crud.Str(r[8])), nilIfEmpty(crud.Str(r[9])), toInt(r[10]), toInt(r[11])); err != nil {
			return err
		}
	}
	return nil
}

// participantSetupAction: ExportParticipant.setup – neues Gerät (Benutzerschlüssel in
// neuer Fassung, eigene Startdatei); der Einrichtungslink mit dem privaten Schlüssel
// erscheint einmal. Die übrigen Geräte bleiben.
func (m *Module) participantSetupAction(ctx context.Context, req sdk.Request) (sdk.Response, error) {
	var in recordInput
	if err := sdk.Decode(req.Payload, &in); err != nil {
		return sdk.Response{}, err
	}
	cc, id, err := splitKey(in.ID, "Teilnehmer")
	if err != nil {
		return sdk.Response{}, err
	}
	return m.setupDevice(ctx, cc, id, 0, strings.TrimSpace(crud.Str(in.Data["device_name"])))
}

// deviceSetupAction: ExportDevice.setup – Schlüssel des Geräts erneuern (neuer Schlüssel,
// neue Startdatei; die bisherige wird geleert).
func (m *Module) deviceSetupAction(ctx context.Context, req sdk.Request) (sdk.Response, error) {
	cc, pid, no, err := deviceKey(req)
	if err != nil {
		return sdk.Response{}, err
	}
	return m.setupDevice(ctx, cc, pid, no, "")
}

// deviceKey: „2000|TN-2026-0001|2“ → Buchungskreis, Teilnehmer, Gerät.
func deviceKey(req sdk.Request) (string, string, int, error) {
	var in recordInput
	if err := sdk.Decode(req.Payload, &in); err != nil {
		return "", "", 0, err
	}
	cc, rest, err := splitKey(in.ID, "Gerät")
	if err != nil {
		return "", "", 0, err
	}
	pid, n, ok := strings.Cut(rest, "|")
	no, err := strconv.Atoi(n)
	if !ok || pid == "" || err != nil || no <= 0 {
		return "", "", 0, crud.Invalid("Gerät %q: Buchungskreis|Teilnehmer|Nr. erwartet", in.ID)
	}
	return cc, pid, no, nil
}

// setupDevice: no = 0 legt ein neues Gerät an, sonst wird Gerät no neu eingerichtet.
func (m *Module) setupDevice(ctx context.Context, cc, id string, no int, devName string) (sdk.Response, error) {
	if err := requireWrite(ctx, participantObject, "setup", cc); err != nil {
		return sdk.Response{}, err
	}
	if role, err := m.qrBlocked(ctx, cc, id); err != nil {
		return sdk.Response{}, err
	} else if role != "" {
		return sdk.Response{}, crud.Invalid("Einrichtung per QR-Code ist für die Rolle %s ausgeschaltet – bitte „Einladen …“ am Teilnehmer bzw. „Neu einladen …“ am Gerät (Link und Code getrennt)", role)
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	ds, err := m.setupDeviceLink(ctx, cc, id, no, devName)
	if err != nil {
		return sdk.Response{}, err
	}
	link := ds.link.URL(ds.tgt.pwaURL)
	return sdk.Response{Payload: map[string]any{
		"message": fmt.Sprintf("%s – %s: %s. Den QR-Code mit dem Gerät scannen bzw. den Link dort öffnen – er enthält den privaten Schlüssel und wird nur jetzt angezeigt.", ds.name, ds.devName, ds.what),
		"qr":      []map[string]any{{"text": link, "caption": "Einrichtung für " + ds.name + " – " + ds.devName, "level": "L"}},
		"copy":    []map[string]any{{"label": "Einrichtungslink", "value": link}},
	}}, nil
}

// deviceSetup: Ergebnis von setupDeviceLink – Einrichtungsdaten mit dem privaten Schlüssel.
type deviceSetup struct {
	link                cm1.SetupLink
	tgt                 *storeTgt
	name, devName, what string
	devNo               int
}

// setupDeviceLink: Gerät anlegen bzw. neu einrichten (Schlüssel, Startdatei, Veröffentlichung);
// liefert die Einrichtungsdaten. Aufrufer hält m.mu.
func (m *Module) setupDeviceLink(ctx context.Context, cc, id string, no int, devName string) (*deviceSetup, error) {
	if err := m.migrateDevices(ctx, cc); err != nil {
		return nil, err
	}
	p, err := m.one(ctx, `SELECT name, COALESCE(target, ''), status, COALESCE(uid, ''), COALESCE(key_no, 0)
		FROM export__participant WHERE company_code = ? AND participant_id = ?`, cc, id)
	if err != nil {
		return nil, err
	}
	if p == nil {
		return nil, fmt.Errorf("%w: Teilnehmer %s", sdk.ErrNotFound, cc+"|"+id)
	}
	name, tgtCode, uid, keyNo := crud.Str(p[0]), crud.Str(p[1]), crud.Str(p[3]), toInt(p[4])
	tgt, err := m.storeTarget(ctx, cc, tgtCode)
	if err != nil {
		return nil, err
	}
	if tgt.publicURL == "" || tgt.pwaURL == "" {
		return nil, crud.Invalid("Ablage %s: Adresse der Ablage und Adresse der App fehlen (Ziel bearbeiten)", tgt.code)
	}
	sk, err := m.serverKeys(ctx)
	if err != nil {
		return nil, err
	}
	oldStart, what := "", "eingerichtet"
	if no > 0 {
		what = "neuer Schlüssel"
		d, err := m.one(ctx, "SELECT status, COALESCE(start_id, ''), name FROM export__device WHERE company_code = ? AND participant_id = ? AND device_no = ?", cc, id, no)
		if err != nil {
			return nil, err
		}
		if d == nil {
			return nil, fmt.Errorf("%w: Gerät %d von %s", sdk.ErrNotFound, no, id)
		}
		oldStart, devName = crud.Str(d[1]), crud.Str(d[2])
		// bisherige Einrichtung: Startdatei leeren (mit dem alten Schlüssel, den das Gerät noch hat)
		if oldStart != "" && crud.Str(d[0]) == devActive {
			if err := m.writeEmptyStart(ctx, cc, id, no, tgt, sk); err != nil {
				return nil, err
			}
		}
	} else {
		r, err := m.one(ctx, "SELECT COALESCE(MAX(device_no), 0) FROM export__device WHERE company_code = ? AND participant_id = ?", cc, id)
		if err != nil {
			return nil, err
		}
		no = toInt(r[0]) + 1
		if devName == "" {
			devName = fmt.Sprintf("Gerät %d", no)
		}
	}
	if uid == "" {
		uid = cm1.NewID()
	}
	keyNo++
	secret, public, err := cm1.NewAgeKey()
	if err != nil {
		return nil, err
	}
	keyName := fmt.Sprintf("user:%s:%d", uid, keyNo)
	startID := cm1.NewID()
	now, by := m.stamp(), nilIfEmpty(userOf(ctx))
	err = m.db.InTx(ctx, nil, func(ctx context.Context) error {
		if err := m.insertKey(ctx, keyName, keyUser, keyNo, cc, "", id, public, ""); err != nil {
			return err
		}
		if err := m.revokeDeviceSigner(ctx, cc, id, no); err != nil {
			return err
		}
		if oldStart != "" {
			if _, err := m.db.Exec(ctx, "UPDATE export__store_file SET unused_since = ? WHERE company_code = ? AND target = ? AND path = ? AND unused_since IS NULL",
				now, cc, tgt.code, "i/"+oldStart); err != nil {
				return err
			}
		}
		res, err := m.db.Exec(ctx, `UPDATE export__device SET status = ?, key_no = ?, user_key = ?, user_public = ?, start_id = ?, start_version = 0, start_hash = NULL,
			start_at = NULL, sign_key = NULL, setup_at = ?, setup_by = ?, locked_at = NULL WHERE company_code = ? AND participant_id = ? AND device_no = ?`,
			devActive, keyNo, keyName, public, startID, now, by, cc, id, no)
		if err != nil {
			return err
		}
		if res.RowsAffected == 0 {
			if _, err := m.db.Exec(ctx, `INSERT INTO export__device (company_code, participant_id, device_no, name, status, key_no, user_key, user_public, start_id,
				start_version, setup_at, setup_by) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, 0, ?, ?)`, cc, id, no, devName, devActive, keyNo, keyName, public, startID, now, by); err != nil {
				return err
			}
		}
		_, err = m.db.Exec(ctx, `UPDATE export__participant SET status = ?, uid = ?, key_no = ?, setup_at = ?, setup_by = ?, locked_at = NULL,
			log = CASE WHEN COALESCE(log, '') = '' THEN '' ELSE log || ? END || ? WHERE company_code = ? AND participant_id = ?`, tnActive, uid, keyNo, now, by, "\n",
			fmt.Sprintf("%s %s (Gerät %d) %s von %s (Schlüssel %s)", now, devName, no, what, firstNonEmpty(userOf(ctx), "System"), keyName), cc, id)
		return err
	})
	if err != nil {
		return nil, err
	}
	if _, err := m.publish(ctx, cc, tgt.code); err != nil {
		return nil, err
	}
	sig := sk.sigs[0]
	link := cm1.SetupLink{Ablage: tgt.publicURL, Start: startID, Name: name, Key: cm1.LinkKey{Name: keyName, Secret: secret},
		Sig: cm1.LinkSigner{Key: sig.name, Public: sig.public}}
	return &deviceSetup{link: link, tgt: tgt, name: name, devName: devName, what: what, devNo: no}, nil
}

// deviceLockAction: ExportDevice.lock – Startdatei des Geräts leeren; Datasets und Module
// des Teilnehmers bekommen neue Schlüssel (das Gerät kannte die bisherigen).
func (m *Module) deviceLockAction(ctx context.Context, req sdk.Request) (sdk.Response, error) {
	cc, pid, no, err := deviceKey(req)
	if err != nil {
		return sdk.Response{}, err
	}
	if err := requireWrite(ctx, participantObject, "lock", cc); err != nil {
		return sdk.Response{}, err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	d, err := m.one(ctx, `SELECT d.status, d.name, COALESCE(p.target, ''), p.status FROM export__device d JOIN export__participant p
		ON p.company_code = d.company_code AND p.participant_id = d.participant_id WHERE d.company_code = ? AND d.participant_id = ? AND d.device_no = ?`, cc, pid, no)
	if err != nil {
		return sdk.Response{}, err
	}
	if d == nil {
		return sdk.Response{}, fmt.Errorf("%w: Gerät %d von %s", sdk.ErrNotFound, no, pid)
	}
	if crud.Str(d[0]) == devLocked {
		return sdk.Response{}, crud.Invalid("%s (Gerät %d) ist schon gesperrt", crud.Str(d[1]), no)
	}
	now := m.stamp()
	if _, err := m.db.Exec(ctx, "UPDATE export__device SET status = ?, locked_at = ? WHERE company_code = ? AND participant_id = ? AND device_no = ?",
		devLocked, now, cc, pid, no); err != nil {
		return sdk.Response{}, err
	}
	if err := m.revokeDeviceSigner(ctx, cc, pid, no); err != nil {
		return sdk.Response{}, err
	}
	if _, err := m.db.Exec(ctx, `UPDATE export__participant SET log = CASE WHEN COALESCE(log, '') = '' THEN '' ELSE log || ? END || ?
		WHERE company_code = ? AND participant_id = ?`, "\n", fmt.Sprintf("%s %s (Gerät %d) gesperrt von %s", now, crud.Str(d[1]), no, firstNonEmpty(userOf(ctx), "System")),
		cc, pid); err != nil {
		return sdk.Response{}, err
	}
	msg := fmt.Sprintf("%s (Gerät %d) gesperrt", crud.Str(d[1]), no)
	if crud.Str(d[3]) == tnActive {
		out, err := m.publishOpts(ctx, cc, crud.Str(d[2]), pid)
		if err != nil {
			return sdk.Response{}, err
		}
		msg += " – " + out
	}
	return sdk.Response{Payload: map[string]any{"message": msg}}, nil
}

// emptyStartNote: Hinweis der leeren Startdatei – die App zeigt ihn statt der Module.
const emptyStartNote = "Dieses Gerät ist nicht mehr eingerichtet: Der Zugang wurde neu eingerichtet oder gesperrt. Bitte den neuen Einrichtungslink öffnen bzw. bei der Verwaltung anfragen."

// writeEmptyStart: Startdatei eines Geräts mit leeren Listen (gesperrt bzw. neu
// eingerichtet) – die App löscht dann alles; die Datei wird nach der Aufbewahrung gelöscht.
func (m *Module) writeEmptyStart(ctx context.Context, cc, pid string, no int, t *storeTgt, sk *serverKeys) error {
	r, err := m.one(ctx, `SELECT p.name, COALESCE(p.uid, ''), COALESCE(d.user_key, ''), COALESCE(d.user_public, ''), COALESCE(d.start_id, ''), COALESCE(d.start_version, 0)
		FROM export__device d JOIN export__participant p ON p.company_code = d.company_code AND p.participant_id = d.participant_id
		WHERE d.company_code = ? AND d.participant_id = ? AND d.device_no = ?`, cc, pid, no)
	if err != nil || r == nil || crud.Str(r[4]) == "" || crud.Str(r[3]) == "" {
		return err
	}
	w, err := t.writer()
	if err != nil {
		return err
	}
	st := startJSON{Fassung: toInt(r[5]) + 1, Erstellt: m.stamp(), Teilnehmer: map[string]any{"id": crud.Str(r[1]), "name": crud.Str(r[0])},
		Server: map[string]any{}, Schluessel: []map[string]any{}, Datasets: []map[string]any{}, Modules: []string{},
		Hinweise: []any{emptyStartNote}}
	if err := m.writeStart(ctx, t, w, sk, crud.Str(r[4]), crud.Str(r[2]), crud.Str(r[3]), st); err != nil {
		return err
	}
	if _, err := m.db.Exec(ctx, "UPDATE export__device SET start_version = ?, start_hash = ?, start_at = ? WHERE company_code = ? AND participant_id = ? AND device_no = ?",
		st.Fassung, lockedHash, m.stamp(), cc, pid, no); err != nil {
		return err
	}
	_, err = m.db.Exec(ctx, "UPDATE export__store_file SET unused_since = ? WHERE company_code = ? AND target = ? AND path = ? AND unused_since IS NULL",
		m.stamp(), cc, t.code, "i/"+crud.Str(r[4]))
	return err
}

// devSigner: Signaturschlüssel eines Geräts für den Rückkanal (Ed25519, Name dev:<uid>:<n>,
// n = Fassung des Benutzerschlüssels). Der Server erzeugt ihn und gibt ihn dem Gerät in
// seiner Startdatei; so bekommen auch schon eingerichtete Geräte einen ohne neuen Link.
type devSigner struct{ name, public, secret string }

func (m *Module) deviceSigner(ctx context.Context, cc, pid, uid string, d *devRow) (devSigner, error) {
	if d.signKey != "" {
		r, err := m.one(ctx, "SELECT COALESCE(public, ''), COALESCE(secret, '') FROM export__key WHERE key_name = ? AND revoked_at IS NULL", d.signKey)
		if err != nil {
			return devSigner{}, err
		}
		if r != nil {
			sec, err := m.unseal(ctx, crud.Str(r[1]))
			if err != nil {
				return devSigner{}, err
			}
			return devSigner{name: d.signKey, public: crud.Str(r[0]), secret: sec}, nil
		}
	}
	seed := make([]byte, ed25519.SeedSize)
	if _, err := rand.Read(seed); err != nil {
		return devSigner{}, err
	}
	sec := cm1.B64(seed)
	sealed, err := m.seal(ctx, sec)
	if err != nil {
		return devSigner{}, err
	}
	pub := cm1.B64(ed25519.NewKeyFromSeed(seed).Public().(ed25519.PublicKey))
	name := fmt.Sprintf("dev:%s:%d", uid, d.keyNo)
	if r, err := m.one(ctx, "SELECT 1 FROM export__key WHERE key_name = ?", name); err != nil {
		return devSigner{}, err
	} else if r != nil {
		name = fmt.Sprintf("dev:%s:%d.%s", uid, d.keyNo, cm1.NewID()[:6]) // Name schon vergeben (widerrufen)
	}
	if err := m.insertKey(ctx, name, keyDevice, d.keyNo, cc, "", pid, pub, sealed); err != nil {
		return devSigner{}, err
	}
	if _, err := m.db.Exec(ctx, "UPDATE export__device SET sign_key = ? WHERE company_code = ? AND participant_id = ? AND device_no = ?", name, cc, pid, d.no); err != nil {
		return devSigner{}, err
	}
	d.signKey = name
	return devSigner{name: name, public: pub, secret: sec}, nil
}

// revokeDeviceSigner: Signaturschlüssel des Geräts widerrufen (gesperrt bzw. neuer Schlüssel).
func (m *Module) revokeDeviceSigner(ctx context.Context, cc, pid string, no int) error {
	_, err := m.db.Exec(ctx, `UPDATE export__key SET revoked_at = ? WHERE revoked_at IS NULL AND key_name IN
		(SELECT sign_key FROM export__device WHERE company_code = ? AND participant_id = ? AND device_no = ? AND sign_key IS NOT NULL)`, m.stamp(), cc, pid, no)
	return err
}

// qrBlocked (seit 0.17.0): Rolle (Schlüssel und Bezeichnung) des Teilnehmers, die keine
// Einrichtung per QR-Code am Bildschirm erlaubt; "" = erlaubt.
func (m *Module) qrBlocked(ctx context.Context, cc, pid string) (string, error) {
	r, err := m.one(ctx, `SELECT r.code, r.name FROM export__participant_role pr JOIN export__role r ON r.company_code = pr.company_code AND r.code = pr.role
		WHERE pr.company_code = ? AND pr.participant_id = ? AND (pr.valid_to IS NULL OR pr.valid_to >= ?) AND r.qr_setup = ? ORDER BY pr.role_no`, cc, pid, m.today(), false)
	if err != nil || r == nil {
		return "", err
	}
	return crud.Str(r[0]) + " " + crud.Str(r[1]), nil
}
