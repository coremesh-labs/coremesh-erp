package llm

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/coremesh-labs/coremesh/pkg/sdk"
)

// Gemeinsamer Dienst: Alle Installationen eines Benutzers auf einem Rechner teilen sich
// einen llama-server im Router-Modus (--models-preset). Gleiches Modell mit gleichen
// Einstellungen ist so nur einmal geladen; selten gebrauchte Modelle schlafen nach einer
// Ruhezeit ein, und der Router entlädt, wenn der Grafikspeicher knapp wird.
//
// Im gemeinsamen Verzeichnis (Einstellung shared_dir):
//
//	models/                 Modelldateien (einmal je Rechner)
//	presets.d/<inst>.json   Anmeldung je Installation: ihre aktiven Modelle (Lebenszeichen = Änderungszeit)
//	presets.ini             daraus gebildet, für den Router
//	server.json             Adresse und Schlüssel des Routers (nur für den Benutzer lesbar)
//	server.lock             wer die Sperre hält, betreibt den Router
//
// Endet die Installation, die den Router betreibt, nimmt eine andere die Sperre und startet
// ihn neu (binnen sharedTick).

const (
	stIdle = "RUHT" // gemeinsamer Dienst: Modell nicht geladen, lädt bei der nächsten Anfrage
)

var (
	sharedTick      = 5 * time.Second  // Sperre, Anmeldungen, Zustand prüfen
	sharedHeartbeat = time.Minute      // Lebenszeichen der Anmeldung
	sharedStale     = 10 * time.Minute // Anmeldungen ohne Lebenszeichen zählen nicht
)

// backend: ein Modell, an das Anfragen gehen – eigener Server (runner) oder Modell im
// gemeinsamen Dienst (sharedModel).
type backend interface {
	cfg() model
	apiName() string // Name des Modells in der Anfrage (Feld model)
	call(ctx context.Context, path string, in, out any) error
	status() (string, string)
}

var (
	_ backend = (*runner)(nil)
	_ backend = (*sharedModel)(nil)
)

func (r *runner) apiName() string { return r.cfg().Code }

type endpoint struct {
	Base    string   `json:"base"`
	Key     string   `json:"key"`
	PID     int      `json:"pid"`
	Owner   string   `json:"owner"` // Name der Installation, die den Router betreibt
	Devices []string `json:"devices"`
	Started string   `json:"started"`
}

type registration struct {
	Inst   string        `json:"inst"`
	Name   string        `json:"name"`
	Dir    string        `json:"dir"`
	Models []presetEntry `json:"models"`
}

type presetEntry struct {
	Name string      `json:"name"`
	Code string      `json:"code"`
	Args [][2]string `json:"args"`
}

type sharedSvc struct {
	m        *Module
	dir      string
	inst     string // Kennung der Installation (Prüfwert ihres Verzeichnisses)
	instName string // Name der Installation (Verzeichnis), für Meldungen

	mu       sync.Mutex
	models   map[string]*sharedModel // Code → Modell dieser Installation
	reg      []byte                  // zuletzt geschriebene Anmeldung
	regAt    time.Time
	ep       endpoint
	epMod    time.Time
	states   map[string]routerModel // Routername → Zustand
	release  func()                 // Sperre gehalten (= betreibt den Router)
	rt       *routerProc
	closed   bool
	stopTick chan struct{}
	tickDone chan struct{}
}

type routerModel struct{ Value, Msg string }

func newShared(m *Module, dir string) *sharedSvc {
	// Installation = Verzeichnis über data/llm (Arbeitsverzeichnis des Hosts).
	inst := filepath.Dir(m.cfg.Dir)
	if filepath.Base(inst) == "data" {
		inst = filepath.Dir(inst)
	}
	sum := sha256.Sum256([]byte(m.cfg.Dir))
	return &sharedSvc{m: m, dir: dir, inst: hex.EncodeToString(sum[:6]), instName: filepath.Base(inst),
		models: map[string]*sharedModel{}, states: map[string]routerModel{}}
}

// defaultSharedDir: Standard des gemeinsamen Verzeichnisses je Betriebssystem. Plugins
// laufen ohne HOME; das Heimverzeichnis kommt dann aus der Benutzerdatenbank. "" = nicht
// bestimmbar (dann kein gemeinsamer Dienst – nie ein temporäres Verzeichnis, das oft im
// Arbeitsspeicher liegt).
func defaultSharedDir() string {
	if runtime.GOOS == "windows" {
		if d := os.Getenv("LOCALAPPDATA"); d != "" {
			return filepath.Join(d, "coremesh", "llm")
		}
	}
	home, _ := os.UserHomeDir()
	if home == "" {
		if u, err := user.Current(); err == nil {
			home = u.HomeDir
		}
	}
	switch runtime.GOOS {
	case "windows":
		if home != "" {
			return filepath.Join(home, "AppData", "Local", "coremesh", "llm")
		}
	case "darwin":
		if home != "" {
			return filepath.Join(home, "Library", "Application Support", "coremesh", "llm")
		}
	default:
		if d := os.Getenv("XDG_DATA_HOME"); d != "" {
			return filepath.Join(d, "coremesh", "llm")
		}
		if home != "" {
			return filepath.Join(home, ".local", "share", "coremesh", "llm")
		}
	}
	return ""
}

func (s *sharedSvc) modelsDir() string { return filepath.Join(s.dir, "models") }
func (s *sharedSvc) regDir() string    { return filepath.Join(s.dir, "presets.d") }
func (s *sharedSvc) regFile() string   { return filepath.Join(s.regDir(), s.inst+".json") }

// start: Prüfschleife im Hintergrund (Sperre, Anmeldungen, Zustand).
func (s *sharedSvc) start() {
	_ = os.MkdirAll(s.regDir(), 0o700)
	s.stopTick, s.tickDone = make(chan struct{}), make(chan struct{})
	go func() {
		defer close(s.tickDone)
		for {
			s.tick()
			select {
			case <-s.stopTick:
				return
			case <-time.After(sharedTick):
			}
		}
	}()
}

// close: Anmeldung entfernen, Router beenden, Sperre freigeben.
func (s *sharedSvc) close() {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return
	}
	s.closed = true
	stop := s.stopTick
	s.mu.Unlock()
	if stop != nil {
		close(stop)
		<-s.tickDone
	}
	_ = os.Remove(s.regFile())
	s.mu.Lock()
	rt, rel := s.rt, s.release
	s.rt, s.release = nil, nil
	s.mu.Unlock()
	if rt != nil {
		rt.stop()
		_ = os.Remove(filepath.Join(s.dir, "server.json"))
	}
	if rel != nil {
		rel()
	}
}

// sync: Katalog → Modelle dieser Installation; Dateien bereitstellen, Anmeldung schreiben.
func (s *sharedSvc) sync(ctx context.Context, xs []model) error {
	want := map[string]model{}
	for _, x := range xs {
		if x.Active {
			want[x.Code] = x
		}
	}
	s.mu.Lock()
	for code := range s.models {
		if _, ok := want[code]; !ok {
			delete(s.models, code)
		}
	}
	for code, x := range want {
		if sm := s.models[code]; sm != nil {
			sm.setModel(x)
		} else {
			s.models[code] = &sharedModel{s: s, model: x, fileState: stLoad}
		}
	}
	list := make([]*sharedModel, 0, len(s.models))
	for _, sm := range s.models {
		list = append(list, sm)
	}
	s.mu.Unlock()
	sort.Slice(list, func(i, j int) bool { return list[i].cfg().Code < list[j].cfg().Code })

	var entries []presetEntry
	for _, sm := range list {
		x := sm.cfg()
		path, err := s.m.ensureModel(ctx, x, func(msg string) { sm.setFile(stDownload, msg) })
		var mmproj string
		if err == nil && x.MMFile != "" {
			mm := model{Code: x.Code, File: x.MMFile, URL: x.MMURL, SHA: x.MMSHA}
			mmproj, err = s.m.ensureModel(ctx, mm, func(msg string) { sm.setFile(stDownload, "Bilddatei: "+msg) })
		}
		if err != nil {
			sm.setFile(stError, err.Error())
			continue
		}
		e := presetEntry{Code: x.Code, Args: presetArgs(x, path, mmproj)}
		e.Name = presetName(x.Code, e.Args)
		sm.setName(e.Name)
		sm.setFile("", "")
		entries = append(entries, e)
	}
	return s.writeRegistration(entries)
}

func (s *sharedSvc) writeRegistration(entries []presetEntry) error {
	b, err := json.MarshalIndent(registration{Inst: s.inst, Name: s.instName, Dir: s.m.cfg.Dir, Models: entries}, "", "  ")
	if err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return nil
	}
	if bytes.Equal(b, s.reg) && time.Since(s.regAt) < sharedHeartbeat {
		return nil
	}
	if err := os.MkdirAll(s.regDir(), 0o700); err != nil {
		return err
	}
	if err := writeAtomic(s.regFile(), b, 0o600); err != nil {
		return err
	}
	s.reg, s.regAt = b, time.Now()
	return nil
}

// tick: Lebenszeichen, Sperre, Router (wer die Sperre hält), Adresse und Zustand.
func (s *sharedSvc) tick() {
	s.mu.Lock()
	reg, regAt, closed := s.reg, s.regAt, s.closed
	s.mu.Unlock()
	if closed {
		return
	}
	if reg != nil && time.Since(regAt) >= sharedHeartbeat {
		now := time.Now()
		if err := os.Chtimes(s.regFile(), now, now); err != nil {
			_ = writeAtomic(s.regFile(), reg, 0o600) // Datei fehlt (z. B. von Hand gelöscht)
		}
		s.mu.Lock()
		s.regAt = now
		s.mu.Unlock()
	}
	s.mu.Lock()
	owner := s.release != nil
	s.mu.Unlock()
	if !owner {
		rel, ok, err := tryLock(filepath.Join(s.dir, "server.lock"))
		if err != nil {
			s.m.log.Warn("Sprachmodell: Sperre des gemeinsamen Dienstes", "err", err.Error())
		}
		if ok {
			s.mu.Lock()
			s.release = rel
			s.mu.Unlock()
			owner = true
			killStale(s.dir, s.m.log) // Router eines abgestürzten Vorgängers
			s.m.log.Info("Sprachmodell: betreibe den gemeinsamen Dienst", "dir", s.dir)
		}
	}
	if owner {
		s.ensureRouter()
	}
	s.readEndpoint()
	s.refreshStates()
}

// ensureRouter: presets.ini aus allen frischen Anmeldungen; Router starten oder bei
// geänderten Anmeldungen neu starten.
func (s *sharedSvc) ensureRouter() {
	ini, n := s.union()
	s.mu.Lock()
	rt := s.rt
	s.mu.Unlock()
	if rt != nil && rt.ini == ini {
		return
	}
	if rt != nil {
		s.m.log.Info("Sprachmodell: Anmeldungen geändert, gemeinsamer Dienst startet neu")
		rt.stop()
	}
	if n == 0 {
		s.mu.Lock()
		s.rt = nil
		s.mu.Unlock()
		_ = os.Remove(filepath.Join(s.dir, "server.json"))
		return
	}
	rt = s.startRouter(ini)
	s.mu.Lock()
	s.rt = rt
	s.mu.Unlock()
}

// union: presets.ini aus den frischen Anmeldungen (gleiche Namen einmal), Anzahl Modelle.
func (s *sharedSvc) union() (string, int) {
	files, _ := filepath.Glob(filepath.Join(s.regDir(), "*.json"))
	sort.Strings(files)
	seen := map[string]bool{}
	var b strings.Builder
	for _, f := range files {
		fi, err := os.Stat(f)
		if err != nil || time.Since(fi.ModTime()) > sharedStale {
			continue
		}
		raw, err := os.ReadFile(f)
		if err != nil {
			continue
		}
		var r registration
		if json.Unmarshal(raw, &r) != nil {
			continue
		}
		for _, e := range r.Models {
			if seen[e.Name] || !iniName.MatchString(e.Name) {
				continue
			}
			seen[e.Name] = true
			fmt.Fprintf(&b, "[%s]\n", e.Name)
			for _, kv := range e.Args {
				if !iniKey.MatchString(kv[0]) || strings.ContainsAny(kv[1], "\r\n") {
					continue
				}
				fmt.Fprintf(&b, "%s = %s\n", kv[0], kv[1])
			}
			b.WriteString("\n")
		}
	}
	return b.String(), len(seen)
}

var (
	iniName = regexp.MustCompile(`^[A-Za-z0-9_.-]+$`)
	iniKey  = regexp.MustCompile(`^[a-z0-9][a-z0-9-]*$`)
)

// presetArgs: Startparameter eines Modells als Einträge der presets.ini.
func presetArgs(x model, path, mmproj string) [][2]string {
	a := [][2]string{{"model", path}, {"ctx-size", strconv.Itoa(x.Ctx)}, {"threads", strconv.Itoa(x.Threads)},
		{"parallel", strconv.Itoa(max(1, x.Parallel))}}
	if x.Purpose == purposeEmbed {
		a = append(a, [2]string{"embeddings", "true"})
		if x.Pooling != "" {
			a = append(a, [2]string{"pooling", x.Pooling})
		}
	} else {
		a = append(a, [2]string{"jinja", "true"})
		if mmproj != "" {
			a = append(a, [2]string{"mmproj", mmproj})
		}
	}
	if x.GPU == gpuOff {
		a = append(a, [2]string{"device", "none"}, [2]string{"n-gpu-layers", "0"})
	}
	if x.Idle > 0 {
		a = append(a, [2]string{"sleep-idle-seconds", strconv.Itoa(x.Idle * 60)})
	}
	return append(a, extraArgs(x.Extra)...)
}

var numRe = regexp.MustCompile(`^-?[0-9.]+$`)

// extraArgs: „-ub 2048 --no-mmap“ → [ub 2048] [no-mmap true].
func extraArgs(s string) [][2]string {
	f := strings.Fields(s)
	var out [][2]string
	for i := 0; i < len(f); i++ {
		if !strings.HasPrefix(f[i], "-") || numRe.MatchString(f[i]) {
			continue
		}
		k := strings.TrimLeft(f[i], "-")
		if j := strings.Index(k, "="); j > 0 {
			out = append(out, [2]string{k[:j], k[j+1:]})
			continue
		}
		if i+1 < len(f) && (!strings.HasPrefix(f[i+1], "-") || numRe.MatchString(f[i+1])) {
			out = append(out, [2]string{k, f[i+1]})
			i++
			continue
		}
		out = append(out, [2]string{k, "true"})
	}
	return out
}

// presetName: Schlüssel + Prüfwert der Startparameter – gleiche Einträge verschiedener
// Installationen ergeben denselben Namen und teilen sich das Modell.
func presetName(code string, args [][2]string) string {
	h := sha256.New()
	for _, kv := range args {
		fmt.Fprintf(h, "%s=%s\n", kv[0], kv[1])
	}
	return code + "-" + hex.EncodeToString(h.Sum(nil))[:8]
}

// --- Router ------------------------------------------------------------------------------

type routerProc struct {
	s      *sharedSvc
	ini    string
	ctx    context.Context
	cancel context.CancelFunc
	done   chan struct{}
}

func (s *sharedSvc) startRouter(ini string) *routerProc {
	ctx, cancel := context.WithCancel(context.Background())
	rt := &routerProc{s: s, ini: ini, ctx: ctx, cancel: cancel, done: make(chan struct{})}
	go rt.loop()
	return rt
}

func (rt *routerProc) stop() { rt.cancel(); <-rt.done }

func (rt *routerProc) loop() {
	defer close(rt.done)
	wait := 5 * time.Second
	for rt.ctx.Err() == nil {
		started := time.Now()
		err := rt.runOnce()
		if rt.ctx.Err() != nil {
			break
		}
		if err == nil {
			err = errors.New("Server beendet")
		}
		rt.s.setRouterError(err.Error())
		rt.s.m.log.Warn("Sprachmodell: gemeinsamer Dienst beendet, Neustart folgt", "err", err.Error(), "wait", wait.String())
		if time.Since(started) > 10*time.Minute {
			wait = 5 * time.Second
		}
		select {
		case <-rt.ctx.Done():
		case <-time.After(wait):
		}
		wait = min(wait*2, 5*time.Minute)
	}
}

func (rt *routerProc) runOnce() error {
	s, m := rt.s, rt.s.m
	server, err := m.ensureServer()
	if err != nil {
		return err
	}
	ini := filepath.Join(s.dir, "presets.ini")
	if err := writeAtomic(ini, []byte(rt.ini), 0o600); err != nil {
		return err
	}
	port, err := freePort()
	if err != nil {
		return err
	}
	key := randomKey()
	keyFile := filepath.Join(s.dir, "server.key")
	if err := writeAtomic(keyFile, []byte(key+"\n"), 0o600); err != nil {
		return err
	}
	args := []string{"--models-preset", ini, "--host", "127.0.0.1", "--port", strconv.Itoa(port), "--api-key-file", keyFile,
		"--no-webui", "--models-max", strconv.Itoa(m.cfg.modelsMax()), "--models-memory-margin", strconv.Itoa(m.cfg.memoryMargin())}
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
	pidFile := filepath.Join(s.dir, "router.pid")
	_ = os.WriteFile(pidFile, []byte(strconv.Itoa(cmd.Process.Pid)), 0o600)
	defer os.Remove(pidFile)
	lg := &runner{m: m, model: model{Code: "router"}}
	logsDone := make(chan struct{})
	go func() { defer close(logsDone); lg.readLogs(out) }()
	exited := make(chan struct{})
	var procErr error
	go func() { <-logsDone; procErr = cmd.Wait(); close(exited) }()

	base := "http://127.0.0.1:" + strconv.Itoa(port)
	if err := waitHealthy(rt.ctx, base, key, exited, func() error { return procErr }); err != nil {
		stopProcess(cmd, exited)
		if rt.ctx.Err() != nil {
			return nil
		}
		return fmt.Errorf("%w%s", err, lg.tail())
	}
	m.mu.Lock()
	devices := slices.Clone(m.devices)
	m.mu.Unlock()
	ep := endpoint{Base: base, Key: key, PID: cmd.Process.Pid, Owner: s.instName, Devices: devices, Started: time.Now().Format(time.RFC3339)}
	b, _ := json.MarshalIndent(ep, "", "  ")
	if err := writeAtomic(filepath.Join(s.dir, "server.json"), b, 0o600); err != nil {
		stopProcess(cmd, exited)
		return err
	}
	s.setRouterError("")
	m.log.Info("Sprachmodell: gemeinsamer Dienst bereit", "pid", cmd.Process.Pid, "port", port)
	select {
	case <-exited:
		if procErr == nil {
			return errors.New("Server beendet" + lg.tail())
		}
		return fmt.Errorf("Server beendet: %v%s", procErr, lg.tail())
	case <-rt.ctx.Done():
		stopProcess(cmd, exited)
		return nil
	}
}

// --- Adresse und Zustand -----------------------------------------------------------------

// readEndpoint: server.json lesen, wenn geändert.
func (s *sharedSvc) readEndpoint() {
	f := filepath.Join(s.dir, "server.json")
	fi, err := os.Stat(f)
	if err != nil {
		s.mu.Lock()
		s.ep, s.epMod = endpoint{}, time.Time{}
		s.mu.Unlock()
		return
	}
	s.mu.Lock()
	same := fi.ModTime().Equal(s.epMod)
	s.mu.Unlock()
	if same {
		return
	}
	b, err := os.ReadFile(f)
	if err != nil {
		return
	}
	var ep endpoint
	if json.Unmarshal(b, &ep) != nil {
		return
	}
	s.mu.Lock()
	s.ep, s.epMod = ep, fi.ModTime()
	s.mu.Unlock()
}

func (s *sharedSvc) endpoint() endpoint {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.ep
}

// refreshStates: Zustand der Modelle beim Router (GET /models).
func (s *sharedSvc) refreshStates() {
	ep := s.endpoint()
	states := map[string]routerModel{}
	if ep.Base != "" {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		var out struct {
			Data []struct {
				ID     string `json:"id"`
				Status struct {
					Value    string `json:"value"`
					Failed   bool   `json:"failed"`
					ExitCode int    `json:"exit_code"`
				} `json:"status"`
			} `json:"data"`
		}
		if err := s.do(ctx, ep, http.MethodGet, "/models", nil, &out); err != nil {
			s.mu.Lock()
			s.ep, s.epMod = endpoint{}, time.Time{} // erneut lesen; Router wechselt gerade
			s.mu.Unlock()
		} else {
			for _, d := range out.Data {
				rm := routerModel{Value: d.Status.Value}
				if d.Status.Failed {
					rm.Value, rm.Msg = "failed", fmt.Sprintf("Modell beim Laden beendet (Code %d)", d.Status.ExitCode)
				}
				states[d.ID] = rm
			}
		}
	}
	s.mu.Lock()
	s.states = states
	s.mu.Unlock()
}

func (s *sharedSvc) setRouterError(msg string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if msg == "" {
		delete(s.states, "")
		return
	}
	s.states[""] = routerModel{Value: "failed", Msg: msg}
}

// get: Modell dieser Installation.
func (s *sharedSvc) get(code string) *sharedModel {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.models[code]
}

// do: Anfrage an den Router.
func (s *sharedSvc) do(ctx context.Context, ep endpoint, method, path string, in, out any) error {
	var body io.Reader
	if in != nil {
		b, err := json.Marshal(in)
		if err != nil {
			return err
		}
		body = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, ep.Base+path, body)
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+ep.Key)
	resp, err := (&http.Client{Timeout: 15 * time.Minute}).Do(req)
	if err != nil {
		return fmt.Errorf("%w: %v", sdk.ErrUnavailable, err)
	}
	defer resp.Body.Close()
	return decodeResponse(resp, out)
}

// decodeResponse: Antwort eines llama-server (Fehlermeldung aus error.message).
func decodeResponse(resp *http.Response, out any) error {
	b, _ := io.ReadAll(io.LimitReader(resp.Body, 256<<20))
	if resp.StatusCode != http.StatusOK {
		msg := strings.TrimSpace(string(b))
		var e struct {
			Error struct {
				Message string `json:"message"`
			} `json:"error"`
		}
		if json.Unmarshal(b, &e) == nil && e.Error.Message != "" {
			msg = e.Error.Message
		}
		if resp.StatusCode == http.StatusBadRequest {
			return fmt.Errorf("%w: %s", sdk.ErrInvalidArgument, msg)
		}
		return fmt.Errorf("%w: %s %s", sdk.ErrUnavailable, resp.Status, msg)
	}
	if out == nil {
		return nil
	}
	return json.Unmarshal(b, out)
}

// --- Modell im gemeinsamen Dienst -------------------------------------------------------

type sharedModel struct {
	s *sharedSvc

	mu        sync.Mutex
	model     model
	name      string // Name beim Router ("" = noch nicht angemeldet)
	fileState string // HERUNTERLADEN, FEHLER (Datei) oder leer
	fileMsg   string
}

func (sm *sharedModel) cfg() model {
	sm.mu.Lock()
	defer sm.mu.Unlock()
	return sm.model
}

func (sm *sharedModel) setModel(x model) { sm.mu.Lock(); sm.model = x; sm.mu.Unlock() }
func (sm *sharedModel) setName(n string) { sm.mu.Lock(); sm.name = n; sm.mu.Unlock() }
func (sm *sharedModel) setFile(st, msg string) {
	sm.mu.Lock()
	sm.fileState, sm.fileMsg = st, msg
	sm.mu.Unlock()
}

func (sm *sharedModel) apiName() string {
	sm.mu.Lock()
	defer sm.mu.Unlock()
	return sm.name
}

func (sm *sharedModel) status() (string, string) {
	sm.mu.Lock()
	name, fst, fmsg := sm.name, sm.fileState, sm.fileMsg
	sm.mu.Unlock()
	if fst != "" {
		return fst, fmsg
	}
	s := sm.s
	s.mu.Lock()
	ep, st, rerr := s.ep, s.states[name], s.states[""]
	s.mu.Unlock()
	if rerr.Value != "" && ep.Base == "" {
		return stError, "gemeinsamer Dienst: " + rerr.Msg
	}
	if ep.Base == "" || name == "" {
		return stStart, "gemeinsamer Dienst startet"
	}
	by := "gemeinsamer Dienst, betrieben von " + ep.Owner
	switch st.Value {
	case "loaded":
		return stReady, joinMsg(sm.s.deviceText(sm.cfg(), ep), by)
	case "loading":
		return stStart, by
	case "unloaded", "sleeping":
		return stIdle, joinMsg("lädt bei der nächsten Anfrage", by)
	case "failed":
		return stError, joinMsg(st.Msg, by)
	case "":
		return stStart, "wird im gemeinsamen Dienst angemeldet"
	}
	return stIdle, by
}

func joinMsg(a, b string) string {
	if a == "" {
		return b
	}
	return a + " – " + b
}

func (s *sharedSvc) deviceText(x model, ep endpoint) string {
	if x.GPU == gpuOff {
		return "rechnet auf dem Prozessor (Einstellung)"
	}
	if len(ep.Devices) == 0 {
		return "rechnet auf dem Prozessor (keine Grafik erkannt)"
	}
	return "rechnet auf der Grafik: " + strings.Join(ep.Devices, ", ")
}

// call: Anfrage an das Modell; wechselt gerade der Betreiber des Routers, einmal mit der
// neuen Adresse wiederholen.
func (sm *sharedModel) call(ctx context.Context, path string, in, out any) error {
	if st, msg := sm.status(); st == stDownload || (st == stError && sm.apiName() == "") {
		return fmt.Errorf("%w: Modell %s ist nicht bereit (%s: %s)", sdk.ErrUnavailable, sm.cfg().Code, st, msg)
	}
	ep := sm.s.endpoint()
	if ep.Base == "" || sm.apiName() == "" {
		return fmt.Errorf("%w: Modell %s: gemeinsamer Dienst startet", sdk.ErrUnavailable, sm.cfg().Code)
	}
	err := sm.s.do(ctx, ep, http.MethodPost, path, in, out)
	if err != nil && errors.Is(err, sdk.ErrUnavailable) && ctx.Err() == nil {
		sm.s.mu.Lock()
		sm.s.epMod = time.Time{}
		sm.s.mu.Unlock()
		sm.s.readEndpoint()
		if ep2 := sm.s.endpoint(); ep2.Base != "" && ep2.Base != ep.Base {
			err = sm.s.do(ctx, ep2, http.MethodPost, path, in, out)
		}
	}
	if err == nil { // beantwortet = geladen (bis zur nächsten Abfrage beim Router)
		sm.s.mu.Lock()
		sm.s.states[sm.apiName()] = routerModel{Value: "loaded"}
		sm.s.mu.Unlock()
	}
	return err
}

// unload: Modell beim Router entladen (Aktion „Neu starten“); lädt bei der nächsten Anfrage.
func (sm *sharedModel) unload(ctx context.Context) error {
	ep := sm.s.endpoint()
	if ep.Base == "" || sm.apiName() == "" {
		return nil
	}
	return sm.s.do(ctx, ep, http.MethodPost, "/models/unload", map[string]any{"model": sm.apiName()}, nil)
}

// writeAtomic: über eine Zwischendatei, damit Leser nie eine halbe Datei sehen.
func writeAtomic(path string, b []byte, perm os.FileMode) error {
	tmp := path + ".tmp-" + strconv.Itoa(os.Getpid())
	if err := os.WriteFile(tmp, b, perm); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

// waitLock: Sperre path nehmen, notfalls warten (z. B. lädt eine andere Installation
// dieselbe Modelldatei).
func waitLock(ctx context.Context, path string) (func(), error) {
	for {
		rel, ok, err := tryLock(path)
		if err != nil {
			return nil, err
		}
		if ok {
			return rel, nil
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(2 * time.Second):
		}
	}
}
