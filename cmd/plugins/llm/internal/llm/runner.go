package llm

import (
	"bufio"
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/coremesh-labs/coremesh/pkg/sdk"
	"github.com/coremesh-labs/coremesh/pkg/sdk/crud"

	"github.com/coremesh-labs/coremesh-erp/cmd/plugins/llm/internal/llamacpp"
)

// Zustände eines Modells (Anzeige im Katalog und im Dashboard).
const (
	stOff      = "AUS"
	stLoad     = "LÄDT"
	stStart    = "STARTET"
	stReady    = "BEREIT"
	stError    = "FEHLER"
	stDownload = "HERUNTERLADEN"
)

// runner betreibt den llama-server eines Modells: Datei bereitstellen, Server starten,
// auf Bereitschaft warten, bei Absturz mit wachsender Pause neu starten, beenden.
type runner struct {
	m     *Module
	model model

	ctx    context.Context
	cancel context.CancelFunc
	done   chan struct{}

	mu       sync.Mutex
	state    string
	msg      string
	base     string // http://127.0.0.1:<port>
	key      string
	slots    chan struct{} // gleichzeitige Anfragen
	lastLogs []string      // letzte Zeilen des Servers (Fehlermeldung)
}

func (m *Module) newRunner(x model) *runner {
	ctx, cancel := context.WithCancel(context.Background())
	r := &runner{m: m, model: x, ctx: ctx, cancel: cancel, done: make(chan struct{}), state: stLoad,
		slots: make(chan struct{}, max(1, x.Parallel))}
	go r.loop()
	return r
}

// cfg: Eintrag des Katalogs (Kopie; Bezeichnung und Anweisung ändern sich ohne Neustart).
func (r *runner) cfg() model {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.model
}

func (r *runner) setModel(x model) {
	r.mu.Lock()
	r.model = x
	r.mu.Unlock()
}

func (r *runner) set(state, msg string) {
	r.mu.Lock()
	r.state, r.msg = state, msg
	r.mu.Unlock()
}

func (r *runner) status() (string, string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.state, r.msg
}

// endpoint: Adresse und Schlüssel, sofern bereit.
func (r *runner) endpoint() (base, key string, ok bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.base, r.key, r.state == stReady && r.base != ""
}

func (r *runner) stop() {
	r.cancel()
	<-r.done
}

func (r *runner) loop() {
	defer close(r.done)
	log := r.m.log.With("model", r.cfg().Code)
	wait := 5 * time.Second
	for r.ctx.Err() == nil {
		started := time.Now()
		err := r.runOnce()
		if r.ctx.Err() != nil {
			break
		}
		if err == nil {
			err = errors.New("Server beendet")
		}
		r.set(stError, err.Error())
		log.Warn("Sprachmodell: Server beendet, Neustart folgt", "err", err.Error(), "wait", wait.String())
		if time.Since(started) > 10*time.Minute {
			wait = 5 * time.Second // lief lange: wieder kurz warten
		}
		select {
		case <-r.ctx.Done():
		case <-time.After(wait):
		}
		wait = min(wait*2, 5*time.Minute)
	}
	r.set(stOff, "")
	r.mu.Lock()
	r.base, r.key = "", ""
	r.mu.Unlock()
}

// runOnce: Datei und Server bereitstellen, starten, laufen lassen bis zum Ende.
func (r *runner) runOnce() error {
	x := r.cfg()
	path, err := r.m.ensureModel(r.ctx, x, func(msg string) { r.set(stDownload, msg) })
	if err != nil {
		return err
	}
	var mmproj string
	if x.MMFile != "" {
		mm := model{Code: x.Code, File: x.MMFile, URL: x.MMURL, SHA: x.MMSHA}
		if mmproj, err = r.m.ensureModel(r.ctx, mm, func(msg string) { r.set(stDownload, "Bilddatei: "+msg) }); err != nil {
			return err
		}
	}
	server, err := r.m.ensureServer()
	if err != nil {
		return err
	}
	port, err := freePort()
	if err != nil {
		return err
	}
	key := randomKey()
	args := []string{"-m", path, "--host", "127.0.0.1", "--port", strconv.Itoa(port), "--api-key", key,
		"-t", strconv.Itoa(x.Threads), "-c", strconv.Itoa(x.Ctx), "--parallel", strconv.Itoa(max(1, x.Parallel)),
		"--no-webui"}
	if x.Purpose == purposeEmbed {
		args = append(args, "--embedding")
		if x.Pooling != "" {
			args = append(args, "--pooling", x.Pooling)
		}
	} else {
		args = append(args, "--jinja")
		if mmproj != "" {
			args = append(args, "--mmproj", mmproj)
		}
	}
	if x.GPU == gpuOff {
		args = append(args, "--device", "none", "-ngl", "0")
	}
	if x.Idle > 0 {
		args = append(args, "--sleep-idle-seconds", strconv.Itoa(x.Idle*60))
	}
	args = append(args, strings.Fields(x.Extra)...)

	r.set(stStart, "")
	cmd := exec.Command(server, args...)
	cmd.Dir = filepath.Dir(server)
	cmd.Env = serverEnv(filepath.Dir(server))
	prepareCmd(cmd)
	out, err := cmd.StdoutPipe()
	if err != nil {
		return err
	}
	cmd.Stderr = cmd.Stdout
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("llama-server startet nicht: %w", err)
	}
	afterStart(cmd)
	pidFile := filepath.Join(r.m.cfg.Dir, x.Code+".pid")
	_ = os.MkdirAll(r.m.cfg.Dir, 0o755)
	_ = os.WriteFile(pidFile, []byte(strconv.Itoa(cmd.Process.Pid)), 0o644)
	defer os.Remove(pidFile)
	logsDone := make(chan struct{})
	go func() { defer close(logsDone); r.readLogs(out) }()

	// exited wird geschlossen, wenn der Prozess endet; procErr ist dann gesetzt.
	exited := make(chan struct{})
	var procErr error
	go func() { <-logsDone; procErr = cmd.Wait(); close(exited) }()

	base := "http://127.0.0.1:" + strconv.Itoa(port)
	ready := make(chan error, 1)
	go func() { ready <- waitHealthy(r.ctx, base, key, exited, func() error { return procErr }) }()
	select {
	case err := <-ready:
		if err != nil {
			stopProcess(cmd, exited)
			return fmt.Errorf("%w%s", err, r.tail())
		}
	case <-r.ctx.Done():
		stopProcess(cmd, exited)
		return nil
	}
	r.mu.Lock()
	r.base, r.key, r.state, r.msg = base, key, stReady, r.m.deviceText(x)
	r.mu.Unlock()
	r.m.log.Info("Sprachmodell bereit", "model", x.Code, "pid", cmd.Process.Pid)

	select {
	case <-exited:
		err := procErr
		r.mu.Lock()
		r.base, r.key = "", ""
		r.mu.Unlock()
		if err == nil {
			return errors.New("Server beendet" + r.tail())
		}
		return fmt.Errorf("Server beendet: %v%s", err, r.tail())
	case <-r.ctx.Done():
		r.mu.Lock()
		r.base, r.key = "", ""
		r.mu.Unlock()
		stopProcess(cmd, exited)
		return nil
	}
}

// readLogs: Ausgabe des Servers ins Log (Debug), die letzten Zeilen für Fehlermeldungen.
func (r *runner) readLogs(rd io.Reader) {
	sc := bufio.NewScanner(rd)
	sc.Buffer(make([]byte, 64*1024), 1024*1024)
	for sc.Scan() {
		line := sc.Text()
		r.m.log.Debug("llama-server", "model", r.cfg().Code, "line", line)
		r.mu.Lock()
		r.lastLogs = append(r.lastLogs, line)
		if len(r.lastLogs) > 8 {
			r.lastLogs = r.lastLogs[len(r.lastLogs)-8:]
		}
		r.mu.Unlock()
	}
}

func (r *runner) tail() string {
	r.mu.Lock()
	defer r.mu.Unlock()
	var keep []string
	for _, l := range r.lastLogs {
		if strings.TrimSpace(l) != "" {
			keep = append(keep, strings.TrimSpace(l))
		}
	}
	if len(keep) == 0 {
		return ""
	}
	if len(keep) > 3 {
		keep = keep[len(keep)-3:]
	}
	return " (" + strings.Join(keep, " | ") + ")"
}

// waitHealthy fragt /health, bis der Server bereit ist (Modell geladen).
func waitHealthy(ctx context.Context, base, key string, exited <-chan struct{}, procErr func() error) error {
	client := &http.Client{Timeout: 5 * time.Second}
	deadline := time.Now().Add(10 * time.Minute)
	for time.Now().Before(deadline) {
		req, _ := http.NewRequestWithContext(ctx, http.MethodGet, base+"/health", nil)
		req.Header.Set("Authorization", "Bearer "+key)
		if resp, err := client.Do(req); err == nil {
			resp.Body.Close()
			if resp.StatusCode == http.StatusOK {
				return nil
			}
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-exited:
			err := procErr()
			if err == nil {
				err = errors.New("ohne Fehlercode")
			}
			return fmt.Errorf("Server beim Laden beendet: %v", err)
		case <-time.After(500 * time.Millisecond):
		}
	}
	return errors.New("Server nach 10 Minuten nicht bereit")
}

// stopProcess: erst freundlich beenden, nach 10 s hart.
func stopProcess(cmd *exec.Cmd, exited <-chan struct{}) {
	if cmd.Process == nil {
		return
	}
	if runtime.GOOS == "windows" {
		_ = cmd.Process.Kill()
	} else {
		_ = cmd.Process.Signal(os.Interrupt)
	}
	select {
	case <-exited:
	case <-time.After(10 * time.Second):
		_ = cmd.Process.Kill()
		<-exited
	}
}

func freePort() (int, error) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return 0, err
	}
	defer l.Close()
	return l.Addr().(*net.TCPAddr).Port, nil
}

func randomKey() string {
	b := make([]byte, 24)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

// serverEnv: knappe Umgebung für den Server; Bibliotheken liegen neben dem Programm.
func serverEnv(dir string) []string {
	env := []string{"LLAMA_ARG_NO_WEBUI=1"}
	switch runtime.GOOS {
	case "linux":
		// Vulkan: übersetzte Shader im Arbeitsverzeichnis zwischenspeichern (schnellerer
		// Start); bleibt bei neuer llama.cpp-Fassung erhalten (kein Verzeichnis mit .ok).
		env = append(env, "LD_LIBRARY_PATH="+dir, "MESA_SHADER_CACHE_DIR="+filepath.Join(filepath.Dir(dir), "shader-cache"))
		for _, k := range []string{"HOME", "XDG_RUNTIME_DIR"} {
			if v := os.Getenv(k); v != "" {
				env = append(env, k+"="+v)
			}
		}
	case "darwin":
		env = append(env, "DYLD_LIBRARY_PATH="+dir)
	case "windows":
		for _, k := range []string{"SYSTEMROOT", "WINDIR", "TEMP", "TMP"} {
			if v := os.Getenv(k); v != "" {
				env = append(env, k+"="+v)
			}
		}
		env = append(env, "PATH="+dir)
	}
	return env
}

// ensureServer: eingebettetes llama.cpp einmal auspacken (oder server_path).
func (m *Module) ensureServer() (string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.server != "" {
		return m.server, nil
	}
	if m.cfg.ServerPath != "" {
		if _, err := os.Stat(m.cfg.ServerPath); err != nil {
			return "", fmt.Errorf("server_path: %w", err)
		}
		m.server = m.cfg.ServerPath
		return m.server, nil
	}
	p, err := llamacpp.Extract(llamacpp.Archive(), filepath.Join(m.cfg.Dir, "llama.cpp"))
	if err != nil {
		return "", err
	}
	m.log.Info("llama.cpp ausgepackt", "version", llamacpp.Version(), "path", p)
	m.server = p
	m.devices = listDevices(p)
	m.log.Info("llama.cpp: Grafik", "devices", strings.Join(m.devices, "; "))
	return p, nil
}

// listDevices: Geräte, auf die llama.cpp rechnen kann (Grafik über Vulkan/Metal), ohne
// den Prozessor. Leer = keine Grafik (oder kein Treiber) – dann rechnet der Prozessor.
func listDevices(server string) []string {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, server, "--list-devices")
	cmd.Dir = filepath.Dir(server)
	cmd.Env = serverEnv(filepath.Dir(server))
	prepareCmd(cmd)
	out, _ := cmd.CombinedOutput()
	return parseDevices(string(out))
}

// parseDevices liest die Ausgabe von --list-devices:
//
//	Available devices:
//	  Vulkan0: AMD Radeon 780M Graphics (RADV PHOENIX) (7870 MiB, 7131 MiB free)
func parseDevices(out string) []string {
	var list []string
	seen := false
	for _, ln := range strings.Split(out, "\n") {
		t := strings.TrimSpace(ln)
		if strings.HasPrefix(t, "Available devices") {
			seen = true
			continue
		}
		if !seen || t == "" || t == "(none)" {
			continue
		}
		if i := strings.Index(t, ": "); i > 0 && !strings.Contains(t[:i], " ") {
			name := t[i+2:]
			if j := strings.Index(name, " ("); j > 0 {
				name = name[:j]
			}
			list = append(list, name)
		}
	}
	return list
}

// deviceText: Hinweis im Zustand eines bereiten Modells, worauf es rechnet.
func (m *Module) deviceText(x model) string {
	m.mu.Lock()
	defer m.mu.Unlock()
	if x.GPU == gpuOff {
		return "rechnet auf dem Prozessor (Einstellung)"
	}
	if len(m.devices) == 0 {
		if m.cfg.ServerPath != "" {
			return ""
		}
		return "rechnet auf dem Prozessor (keine Grafik erkannt)"
	}
	return "rechnet auf der Grafik: " + strings.Join(m.devices, ", ")
}

// --- Abgleich Katalog ↔ laufende Server -------------------------------------------------

// kick: Abgleich kurz nach einer Änderung im Katalog (nach dem Ende der Transaktion).
func (m *Module) kick(ctx context.Context) {
	if !on(m.cfg.Autostart, true) {
		return
	}
	go func() {
		time.Sleep(2 * time.Second)
		m.reconcileOnce(systemCtx())
	}()
}

// systemCtx: eigene Systemanfrage für Arbeit im Hintergrund (die Anfrage des Starts
// gilt danach nicht mehr; ingress: true in der Konfiguration).
func systemCtx() context.Context {
	return sdk.WithCall(context.Background(), sdk.CallContext{RequestID: "llm-" + crud.NewID(), Metadata: map[string]string{"ingress": Name}})
}

// reconcile: beim Start übrig gebliebene Server beenden, dann jede Minute abgleichen
// (solange der Katalog nicht lesbar ist – z. B. Tabelle noch nicht angelegt – alle 5 s).
func (m *Module) reconcile() {
	_ = os.MkdirAll(m.cfg.Dir, 0o755)
	killStale(m.cfg.Dir, m.log)
	for {
		err := m.reconcileOnce(systemCtx())
		m.mu.Lock()
		closed := m.closed
		m.mu.Unlock()
		if closed {
			return
		}
		if err != nil {
			time.Sleep(5 * time.Second)
		} else {
			time.Sleep(time.Minute)
		}
	}
}

var reconcileMu sync.Mutex

func (m *Module) reconcileOnce(ctx context.Context) error {
	reconcileMu.Lock()
	defer reconcileMu.Unlock()
	xs, err := m.models(ctx)
	if err != nil {
		m.log.Debug("Sprachmodell: Katalog nicht lesbar", "err", err.Error())
		return err
	}
	if m.migrate(ctx) {
		if xs, err = m.models(ctx); err != nil {
			return err
		}
	}
	if m.shared != nil {
		return m.shared.sync(ctx, xs)
	}
	want := map[string]model{}
	for _, x := range xs {
		if x.Active {
			want[x.Code] = x
		}
	}
	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		return nil
	}
	var stop []*runner
	for code, r := range m.runners {
		if x, ok := want[code]; !ok || x.key() != r.cfg().key() {
			stop = append(stop, r)
			delete(m.runners, code)
		} else {
			r.setModel(x) // Bezeichnung, Anweisung: ohne Neustart
		}
	}
	m.mu.Unlock()
	for _, r := range stop {
		r.stop()
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.closed {
		return nil
	}
	for code, x := range want {
		if _, ok := m.runners[code]; !ok {
			m.runners[code] = m.newRunner(x)
		}
	}
	return nil
}

// restart: Server eines Modells neu starten (Aktion „Neu starten“); im gemeinsamen Dienst
// wird das Modell entladen und bei der nächsten Anfrage neu geladen.
func (m *Module) restart(code string) bool {
	if m.shared != nil {
		sm := m.shared.get(code)
		if sm == nil {
			return false
		}
		ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
		defer cancel()
		if err := sm.unload(ctx); err != nil {
			m.log.Warn("Sprachmodell: Entladen", "model", code, "err", err.Error())
		}
		return true
	}
	m.mu.Lock()
	r, ok := m.runners[code]
	if ok {
		delete(m.runners, code)
	}
	m.mu.Unlock()
	if ok {
		r.stop()
	}
	_ = m.reconcileOnce(systemCtx())
	return ok
}

func (m *Module) runner(code string) *runner {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.runners[code]
}

// backend: Modell, an das Anfragen gehen (eigener Server oder gemeinsamer Dienst); nil =
// läuft nicht.
func (m *Module) backend(code string) backend {
	if m.shared != nil {
		if sm := m.shared.get(code); sm != nil {
			return sm
		}
		return nil
	}
	if r := m.runner(code); r != nil {
		return r
	}
	return nil
}

func (m *Module) stateOf(code string, active bool) (string, string) {
	if b := m.backend(code); b != nil {
		return b.status()
	}
	if !active {
		return stOff, ""
	}
	return stLoad, ""
}

// migrate: einmalige Anpassung des Katalogs an llm 0.2.0 (Marke im Arbeitsverzeichnis).
// Antworten ohne Ruhezeit: 10 Minuten. Qwen3-Embedding mit den alten Vorschlagswerten
// (Kontext 8192, -ub 8192 -b 8192, 2,3 GB Grafikspeicher): Kontext 4096, -ub 2048 -b 2048
// (0,8 GB). Selbst geänderte Werte bleiben. true = Katalog geändert.
func (m *Module) migrate(ctx context.Context) bool {
	mark := filepath.Join(m.cfg.Dir, ".katalog-0.2.0")
	if _, err := os.Stat(mark); err == nil {
		return false
	}
	n := int64(0)
	for _, q := range []string{
		`UPDATE llm__model SET idle_minutes = 10 WHERE purpose = 'CHAT' AND idle_minutes IS NULL`,
		`UPDATE llm__model SET ctx_size = 4096, extra_args = '-ub 2048 -b 2048' WHERE code = 'QWEN3_EMBED_06B' AND ctx_size = 8192 AND extra_args = '-ub 8192 -b 8192'`,
	} {
		res, err := m.db.Exec(ctx, q)
		if err != nil {
			m.log.Warn("Sprachmodell: Katalog nicht angepasst", "err", err.Error())
			return false
		}
		n += res.RowsAffected
	}
	_ = os.MkdirAll(m.cfg.Dir, 0o755)
	_ = os.WriteFile(mark, []byte(time.Now().Format(time.RFC3339)+"\n"), 0o644)
	if n > 0 {
		m.log.Info("Sprachmodell: Katalog an 0.2.0 angepasst (Ruhezeit, Puffer Vektoren)", "zeilen", n)
	}
	return n > 0
}
