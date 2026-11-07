package export

import (
	"encoding/xml"
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"mime"
	"net/http"
	"net/url"
	"path"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/coremesh-labs/coremesh/pkg/sdk"
	"github.com/coremesh-labs/coremesh/pkg/sdk/crud"
)

// Anbieter R2 (seit 0.7.0): Cloudflare R2 über die S3-Schnittstelle, jede Anfrage mit
// AWS Signature Version 4 signiert (eigene Umsetzung, nur Standardbibliothek; geprüft
// gegen das Beispiel der AWS-Dokumentation). Nur der Server schreibt – mit einem Token,
// das nur „Object Read & Write“ für den einen Bucket darf; das Secret liegt mit dem
// Hauptschlüssel verschlüsselt in export__secret. Die App liest ohne Schlüssel über einen
// Worker vor dem Bucket (deploy/r2-worker): die Dateien sind ohnehin verschlüsselt und signiert.
//
// Zwischenspeicher je Pfad: i/ (Startdateien, Index, Modulliste) nie, o/ und m/
// (Pfad = Prüfsumme) für immer, app/ (die App) nie – ihr Service Worker hält sie offline.

const (
	providerR2 = "R2"
	r2Region   = "auto"
	r2Service  = "s3"
	appPrefix  = "app/"

	secretR2 = "r2_secret"
)

// r2Endpoint: S3-Adresse des Kontos (in Tests ersetzbar).
var r2Endpoint = func(account string) string { return "https://" + account + ".r2.cloudflarestorage.com" }

var accountRe = regexp.MustCompile(`^[0-9a-f]{32}$`)
var bucketRe = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{1,61}[a-z0-9]$`)

// cacheControl: Zwischenspeicher-Regel für einen Pfad der Ablage.
func cacheControl(p string) string {
	switch {
	case strings.HasPrefix(p, "o/"), strings.HasPrefix(p, "m/"):
		return "public, max-age=31536000, immutable"
	default:
		return "no-cache"
	}
}

// appContentType: Content-Type der App-Dateien nach der Endung.
func appContentType(p string) string {
	switch path.Ext(p) {
	case ".wasm":
		return "application/wasm"
	case ".webmanifest":
		return "application/manifest+json"
	case ".js", ".mjs":
		return "text/javascript; charset=utf-8"
	}
	if ct := mime.TypeByExtension(path.Ext(p)); ct != "" {
		return ct
	}
	return "application/octet-stream"
}

type r2Writer struct {
	endpoint, bucket, keyID, secret string
	client                          *http.Client
	now                             func() time.Time
}

func (w *r2Writer) objectURL(p string) (string, error) {
	if p == "" || strings.Contains(p, "..") || strings.HasPrefix(p, "/") {
		return "", fmt.Errorf("Pfad %q in der Ablage ungültig", p)
	}
	return strings.TrimRight(w.endpoint, "/") + "/" + w.bucket + "/" + p, nil
}

func (w *r2Writer) put(p string, b []byte) error {
	ct := "application/octet-stream"
	if strings.HasPrefix(p, appPrefix) {
		ct = appContentType(p)
	}
	return w.do(http.MethodPut, p, b, map[string]string{"Content-Type": ct, "Cache-Control": cacheControl(p)})
}

func (w *r2Writer) remove(p string) error {
	return w.do(http.MethodDelete, p, nil, nil)
}

func (w *r2Writer) do(method, p string, body []byte, headers map[string]string) error {
	u, err := w.objectURL(p)
	if err != nil {
		return err
	}
	_, err = w.send(method, u, p, body, headers)
	return err
}

func (w *r2Writer) get(p string) ([]byte, error) {
	u, err := w.objectURL(p)
	if err != nil {
		return nil, err
	}
	return w.send(http.MethodGet, u, p, nil, nil)
}

// list: ListObjectsV2 mit Präfix, alle Seiten.
func (w *r2Writer) list(prefix string) ([]string, error) {
	var out []string
	token := ""
	for page := 0; page < 50; page++ {
		q := url.Values{"list-type": {"2"}, "prefix": {prefix}}
		if token != "" {
			q.Set("continuation-token", token)
		}
		u := strings.TrimRight(w.endpoint, "/") + "/" + w.bucket + "?" + q.Encode()
		b, err := w.send(http.MethodGet, u, prefix+"*", nil, nil)
		if err != nil {
			return nil, err
		}
		var res struct {
			Contents []struct {
				Key string `xml:"Key"`
			} `xml:"Contents"`
			IsTruncated           bool   `xml:"IsTruncated"`
			NextContinuationToken string `xml:"NextContinuationToken"`
		}
		if err := xml.Unmarshal(b, &res); err != nil {
			return nil, fmt.Errorf("R2 Liste %s: %w", prefix, err)
		}
		for _, c := range res.Contents {
			out = append(out, c.Key)
		}
		if !res.IsTruncated || res.NextContinuationToken == "" {
			break
		}
		token = res.NextContinuationToken
	}
	return out, nil
}

// send: signierte Anfrage; liefert den Inhalt der Antwort.
func (w *r2Writer) send(method, u, p string, body []byte, headers map[string]string) ([]byte, error) {
	req, err := http.NewRequest(method, u, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	sum := sha256.Sum256(body)
	signV4(req, hex.EncodeToString(sum[:]), w.keyID, w.secret, r2Region, r2Service, w.now())
	resp, err := w.client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("R2 %s %s: %w", method, p, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusNotFound && method == http.MethodDelete {
		return nil, nil
	}
	if resp.StatusCode/100 != 2 {
		msg, _ := io.ReadAll(io.LimitReader(resp.Body, 2048))
		return nil, fmt.Errorf("R2 %s %s: %s %s", method, p, resp.Status, s3Error(msg))
	}
	return io.ReadAll(io.LimitReader(resp.Body, 64<<20))
}

// s3Error: Code und Meldung aus der XML-Antwort (ohne XML-Bibliothek, nur zum Anzeigen).
func s3Error(b []byte) string {
	s := string(b)
	pick := func(tag string) string {
		_, rest, ok := strings.Cut(s, "<"+tag+">")
		if !ok {
			return ""
		}
		v, _, _ := strings.Cut(rest, "</"+tag+">")
		return v
	}
	return strings.TrimSpace(pick("Code") + " " + pick("Message"))
}

// --- AWS Signature Version 4 -----------------------------------------------------------

// signV4 setzt x-amz-date, x-amz-content-sha256 und Authorization (Header-Variante).
func signV4(req *http.Request, payloadHash, keyID, secret, region, service string, t time.Time) {
	t = t.UTC()
	amzDate, day := t.Format("20060102T150405Z"), t.Format("20060102")
	req.Header.Set("x-amz-date", amzDate)
	req.Header.Set("x-amz-content-sha256", payloadHash)
	host := req.URL.Host
	req.Host = host

	// signierte Header: host und alle gesetzten, klein geschrieben und sortiert
	hs := map[string]string{"host": host}
	for k, vs := range req.Header {
		hs[strings.ToLower(k)] = strings.Join(strings.Fields(strings.Join(vs, ",")), " ")
	}
	names := make([]string, 0, len(hs))
	for k := range hs {
		names = append(names, k)
	}
	sort.Strings(names)
	var canonHeaders strings.Builder
	for _, k := range names {
		canonHeaders.WriteString(k + ":" + hs[k] + "\n")
	}
	signed := strings.Join(names, ";")
	canon := strings.Join([]string{req.Method, canonPath(req.URL), canonQuery(req.URL), canonHeaders.String(), signed, payloadHash}, "\n")
	scope := day + "/" + region + "/" + service + "/aws4_request"
	ch := sha256.Sum256([]byte(canon))
	toSign := "AWS4-HMAC-SHA256\n" + amzDate + "\n" + scope + "\n" + hex.EncodeToString(ch[:])
	k := hmacSHA256([]byte("AWS4"+secret), day)
	k = hmacSHA256(k, region)
	k = hmacSHA256(k, service)
	k = hmacSHA256(k, "aws4_request")
	sig := hex.EncodeToString(hmacSHA256(k, toSign))
	req.Header.Set("Authorization", "AWS4-HMAC-SHA256 Credential="+keyID+"/"+scope+", SignedHeaders="+signed+", Signature="+sig)
}

func hmacSHA256(key []byte, data string) []byte {
	h := hmac.New(sha256.New, key)
	h.Write([]byte(data))
	return h.Sum(nil)
}

// canonPath: jedes Segment nach RFC 3986 kodiert (S3: nicht doppelt kodieren).
func canonPath(u *url.URL) string {
	p := u.EscapedPath()
	if p == "" {
		return "/"
	}
	segs := strings.Split(p, "/")
	for i, s := range segs {
		if d, err := url.PathUnescape(s); err == nil {
			segs[i] = uriEncode(d)
		}
	}
	return strings.Join(segs, "/")
}

func canonQuery(u *url.URL) string {
	q := u.Query()
	keys := make([]string, 0, len(q))
	for k := range q {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var parts []string
	for _, k := range keys {
		vs := append([]string{}, q[k]...)
		sort.Strings(vs)
		for _, v := range vs {
			parts = append(parts, uriEncode(k)+"="+uriEncode(v))
		}
	}
	return strings.Join(parts, "&")
}

// uriEncode: alles außer A–Z a–z 0–9 - . _ ~ als %XX (Großbuchstaben).
func uriEncode(s string) string {
	var b strings.Builder
	for _, c := range []byte(s) {
		if c >= 'A' && c <= 'Z' || c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '-' || c == '.' || c == '_' || c == '~' {
			b.WriteByte(c)
		} else {
			fmt.Fprintf(&b, "%%%02X", c)
		}
	}
	return b.String()
}

// --- Geheimnisse der Ziele -------------------------------------------------------------

// storeSecret: Geheimnis eines Ziels (mit dem Hauptschlüssel verschlüsselt) speichern.
func (m *Module) storeSecret(ctx context.Context, cc, target, name, plain string) error {
	sealed, err := m.seal(ctx, plain)
	if err != nil {
		return err
	}
	if _, err := m.db.Exec(ctx, "DELETE FROM export__secret WHERE company_code = ? AND target = ? AND name = ?", cc, target, name); err != nil {
		return err
	}
	_, err = m.db.Exec(ctx, "INSERT INTO export__secret (company_code, target, name, value, changed_at) VALUES (?, ?, ?, ?, ?)", cc, target, name, sealed, m.stamp())
	return err
}

func (m *Module) targetSecret(ctx context.Context, cc, target, name string) (string, error) {
	r, err := m.one(ctx, "SELECT value FROM export__secret WHERE company_code = ? AND target = ? AND name = ?", cc, target, name)
	if err != nil || r == nil {
		return "", err
	}
	return m.unseal(ctx, crud.Str(r[0]))
}

func (m *Module) hasSecret(ctx context.Context, cc, target, name string) bool {
	r, err := m.one(ctx, "SELECT 1 FROM export__secret WHERE company_code = ? AND target = ? AND name = ?", cc, target, name)
	return err == nil && r != nil
}

// targetCheckAction: ExportTarget.check – Prüfdatei schreiben und löschen (Rechte, Adresse, Secret).
func (m *Module) targetCheckAction(ctx context.Context, req sdk.Request) (sdk.Response, error) {
	var in struct {
		ID string `json:"id"`
	}
	if err := sdk.Decode(req.Payload, &in); err != nil {
		return sdk.Response{}, err
	}
	cc, code, ok := strings.Cut(in.ID, "|")
	if !ok {
		return sdk.Response{}, crud.Invalid("Ziel %q: erwartet Buchungskreis|Ziel", in.ID)
	}
	if err := requireWrite(ctx, targetObject, "update", cc); err != nil {
		return sdk.Response{}, err
	}
	t, err := m.storeTarget(ctx, cc, code)
	if err != nil {
		return sdk.Response{}, err
	}
	w, err := t.writer()
	if err != nil {
		return sdk.Response{}, err
	}
	p := "i/_pruefung"
	if err := w.put(p, []byte("coremesh "+m.stamp())); err != nil {
		return sdk.Response{}, crud.Invalid("Ablage %s: Schreiben nicht möglich – %v", code, err)
	}
	if err := w.remove(p); err != nil {
		return sdk.Response{}, crud.Invalid("Ablage %s: Löschen nicht möglich – %v", code, err)
	}
	return sdk.Response{Payload: map[string]any{"message": fmt.Sprintf("Ablage %s: Schreiben und Löschen in Ordnung (%s)", code, firstNonEmpty(t.r2Bucket, t.path))}}, nil
}
