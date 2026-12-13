package agent

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"strconv"
	"strings"
	"time"

	"github.com/coremesh-labs/coremesh/pkg/sdk"
	"github.com/coremesh-labs/coremesh/pkg/sdk/crud"
)

// Wer einen Schritt gemacht hat.
const (
	actorPlanner  = "PLANER"
	actorExecutor = "AUSFUEHRER"
	actorSystem   = "SYSTEM"
)

// profile: eine Einsatzstelle.
type profile struct {
	Code, Name, Level, Planner, PlannerModel, Effort, Executor, Kind, System string
	ExecKind, ExecProvider, ExecEffort, CacheTTL                             string
	Modules                                                                  []string
	MaxStages, MaxCalls, Timeout, Excerpt, History                           int
}

func (m *Module) loadProfile(ctx context.Context, code string) (*profile, error) {
	res, err := m.db.Query(ctx, `SELECT code, name, level, planner, planner_model, effort, executor_model, result_kind, system_text,
		modules, max_stages, max_calls, timeout_seconds, excerpt_chars, history_messages,
		executor_kind, executor_provider, executor_effort, cache_ttl FROM agent__profile WHERE code = ? AND is_active = ?`, code, true)
	if err != nil {
		return nil, err
	}
	if len(res.Rows) == 0 {
		return nil, fmt.Errorf("%w: Einsatzstelle %s gibt es nicht oder sie ist inaktiv", sdk.ErrInvalidArgument, code)
	}
	r := res.Rows[0]
	p := &profile{Code: crud.Str(r[0]), Name: crud.Str(r[1]), Level: crud.Str(r[2]), Planner: crud.Str(r[3]), PlannerModel: crud.Str(r[4]),
		Effort: crud.Str(r[5]), Executor: crud.Str(r[6]), Kind: firstOf(crud.Str(r[7]), kindAnswer), System: crud.Str(r[8]),
		Modules: splitList(strings.ToLower(crud.Str(r[9]))), MaxStages: toInt(r[10]), MaxCalls: toInt(r[11]), Timeout: toInt(r[12]), Excerpt: toInt(r[13]), History: toInt(r[14]),
		ExecKind: firstOf(crud.Str(r[15]), execLocal), ExecProvider: crud.Str(r[16]), ExecEffort: crud.Str(r[17]),
		CacheTTL: firstOf(crud.Str(r[18]), ttlHour)}
	if p.MaxStages <= 0 {
		p.MaxStages = 4
	}
	if p.MaxCalls <= 0 {
		p.MaxCalls = 5
	}
	if p.Timeout <= 0 {
		p.Timeout = 900
	}
	if p.Excerpt <= 0 {
		p.Excerpt = 300
	}
	return p, nil
}

// run: Zustand eines Laufs.
type run struct {
	ID        int64
	P         *profile
	Question  string
	Kind      string
	start     time.Time
	line      int
	stage     int
	in, out   int64 // Token des Planers
	local     int64 // Token des lokalen Modells
	cost      float64
	sources   []source
	notes     []string
	proposals []proposal      // geprüfte Vorschläge (Gespräch: je eine Nachricht)
	choices   []string        // Rückfrage: Antworten zum Anklicken
	objects   map[string]bool // bekannte Objects (Verweise im Text erkennen)

	// Gespräch (seit 0.2.0): Runde eines Gesprächs, fragende Person, bisheriger Verlauf
	// für den Planer und die Fundstellen früherer Antworten (gelten als nachgewiesen).
	Chat    int64
	User    string
	History string
	prior   []source
	About   about             // Datensatz, dem das Gespräch gilt („Agent fragen …“)
	Guide   bool              // führt About durch seinen Ablauf (guide.go)
	pending bool              // geführter Ablauf: das Dokument wartet noch auf eine Antwort
	Say     bool              // die Person hat in dieser Runde geschrieben
	alias   map[string]string // Verweis im Text („Process/AF-2026-0004“) → Datensatz („Process/2000|AF-2026-0004“)
}

func (r *run) know(w *world) {
	r.objects = map[string]bool{ftssObject: true}
	for o := range w.moduleOf {
		r.objects[o] = true
	}
}

type source struct {
	Object, ID, Title, Note string
	Checked                 bool
}

// askAction: „Fragen …“ – legt den Lauf an und startet ihn im Hintergrund, im Namen der
// fragenden Person (ihre Rechte gelten für jeden Aufruf). Das Fenster öffnet den Lauf.
func (m *Module) askAction(ctx context.Context, req sdk.Request) (sdk.Response, error) {
	d := flat(req.Payload)
	q := strings.TrimSpace(firstOf(crud.Str(d["ask_question"]), crud.Str(d["question"])))
	if q == "" {
		return sdk.Response{}, fmt.Errorf("%w: Frage fehlt", sdk.ErrInvalidArgument)
	}
	p, err := m.loadProfile(ctx, firstOf(crud.Str(d["ask_profile"]), crud.Str(d["profile"]), m.cfg.Profile))
	if err != nil {
		return sdk.Response{}, err
	}
	if err := m.checkBudget(ctx, p); err != nil {
		return sdk.Response{}, err
	}
	r := &run{P: p, Question: q, Kind: p.Kind, start: time.Now(), User: sdk.CallFromContext(ctx).UserID}
	if err := m.startRun(ctx, r); err != nil {
		return sdk.Response{}, err
	}
	id := strconv.FormatInt(r.ID, 10)
	return sdk.Response{Payload: map[string]any{"id": r.ID, "message": "Frage " + id + " läuft – die Seite zeigt den Stand (neu laden)",
		"open": map[string]any{"object": runObject, "id": id}}}, nil
}

// startRun legt den Lauf an und startet ihn im Hintergrund, im Namen der Person (ihre
// Rechte gelten für jeden Aufruf).
func (m *Module) startRun(ctx context.Context, r *run) error {
	call := sdk.CallFromContext(ctx)
	if err := m.insertRun(ctx, r, r.User); err != nil {
		return err
	}
	if r.Chat != 0 {
		if _, err := m.db.Exec(ctx, `UPDATE agent__chat SET current_run = ? WHERE id = ?`, r.ID, r.Chat); err != nil {
			return err
		}
	}
	// Eigene Wurzelanfrage im Namen der Person: neue Kennung, gleicher Benutzer und Mandant.
	call.RequestID = fmt.Sprintf("agent-%d-%s", r.ID, randHex(4))
	timeout := time.Duration(r.P.Timeout) * time.Second
	bctx, cancel := context.WithCancel(sdk.WithCall(context.Background(), call))
	if m.cfg.Sync {
		bctx, cancel = context.WithCancel(context.WithoutCancel(ctx))
	}
	m.mu.Lock()
	m.cancels[r.ID] = cancel
	m.mu.Unlock()
	work := func() {
		defer func() {
			m.mu.Lock()
			delete(m.cancels, r.ID)
			m.mu.Unlock()
			cancel()
		}()
		if r.Guide { // viele Dokumente auf einmal: der Reihe nach, das Zeitlimit zählt erst ab hier
			select {
			case m.guideSlots <- struct{}{}:
				defer func() { <-m.guideSlots }()
			case <-bctx.Done():
			}
			r.start = time.Now()
		}
		tctx, done := context.WithTimeout(bctx, timeout)
		defer done()
		m.execute(tctx, r)
	}
	if m.cfg.Sync {
		work()
	} else {
		go work()
	}
	return nil
}

func (m *Module) cancelAction(ctx context.Context, req sdk.Request) (sdk.Response, error) {
	var in struct {
		ID string `json:"id"`
	}
	if err := sdk.Decode(req.Payload, &in); err != nil {
		return sdk.Response{}, err
	}
	id, err := strconv.ParseInt(strings.TrimSpace(in.ID), 10, 64)
	if err != nil {
		return sdk.Response{}, fmt.Errorf("%w: Nummer %q", sdk.ErrInvalidArgument, in.ID)
	}
	// nur eigene Läufe (bzw. alle für Verwalter) – wie die Übersicht
	w, a, _, _ := m.ownRuns(ctx)
	q := `SELECT status FROM agent__run WHERE id = ?`
	if w != "" {
		q += " AND " + w
	}
	res, err := m.db.Query(ctx, q, append([]any{id}, a...)...)
	if err != nil {
		return sdk.Response{}, err
	}
	if len(res.Rows) == 0 {
		return sdk.Response{}, fmt.Errorf("%w: Frage %d", sdk.ErrNotFound, id)
	}
	if crud.Str(res.Rows[0][0]) != stRunning {
		return sdk.Response{Payload: map[string]any{"message": "Lauf ist schon beendet"}}, nil
	}
	m.mu.Lock()
	c := m.cancels[id]
	m.mu.Unlock()
	if c != nil {
		c()
	}
	_, err = m.db.Exec(ctx, `UPDATE agent__run SET status = ?, message = ?, finished_at = ? WHERE id = ? AND status = ?`,
		stCanceled, "von der Person abgebrochen", now(), id, stRunning)
	return sdk.Response{Payload: map[string]any{"message": "abgebrochen"}}, err
}

// execute: der Lauf – Planer oder fester Ablauf, am Ende Ergebnis und Status.
func (m *Module) execute(ctx context.Context, r *run) {
	var res *result
	var err error
	func() {
		defer func() {
			if x := recover(); x != nil {
				err = fmt.Errorf("interner Fehler: %v", x)
			}
		}()
		if r.Guide {
			res, err = m.guideFlow(ctx, r)
		} else if r.P.Level == levelLocal {
			res, err = m.localFlow(ctx, r)
		} else {
			res, err = m.plannerFlow(ctx, r)
		}
	}()
	status, msg := stDone, strings.Join(r.notes, "; ")
	switch {
	case errors.Is(ctx.Err(), context.Canceled):
		status, msg = stCanceled, firstOf(msg, "abgebrochen")
	case errors.Is(ctx.Err(), context.DeadlineExceeded):
		status, msg = stError, fmt.Sprintf("Zeitlimit (%d s) erreicht", r.P.Timeout)
	case err != nil:
		status, msg = stError, err.Error()
	}
	answer, js := "", ""
	if res != nil {
		answer = res.markdown(r)
		b, _ := json.Marshal(res)
		js = string(b)
	}
	// Zustand mit eigenem Kontext schreiben (der des Laufs kann abgelaufen sein)
	wctx := context.WithoutCancel(ctx)
	if err := m.saveSources(wctx, r); err != nil {
		m.log.WarnContext(wctx, "Fundstellen nicht gespeichert", "run", r.ID, "err", err)
	}
	if _, err := m.db.Exec(wctx, `UPDATE agent__run SET status = ?, message = ?, answer = ?, result_json = ?, result_kind = ?, stages = ?,
		tokens_in = ?, tokens_out = ?, tokens_local = ?, cost_eur = ?, finished_at = ?, duration_s = ? WHERE id = ? AND status = ?`,
		status, nilIfEmpty(msg), nilIfEmpty(answer), nilIfEmpty(js), r.Kind, r.stage, r.in, r.out, r.local, math.Round(r.cost*10000)/10000,
		now(), math.Round(time.Since(r.start).Seconds()*10)/10, r.ID, stRunning); err != nil {
		m.log.ErrorContext(wctx, "Lauf nicht abgeschlossen", "run", r.ID, "err", err)
	}
	m.finishChat(wctx, r, status, msg, answer)
	m.log.InfoContext(wctx, "Frage beantwortet", "run", r.ID, "status", status, "etappen", r.stage, "kosten_eur", r.cost)
}

func (m *Module) insertRun(ctx context.Context, r *run, user string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	res, err := m.db.Query(ctx, `SELECT COALESCE(MAX(id), 0) FROM agent__run`)
	if err != nil {
		return err
	}
	id := int64(toInt(res.Rows[0][0])) + 1
	if id <= m.lastID {
		id = m.lastID + 1
	}
	m.lastID, r.ID = id, id
	planner := ""
	if r.P.Level != levelLocal {
		planner = strings.Trim(firstOf(r.P.Planner, "(erster aktiver Dienst)")+" "+r.P.PlannerModel, " ")
	}
	_, err = m.db.Exec(ctx, `INSERT INTO agent__run (id, profile, user_id, question, status, level, result_kind, planner, started_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`, id, r.P.Code, nilIfEmpty(user), r.Question, stRunning, r.P.Level, r.Kind, nilIfEmpty(planner), now())
	return err
}

// step: ein Eintrag im Protokoll des Laufs.
type step struct {
	Actor, Kind, Domain, Title, Input, Output, SentOut string
	In, Out                                            int64
	Dur                                                time.Duration
}

func (m *Module) logStep(ctx context.Context, r *run, s step) {
	r.line++
	_, err := m.db.Exec(context.WithoutCancel(ctx), `INSERT INTO agent__step (run, line_no, stage, actor, kind, domain, title, input, output, sent_out,
		tokens_in, tokens_out, duration_ms, created_at) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		r.ID, r.line, r.stage, s.Actor, s.Kind, nilIfEmpty(s.Domain), nilIfEmpty(clip(s.Title, 300)), nilIfEmpty(clip(s.Input, 20000)),
		nilIfEmpty(clip(s.Output, 20000)), nilIfEmpty(s.SentOut), s.In, s.Out, s.Dur.Milliseconds(), now())
	if err != nil {
		m.log.WarnContext(ctx, "Schritt nicht protokolliert", "run", r.ID, "err", err)
	}
	m.chatStep(ctx, r, s)
}

func (m *Module) saveSources(ctx context.Context, r *run) error {
	for i, s := range r.sources {
		if _, err := m.db.Exec(ctx, `INSERT INTO agent__source (run, line_no, object, entry_id, title, note, checked) VALUES (?, ?, ?, ?, ?, ?, ?)`,
			r.ID, i+1, s.Object, s.ID, nilIfEmpty(clip(s.Title, 300)), nilIfEmpty(clip(s.Note, 500)), s.Checked); err != nil {
			return err
		}
	}
	return nil
}

// addSource: Fundstelle einmal aufnehmen (geprüft, wenn sie in einem Werkzeugergebnis vorkam).
func (r *run) addSource(s source) {
	if s.Object == "" || s.ID == "" {
		return
	}
	for i, x := range r.sources {
		if x.Object == s.Object && x.ID == s.ID {
			if r.sources[i].Note == "" {
				r.sources[i].Note = s.Note
			}
			if r.sources[i].Title == "" {
				r.sources[i].Title = s.Title
			}
			r.sources[i].Checked = r.sources[i].Checked || s.Checked
			return
		}
	}
	r.sources = append(r.sources, s)
}

// --- Kosten und Budget ----------------------------------------------------------------

// price: US-$ je 1 Mio. Token für Dienst und Modell (Eintrag mit Dienst geht vor).
func (m *Module) price(ctx context.Context, provider, model string) (in, out, cr, cw, cw1h float64, ok bool) {
	res, err := m.db.Query(ctx, `SELECT input_usd, output_usd, cache_read_usd, cache_write_usd, cache_write_1h_usd FROM agent__price
		WHERE is_active = ? AND model = ? AND (provider = ? OR provider IS NULL OR provider = '')
		ORDER BY CASE WHEN provider = ? THEN 0 ELSE 1 END LIMIT 1`, true, model, provider, provider)
	if err != nil || len(res.Rows) == 0 {
		return 0, 0, 0, 0, 0, false
	}
	r := res.Rows[0]
	return toFloat(r[0]), toFloat(r[1]), toFloat(r[2]), toFloat(r[3]), toFloat(r[4]), true
}

// charge: Token eines Planer-Aufrufs zählen und Kosten in Euro aufschlagen; write1h ist der
// Teil von cacheWrite, der eine Stunde gespeichert bleibt (eigener Preis).
func (m *Module) charge(ctx context.Context, r *run, provider, model string, in, out, cacheRead, cacheWrite, write1h int64) float64 {
	r.in += in + cacheRead + cacheWrite
	r.out += out
	pi, po, pr, pw, ph, ok := m.price(ctx, provider, model)
	if !ok {
		note := "kein Preis für " + model + " (Preise) – Kosten nicht gezählt"
		if !strings.Contains(strings.Join(r.notes, ";"), note) {
			r.notes = append(r.notes, note)
		}
		return 0
	}
	if pr == 0 {
		pr = pi
	}
	if pw == 0 {
		pw = pi
	}
	if ph == 0 {
		ph = 2 * pi
	}
	write1h = min(write1h, cacheWrite)
	usd := (float64(in)*pi + float64(out)*po + float64(cacheRead)*pr + float64(cacheWrite-write1h)*pw + float64(write1h)*ph) / 1e6
	eur := usd * m.cfg.USDEUR
	r.cost += eur
	return eur
}

func (m *Module) spentThisMonth(ctx context.Context) (float64, error) {
	first := time.Now().Format("2006-01") + "-01"
	res, err := m.db.Query(ctx, `SELECT COALESCE(SUM(cost_eur), 0) FROM agent__run WHERE started_at >= ?`, first)
	if err != nil {
		return 0, err
	}
	return toFloat(res.Rows[0][0]), nil
}

// overBudget: während des Laufs – Kosten dieses Laufs (noch nicht gespeichert) eingerechnet.
func (m *Module) overBudget(ctx context.Context, r *run) error {
	if m.cfg.BudgetMonth <= 0 {
		return nil
	}
	spent, err := m.spentThisMonth(ctx)
	if err != nil {
		return err
	}
	if spent+r.cost >= m.cfg.BudgetMonth {
		return fmt.Errorf("Budget des Monats erreicht (%.2f € von %.2f €) – Lauf angehalten", spent+r.cost, m.cfg.BudgetMonth)
	}
	return nil
}

// --- Hilfen ---------------------------------------------------------------------------

func flat(payload any) map[string]any {
	var p map[string]any
	_ = sdk.Decode(payload, &p)
	if d, ok := p["data"].(map[string]any); ok {
		for k, v := range p {
			if k != "data" {
				d[k] = v
			}
		}
		return d
	}
	if p == nil {
		p = map[string]any{}
	}
	return p
}

func now() string { return time.Now().UTC().Format(time.RFC3339) }

func randHex(n int) string {
	b := make([]byte, n)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

func firstOf(xs ...string) string {
	for _, x := range xs {
		if strings.TrimSpace(x) != "" {
			return x
		}
	}
	return ""
}

func nilIfEmpty(s string) any {
	if strings.TrimSpace(s) == "" {
		return nil
	}
	return s
}

// clip: höchstens n Zeichen (Runen), mit … am Ende.
func clip(s string, n int) string {
	rs := []rune(s)
	if n <= 0 || len(rs) <= n {
		return s
	}
	return string(rs[:n]) + " …"
}

func toInt(v any) int {
	switch x := v.(type) {
	case int:
		return x
	case int64:
		return int(x)
	case float64:
		return int(x)
	case string:
		n, _ := strconv.Atoi(strings.TrimSpace(x))
		return n
	case json.Number:
		n, _ := x.Int64()
		return int(n)
	}
	return 0
}

func toFloat(v any) float64 {
	switch x := v.(type) {
	case float64:
		return x
	case int64:
		return float64(x)
	case int:
		return float64(x)
	case string:
		f, _ := strconv.ParseFloat(strings.TrimSpace(x), 64)
		return f
	case json.Number:
		f, _ := x.Float64()
		return f
	}
	return 0
}
