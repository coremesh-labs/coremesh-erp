package export

import (
	"crypto/sha256"
	"encoding/hex"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

// Beispiel „GET Object“ aus der AWS-Dokumentation (Signature Version 4, Header-Variante).
func TestSignV4AWSExample(t *testing.T) {
	req, _ := http.NewRequest(http.MethodGet, "https://examplebucket.s3.amazonaws.com/test.txt", nil)
	req.Header.Set("Range", "bytes=0-9")
	empty := sha256.Sum256(nil)
	signV4(req, hex.EncodeToString(empty[:]), "AKIAIOSFODNN7EXAMPLE", "wJalrXUtnFEMI/K7MDENG/bPxRfiCYEXAMPLEKEY", "us-east-1", "s3",
		time.Date(2013, 5, 24, 0, 0, 0, 0, time.UTC))
	want := "AWS4-HMAC-SHA256 Credential=AKIAIOSFODNN7EXAMPLE/20130524/us-east-1/s3/aws4_request, " +
		"SignedHeaders=host;range;x-amz-content-sha256;x-amz-date, Signature=f0e8bdb87c964420e857bd35b5d6ed310bd44f0170aba48dd91039c6036bdb41"
	if got := req.Header.Get("Authorization"); got != want {
		t.Fatalf("Authorization:\n%s\n%s", got, want)
	}
}

// fakeR2: S3-Nachbau – prüft die Signatur mit demselben Secret und hält die Objekte.
type fakeR2 struct {
	mu      sync.Mutex
	objects map[string][]byte
	headers map[string]http.Header
	secret  string
}

func (f *fakeR2) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(r.Body)
	sum := sha256.Sum256(body)
	if r.Header.Get("x-amz-content-sha256") != hex.EncodeToString(sum[:]) {
		http.Error(w, "<Code>XAmzContentSHA256Mismatch</Code>", http.StatusBadRequest)
		return
	}
	// Signatur nachrechnen: gleiche Header, gleiche Zeit
	chk, _ := http.NewRequest(r.Method, "http://"+r.Host+r.URL.RequestURI(), nil)
	auth := r.Header.Get("Authorization")
	_, signed, _ := strings.Cut(auth, "SignedHeaders=")
	signed, _, _ = strings.Cut(signed, ",")
	for _, h := range strings.Split(signed, ";") {
		if h != "host" && !strings.HasPrefix(h, "x-amz-") {
			chk.Header.Set(h, r.Header.Get(h))
		}
	}
	at, _ := time.Parse("20060102T150405Z", r.Header.Get("x-amz-date"))
	keyID := strings.TrimPrefix(strings.SplitN(auth, "/", 2)[0], "AWS4-HMAC-SHA256 Credential=")
	signV4(chk, hex.EncodeToString(sum[:]), keyID, f.secret, "auto", "s3", at)
	if chk.Header.Get("Authorization") != auth {
		http.Error(w, "<Code>SignatureDoesNotMatch</Code><Message>falsch signiert</Message>", http.StatusForbidden)
		return
	}
	key := strings.TrimPrefix(r.URL.Path, "/vuv/")
	f.mu.Lock()
	defer f.mu.Unlock()
	switch r.Method {
	case http.MethodPut:
		f.objects[key] = body
		f.headers[key] = r.Header.Clone()
	case http.MethodDelete:
		delete(f.objects, key)
		w.WriteHeader(http.StatusNoContent)
	}
}

func TestAblageR2(t *testing.T) {
	fake := &fakeR2{objects: map[string][]byte{}, headers: map[string]http.Header{}, secret: "geheim-wagner"}
	srv := httptest.NewServer(fake)
	defer srv.Close()
	old := r2Endpoint
	r2Endpoint = func(string) string { return srv.URL }
	defer func() { r2Endpoint = old }()

	e := faust(t)
	e.m.cfg.KeyFile = t.TempDir() + "/master.key"
	e.at("2026-01-10")
	acct := "b13e37b8f6be4158217f34c20c5d5239"
	if _, err := e.call(targetObject, "create", map[string]any{"data": map[string]any{"company_code": "1000", "code": "R2", "name": "R2", "kind": targetStore,
		"provider": "R2", "r2_account": "falsch", "r2_bucket": "vuv", "r2_key_id": "k1", "public_url": "https://vuv.camel-leipzig-14.workers.dev/"}}); err == nil {
		t.Fatal("falsche Account-ID")
	}
	if _, err := e.call(targetObject, "create", map[string]any{"data": map[string]any{"company_code": "1000", "code": "R2", "name": "R2", "kind": targetStore,
		"provider": "R2", "r2_account": acct, "r2_bucket": "vuv", "r2_key_id": "k1", "public_url": "https://vuv.camel-leipzig-14.workers.dev/"}}); err == nil ||
		!strings.Contains(err.Error(), "Secret Access Key fehlt") {
		t.Fatalf("ohne Secret: %v", err)
	}
	e.create(targetObject, map[string]any{"company_code": "1000", "code": "R2", "name": "Ablage R2", "kind": targetStore, "provider": "R2",
		"r2_account": acct, "r2_bucket": "vuv", "r2_key_id": "k1", "r2_secret": "geheim-wagner",
		"public_url": "https://vuv.camel-leipzig-14.workers.dev/", "pwa_url": "https://vuv.camel-leipzig-14.workers.dev/app/"})
	got := e.must(targetObject, "get", map[string]any{"id": "1000|R2"})
	if got["r2_secret"] != nil || got["has_r2_secret"] != true {
		t.Fatalf("Secret sichtbar oder fehlt: %v", got)
	}
	if r, _ := e.m.one(e.ctx, "SELECT value FROM export__secret WHERE target = 'R2'"); r == nil || !strings.HasPrefix(r[0].(string), "x1:") || strings.Contains(r[0].(string), "geheim") {
		t.Fatalf("Secret nicht verschlüsselt: %v", r)
	}
	// Ändern ohne Secret: bleibt
	e.must(targetObject, "update", map[string]any{"id": "1000|R2", "data": map[string]any{"name": "Ablage R2 vuv"}})
	if r := e.must(targetObject, "check", map[string]any{"id": "1000|R2"}); !strings.Contains(r["message"].(string), "in Ordnung") || len(fake.objects) != 0 {
		t.Fatalf("Verbindung: %v %v", r, fake.objects)
	}
	// liefern: Dateien, Index, Startdatei, Modulliste und App im Bucket
	e.create(viewObject, map[string]any{"company_code": "1000", "view_id": "STB", "name": "Steuerbüro", "view_type": "STEUERBUERO", "target": "R2"})
	r := e.create(participantObject, map[string]any{"company_code": "1000", "name": "Wagner", "target": "R2"})
	e.create(partRoleObject, map[string]any{"company_code": "1000", "participant_id": r["participant_id"], "role_no": 1, "role": "STB"})
	e.must(participantObject, "setup", map[string]any{"id": "1000|TN-2026-0001"})
	e.must(viewObject, "compose", map[string]any{"id": "1000|STB", "data": map[string]any{}})
	e.must(runObject, "export", map[string]any{"id": "1000|EX-2026-0001", "data": map[string]any{"export_target": "R2"}})
	var data, index, modules, app int
	for k := range fake.objects {
		switch {
		case strings.HasPrefix(k, "o/"):
			data++
			if fake.headers[k].Get("Cache-Control") != "public, max-age=31536000, immutable" {
				t.Fatalf("%s: %v", k, fake.headers[k])
			}
		case k == "i/modules":
			modules++
		case strings.HasPrefix(k, "i/"):
			index++
			if fake.headers[k].Get("Cache-Control") != "no-cache" {
				t.Fatalf("%s: %v", k, fake.headers[k])
			}
		case strings.HasPrefix(k, appPrefix):
			app++
			if strings.HasSuffix(k, ".wasm") && fake.headers[k].Get("Content-Type") != "application/wasm" {
				t.Fatalf("%s: %v", k, fake.headers[k])
			}
		}
	}
	if data < 4 || index < 2 || modules != 1 || app == 0 || fake.objects["app/index.html"] == nil {
		t.Fatalf("Bucket: %d Daten, %d Index/Start, %d Modulliste, %d App", data, index, modules, app)
	}
	// Belegung lesbar (alle Dateiarten im Katalog, auch Module)
	if l := items(e.must(storeFileObject, "list", map[string]any{"query": map[string]any{"target": "R2"}})); len(l) < 6 {
		t.Fatalf("Dateien in der Ablage: %d", len(l))
	}
	// falsches Secret: verständliche Meldung
	e.must(targetObject, "update", map[string]any{"id": "1000|R2", "data": map[string]any{"r2_secret": "falsch"}})
	if _, err := e.call(targetObject, "check", map[string]any{"id": "1000|R2"}); err == nil || !strings.Contains(err.Error(), "SignatureDoesNotMatch") {
		t.Fatalf("falsches Secret: %v", err)
	}
}
