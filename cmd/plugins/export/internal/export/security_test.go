package export

import (
	"crypto/ed25519"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/coremesh-labs/coremesh-erp/pkg/cm1"
	"github.com/coremesh-labs/coremesh/pkg/sdk"
)

// TestSecurity (0.18.0): Geräteliste für den Worker, signierte App, Sicherheitsmeldungen von
// Worker (s/) und App (ALARM).
func TestSecurity(t *testing.T) {
	e := faust(t)
	dir := filepath.Join(t.TempDir(), "ablage")
	appDir := filepath.Join(t.TempDir(), "app")
	e.m.cfg.KeyFile = filepath.Join(t.TempDir(), "keys", "master.key")
	e.at("2026-11-08")
	e.create(targetObject, map[string]any{"company_code": "1000", "code": "APP", "name": "Ablage der App", "kind": targetStore, "path": dir,
		"public_url": "https://faust.local:8443/files/ablage", "pwa_url": "https://faust.local:8443/app/", "app_path": appDir, "sec_signature": secRequired})
	r := e.create(participantObject, map[string]any{"company_code": "1000", "name": "Wagner", "target": "APP"})
	e.create(partRoleObject, map[string]any{"company_code": "1000", "participant_id": r["participant_id"], "role_no": 1, "role": "STB"})
	e.must(participantObject, "setup", map[string]any{"id": "1000|TN-2026-0001"})
	e.must(targetObject, "publish", map[string]any{"id": "1000|APP"})

	// Geräteliste: aktives Gerät mit Signaturschlüssel, Regeln des Ziels
	var cfg struct {
		Regeln  map[string]any    `json:"regeln"`
		Geraete map[string]string `json:"geraete"`
	}
	b, err := os.ReadFile(filepath.Join(dir, workerConfigPath))
	if err != nil || json.Unmarshal(b, &cfg) != nil {
		t.Fatalf("Geräteliste: %v %s", err, b)
	}
	key := e.str("SELECT sign_key FROM export__device WHERE participant_id = ?", "TN-2026-0001")
	if cfg.Regeln["signatur"] != secRequired || cfg.Regeln["fenster_s"] != float64(defaultSecWindow) || cfg.Geraete[key] == "" {
		t.Fatalf("Geräteliste: %+v (Gerät %s)", cfg, key)
	}

	// App-Signatur: jede Datei mit SHA-256, signiert mit dem Signaturschlüssel des Servers
	var sig struct {
		Key      string            `json:"key"`
		Dateien  map[string]string `json:"dateien"`
		Signatur string            `json:"signatur"`
	}
	b, err = os.ReadFile(filepath.Join(appDir, appSigFile))
	if err != nil || json.Unmarshal(b, &sig) != nil || len(sig.Dateien) == 0 {
		t.Fatalf("shell.sig: %v %s", err, b)
	}
	idx, _ := os.ReadFile(filepath.Join(appDir, "index.html"))
	if sig.Dateien["index.html"] != sha256Hex(idx) {
		t.Fatal("Prüfsumme index.html")
	}
	pub := e.str("SELECT public FROM export__key WHERE key_name = ?", sig.Key)
	pk, _ := cm1.UnB64(pub)
	raw, _ := cm1.UnB64(sig.Signatur)
	if !ed25519.Verify(ed25519.PublicKey(pk), appSigText(sig.Dateien), raw) {
		t.Fatal("Signatur der App ungültig")
	}

	// Gerät gesperrt → nicht mehr in der Liste
	e.must(deviceObject, "lock", map[string]any{"id": "1000|TN-2026-0001|1"})
	e.must(targetObject, "publish", map[string]any{"id": "1000|APP"})
	b, _ = os.ReadFile(filepath.Join(dir, workerConfigPath))
	if strings.Contains(string(b), key) {
		t.Fatal("gesperrtes Gerät noch in der Geräteliste")
	}

	// Meldung des Workers unter s/ → Sicherheitsmeldung am Teilnehmer
	_ = os.MkdirAll(filepath.Join(dir, "s"), 0o755)
	alarm := `{"art":"TLS","gewicht":"WARN","grund":"andere Verschlüsselungsverfahren bei gleicher Browserkennung","key":"` + key + `","pfad":"o/abc","netz":"Faust Telekom","land":"DE"}`
	if err := os.WriteFile(filepath.Join(dir, "s", "1762600000000-x.json"), []byte(alarm), 0o644); err != nil {
		t.Fatal(err)
	}
	sys := sdk.WithCall(e.ctx, sdk.CallContext{RequestID: "timer"})
	e.m.mu.Lock()
	e.m.storeTick(sys)
	e.m.mu.Unlock()
	if a, _ := e.m.one(e.ctx, "SELECT kind, severity, participant_id, device_no, net, status FROM export__alarm WHERE alarm_id = ?", "AL-2026-0001"); a == nil ||
		a[0] != "TLS" || a[1] != sevWarn || a[2] != "TN-2026-0001" || toInt(a[3]) != 1 || a[4] != "Faust Telekom" || a[5] != alarmNew {
		t.Fatalf("Meldung des Workers: %v", a)
	}
	if fs, _ := os.ReadDir(filepath.Join(dir, "s")); len(fs) != 0 {
		t.Fatal("Meldung nach dem Abholen noch in der Ablage")
	}
	// Meldung der App (Nachricht ALARM)
	e.must(alarmObject, "fromApp", map[string]any{"company_code": "1000", "participant_id": "TN-2026-0001", "device_no": 1,
		"data": map[string]any{"art": "APP_FILE", "grund": "index.html passt nicht zur Signatur"}})
	if a := e.str("SELECT kind FROM export__alarm WHERE alarm_id = ?", "AL-2026-0002"); a != "APP_FILE" {
		t.Fatalf("Meldung der App: %q", a)
	}
	e.must(alarmObject, "check", map[string]any{"id": "1000|AL-2026-0002"})
	if st := e.str("SELECT status FROM export__alarm WHERE alarm_id = ?", "AL-2026-0002"); st != alarmChecked {
		t.Fatalf("geprüft: %q", st)
	}
	if _, err := e.call(alarmObject, "create", map[string]any{"data": map[string]any{"company_code": "1000", "alarm_id": "X"}}); err == nil {
		t.Fatal("Meldung von Hand angelegt")
	}
}
