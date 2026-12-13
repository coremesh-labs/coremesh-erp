package agent

// Gespräche (seit 0.2.0): AgentChat mit AgentMessage. Jede Nachricht der Person startet
// eine Runde (ein AgentRun wie bisher, als Protokoll); der Planer bekommt den bisherigen
// Verlauf mit – so viel, wie die Stufe der Einsatzstelle hinausgehen lässt. Während der
// Runde wird jeder Schritt eine kurze Zeile im Verlauf; jede Nachricht und jeder
// Zustandswechsel geht als UiEvent an offene Seiten (Abschnitt „Verlauf“ der Weboberfläche).

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"strconv"
	"strings"
	"time"

	"github.com/coremesh-labs/coremesh/pkg/sdk"
	"github.com/coremesh-labs/coremesh/pkg/sdk/crud"
	"github.com/coremesh-labs/coremesh/pkg/sdk/metamodel"
	"github.com/coremesh-labs/coremesh/pkg/sdk/module"
	"github.com/coremesh-labs/coremesh/pkg/sdk/uievents"
)

const (
	chatObject    = "AgentChat"
	messageObject = "AgentMessage"

	// Zustand eines Gesprächs
	chatReady = "BEREIT"
	chatBusy  = "ARBEITET"

	// Absender einer Nachricht
	roleUser  = "SIE"
	roleAgent = "AGENT"
	roleStep  = "SCHRITT"
	roleError = "FEHLER"

	startAction = "start" // „Neues Gespräch …“, an Datensätzen „Agent fragen …“

	defaultHistory = 12
)

var (
	chatStates = []metamodel.Option{{Value: chatReady, Label: "bereit"}, {Value: chatBusy, Label: "arbeitet …"}, {Value: chatWaiting, Label: "wartet auf Sie"}}
	roles      = []metamodel.Option{{Value: roleUser, Label: "Sie"}, {Value: roleAgent, Label: "Agent"},
		{Value: roleStep, Label: "Schritt"}, {Value: roleError, Label: "Fehler"}, {Value: roleProposal, Label: "Vorschlag"}}
)

func (m *Module) chatEntity() *crud.Entity {
	return &crud.Entity{
		Object: chatObject, Title: "Gespräche", Icon: "icon-message-circle", Table: "agent__chat", Section: "Agent",
		Keys: []string{"id"}, Order: "updated_at DESC", NoCreate: true, TitleField: "title",
		Decorate: decorateChat, FormState: m.chatForm,
		Filters: []string{"status", "profile", "keep"}, Search: []string{"title"},
		ListScope: m.ownRuns, CheckRecord: m.ownRecord,
		Fields: []crud.Field{
			{Key: "id", Label: "Nummer", Type: tNum, ReadOnly: true},
			{Key: "title", Label: "Gespräch", Type: tText, Listable: true, ReadOnly: true, Wide: true, Wrap: true},
			{Key: "status", Label: "Zustand", Type: tSel, Listable: true, ReadOnly: true, Options: chatStates},
			{Key: "profile", Label: "Einsatzstelle", Type: tText, Listable: true, ReadOnly: true, Ref: refProfile},
			{Key: "messages", Label: "Nachrichten", Type: tNum, ReadOnly: true},
			{Key: "cost_eur", Label: "Kosten (€)", Short: "€", Type: tNum, Listable: true, ReadOnly: true},
			{Key: "keep", Label: "Aufbewahren", Type: tBool,
				Help: "Ja: Das Gespräch wird nicht von selbst gelöscht. Sonst löscht es das System, wenn es länger ruht als an der Einsatzstelle eingestellt (Vorgabe 90 Tage)."},
			{Key: "about_label", Label: "Datensatz", Type: tText, ReadOnly: true,
				Help: "Das Gespräch wurde mit „Agent fragen …“ an diesem Datensatz begonnen. Der Agent bekommt in jeder Runde seinen heutigen Stand."},
			{Key: "guided", Label: "Führt den Ablauf", Type: tBool, ReadOnly: true,
				Help: "Ja: Der Agent führt das Dokument durch seinen Workflow („Vom Agenten vorbereiten“). Er hält an, wo Sie entscheiden, und macht danach von selbst weiter."},
			{Key: "current_run", Label: "Laufende Runde", Type: tNum, ReadOnly: true},
			{Key: "user_id", Label: "Person", Type: tText, ReadOnly: true},
			{Key: "created_at", Label: "Begonnen", Type: tText, ReadOnly: true},
			{Key: "updated_at", Label: "Zuletzt", Type: tText, Listable: true, ReadOnly: true},
			{Key: "say_text", Label: "Ihre Nachricht", Type: tArea, ActionOnly: true, Wide: true,
				Help: "In eigenen Worten, z. B. „Was hat SISKA zur Akonto-Periode geschrieben?“. Im laufenden Gespräch genügt eine Nachfrage wie „Und bis wann?“."},
			{Key: "say_profile", Label: "Einsatzstelle", Type: tText, ActionOnly: true, Ref: refProfile,
				Help: "Leer = Vorgabe (Einstellung default_profile). Gilt für das ganze Gespräch."},
		},
		Sections: []metamodel.SectionDefinition{
			{Key: "verlauf", Title: "Verlauf", Thread: &metamodel.Thread{Object: messageObject, ForeignKey: "chat", Seq: "nr", Role: "role",
				Mine: []string{roleUser}, Minor: []string{roleStep}, Body: "text", Detail: "detail", Refs: "refs",
				Input: "say", Stop: "stop", Status: "status", Busy: []string{chatBusy}, Actions: []string{decideAction}, Choices: "choices"}},
			{Key: "dokument", Title: "Dokument", Viewer: true}, // nur bei geführten Abläufen (decorateChat)
			{Key: "gespraech", Title: "Gespräch", Collapsed: true, Fields: []string{"keep", "about_label", "guided", "profile", "messages", "cost_eur", "current_run", "user_id", "created_at", "updated_at"}},
		},
		Routes: map[string]module.HandlerFunc{"guide": m.guideAction, metamodel.ContentAction: m.chatContent},
		Actions: []crud.Action{
			{ActionConfig: metamodel.ActionConfig{Name: startAction, Kind: metamodel.KindCustom, Label: "Neues Gespräch …", Fields: []string{"say_text", "say_profile"}, FormState: true},
				Handle: m.chatStartAction},
			{ActionConfig: metamodel.ActionConfig{Name: "say", Kind: metamodel.KindCustom, Label: "Antworten …", Record: true, Fields: []string{"say_text"}},
				Handle: m.chatSayAction},
			{ActionConfig: metamodel.ActionConfig{Name: "stop", Kind: metamodel.KindCustom, Label: "Anhalten", Record: true},
				Handle: m.chatStopAction},
			{ActionConfig: metamodel.ActionConfig{Name: removeAction, Kind: metamodel.KindCustom, Label: "Löschen …", Icon: "icon-trash", Record: true, Bulk: true,
				Confirm: "Gespräch mit allen Nachrichten löschen? Das lässt sich nicht rückgängig machen. Kosten und ausgeführte Änderungen bleiben nachvollziehbar."},
				Handle: m.chatRemoveAction},
		},
	}
}

func (m *Module) messageEntity() *crud.Entity {
	return &crud.Entity{
		Object: messageObject, Title: "Nachrichten der Gespräche", Icon: "icon-list", Table: "agent__message", Section: "Agent",
		Keys: []string{"chat", "nr"}, Order: "chat DESC, nr", NoCreate: true, Filters: []string{"chat", "role", "after"},
		FilterExpr: map[string]func(v any) (string, []any){"after": func(v any) (string, []any) { return "nr > ?", []any{toInt(v)} }},
		ListScope:  m.ownMessages, CheckRecord: m.ownChild("chat", "agent__chat"),
		Fields: []crud.Field{
			{Key: "chat", Label: "Gespräch", Type: tNum, Listable: true, ReadOnly: true},
			{Key: "nr", Label: "Nr.", Type: tNum, Listable: true, ReadOnly: true},
			{Key: "role", Label: "Absender", Type: tSel, Listable: true, ReadOnly: true, Options: roles},
			{Key: "text", Label: "Text", Type: tMD, Listable: true, ReadOnly: true, Wide: true, Wrap: true},
			{Key: "detail", Label: "Einzelheiten", Type: tArea, ReadOnly: true, Wide: true},
			{Key: "refs", Label: "Verweise", Type: tArea, ReadOnly: true},
			{Key: "choices", Label: "Antworten zur Auswahl", Type: tArea, ReadOnly: true},
			{Key: "run", Label: "Runde (Lauf)", Type: tNum, ReadOnly: true},
			{Key: "proposal_state", Label: "Vorschlag", Type: tSel, Listable: true, ReadOnly: true, Options: propStates},
			{Key: "proposal", Label: "Vorschlag (Daten)", Type: tArea, ReadOnly: true},
			{Key: "created_at", Label: "Zeit", Type: tText, ReadOnly: true},
			{Key: "after", Label: "Nach Nr.", Type: tNum, FilterOnly: true, ReadOnly: true},
		},
		Decorate:  decorateMessage,
		FormState: m.proposalForm,
		Actions: []crud.Action{
			{ActionConfig: metamodel.ActionConfig{Name: decideAction, Kind: metamodel.KindCustom, Label: "Vorschlag prüfen …", Record: true, FormState: true},
				Handle: m.decideHandler},
		},
	}
}

func (m *Module) ownMessages(ctx context.Context) (string, []any, bool, error) {
	w, a, none, err := m.ownRuns(ctx)
	if w == "" || err != nil {
		return w, a, none, err
	}
	return "chat IN (SELECT id FROM agent__chat WHERE " + w + ")", a, none, nil
}

// chatStartAction: „Neues Gespräch …“ – legt das Gespräch an und startet die erste Runde.
func (m *Module) chatStartAction(ctx context.Context, req sdk.Request) (sdk.Response, error) {
	d := flat(req.Payload)
	text := strings.TrimSpace(firstOf(crud.Str(d["say_text"]), crud.Str(d["text"])))
	if text == "" {
		return sdk.Response{}, fmt.Errorf("%w: Nachricht fehlt", sdk.ErrInvalidArgument)
	}
	p, err := m.loadProfile(ctx, firstOf(crud.Str(d["say_profile"]), crud.Str(d["profile"]), m.cfg.Profile))
	if err != nil {
		return sdk.Response{}, err
	}
	if err := m.checkBudget(ctx, p); err != nil {
		return sdk.Response{}, err
	}
	var ab about
	if rid := crud.Str(d["id"]); strings.TrimSpace(rid) != "" { // „Agent fragen …“ am Datensatz
		if ab, err = m.loadAbout(ctx, rid); err != nil {
			return sdk.Response{}, err
		}
	}
	id, err := m.insertChat(ctx, text, p, ab, false)
	if err != nil {
		return sdk.Response{}, err
	}
	if err := m.chatRound(ctx, id, p, round{Text: text, About: ab, First: true}); err != nil {
		return sdk.Response{}, err
	}
	sid := strconv.FormatInt(id, 10)
	return sdk.Response{Payload: map[string]any{"id": id, "message": "Gespräch " + sid + " begonnen",
		"open": map[string]any{"object": chatObject, "id": sid}}}, nil
}

// insertChat: neues Gespräch der Person; guided = es führt einen Datensatz durch seinen Ablauf.
func (m *Module) insertChat(ctx context.Context, title string, p *profile, ab about, guided bool) (int64, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	res, err := m.db.Query(ctx, `SELECT COALESCE(MAX(id), 0) FROM agent__chat`)
	if err != nil {
		return 0, err
	}
	id := int64(toInt(res.Rows[0][0])) + 1
	if id <= m.lastChat {
		id = m.lastChat + 1
	}
	m.lastChat = id
	t := now()
	_, err = m.db.Exec(ctx, `INSERT INTO agent__chat (id, title, profile, user_id, status, messages, cost_eur, created_at, updated_at,
		about_object, about_id, about_label, guided) VALUES (?, ?, ?, ?, ?, 0, 0, ?, ?, ?, ?, ?, ?)`, id, clip(strings.Join(strings.Fields(title), " "), 80), p.Code,
		nilIfEmpty(sdk.CallFromContext(ctx).UserID), chatReady, t, t, nilIfEmpty(ab.Object), nilIfEmpty(ab.ID), nilIfEmpty(ab.Label), guided)
	return id, err
}

// chatSayAction: „Antworten …“ – neue Nachricht der Person, neue Runde.
func (m *Module) chatSayAction(ctx context.Context, req sdk.Request) (sdk.Response, error) {
	d := flat(req.Payload)
	id, err := strconv.ParseInt(strings.TrimSpace(crud.Str(d["id"])), 10, 64)
	if err != nil {
		return sdk.Response{}, fmt.Errorf("%w: Gespräch %q", sdk.ErrInvalidArgument, d["id"])
	}
	text := strings.TrimSpace(firstOf(crud.Str(d["say_text"]), crud.Str(d["text"])))
	if text == "" {
		return sdk.Response{}, fmt.Errorf("%w: Nachricht fehlt", sdk.ErrInvalidArgument)
	}
	c, err := m.ownChat(ctx, id)
	if err != nil {
		return sdk.Response{}, err
	}
	if c.status == chatBusy {
		return sdk.Response{}, fmt.Errorf("%w: Der Agent arbeitet noch – warten oder „Anhalten“", sdk.ErrFailedPrecondition)
	}
	p, err := m.loadProfile(ctx, c.profile)
	if err != nil {
		return sdk.Response{}, err
	}
	if err := m.checkBudget(ctx, p); err != nil {
		return sdk.Response{}, err
	}
	if err := m.chatRound(ctx, id, p, round{Text: text, About: c.about, Guide: c.guided, Say: true}); err != nil {
		return sdk.Response{}, err
	}
	return sdk.Response{Payload: map[string]any{"message": "gesendet"}}, nil
}

// chatStopAction: „Anhalten“ – bricht die laufende Runde ab.
func (m *Module) chatStopAction(ctx context.Context, req sdk.Request) (sdk.Response, error) {
	d := flat(req.Payload)
	id, err := strconv.ParseInt(strings.TrimSpace(crud.Str(d["id"])), 10, 64)
	if err != nil {
		return sdk.Response{}, fmt.Errorf("%w: Gespräch %q", sdk.ErrInvalidArgument, d["id"])
	}
	c, err := m.ownChat(ctx, id)
	if err != nil {
		return sdk.Response{}, err
	}
	if c.status != chatBusy || c.run == 0 {
		return sdk.Response{Payload: map[string]any{"message": "Der Agent arbeitet gerade nicht"}}, nil
	}
	m.mu.Lock()
	cancel := m.cancels[c.run]
	m.mu.Unlock()
	if cancel != nil {
		cancel() // execute schreibt Lauf, Nachricht und Zustand
		return sdk.Response{Payload: map[string]any{"message": "angehalten"}}, nil
	}
	// keine laufende Runde mehr (z. B. nach einem Neustart): Zustand richtigstellen
	_, err = m.db.Exec(ctx, `UPDATE agent__chat SET status = ?, current_run = NULL WHERE id = ?`, chatReady, id)
	m.pushStatus(ctx, id, c.user, false, "bereit")
	return sdk.Response{Payload: map[string]any{"message": "angehalten"}}, err
}

type chatRow struct {
	status, profile, user string
	run                   int64
	about                 about
	guided                bool
}

// ownChat: Gespräch der Person (wer Einsatzstellen pflegen darf: jedes).
func (m *Module) ownChat(ctx context.Context, id int64) (*chatRow, error) {
	w, a, _, _ := m.ownRuns(ctx)
	q := `SELECT status, profile, user_id, current_run, about_object, about_id, about_label, guided FROM agent__chat WHERE id = ?`
	if w != "" {
		q += " AND " + w
	}
	res, err := m.db.Query(ctx, q, append([]any{id}, a...)...)
	if err != nil {
		return nil, err
	}
	if len(res.Rows) == 0 {
		return nil, fmt.Errorf("%w: Gespräch %d", sdk.ErrNotFound, id)
	}
	r := res.Rows[0]
	return &chatRow{status: crud.Str(r[0]), profile: crud.Str(r[1]), user: crud.Str(r[2]), run: int64(toInt(r[3])),
		about: about{Object: crud.Str(r[4]), ID: crud.Str(r[5]), Label: crud.Str(r[6])}, guided: crud.AsBool(r[7])}, nil
}

func (m *Module) checkBudget(ctx context.Context, p *profile) error {
	if p.Level == levelLocal || m.cfg.BudgetMonth <= 0 {
		return nil
	}
	spent, err := m.spentThisMonth(ctx)
	if err != nil {
		return err
	}
	if spent >= m.cfg.BudgetMonth {
		return fmt.Errorf("%w: Budget des Monats erreicht (%.2f € von %.2f €) – Einsatzstelle „Nur im Haus“ wählen oder Budget erhöhen (Einstellung budget_month_eur)",
			sdk.ErrInvalidArgument, spent, m.cfg.BudgetMonth)
	}
	return nil
}

// round: was eine Runde auslöst.
type round struct {
	Text  string // Nachricht der Person; leer = der geführte Ablauf geht nach einer Entscheidung weiter
	About about
	First bool // erste Runde des Gesprächs
	Guide bool // führt den Datensatz durch seinen Ablauf (guide.go)
	Say   bool // die Person hat selbst geschrieben
}

// chatRound: Nachricht der Person speichern, Verlauf für den Planer aufbereiten, Runde starten.
func (m *Module) chatRound(ctx context.Context, chat int64, p *profile, in round) error {
	history, prior, err := m.chatHistory(ctx, chat, p)
	if err != nil {
		return err
	}
	user := sdk.CallFromContext(ctx).UserID
	// erst belegen (schützt vor doppeltem Absenden), dann Nachricht und Runde
	res, err := m.db.Exec(ctx, `UPDATE agent__chat SET status = ?, current_run = NULL, updated_at = ? WHERE id = ? AND status <> ?`,
		chatBusy, now(), chat, chatBusy)
	if err != nil {
		return err
	}
	if res.RowsAffected == 0 {
		return fmt.Errorf("%w: Der Agent arbeitet noch – warten oder „Anhalten“", sdk.ErrFailedPrecondition)
	}
	m.pushStatus(ctx, chat, user, true, "arbeitet …")
	release := func(why string) {
		wctx := context.WithoutCancel(ctx)
		m.addMessage(wctx, chat, user, roleError, why, "", nil, 0)
		m.db.Exec(wctx, `UPDATE agent__chat SET status = ?, current_run = NULL WHERE id = ?`, chatReady, chat)
		m.pushStatus(wctx, chat, user, false, "bereit")
	}
	var refs []msgRef
	if in.First {
		refs = in.About.ref() // womit das Gespräch begann
	}
	if in.Text != "" {
		if _, err := m.addMessage(ctx, chat, user, roleUser, in.Text, "", refs, 0); err != nil {
			release("Nachricht nicht gespeichert: " + err.Error())
			return err
		}
	}
	r := &run{P: p, Question: firstOf(in.Text, "Weiter nach Ihrer Entscheidung: "+in.About.Label), Kind: p.Kind, start: time.Now(), Chat: chat, User: user,
		History: history, prior: prior, About: in.About, Guide: in.Guide, Say: in.Say}
	if err := m.startRun(ctx, r); err != nil {
		release("Runde nicht gestartet: " + err.Error())
		return err
	}
	return nil
}

// chatHistory: bisheriger Verlauf (Nachrichten der Person und Antworten, ohne Schritte) –
// höchstens history_messages; bei AUSZUEGE die Antworten gekürzt auf excerpt_chars, denn sie
// stammen aus den Unterlagen. Dazu die Fundstellen der Antworten (Titel und Nummer), die
// Antworten zur Auswahl einer Rückfrage und Vorschläge mit ihrem Ausgang (seit 0.5.0).
func (m *Module) chatHistory(ctx context.Context, chat int64, p *profile) (string, []source, error) {
	n := p.History
	if n <= 0 {
		n = defaultHistory
	}
	res, err := m.db.Query(ctx, `SELECT role, text, refs, choices, proposal, proposal_state FROM agent__message WHERE chat = ? AND role IN (?, ?, ?) ORDER BY nr DESC LIMIT ?`,
		chat, roleUser, roleAgent, roleProposal, n)
	if err != nil {
		return "", nil, err
	}
	var lines []string
	var prior []source
	for i := len(res.Rows) - 1; i >= 0; i-- {
		row := res.Rows[i]
		text := strings.TrimSpace(crud.Str(row[1]))
		if crud.Str(row[0]) == roleUser {
			lines = append(lines, "Person: "+text)
			continue
		}
		if crud.Str(row[0]) == roleProposal {
			var pr proposal
			if json.Unmarshal([]byte(crud.Str(row[4])), &pr) != nil {
				continue
			}
			text = pr.historyText(crud.Str(row[5]))
			if p.Level != levelFull {
				text = clip(text, p.Excerpt)
			}
			lines = append(lines, "Agent, "+text)
			if pr.Object != "" && pr.ID != "" {
				prior = append(prior, source{Object: pr.Object, ID: pr.ID, Title: pr.Label, Checked: true})
			}
			continue
		}
		if p.Level != levelFull {
			text = clip(text, p.Excerpt)
		}
		var choices []string
		if json.Unmarshal([]byte(crud.Str(row[3])), &choices) == nil && len(choices) > 0 {
			text += "\n  Zur Auswahl: " + strings.Join(choices, " | ")
		}
		var refs []msgRef
		_ = json.Unmarshal([]byte(crud.Str(row[2])), &refs)
		var fs []string
		for _, x := range refs {
			fs = append(fs, x.Object+"/"+x.ID+" "+clip(x.Label, 80))
			prior = append(prior, source{Object: x.Object, ID: x.ID, Title: x.Label, Checked: true})
		}
		line := "Agent: " + text
		if len(fs) > 0 {
			line += "\n  Fundstellen: " + strings.Join(fs, "; ")
		}
		lines = append(lines, line)
	}
	return strings.Join(lines, "\n"), prior, nil
}

type msgRef struct {
	Object string `json:"object"`
	ID     string `json:"id"`
	Label  string `json:"label"`
	N      int    `json:"n,omitempty"` // Nummer im Text ([n] wird zum Link)
}

// addMessage: nächste Nummer im Gespräch, Nachricht speichern, UiEvent message.
func (m *Module) addMessage(ctx context.Context, chat int64, user, role, text, detail string, refs []msgRef, runID int64) (int64, error) {
	return m.insertMessage(ctx, chat, user, message{Role: role, Text: text, Detail: detail, Refs: refs, Run: runID})
}

// message: eine neue Nachricht; Proposal/State nur bei Vorschlägen, Choices nur bei Rückfragen.
type message struct {
	Role, Text, Detail string
	Refs               []msgRef
	Choices            []string
	Run                int64
	Proposal, State    string
}

// insertMessage: Nachricht speichern und offenen Seiten melden.
func (m *Module) insertMessage(ctx context.Context, chat int64, user string, msg message) (int64, error) {
	var refsJSON, choicesJSON string
	if len(msg.Refs) > 0 {
		b, _ := json.Marshal(msg.Refs)
		refsJSON = string(b)
	}
	if len(msg.Choices) > 0 {
		b, _ := json.Marshal(msg.Choices)
		choicesJSON = string(b)
	}
	m.mu.Lock()
	res, err := m.db.Query(ctx, `SELECT COALESCE(MAX(nr), 0) FROM agent__message WHERE chat = ?`, chat)
	if err != nil {
		m.mu.Unlock()
		return 0, err
	}
	nr := int64(toInt(res.Rows[0][0])) + 1
	_, err = m.db.Exec(ctx, `INSERT INTO agent__message (chat, nr, role, text, detail, refs, choices, run, proposal, proposal_state, created_at) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		chat, nr, msg.Role, clip(msg.Text, 20000), nilIfEmpty(clip(msg.Detail, 8000)), nilIfEmpty(refsJSON), nilIfEmpty(choicesJSON), nilIfZero(msg.Run),
		nilIfEmpty(msg.Proposal), nilIfEmpty(msg.State), now())
	if err == nil && msg.Role != roleStep {
		_, err = m.db.Exec(ctx, `UPDATE agent__chat SET messages = messages + 1, updated_at = ? WHERE id = ?`, now(), chat)
	}
	m.mu.Unlock()
	if err != nil {
		return 0, err
	}
	m.push(ctx, uievents.Event{Object: chatObject, ID: strconv.FormatInt(chat, 10), Kind: uievents.Message, Seq: nr,
		Users: nonEmpty(user), Data: map[string]any{"seq": nr}})
	return nr, nil
}

// pushStatus: Zustand an offene Seiten (busy = arbeitet).
func (m *Module) pushStatus(ctx context.Context, chat int64, user string, busy bool, text string) {
	m.push(ctx, uievents.Event{Object: chatObject, ID: strconv.FormatInt(chat, 10), Kind: uievents.Status, Seq: time.Now().UnixMilli(),
		Users: nonEmpty(user), Data: map[string]any{"busy": busy, "text": text}})
}

func (m *Module) push(ctx context.Context, ev uievents.Event) {
	if err := uievents.Push(context.WithoutCancel(ctx), m.services, ev); err != nil {
		m.log.DebugContext(ctx, "UiEvent nicht gemeldet", "err", err)
	}
}

// chatStep: ein Schritt der Runde als kurze Zeile im Verlauf (Einzelheiten aufklappbar).
func (m *Module) chatStep(ctx context.Context, r *run, s step) {
	if r.Chat == 0 {
		return
	}
	line, detail := stepLine(s)
	if line == "" {
		return
	}
	m.addMessage(context.WithoutCancel(ctx), r.Chat, r.User, roleStep, line, detail, nil, r.ID)
	m.pushStatus(ctx, r.Chat, r.User, true, line)
}

// stepLine: was der Schritt für die Person bedeutet.
func stepLine(s step) (string, string) {
	switch s.Kind {
	case "PLAN":
		goals := strings.Split(strings.TrimSpace(s.Input), "\n")
		switch {
		case len(goals) == 1 && goals[0] != "":
			return "plant: " + clip(goals[0], 200), s.Title
		case len(goals) > 1:
			return fmt.Sprintf("plant %d Schritte: %s …", len(goals), clip(goals[0], 160)), s.Title + "\n\n" + s.Input
		}
		return "plant: " + s.Title, ""
	case "SUCHEN", "LISTE", "ANZEIGEN", "LESEN":
		// Titel der Werkzeugschritte: „<aktion> <Object> <id> <text>“ – Aktion vorne weg
		t := strings.Join(strings.Fields(s.Title), " ")
		if f := strings.Fields(t); len(f) > 0 && strings.EqualFold(f[0], s.Kind) {
			t = strings.TrimSpace(strings.TrimPrefix(t, f[0]))
		}
		if s.Kind == "SUCHEN" {
			return "sucht „" + clip(t, 120) + "“", s.Output
		}
		verb := map[string]string{"LISTE": "sieht nach", "ANZEIGEN": "liest", "LESEN": "liest"}[s.Kind]
		if s.Domain != "" {
			return verb + " (" + s.Domain + "): " + clip(t, 160), s.Output
		}
		return verb + ": " + clip(t, 160), s.Output
	case "FERTIG":
		return "Schritt erledigt – " + clip(s.Title, 200), ""
	case closeAsk:
		return "gibt Zwischenergebnisse an den Planer", "Ging hinaus:\n" + s.SentOut
	case "GESPRAECH":
		return "gibt den bisherigen Verlauf an den Planer", "Ging hinaus:\n" + s.SentOut
	case closeResult:
		return "stellt die Antwort zusammen", ""
	case "FEHLER":
		return "Fehler: " + clip(firstOf(s.Output, s.Title), 300), ""
	case "DATENSATZ":
		return "beginnt mit: " + clip(s.Title, 200), "Ging hinaus:\n" + s.SentOut
	case kindFlow:
		return clip(s.Title, 400), s.Output
	case kindPropose:
		return "prüft den Vorschlag: " + clip(s.Title, 200), s.Output
	}
	return "", ""
}

// finishChat: Ende der Runde – Antwort bzw. Meldung als Nachricht, Zustand bereit.
func (m *Module) finishChat(ctx context.Context, r *run, status, msg, answer string) {
	if r.Chat == 0 {
		return
	}
	var refs []msgRef
	for i, s := range r.sources {
		if s.Checked && objectRe.MatchString(s.Object) {
			refs = append(refs, msgRef{Object: s.Object, ID: s.ID, Label: firstOf(shortRef(s), s.ID), N: i + 1})
		}
	}
	text, role := answer, roleAgent
	var details []string
	if msg != "" {
		details = append(details, msg)
	}
	details = append(details, fmt.Sprintf("Runde %d: %.1f s, %.4f €, Etappen %d", r.ID, time.Since(r.start).Seconds(), r.cost, r.stage))
	switch {
	case status == stCanceled:
		text, role = firstOf(answer, "Angehalten."), roleError
	case status == stError:
		text, role = "Das hat nicht geklappt: "+firstOf(msg, "unbekannter Fehler"), roleError
	case strings.TrimSpace(text) == "":
		text = "Keine Antwort gefunden."
	}
	if role == roleAgent && len(r.sources) > 0 {
		// Liste der Fundstellen wie im Lauf ([n] im Text)
		var b strings.Builder
		for i, s := range r.sources {
			fmt.Fprintf(&b, "\n[%d] %s", i+1, firstOf(s.Title, s.Object+" "+s.ID))
			if !s.Checked {
				b.WriteString(" (nicht nachgewiesen)")
			}
		}
		details = append([]string{"Fundstellen:" + b.String()}, details...)
	}
	wctx := context.WithoutCancel(ctx)
	answerMsg := message{Role: role, Text: text, Detail: strings.Join(details, "\n\n"), Refs: refs, Run: r.ID}
	if role == roleAgent {
		answerMsg.Choices = r.choices
	}
	if role == roleAgent && r.Guide && len(r.proposals) > 0 && strings.TrimSpace(answer) == "" {
		// geführter Ablauf: der Vorschlag selbst ist die Nachricht
	} else if _, err := m.insertMessage(wctx, r.Chat, r.User, answerMsg); err != nil {
		m.log.WarnContext(wctx, "Antwort nicht in das Gespräch geschrieben", "chat", r.Chat, "err", err)
	}
	if role == roleAgent {
		m.addProposals(wctx, r)
	}
	idle, idleText := chatReady, "bereit"
	if r.Guide && (r.pending || m.openDecision(wctx, r.Chat)) {
		idle, idleText = chatWaiting, "wartet auf Sie"
	}
	if _, err := m.db.Exec(wctx, `UPDATE agent__chat SET status = ?, current_run = NULL, cost_eur = ROUND(COALESCE(cost_eur, 0) + ?, 4), updated_at = ?
		WHERE id = ? AND (current_run = ? OR current_run IS NULL)`, idle, math.Round(r.cost*10000)/10000, now(), r.Chat, r.ID); err != nil {
		m.log.WarnContext(wctx, "Gespräch nicht freigegeben", "chat", r.Chat, "err", err)
	}
	m.pushStatus(wctx, r.Chat, r.User, false, idleText)
}

// openDecision: wartet im Gespräch ein offener Vorschlag?
func (m *Module) openDecision(ctx context.Context, chat int64) bool {
	res, err := m.db.Query(ctx, `SELECT COUNT(*) FROM agent__message WHERE chat = ? AND role = ? AND proposal_state = ?`, chat, roleProposal, propOpen)
	return err == nil && len(res.Rows) > 0 && toInt(res.Rows[0][0]) > 0
}

// shortRef: Bezeichnung einer Fundstelle für den Verweis – die Nummer (letzter Teil des
// Schlüssels, z. B. AF-2026-0004); sagt sie nichts aus (Prüfsumme, Datum, laufende Nummer),
// der Titel.
func shortRef(s source) string {
	id := s.ID
	if i := strings.LastIndex(id, "|"); i >= 0 {
		id = id[i+1:]
	}
	if (s.Object == ftssObject || hashRe.MatchString(id) || !letterRe.MatchString(id)) && s.Title != "" {
		return clip(s.Title, 60)
	}
	return id
}

func nonEmpty(s string) []string {
	if s == "" {
		return nil
	}
	return []string{s}
}

func nilIfZero(n int64) any {
	if n == 0 {
		return nil
	}
	return n
}
