package llm

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

// TestSharedService: zwei Installationen teilen sich einen Router; gleiche Modelle einmal,
// Dateien aus der Installation übernommen, Betreiber wechselt beim Herunterfahren.
func TestSharedService(t *testing.T) {
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	tmp := t.TempDir()
	fake := filepath.Join(tmp, "llama-server")
	if err := os.Symlink(exe, fake); err != nil {
		t.Skip("kein Verweis möglich:", err)
	}
	oldTick, oldHB := sharedTick, sharedHeartbeat
	sharedTick, sharedHeartbeat = 100*time.Millisecond, time.Second
	t.Cleanup(func() { sharedTick, sharedHeartbeat = oldTick, oldHB })

	sd := filepath.Join(tmp, "gemeinsam")
	content := []byte("GGUF")
	sum := shaOf(content)
	opts := map[string]any{"shared": true, "shared_dir": sd, "server_path": fake}
	a := setup(t, opts)
	b := setup(t, opts)
	// Datei nur in der Ablage von A: wird übernommen.
	os.MkdirAll(a.m.cfg.ModelsDir, 0o755)
	os.WriteFile(filepath.Join(a.m.cfg.ModelsDir, "t.gguf"), content, 0o644)
	for _, e := range []*env{a, b} {
		if _, err := e.db.Exec(`INSERT INTO llm__model (code, name, purpose, file_name, sha256, parallel, sort_order, is_active) VALUES
			('EMB', 'Vektoren', 'EMBEDDING', 't.gguf', ?, 2, 1, 1)`, sum); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := a.db.Exec(`INSERT INTO llm__model (code, name, purpose, file_name, sha256, idle_minutes, sort_order, is_active) VALUES
		('CHAT', 'Antworten', 'CHAT', 't.gguf', ?, 10, 2, 1)`, sum); err != nil {
		t.Fatal(err)
	}

	a.m.shared.start()
	if err := a.m.reconcileOnce(a.ctx); err != nil {
		t.Fatal(err)
	}
	fa, _ := os.Stat(filepath.Join(a.m.cfg.ModelsDir, "t.gguf"))
	fs, err := os.Stat(filepath.Join(sd, "models", "t.gguf"))
	if err != nil || !os.SameFile(fa, fs) {
		t.Fatalf("Datei nicht per Hardlink übernommen: %v", err)
	}
	b.m.shared.start()
	if err := b.m.reconcileOnce(b.ctx); err != nil {
		t.Fatal(err)
	}

	// Beide antworten über denselben Router.
	waitCall(t, a, "embed", map[string]any{"text": "ab"})
	waitCall(t, b, "embed", map[string]any{"text": "ab"})
	if r := waitCall(t, a, "chat", map[string]any{"prompt": "Hallo"}); r["text"] != "Antwort: Hallo" {
		t.Errorf("chat: %v", r)
	}
	if st, _ := a.m.stateOf("EMB", true); st != stReady {
		t.Errorf("Zustand nach Anfrage: %s", st)
	}
	ini := readFile(t, filepath.Join(sd, "presets.ini"))
	if n := strings.Count(ini, "[EMB-"); n != 1 {
		t.Errorf("gleiches Modell %d-mal im Router:\n%s", n, ini)
	}
	if !strings.Contains(ini, "sleep-idle-seconds = 600") || !strings.Contains(ini, "embeddings = true") {
		t.Errorf("presets.ini:\n%s", ini)
	}
	var ep endpoint
	json.Unmarshal([]byte(readFile(t, filepath.Join(sd, "server.json"))), &ep)
	if ep.Owner != a.m.shared.instName {
		t.Errorf("Betreiber %q, erwartet %q", ep.Owner, a.m.shared.instName)
	}
	if fi, _ := os.Stat(filepath.Join(sd, "server.json")); fi.Mode().Perm() != 0o600 {
		t.Errorf("server.json lesbar für andere: %v", fi.Mode())
	}

	// Neu starten = entladen.
	if !a.m.restart("EMB") {
		t.Error("restart")
	}
	a.m.shared.refreshStates()
	if st, _ := a.m.stateOf("EMB", true); st != stIdle {
		t.Errorf("nach Entladen: %s", st)
	}

	// A endet: B übernimmt, CHAT fällt weg.
	routerPID := ep.PID
	a.m.Shutdown(a.ctx)
	if alive(routerPID) {
		t.Error("Router von A läuft weiter")
	}
	waitCall(t, b, "embed", map[string]any{"text": "abc"})
	json.Unmarshal([]byte(readFile(t, filepath.Join(sd, "server.json"))), &ep)
	if ep.Owner != b.m.shared.instName || ep.PID == routerPID {
		t.Errorf("kein Wechsel des Betreibers: %+v", ep)
	}
	if ini := readFile(t, filepath.Join(sd, "presets.ini")); strings.Contains(ini, "[CHAT-") {
		t.Errorf("Modell von A noch angemeldet:\n%s", ini)
	}

	// Router stürzt ab: B startet ihn neu.
	syscall.Kill(ep.PID, syscall.SIGKILL)
	time.Sleep(300 * time.Millisecond)
	waitCall(t, b, "embed", map[string]any{"text": "abcd"})
	b.m.Shutdown(b.ctx)
	if _, err := os.Stat(filepath.Join(sd, "server.json")); err == nil {
		t.Error("server.json bleibt nach dem Herunterfahren")
	}
}

func TestPresetArgs(t *testing.T) {
	got := extraArgs("-ub 2048 --no-mmap -b=512 --temp -1 -fa")
	want := [][2]string{{"ub", "2048"}, {"no-mmap", "true"}, {"b", "512"}, {"temp", "-1"}, {"fa", "true"}}
	if len(got) != len(want) {
		t.Fatalf("%v", got)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("%d: %v statt %v", i, got[i], want[i])
		}
	}
	x := model{Code: "E", Purpose: purposeEmbed, Ctx: 4096, Threads: 4, Parallel: 2, Pooling: "last"}
	n1 := presetName("E", presetArgs(x, "/m/e.gguf", ""))
	x.Ctx = 2048
	if n2 := presetName("E", presetArgs(x, "/m/e.gguf", "")); n1 == n2 || !strings.HasPrefix(n1, "E-") {
		t.Errorf("Namen: %s %s", n1, n2)
	}
}

func TestMigrate(t *testing.T) {
	e := setup(t, nil)
	e.db.Exec(`UPDATE llm__model SET ctx_size = 8192, extra_args = '-ub 8192 -b 8192' WHERE code = 'QWEN3_EMBED_06B'`)
	e.db.Exec(`UPDATE llm__model SET idle_minutes = NULL WHERE code = 'QWEN35_4B'`)
	if !e.m.migrate(e.ctx) {
		t.Fatal("nichts angepasst")
	}
	var ctx int
	var extra string
	var idle int
	e.db.QueryRow(`SELECT ctx_size, extra_args FROM llm__model WHERE code = 'QWEN3_EMBED_06B'`).Scan(&ctx, &extra)
	e.db.QueryRow(`SELECT idle_minutes FROM llm__model WHERE code = 'QWEN35_4B'`).Scan(&idle)
	if ctx != 4096 || extra != "-ub 2048 -b 2048" || idle != 10 {
		t.Errorf("nach der Anpassung: %d %q %d", ctx, extra, idle)
	}
	e.db.Exec(`UPDATE llm__model SET idle_minutes = NULL WHERE code = 'QWEN35_4B'`)
	if e.m.migrate(e.ctx) {
		t.Error("zweites Mal angepasst")
	}
}

// waitCall: Llm.<action>, bis der gemeinsame Dienst antwortet.
func waitCall(t *testing.T, e *env, action string, payload map[string]any) map[string]any {
	t.Helper()
	deadline := time.Now().Add(20 * time.Second)
	for {
		r, err := e.call(serviceObject, action, payload)
		if err == nil {
			return r
		}
		if time.Now().After(deadline) {
			t.Fatalf("%s: %v", action, err)
		}
		time.Sleep(100 * time.Millisecond)
	}
}

func readFile(t *testing.T, f string) string {
	t.Helper()
	b, err := os.ReadFile(f)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestDefaultSharedDirWithoutHome(t *testing.T) {
	t.Setenv("HOME", "")
	t.Setenv("XDG_DATA_HOME", "")
	d := defaultSharedDir()
	if d == "" || strings.HasPrefix(d, os.TempDir()) || !strings.HasSuffix(d, filepath.Join(".local", "share", "coremesh", "llm")) {
		t.Errorf("ohne HOME: %q", d)
	}
}
