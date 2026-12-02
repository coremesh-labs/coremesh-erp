package export

import (
	"bytes"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/ecdh"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/hkdf"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/coremesh-labs/coremesh/pkg/sdk"
	"github.com/coremesh-labs/coremesh/pkg/sdk/crud"
)

// Push-Benachrichtigungen (seit 0.14.0): Die App meldet sich mit einer Push-Adresse des
// Browsers an (Nachrichtenart PUSH_ABO über den Rückkanal → ExportDevice.pushSubscribe; die
// Adresse steht am Gerät). Liefert ein Fachmodul im Abbild „meldungen“ ([{id, titel, text}],
// z. B. Process.exportNotices je Aushang), merkt sich der Export neue Kennungen am Dataset
// (push_pending) und schickt sie nach dem Veröffentlichen an alle Geräte mit Zugriff –
// direkt an den Push-Dienst des Browsers (Web Push, RFC 8030/8291/8292), ohne Worker.
//
//   - Schlüssel (VAPID, P-256) je Ablage, verschlüsselt in export__secret („vapid“); der
//     öffentliche Teil steht in der Startdatei (server.push.vapid).
//   - Inhalt verschlüsselt für das Gerät (aes128gcm): {titel, text, modul}; der Push-Dienst
//     sieht ihn nicht.
//   - Antwortet der Push-Dienst 404/410, ist die Anmeldung erloschen und wird gelöscht.

const (
	vapidSecret = "vapid"
	pushTTL     = 3 * 24 * 60 * 60 // Sekunden: so lange hält der Push-Dienst die Meldung für ein Gerät ohne Netz
)

var b64 = base64.RawURLEncoding

// pushSub: Anmeldung eines Geräts (PushSubscription des Browsers).
type pushSub struct {
	Endpoint string `json:"endpoint"`
	Keys     struct {
		P256dh string `json:"p256dh"`
		Auth   string `json:"auth"`
	} `json:"keys"`
}

// pushMsg: eine Meldung des Fachmoduls.
type pushMsg struct {
	ID    string `json:"id"`
	Titel string `json:"titel"`
	Text  string `json:"text"`
	Modul string `json:"modul,omitempty"` // seit 0.22.0: bei Meldungen am Teilnehmer
}

// vapidKey: Schlüssel der Ablage (bei Bedarf erzeugt); nil ohne Hauptschlüssel.
func (m *Module) vapidKey(ctx context.Context, cc, target string) (*ecdsa.PrivateKey, error) {
	s, err := m.targetSecret(ctx, cc, target, vapidSecret)
	if err != nil {
		return nil, err
	}
	if s != "" {
		der, err := b64.DecodeString(s)
		if err != nil {
			return nil, err
		}
		k, err := x509.ParsePKCS8PrivateKey(der)
		if err != nil {
			return nil, err
		}
		if ek, ok := k.(*ecdsa.PrivateKey); ok {
			return ek, nil
		}
		return nil, errors.New("VAPID: kein P-256-Schlüssel")
	}
	k, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, err
	}
	der, err := x509.MarshalPKCS8PrivateKey(k)
	if err != nil {
		return nil, err
	}
	if err := m.storeSecret(ctx, cc, target, vapidSecret, b64.EncodeToString(der)); err != nil {
		return nil, err
	}
	return k, nil
}

func vapidPublic(k *ecdsa.PrivateKey) string {
	pk, err := k.PublicKey.ECDH()
	if err != nil {
		return ""
	}
	return b64.EncodeToString(pk.Bytes())
}

// vapidAuth: Authorization-Kopf (RFC 8292) für den Push-Dienst des Endpunkts.
func vapidAuth(k *ecdsa.PrivateKey, endpoint, subject string, now time.Time) (string, error) {
	u, err := url.Parse(endpoint)
	if err != nil {
		return "", err
	}
	head := b64.EncodeToString([]byte(`{"typ":"JWT","alg":"ES256"}`))
	claims, _ := json.Marshal(map[string]any{"aud": u.Scheme + "://" + u.Host, "exp": now.Add(12 * time.Hour).Unix(), "sub": subject})
	signing := head + "." + b64.EncodeToString(claims)
	h := sha256.Sum256([]byte(signing))
	r, s, err := ecdsa.Sign(rand.Reader, k, h[:])
	if err != nil {
		return "", err
	}
	sig := make([]byte, 64)
	r.FillBytes(sig[:32])
	s.FillBytes(sig[32:])
	return "vapid t=" + signing + "." + b64.EncodeToString(sig) + ", k=" + vapidPublic(k), nil
}

// pushEncrypt: Inhalt für das Gerät verschlüsseln (RFC 8291, aes128gcm, ein Datensatz).
// as und salt nur für Tests vorgeben (sonst nil: zufällig).
func pushEncrypt(sub pushSub, plain []byte, as *ecdh.PrivateKey, salt []byte) ([]byte, error) {
	uaPub, err := b64.DecodeString(strings.TrimRight(sub.Keys.P256dh, "="))
	if err != nil {
		return nil, fmt.Errorf("p256dh: %w", err)
	}
	auth, err := b64.DecodeString(strings.TrimRight(sub.Keys.Auth, "="))
	if err != nil {
		return nil, fmt.Errorf("auth: %w", err)
	}
	ua, err := ecdh.P256().NewPublicKey(uaPub)
	if err != nil {
		return nil, fmt.Errorf("p256dh: %w", err)
	}
	if as == nil {
		if as, err = ecdh.P256().GenerateKey(rand.Reader); err != nil {
			return nil, err
		}
	}
	if salt == nil {
		salt = make([]byte, 16)
		if _, err := rand.Read(salt); err != nil {
			return nil, err
		}
	}
	shared, err := as.ECDH(ua)
	if err != nil {
		return nil, err
	}
	asPub := as.PublicKey().Bytes()
	prkKey, err := hkdf.Extract(sha256.New, shared, auth)
	if err != nil {
		return nil, err
	}
	keyInfo := "WebPush: info\x00" + string(uaPub) + string(asPub)
	ikm, err := hkdf.Expand(sha256.New, prkKey, keyInfo, 32)
	if err != nil {
		return nil, err
	}
	prk, err := hkdf.Extract(sha256.New, ikm, salt)
	if err != nil {
		return nil, err
	}
	cek, err := hkdf.Expand(sha256.New, prk, "Content-Encoding: aes128gcm\x00", 16)
	if err != nil {
		return nil, err
	}
	nonce, err := hkdf.Expand(sha256.New, prk, "Content-Encoding: nonce\x00", 12)
	if err != nil {
		return nil, err
	}
	block, err := aes.NewCipher(cek)
	if err != nil {
		return nil, err
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return nil, err
	}
	rec := append(append([]byte{}, plain...), 0x02) // letzter Datensatz
	var out bytes.Buffer
	out.Write(salt)
	_ = binary.Write(&out, binary.BigEndian, uint32(4096))
	out.WriteByte(byte(len(asPub)))
	out.Write(asPub)
	out.Write(gcm.Seal(nil, nonce, rec, nil))
	return out.Bytes(), nil
}

var pushClient = &http.Client{Timeout: 20 * time.Second}

// errPushGone: Anmeldung erloschen (404/410).
var errPushGone = errors.New("Push-Anmeldung erloschen")

func sendPush(ctx context.Context, k *ecdsa.PrivateKey, subject string, sub pushSub, payload []byte, now time.Time) error {
	body, err := pushEncrypt(sub, payload, nil, nil)
	if err != nil {
		return err
	}
	auth, err := vapidAuth(k, sub.Endpoint, subject, now)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, sub.Endpoint, bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Encoding", "aes128gcm")
	req.Header.Set("Content-Type", "application/octet-stream")
	req.Header.Set("TTL", fmt.Sprint(pushTTL))
	req.Header.Set("Urgency", "high")
	req.Header.Set("Authorization", auth)
	resp, err := pushClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	switch {
	case resp.StatusCode == http.StatusNotFound || resp.StatusCode == http.StatusGone:
		return errPushGone
	case resp.StatusCode >= 300:
		return fmt.Errorf("Push-Dienst: HTTP %d", resp.StatusCode)
	}
	return nil
}

// pushSubject: Absender für den Push-Dienst (https-Adresse der Ablage bzw. der App).
func pushSubject(t *storeTgt) string {
	for _, u := range []string{t.pwaURL, t.publicURL} {
		if strings.HasPrefix(u, "https://") {
			return u
		}
	}
	return ""
}

// startPush: Angabe für die Startdatei (server.push); nil = ohne Push.
func (m *Module) startPush(ctx context.Context, t *storeTgt) map[string]any {
	if pushSubject(t) == "" {
		return nil
	}
	k, err := m.vapidKey(ctx, t.cc, t.code)
	if err != nil || k == nil {
		if err != nil {
			m.log.Warn("Push: Schlüssel der Ablage", "target", t.cc+"|"+t.code, "error", err)
		}
		return nil
	}
	return map[string]any{"vapid": vapidPublic(k)}
}

// notePushes: neue Meldungen eines Abbilds am Dataset vormerken (erstes Abbild: nur merken).
func (m *Module) notePushes(ctx context.Context, cc, dsID string, msgs []pushMsg) error {
	r, err := m.one(ctx, `SELECT COALESCE(d.push_ids, ''), COALESCE(d.push_pending, ''), COALESCE(d.state_count, 0), COALESCE(t.push, true) FROM export__dataset d
		LEFT JOIN export__view_type t ON t.company_code = d.company_code AND t.code = d.view_type WHERE d.company_code = ? AND d.dataset_id = ?`, cc, dsID)
	if err != nil || r == nil {
		return err
	}
	var known []string
	var pending []pushMsg
	_ = json.Unmarshal([]byte(crud.Str(r[0])), &known)
	_ = json.Unmarshal([]byte(crud.Str(r[1])), &pending)
	seen := map[string]bool{}
	for _, k := range known {
		seen[k] = true
	}
	// erstes Abbild bzw. Push der Sichtart aus: nur merken, nichts melden
	first := (crud.Str(r[0]) == "" && toInt(r[2]) == 0) || !crud.AsBool(r[3])
	ids := []string{}
	for _, p := range msgs {
		ids = append(ids, p.ID)
		if !seen[p.ID] && !first {
			pending = append(pending, p)
		}
	}
	ij, _ := json.Marshal(ids)
	var pj any
	if len(pending) > 0 {
		b, _ := json.Marshal(pending)
		pj = string(b)
	}
	_, err = m.db.Exec(ctx, "UPDATE export__dataset SET push_ids = ?, push_pending = ? WHERE company_code = ? AND dataset_id = ?", string(ij), pj, cc, dsID)
	return err
}

// sendPushes: vorgemerkte Meldungen der gelieferten Datasets an die Geräte mit Zugriff.
// Fehler einzelner Geräte stehen im Protokoll des Datasets; das Veröffentlichen läuft weiter.
func (m *Module) sendPushes(ctx context.Context, t *storeTgt) (int, error) {
	res, err := m.db.Query(ctx, `SELECT dataset_id, push_pending, COALESCE(view_type, '') FROM export__dataset WHERE company_code = ? AND store_target = ?
		AND push_pending IS NOT NULL AND COALESCE(store_version, 0) > 0 AND status <> ?`, t.cc, t.code, dsDeleted)
	if err != nil || len(res.Rows) == 0 {
		return 0, err
	}
	subject := pushSubject(t)
	var k *ecdsa.PrivateKey
	if subject != "" {
		if k, err = m.vapidKey(ctx, t.cc, t.code); err != nil {
			return 0, err
		}
	}
	sent := 0
	for _, r := range res.Rows {
		dsID := crud.Str(r[0])
		var pending []pushMsg
		_ = json.Unmarshal([]byte(crud.Str(r[1])), &pending)
		modul := m.appModule(ctx, t.cc, crud.Str(r[2]))
		var notes []string
		if k != nil && len(pending) > 0 {
			devs, err := m.db.Query(ctx, `SELECT DISTINCT d.participant_id, d.device_no, d.push_sub FROM export__access a
				JOIN export__participant p ON p.company_code = a.company_code AND p.participant_id = a.participant_id
				JOIN export__device d ON d.company_code = a.company_code AND d.participant_id = a.participant_id
				WHERE a.company_code = ? AND a.dataset_id = ? AND a.until IS NULL AND p.status = ? AND d.status = ? AND d.push_sub IS NOT NULL`,
				t.cc, dsID, tnActive, devActive)
			if err != nil {
				return sent, err
			}
			for i := range pending {
				pending[i].Modul = modul
			}
			n, nn := m.pushDevices(ctx, t, k, subject, devs.Rows, pending)
			sent, notes = sent+n, nn
		}
		line := fmt.Sprintf("%s Push: %d Meldung(en)", m.stamp(), len(pending))
		if len(notes) > 0 {
			line += " – " + strings.Join(notes, "; ")
		}
		if _, err := m.db.Exec(ctx, "UPDATE export__dataset SET push_pending = NULL, log = CASE WHEN COALESCE(log, '') = '' THEN '' ELSE log || ? END || ? WHERE company_code = ? AND dataset_id = ?",
			"\n", line, t.cc, dsID); err != nil {
			return sent, err
		}
	}
	return sent, nil
}

// pushDevices: Meldungen an die Geräte (Teilnehmer, Nr., Anmeldung); erloschene Anmeldungen
// werden gelöscht. Liefert die Zahl der gesendeten und Bemerkungen für das Protokoll.
func (m *Module) pushDevices(ctx context.Context, t *storeTgt, k *ecdsa.PrivateKey, subject string, devs [][]any, msgs []pushMsg) (int, []string) {
	sent := 0
	var notes []string
	for _, d := range devs {
		var sub pushSub
		if json.Unmarshal([]byte(crud.Str(d[2])), &sub) != nil || sub.Endpoint == "" {
			continue
		}
		for _, p := range msgs {
			payload, _ := json.Marshal(map[string]any{"titel": p.Titel, "text": p.Text, "modul": p.Modul, "id": p.ID})
			err := sendPush(ctx, k, subject, sub, payload, m.now())
			if errors.Is(err, errPushGone) {
				_, _ = m.db.Exec(ctx, "UPDATE export__device SET push_sub = NULL, push_at = NULL WHERE company_code = ? AND participant_id = ? AND device_no = ?",
					t.cc, crud.Str(d[0]), toInt(d[1]))
				notes = append(notes, fmt.Sprintf("%s Gerät %d: Push-Anmeldung erloschen", crud.Str(d[0]), toInt(d[1])))
				break
			}
			if err != nil {
				notes = append(notes, fmt.Sprintf("%s Gerät %d: %v", crud.Str(d[0]), toInt(d[1]), err))
				continue
			}
			sent++
		}
	}
	return sent, notes
}

// pushSubscribeAction: ExportDevice.pushSubscribe – Nachricht PUSH_ABO aus der App
// {company_code, participant_id, device_no, data: {abo: PushSubscription | null}}.
func (m *Module) pushSubscribeAction(ctx context.Context, req sdk.Request) (sdk.Response, error) {
	var in struct {
		CompanyCode   string         `json:"company_code"`
		ParticipantID string         `json:"participant_id"`
		DeviceNo      int            `json:"device_no"`
		Data          map[string]any `json:"data"`
	}
	if err := sdk.Decode(req.Payload, &in); err != nil {
		return sdk.Response{}, err
	}
	if in.ParticipantID == "" || in.DeviceNo <= 0 {
		return sdk.Response{}, crud.Invalid("Push-Anmeldung: Gerät unbekannt")
	}
	var val any
	text := "Push-Anmeldung entfernt"
	if a, ok := in.Data["abo"].(map[string]any); ok && len(a) > 0 {
		b, _ := json.Marshal(a)
		var sub pushSub
		if json.Unmarshal(b, &sub) != nil || !strings.HasPrefix(sub.Endpoint, "https://") || sub.Keys.P256dh == "" || sub.Keys.Auth == "" {
			return sdk.Response{}, crud.Invalid("Push-Anmeldung unvollständig (endpoint, keys.p256dh, keys.auth)")
		}
		clean, _ := json.Marshal(sub)
		val, text = string(clean), "Push-Anmeldung gespeichert"
	}
	res, err := m.db.Exec(ctx, "UPDATE export__device SET push_sub = ?, push_at = ? WHERE company_code = ? AND participant_id = ? AND device_no = ?",
		val, m.stamp(), in.CompanyCode, in.ParticipantID, in.DeviceNo)
	if err != nil {
		return sdk.Response{}, err
	}
	if res.RowsAffected == 0 {
		return sdk.Response{}, crud.Invalid("Gerät %d des Teilnehmers %s gibt es nicht", in.DeviceNo, in.ParticipantID)
	}
	return sdk.Response{Payload: map[string]any{"message": text}}, nil
}
