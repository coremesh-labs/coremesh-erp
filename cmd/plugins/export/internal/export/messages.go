package export

import (
	"context"
	"crypto/ed25519"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strings"

	"filippo.io/age"
	"github.com/coremesh-labs/coremesh-erp/pkg/cm1"
	"github.com/coremesh-labs/coremesh/pkg/sdk"
	"github.com/coremesh-labs/coremesh/pkg/sdk/crud"
	"github.com/coremesh-labs/coremesh/pkg/sdk/metamodel"
)

// Rückkanal (seit 0.10.0; PWA_Verteilung_Konzept.txt 4): Die App legt Nachrichten über den
// Worker unter r/<id> in die Ablage (cm1, Art message, verschlüsselt für srv-box, signiert
// mit dem Schlüssel des Geräts). Der Server holt sie ab (Zeitgeber bzw. „Nachrichten
// abholen“), prüft Gerät, Signatur, Modul, Nachrichtenart und Bezug und gibt sie an das
// Fachmodul (Katalog Nachrichtenarten: Aufruf Object.action). Jede Nachricht steht danach
// im Eingang (erledigt bzw. abgewiesen) und wird in der Ablage gelöscht; ein Fehler des
// Fachmoduls lässt sie liegen (nächster Versuch).
//
// Nachricht (application/vnd.coremesh.message+json;v=1):
//   {id, art, erstellt, modul, bezug {art, id, dataset}, daten {…}}
// Aufruf des Fachmoduls: {company_code, object_id, data, author, partner_id, ref}

const (
	msgTypeObject = "ExportMessageType"
	messageObject = "ExportMessage"

	msgPrefix  = "r/"
	msgMaxSize = 1 << 20 // 1 MB (Anmerkungen; Fotos später in Teilen)
	msgMaxRun  = 200     // je Lauf und Ablage

	msgDone     = "DONE"
	msgRejected = "REJECTED"
	msgError    = "ERROR"
)

var msgStatus = []metamodel.Option{
	{Value: msgDone, Label: "verarbeitet", Tone: metamodel.ToneSuccess},
	{Value: msgRejected, Label: "abgewiesen", Tone: metamodel.ToneDanger},
	{Value: msgError, Label: "Fehler (wird wiederholt)", Tone: metamodel.ToneAttention},
}

var msgPathRe = regexp.MustCompile(`^r/[A-Za-z0-9_-]{16,64}$`)

// msgTypeDefaults: Vorschlag des Katalogs Nachrichtenarten.
var msgTypeDefaults = []map[string]any{
	{"code": "VORGANG_ANMERKUNG", "name": "Anmerkung zu einem Vorgang", "handler": "Process.appNote", "ref_kind": "VORGANG"},
}

func (m *Module) messageType() *crud.Entity {
	return &crud.Entity{
		Object: msgTypeObject, Customizing: true, Title: "Nachrichtenarten der App", Icon: "icon-inbox", Table: "export__message_type", Section: "Einstellungen",
		Keys: []string{"company_code", "code"}, Order: "company_code, sort_order, code", StatusField: "is_active", TitleField: "name",
		Filters: []string{"company_code"}, Search: []string{"code", "name"},
		Fields: []crud.Field{
			{Key: "company_code", Label: "Buchungskreis", Short: "BuKr", Type: tText, Required: true, Listable: true, Immutable: true, Lookup: lookupCC},
			{Key: "code", Label: "Schlüssel (wie im Manifest des Moduls, z. B. VORGANG_ANMERKUNG)", Short: "Schlüssel", Type: tText, Required: true, Listable: true, Immutable: true},
			{Key: "name", Label: "Bezeichnung", Type: tText, Required: true, Listable: true},
			{Key: "handler", Label: "Verarbeitung (Systemaufruf Object.action, z. B. Process.appNote)", Short: "Verarbeitung", Type: tText, Required: true, Listable: true},
			{Key: "ref_kind", Label: "Bezug (Art des Objekts, z. B. VORGANG; der Teilnehmer muss es in einem Dataset sehen; leer = ohne Bezug)", Short: "Bezug", Type: tText, Listable: true},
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
		Keys: []string{"company_code", "path"}, Order: "company_code, received_at DESC, path",
		Filters: []string{"company_code", "target", "participant_id", "status", "art"},
		Fields: []crud.Field{
			{Key: "company_code", Label: "Buchungskreis", Short: "BuKr", Type: tText, Listable: true, ReadOnly: true, Lookup: lookupCC},
			{Key: "path", Label: "Datei in der Ablage", Type: tText, ReadOnly: true},
			{Key: "target", Label: "Ablage", Type: tText, ReadOnly: true},
			{Key: "received_at", Label: "Abgeholt am", Short: "Eingang", Type: tText, Listable: true, ReadOnly: true},
			{Key: "status", Label: "Status", Type: tSel, Listable: true, ReadOnly: true, Options: msgStatus},
			{Key: "participant_id", Label: "Teilnehmer", Type: tText, Listable: true, ReadOnly: true, Lookup: lookupParticipant},
			{Key: "device_no", Label: "Gerät", Type: tNum, Listable: true, ReadOnly: true},
			{Key: "art", Label: "Nachrichtenart", Short: "Art", Type: tText, Listable: true, ReadOnly: true, Lookup: catalogLookup(msgTypeObject)},
			{Key: "module_id", Label: "Modul der App", Short: "Modul", Type: tText, ReadOnly: true},
			{Key: "object_id", Label: "Bezug", Type: tText, Listable: true, ReadOnly: true},
			{Key: "sent_at", Label: "Auf dem Gerät geschrieben am", Type: tText, ReadOnly: true},
			{Key: "result", Label: "Ergebnis", Type: tText, Listable: true, ReadOnly: true, Wide: true},
			{Key: "processed_at", Label: "Verarbeitet am", Type: tText, ReadOnly: true},
			{Key: "message_id", Label: "Nachrichten-ID", Type: tText, ReadOnly: true},
			{Key: "attempts", Label: "Versuche", Type: tNum, ReadOnly: true},
			{Key: "size", Label: "Größe (Bytes)", Type: tNum, ReadOnly: true},
		},
		Access: &crud.Access{Object: participantObject, Records: true, CompanyCode: "company_code"},
	}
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
		if _, err := m.db.Exec(ctx, "INSERT INTO export__message_type (company_code, code, name, handler, ref_kind, sort_order, is_active) VALUES (?, ?, ?, ?, ?, ?, ?)",
			cc, d["code"], d["name"], d["handler"], d["ref_kind"], (i+1)*10, true); err != nil {
			return 0, err
		}
		n++
	}
	return n, nil
}

// targetMessagesAction: ExportTarget.messages – Nachrichten jetzt abholen.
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
	r, err := m.fetchMessages(ctx, cc, code)
	if err != nil {
		return sdk.Response{}, err
	}
	return sdk.Response{Payload: map[string]any{"message": r.text(code)}}, nil
}

type fetchResult struct{ done, rejected, failed int }

func (r fetchResult) text(code string) string {
	if r.done+r.rejected+r.failed == 0 {
		return fmt.Sprintf("Ablage %s: keine neuen Nachrichten", code)
	}
	return fmt.Sprintf("Ablage %s: %d Nachrichten verarbeitet, %d abgewiesen, %d mit Fehler (werden wiederholt)", code, r.done, r.rejected, r.failed)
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

// fetchMessages: Nachrichten der Ablage abholen und verarbeiten. Aufrufer halten m.mu.
func (m *Module) fetchMessages(ctx context.Context, cc, code string) (fetchResult, error) {
	var res fetchResult
	t, err := m.storeTarget(ctx, cc, code)
	if err != nil {
		return res, err
	}
	w, err := t.writer()
	if err != nil {
		return res, err
	}
	paths, err := w.list(msgPrefix)
	if err != nil {
		return res, err
	}
	if len(paths) == 0 {
		return res, nil
	}
	if _, err := m.setupMessageTypes(ctx, cc); err != nil {
		return res, err
	}
	box, err := m.boxIdentities(ctx)
	if err != nil {
		return res, err
	}
	for i, p := range paths {
		if i >= msgMaxRun {
			break
		}
		prev, err := m.one(ctx, "SELECT status, COALESCE(attempts, 0) FROM export__message WHERE company_code = ? AND path = ?", cc, p)
		if err != nil {
			return res, err
		}
		if prev != nil && crud.Str(prev[0]) != msgError {
			if err := w.remove(p); err != nil { // schon verarbeitet, Löschen war gescheitert
				m.log.Warn("Rückkanal: Datei nicht gelöscht", "path", p, "error", err)
			}
			continue
		}
		attempts := 1
		if prev != nil {
			attempts = toInt(prev[1]) + 1
		}
		rec := map[string]any{"company_code": cc, "path": p, "target": code, "received_at": m.stamp(), "attempts": attempts}
		status, result := m.handleMessage(ctx, cc, w, p, box, rec)
		rec["status"], rec["result"] = status, result
		if status != msgError {
			rec["processed_at"] = m.stamp()
		}
		if err := m.saveMessage(ctx, rec, prev != nil); err != nil {
			return res, err
		}
		switch status {
		case msgDone:
			res.done++
		case msgRejected:
			res.rejected++
		default:
			res.failed++
			continue // liegen lassen: nächster Versuch
		}
		if err := w.remove(p); err != nil {
			m.log.Warn("Rückkanal: Datei nicht gelöscht", "path", p, "error", err)
		}
	}
	return res, nil
}

func (m *Module) saveMessage(ctx context.Context, rec map[string]any, update bool) error {
	cols := []string{"target", "received_at", "status", "result", "processed_at", "message_id", "participant_id", "device_no", "art", "module_id",
		"object_id", "sent_at", "attempts", "size"}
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

// handleMessage: eine Nachricht prüfen und verarbeiten; liefert Status und Ergebnis.
func (m *Module) handleMessage(ctx context.Context, cc string, w storeWriter, p string, box map[string]age.Identity, rec map[string]any) (string, string) {
	if !msgPathRe.MatchString(p) {
		return msgRejected, "Dateiname ungültig"
	}
	b, err := w.get(p)
	if err != nil {
		return msgError, "nicht gelesen: " + err.Error()
	}
	rec["size"] = len(b)
	if len(b) > msgMaxSize {
		return msgRejected, fmt.Sprintf("zu groß (%d Bytes)", len(b))
	}
	f, err := cm1.Parse(b)
	if err != nil {
		return msgRejected, "kein cm1: " + err.Error()
	}
	// Gerät am Signaturschlüssel
	d, err := m.one(ctx, `SELECT d.participant_id, d.device_no, d.status, p.status, p.name, COALESCE(p.partner_id, ''), COALESCE(k.public, '')
		FROM export__device d JOIN export__participant p ON p.company_code = d.company_code AND p.participant_id = d.participant_id
		JOIN export__key k ON k.key_name = d.sign_key AND k.revoked_at IS NULL
		WHERE d.company_code = ? AND d.sign_key = ?`, cc, f.Header.SignedBy)
	if err != nil {
		return msgError, err.Error()
	}
	if d == nil {
		return msgRejected, fmt.Sprintf("Signaturschlüssel %q unbekannt bzw. nicht mehr gültig", f.Header.SignedBy)
	}
	pid, devNo, name, partner := crud.Str(d[0]), toInt(d[1]), crud.Str(d[4]), crud.Str(d[5])
	rec["participant_id"], rec["device_no"] = pid, devNo
	if crud.Str(d[2]) != devActive || crud.Str(d[3]) != tnActive {
		return msgRejected, "Gerät bzw. Teilnehmer gesperrt"
	}
	pub, err := cm1.UnB64(crud.Str(d[6]))
	if err != nil || len(pub) != ed25519.PublicKeySize {
		return msgError, "Signaturschlüssel des Geräts beschädigt"
	}
	h, data, err := cm1.Open(p, b, map[string]ed25519.PublicKey{f.Header.SignedBy: pub}, box)
	if err != nil {
		return msgRejected, "nicht geöffnet: " + err.Error()
	}
	if h.Kind != cm1.KindMessage || h.ContentType != cm1.TypeMessage {
		return msgRejected, fmt.Sprintf("Dateiart %s/%s statt Nachricht", h.Kind, h.ContentType)
	}
	var msg appMessage
	if err := json.Unmarshal(data, &msg); err != nil {
		return msgRejected, "Inhalt: " + err.Error()
	}
	rec["message_id"], rec["art"], rec["module_id"], rec["object_id"], rec["sent_at"] = nilIfEmpty(msg.ID), nilIfEmpty(msg.Art), nilIfEmpty(msg.Modul),
		nilIfEmpty(msg.Bezug.ID), nilIfEmpty(msg.Erstellt)
	if msg.ID == "" || "r/"+msg.ID != p {
		return msgRejected, "Nachrichten-ID passt nicht zum Dateinamen"
	}
	// Nachrichtenart (Katalog) und Modul (Manifest: Rückkanal, Teilnehmer hat es)
	mt, err := m.one(ctx, "SELECT handler, COALESCE(ref_kind, '') FROM export__message_type WHERE company_code = ? AND code = ? AND is_active = ?", cc, msg.Art, true)
	if err != nil {
		return msgError, err.Error()
	}
	if mt == nil {
		return msgRejected, fmt.Sprintf("Nachrichtenart %q nicht im Katalog (Einstellungen → Nachrichtenarten der App)", msg.Art)
	}
	mod, err := m.one(ctx, `SELECT COALESCE(mo.back_channel, '') FROM export__module mo JOIN export__module_access a ON a.company_code = mo.company_code AND a.module_id = mo.module_id
		WHERE mo.company_code = ? AND mo.module_id = ? AND a.participant_id = ? AND a.until IS NULL`, cc, msg.Modul, pid)
	if err != nil {
		return msgError, err.Error()
	}
	if mod == nil {
		return msgRejected, fmt.Sprintf("Modul %q: der Teilnehmer hat es nicht", msg.Modul)
	}
	allowed := false
	for _, a := range splitList(crud.Str(mod[0])) {
		allowed = allowed || a == msg.Art
	}
	if !allowed {
		return msgRejected, fmt.Sprintf("Modul %s darf %s nicht senden (Manifest: Rückkanal)", msg.Modul, msg.Art)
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
	data2 := msg.Daten
	if data2 == nil {
		data2 = map[string]any{}
	}
	resp, err := m.services.Call(ctx, obj, act, map[string]any{"company_code": cc, "object_id": msg.Bezug.ID, "data": data2,
		"author": name, "partner_id": partner, "ref": msg.ID})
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
