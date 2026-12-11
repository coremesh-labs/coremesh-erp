package llm

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/coremesh-labs/coremesh/pkg/sdk"
)

// fakeServer spielt llama-server: /health, /v1/embeddings (Vektor [Länge des Texts, 2]),
// /v1/chat/completions (wiederholt die letzte Frage, mit Denk-Block davor).
func fakeServer(args []string) {
	var port, key, preset string
	mmproj := false
	for i := 0; i < len(args)-1; i++ {
		switch args[i] {
		case "--mmproj":
			mmproj = true
		case "--port":
			port = args[i+1]
		case "--api-key":
			key = args[i+1]
		case "--api-key-file":
			b, _ := os.ReadFile(args[i+1])
			key = strings.TrimSpace(string(b))
		case "--models-preset":
			preset = args[i+1]
		}
	}
	// Router: Modelle aus der presets.ini; „loaded“ nach der ersten Anfrage.
	var routerMu sync.Mutex
	models := map[string]string{} // Name → Zustand
	if preset != "" {
		b, _ := os.ReadFile(preset)
		for _, ln := range strings.Split(string(b), "\n") {
			if strings.HasPrefix(ln, "[") && strings.HasSuffix(ln, "]") {
				models[strings.Trim(ln, "[]")] = "unloaded"
			}
			if strings.HasPrefix(ln, "mmproj = ") {
				mmproj = true
			}
		}
	}
	// route: im Router muss das Modell bekannt sein; es gilt danach als geladen.
	route := func(w http.ResponseWriter, body []byte) bool {
		if preset == "" {
			return true
		}
		var in struct {
			Model string `json:"model"`
		}
		_ = json.Unmarshal(body, &in)
		routerMu.Lock()
		defer routerMu.Unlock()
		if _, ok := models[in.Model]; !ok {
			http.Error(w, `{"error":{"message":"model not found"}}`, http.StatusBadRequest)
			return false
		}
		models[in.Model] = "loaded"
		return true
	}
	auth := func(w http.ResponseWriter, r *http.Request) bool {
		if r.Header.Get("Authorization") != "Bearer "+key {
			http.Error(w, `{"error":{"message":"invalid api key"}}`, http.StatusUnauthorized)
			return false
		}
		return true
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/health", func(w http.ResponseWriter, r *http.Request) {
		if auth(w, r) {
			fmt.Fprint(w, `{"status":"ok"}`)
		}
	})
	mux.HandleFunc("/models", func(w http.ResponseWriter, r *http.Request) {
		if !auth(w, r) {
			return
		}
		routerMu.Lock()
		defer routerMu.Unlock()
		var data []map[string]any
		for n, st := range models {
			data = append(data, map[string]any{"id": n, "status": map[string]any{"value": st}})
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"data": data})
	})
	mux.HandleFunc("/models/unload", func(w http.ResponseWriter, r *http.Request) {
		if !auth(w, r) {
			return
		}
		var in struct {
			Model string `json:"model"`
		}
		_ = json.NewDecoder(r.Body).Decode(&in)
		routerMu.Lock()
		models[in.Model] = "unloaded"
		routerMu.Unlock()
		fmt.Fprint(w, `{"success":true}`)
	})
	mux.HandleFunc("/v1/embeddings", func(w http.ResponseWriter, r *http.Request) {
		if !auth(w, r) {
			return
		}
		body, _ := io.ReadAll(r.Body)
		if !route(w, body) {
			return
		}
		var in struct {
			Input []string `json:"input"`
		}
		_ = json.Unmarshal(body, &in)
		var data []map[string]any
		for i, t := range in.Input {
			data = append(data, map[string]any{"index": i, "embedding": []float64{float64(len(t)), 2}})
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"data": data})
	})
	mux.HandleFunc("/v1/chat/completions", func(w http.ResponseWriter, r *http.Request) {
		if !auth(w, r) {
			return
		}
		body, _ := io.ReadAll(r.Body)
		if !route(w, body) {
			return
		}
		var in struct {
			Messages []map[string]any `json:"messages"`
			Format   map[string]any   `json:"response_format"`
		}
		_ = json.Unmarshal(body, &in)
		var content string
		switch c := in.Messages[len(in.Messages)-1]["content"].(type) {
		case string:
			content = "<think>überlege</think>\nAntwort: " + c
		case []any:
			content = fmt.Sprintf("Bild erhalten (%d Teile, mmproj %v)", len(c), mmproj)
		}
		if in.Format != nil {
			content = `{"ok": true}`
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"choices": []any{map[string]any{"message": map[string]any{"content": content}, "finish_reason": "stop"}}})
	})
	srv := &http.Server{Addr: "127.0.0.1:" + port, Handler: mux}
	go func() {
		c := make(chan os.Signal, 1)
		signal.Notify(c, os.Interrupt)
		<-c
		_ = srv.Shutdown(context.Background())
	}()
	fmt.Println("fake llama-server auf", port)
	_ = srv.ListenAndServe()
}

func shaOf(b []byte) string {
	s := sha256.Sum256(b)
	return hex.EncodeToString(s[:])
}

func TestDownloadAndVerify(t *testing.T) {
	e := setup(t, nil)
	content := []byte(strings.Repeat("GGUF modell ", 1000))
	var hits int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits++
		http.ServeContent(w, r, "m.gguf", time.Now(), strings.NewReader(string(content)))
	}))
	defer srv.Close()
	x := model{Code: "T", File: "m.gguf", URL: srv.URL + "/m.gguf", SHA: shaOf(content)}
	// Teil einer früheren, abgebrochenen Ladung: wird fortgesetzt.
	os.MkdirAll(e.m.cfg.ModelsDir, 0o755)
	os.WriteFile(filepath.Join(e.m.cfg.ModelsDir, "m.gguf.part"), content[:100], 0o644)
	p, err := e.m.ensureModel(context.Background(), x, func(string) {})
	if err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(p); string(b) != string(content) {
		t.Fatalf("Datei falsch (%d Bytes)", len(b))
	}
	// Zweiter Aufruf: geprüft (Marke), ohne zu laden.
	srv.Close()
	if _, err := e.m.ensureModel(context.Background(), x, func(string) {}); err != nil {
		t.Fatalf("vorhandene Datei: %v", err)
	}
	if hits != 1 {
		t.Errorf("Aufrufe der Herkunft: %d", hits)
	}
	// Falsche Prüfsumme: Fehler, Datei wird nicht übernommen.
	srv2 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.Write([]byte("anders")) }))
	defer srv2.Close()
	y := model{Code: "U", File: "u.gguf", URL: srv2.URL, SHA: shaOf(content)}
	if _, err := e.m.ensureModel(context.Background(), y, func(string) {}); err == nil || !strings.Contains(err.Error(), "Prüfsumme") {
		t.Fatalf("falsche Prüfsumme: %v", err)
	}
	if _, err := os.Stat(filepath.Join(e.m.cfg.ModelsDir, "u.gguf")); err == nil {
		t.Error("Datei mit falscher Prüfsumme übernommen")
	}
	// Ohne Herkunft und ohne Datei: Fehler mit Hinweis.
	if _, err := e.m.ensureModel(context.Background(), model{Code: "V", File: "v.gguf"}, func(string) {}); err == nil || !strings.Contains(err.Error(), "fehlt") {
		t.Fatalf("fehlende Datei: %v", err)
	}
}

func TestValidate(t *testing.T) {
	e := setup(t, nil)
	base := map[string]any{"code": "X1", "name": "X", "purpose": purposeChat, "file_name": "x.gguf"}
	with := func(k string, v any) map[string]any {
		r := map[string]any{}
		for a, b := range base {
			r[a] = b
		}
		r[k] = v
		return r
	}
	for _, c := range []map[string]any{
		with("extra_args", "--port 9999"),
		with("file_name", "../x.gguf"),
		with("url", "http://example.org/x.gguf"),
		with("sha256", "abc"),
		with("purpose", "OTHER"),
		with("code", "x1"),
	} {
		if _, err := e.call(modelObject, "create", c); !errors.Is(err, sdk.ErrInvalidArgument) {
			t.Errorf("%v: %v", c, err)
		}
	}
	e.must(modelObject, "create", base)
}

// waitReady wartet, bis die Modelle bereit sind.
func (e *env) waitReady(codes ...string) {
	e.t.Helper()
	deadline := time.Now().Add(20 * time.Second)
	for _, c := range codes {
		for {
			st, msg := e.m.stateOf(c, true)
			if st == stReady {
				break
			}
			if time.Now().After(deadline) {
				e.t.Fatalf("%s nicht bereit: %s %s", c, st, msg)
			}
			time.Sleep(50 * time.Millisecond)
		}
	}
}

func TestServerLifecycle(t *testing.T) {
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	fake := filepath.Join(dir, "llama-server")
	if err := os.Symlink(exe, fake); err != nil {
		t.Skip("kein Verweis möglich:", err)
	}
	e := setup(t, map[string]any{"server_path": fake})
	os.MkdirAll(e.m.cfg.ModelsDir, 0o755)
	content := []byte("GGUF")
	os.WriteFile(filepath.Join(e.m.cfg.ModelsDir, "t.gguf"), content, 0o644)
	if _, err := e.db.Exec(`INSERT INTO llm__model (code, name, purpose, file_name, sha256, query_prefix, sort_order, is_active) VALUES
		('EMB', 'Vektoren', 'EMBEDDING', 't.gguf', ?, 'Q: ', 1, 1), ('CHAT', 'Antworten', 'CHAT', 't.gguf', ?, NULL, 2, 1)`, shaOf(content), shaOf(content)); err != nil {
		t.Fatal(err)
	}
	// Nicht bereit: verständlicher Fehler.
	if _, err := e.call(serviceObject, "embed", map[string]any{"texts": []string{"a"}}); !errors.Is(err, sdk.ErrUnavailable) {
		t.Fatalf("vor dem Start: %v", err)
	}
	e.m.reconcileOnce(e.ctx)
	e.waitReady("EMB", "CHAT")

	res := e.must(serviceObject, "embed", map[string]any{"texts": []string{"ab", "abcd"}, "query": true})
	var out struct {
		Model   string      `json:"model"`
		Dim     int         `json:"dim"`
		Vectors [][]float64 `json:"vectors"`
	}
	sdk.Decode(res, &out)
	if out.Model != "EMB" || out.Dim != 2 || len(out.Vectors) != 2 {
		t.Fatalf("embed: %+v", out)
	}
	// "Q: ab" hat 5 Zeichen → [5, 2] normiert.
	if want := 5 / math.Sqrt(29); math.Abs(out.Vectors[0][0]-want) > 1e-6 {
		t.Errorf("Anweisung vor der Suchanfrage oder Normierung: %v", out.Vectors[0])
	}
	chat := e.must(serviceObject, "chat", map[string]any{"system": "Sei knapp.", "prompt": "Hallo"})
	if chat["text"] != "Antwort: Hallo" || chat["model"] != "CHAT" {
		t.Fatalf("chat: %v", chat)
	}
	js := e.must(serviceObject, "chat", map[string]any{"prompt": "x", "json_schema": map[string]any{"type": "object"}})
	if r, _ := js["result"].(map[string]any); r["ok"] != true {
		t.Fatalf("json_schema: %v", js)
	}
	// Bilder: nur mit Bilddatei.
	img := []map[string]any{{"data": "AAAA", "content_type": "image/png"}}
	if _, err := e.call(serviceObject, "chat", map[string]any{"prompt": "Was steht da?", "images": img}); !errors.Is(err, sdk.ErrInvalidArgument) {
		t.Errorf("Bild ohne Bilddatei: %v", err)
	}
	if _, err := e.db.Exec(`INSERT INTO llm__model (code, name, purpose, file_name, mmproj_file, sort_order, is_active) VALUES
		('VL', 'Bilder', 'CHAT', 't.gguf', 'mm.gguf', 3, 1)`); err != nil {
		t.Fatal(err)
	}
	os.WriteFile(filepath.Join(e.m.cfg.ModelsDir, "mm.gguf"), []byte("MM"), 0o644)
	e.m.reconcileOnce(e.ctx)
	e.waitReady("VL")
	if r := e.must(serviceObject, "chat", map[string]any{"model": "VL", "prompt": "Was steht da?", "images": img}); r["text"] != "Bild erhalten (2 Teile, mmproj true)" {
		t.Errorf("Bild: %v", r["text"])
	}
	if _, err := e.call(serviceObject, "chat", map[string]any{"model": "EMB", "prompt": "x"}); !errors.Is(err, sdk.ErrInvalidArgument) {
		t.Errorf("falscher Zweck: %v", err)
	}
	st := e.must(serviceObject, "status", nil)
	if b, _ := json.Marshal(st); !strings.Contains(string(b), `"state":"BEREIT"`) {
		t.Errorf("status: %s", b)
	}
	rec := e.must(modelObject, "get", map[string]any{"id": "EMB"})
	if rec["state"] != stReady {
		t.Errorf("Zustand im Katalog: %v", rec["state"])
	}
	// Rechte: ohne Leserecht auf die Modelle kein Zugriff.
	e.h.deny["LlmModel.read"] = true
	if _, err := e.call(serviceObject, "embed", map[string]any{"text": "a"}); !errors.Is(err, sdk.ErrPermissionDenied) {
		t.Errorf("ohne Recht: %v", err)
	}
	delete(e.h.deny, "LlmModel.read")

	// Server stürzt ab: wird neu gestartet.
	pid := readPID(t, filepath.Join(e.m.cfg.Dir, "CHAT.pid"))
	syscall.Kill(pid, syscall.SIGKILL)
	time.Sleep(200 * time.Millisecond)
	e.waitReady("CHAT")
	if pid2 := readPID(t, filepath.Join(e.m.cfg.Dir, "CHAT.pid")); pid2 == pid {
		t.Error("kein neuer Prozess")
	}

	// Inaktiv: Server wird beendet.
	e.db.Exec(`UPDATE llm__model SET is_active = 0 WHERE code = 'EMB'`)
	embPID := readPID(t, filepath.Join(e.m.cfg.Dir, "EMB.pid"))
	e.m.reconcileOnce(e.ctx)
	if e.m.runner("EMB") != nil || alive(embPID) {
		t.Error("inaktives Modell läuft weiter")
	}
	// Herunterfahren beendet alle Server.
	chatPID := readPID(t, filepath.Join(e.m.cfg.Dir, "CHAT.pid"))
	e.m.Shutdown(context.Background())
	if alive(chatPID) {
		t.Error("Server läuft nach dem Herunterfahren weiter")
	}
}

func readPID(t *testing.T, f string) int {
	t.Helper()
	b, err := os.ReadFile(f)
	if err != nil {
		t.Fatal(err)
	}
	var pid int
	fmt.Sscan(string(b), &pid)
	return pid
}

func alive(pid int) bool {
	time.Sleep(100 * time.Millisecond)
	b, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid))
	if err != nil {
		return false
	}
	// Zombie (Z) zählt als beendet.
	f := strings.Fields(string(b))
	return len(f) > 2 && f[2] != "Z"
}

func TestParseDevices(t *testing.T) {
	out := "load_backend: loaded Vulkan backend\nAvailable devices:\n  Vulkan0: AMD Radeon 780M Graphics (RADV PHOENIX) (7870 MiB, 7131 MiB free)\n"
	if got := parseDevices(out); len(got) != 1 || got[0] != "AMD Radeon 780M Graphics" {
		t.Fatalf("Geräte: %q", got)
	}
	if got := parseDevices("Available devices:\n  (none)\n"); len(got) != 0 {
		t.Fatalf("ohne Grafik: %q", got)
	}
}
