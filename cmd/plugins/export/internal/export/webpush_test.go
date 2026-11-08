package export

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/ecdh"
	"crypto/hkdf"
	"crypto/rand"
	"crypto/sha256"
	"encoding/binary"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

// pushDevice: Browser-Seite einer Push-Anmeldung (Schlüssel, Entschlüsseln nach RFC 8291).
type pushDevice struct {
	key  *ecdh.PrivateKey
	auth []byte
}

func newPushDevice(t *testing.T) *pushDevice {
	k, err := ecdh.P256().GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	a := make([]byte, 16)
	_, _ = rand.Read(a)
	return &pushDevice{key: k, auth: a}
}

func (d *pushDevice) sub(endpoint string) pushSub {
	var s pushSub
	s.Endpoint = endpoint
	s.Keys.P256dh = b64.EncodeToString(d.key.PublicKey().Bytes())
	s.Keys.Auth = b64.EncodeToString(d.auth)
	return s
}

func (d *pushDevice) decrypt(t *testing.T, body []byte) []byte {
	t.Helper()
	salt, rs, idlen := body[:16], binary.BigEndian.Uint32(body[16:20]), int(body[20])
	if rs != 4096 || idlen != 65 {
		t.Fatalf("Kopf: rs %d idlen %d", rs, idlen)
	}
	asPub, ct := body[21:21+idlen], body[21+idlen:]
	as, err := ecdh.P256().NewPublicKey(asPub)
	if err != nil {
		t.Fatal(err)
	}
	shared, _ := d.key.ECDH(as)
	prkKey, _ := hkdf.Extract(sha256.New, shared, d.auth)
	ikm, _ := hkdf.Expand(sha256.New, prkKey, "WebPush: info\x00"+string(d.key.PublicKey().Bytes())+string(asPub), 32)
	prk, _ := hkdf.Extract(sha256.New, ikm, salt)
	cek, _ := hkdf.Expand(sha256.New, prk, "Content-Encoding: aes128gcm\x00", 16)
	nonce, _ := hkdf.Expand(sha256.New, prk, "Content-Encoding: nonce\x00", 12)
	block, _ := aes.NewCipher(cek)
	gcm, _ := cipher.NewGCM(block)
	plain, err := gcm.Open(nil, nonce, ct, nil)
	if err != nil {
		t.Fatalf("entschlüsseln: %v", err)
	}
	if plain[len(plain)-1] != 0x02 {
		t.Fatalf("Abschluss des Datensatzes: %x", plain[len(plain)-1])
	}
	return plain[:len(plain)-1]
}

// RFC 8291, Anhang A: bekannter Beispielwert.
func TestPushEncryptRFC8291(t *testing.T) {
	asKey, _ := b64.DecodeString("yfWPiYE-n46HLnH0KqZOF1fJJU3MYrct3AELtAQ-oRw")
	as, err := ecdh.P256().NewPrivateKey(asKey)
	if err != nil {
		t.Fatal(err)
	}
	salt, _ := b64.DecodeString("DGv6ra1nlYgDCS1FRnbzlw")
	var sub pushSub
	sub.Keys.P256dh = "BCVxsr7N_eNgVRqvHtD0zTZsEc6-VV-JvLexhqUzORcxaOzi6-AYWXvTBHm4bjyPjs7Vd8pZGH6SRpkNtoIAiw4"
	sub.Keys.Auth = "BTBZMqHH6r4Tts7J_aSIgg"
	out, err := pushEncrypt(sub, []byte("When I grow up, I want to be a watermelon"), as, salt)
	if err != nil {
		t.Fatal(err)
	}
	want := "DGv6ra1nlYgDCS1FRnbzlwAAEABBBP4z9KsN6nGRTbVYI_c7VJSPQTBtkgcy27mlmlMoZIIgDll6e3vCYLocInmYWAmS6TlzAC8wEqKK6PBru3jl7A_yl95bQpu6cVPTpK4Mqgkf1CXztLVBSt2Ks3oZwbuwXPXLWyouBWLVWGNWQexSgSxsj_Qulcy4a-fN"
	if got := b64.EncodeToString(out); got != want {
		t.Fatalf("aes128gcm:\n%s\nerwartet\n%s", got, want)
	}
}

// Push über die Ablage: Anmeldung (PUSH_ABO von der App), erstes Abbild ohne Meldung,
// neuer Aushang → genau eine verschlüsselte Meldung an das Gerät; 410 löscht die Anmeldung.
func TestWebPush(t *testing.T) {
	var mu sync.Mutex
	var got [][]byte
	var auths []string
	status := http.StatusCreated
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		mu.Lock()
		defer mu.Unlock()
		if r.Header.Get("Content-Encoding") != "aes128gcm" || r.Header.Get("TTL") == "" {
			t.Errorf("Köpfe: %v", r.Header)
		}
		got, auths = append(got, b), append(auths, r.Header.Get("Authorization"))
		w.WriteHeader(status)
	}))
	defer srv.Close()
	old := pushClient
	pushClient = srv.Client()
	defer func() { pushClient = old }()

	e := faust(t)
	dir := filepath.Join(t.TempDir(), "ablage")
	e.m.cfg.KeyFile = filepath.Join(t.TempDir(), "keys", "master.key")
	e.at("2026-11-06")
	e.create(targetObject, map[string]any{"company_code": "1000", "code": "APP", "name": "Ablage der App", "kind": targetStore, "path": dir,
		"public_url": "https://faust.local:8443/files/ablage", "pwa_url": "https://faust.local:8443/app/"})
	e.h.buildings = []map[string]any{{"key": "AK", "name": "Auerbachs Keller", "from": "2024-03-01"}}
	e.h.notices = []string{"Wasser abgestellt"}
	r := e.create(participantObject, map[string]any{"company_code": "1000", "name": "Gretchen", "partner_id": "4712", "target": "APP"})
	e.create(partRoleObject, map[string]any{"company_code": "1000", "participant_id": r["participant_id"], "role_no": 1, "role": "MIETER"})
	gretchen := newDevice(t, dir, e.must(participantObject, "setup", map[string]any{"id": "1000|TN-2026-0001"}))
	e.create(viewObject, map[string]any{"company_code": "1000", "view_id": "AH", "name": "Aushänge", "view_type": "AUSHANG", "target": "APP"})
	e.must(viewObject, "compose", map[string]any{"id": "1000|AH", "data": map[string]any{}})
	e.m.storeTick(e.ctx)
	st := gretchen.start()
	push, _ := st.Server["push"].(map[string]any)
	vapid, _ := push["vapid"].(string)
	if pk, err := b64.DecodeString(vapid); err != nil || len(pk) != 65 || pk[0] != 4 {
		t.Fatalf("server.push.vapid: %v", st.Server)
	}
	// Anmeldung aus der App: Nachricht der App selbst (ohne Modul)
	pd := newPushDevice(t)
	abo, _ := json.Marshal(pd.sub(srv.URL + "/push/abc"))
	var aboMap map[string]any
	_ = json.Unmarshal(abo, &aboMap)
	content, _ := json.Marshal(appMessage{ID: "M1", Art: "PUSH_ABO", Modul: "app", Daten: map[string]any{"abo": aboMap}})
	if s, res := e.m.handleMessage(e.ctx, "1000", string(content), "TN-2026-0001", 1); s != msgDone || !strings.Contains(res, "gespeichert") {
		t.Fatalf("PUSH_ABO: %s %s", s, res)
	}
	// Modulnachricht ohne Manifest-Eintrag bleibt abgewiesen
	content, _ = json.Marshal(appMessage{ID: "M2", Art: "VORGANG_ANMERKUNG", Modul: "app"})
	if s, _ := e.m.handleMessage(e.ctx, "1000", string(content), "TN-2026-0001", 1); s != msgRejected {
		t.Fatalf("VORGANG_ANMERKUNG ohne Modul: %s", s)
	}
	if len(got) != 0 {
		t.Fatalf("erstes Abbild meldet nichts: %d", len(got))
	}
	// neuer Aushang
	e.h.notices = append(e.h.notices, "Treppenhausreinigung")
	e.must(viewObject, "compose", map[string]any{"id": "1000|AH", "data": map[string]any{}})
	e.m.storeTick(e.ctx)
	if len(got) != 1 {
		t.Fatalf("Meldungen: %d", len(got))
	}
	var msg map[string]any
	if err := json.Unmarshal(pd.decrypt(t, got[0]), &msg); err != nil || msg["titel"] != "Neuer Aushang: Treppenhausreinigung" || msg["modul"] != "aushang" {
		t.Fatalf("Meldung: %v %v", msg, err)
	}
	if !strings.HasPrefix(auths[0], "vapid t=") || !strings.HasSuffix(auths[0], ", k="+vapid) {
		t.Fatalf("Authorization: %s", auths[0])
	}
	if d := e.dataset("DS-2026-0001"); d["push_pending"] != nil || !strings.Contains(d["log"].(string), "Push: 1 Meldung") {
		t.Fatalf("Dataset nach dem Senden: %v", d)
	}
	// unverändert: nichts Neues
	e.must(viewObject, "compose", map[string]any{"id": "1000|AH", "data": map[string]any{}})
	e.m.storeTick(e.ctx)
	if len(got) != 1 {
		t.Fatalf("ohne neuen Aushang gemeldet: %d", len(got))
	}
	// Anmeldung erloschen
	status = http.StatusGone
	e.h.notices = append(e.h.notices, "Schornsteinfeger")
	e.must(viewObject, "compose", map[string]any{"id": "1000|AH", "data": map[string]any{}})
	e.m.storeTick(e.ctx)
	if r, _ := e.m.one(e.ctx, "SELECT push_sub FROM export__device WHERE participant_id = 'TN-2026-0001'"); r[0] != nil {
		t.Fatalf("erloschene Anmeldung bleibt: %v", r[0])
	}
}
