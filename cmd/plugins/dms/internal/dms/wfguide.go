package dms

import (
	"context"
	"errors"
	"strings"

	"github.com/coremesh-labs/coremesh/pkg/sdk"
	"github.com/coremesh-labs/coremesh/pkg/sdk/crud"
	"github.com/coremesh-labs/coremesh/pkg/sdk/metamodel"
)

// Geführter Ablauf (seit 0.48.0): Ein anderes Modul – der Agent – treibt den Workflow im
// Namen der Person voran und hält dort an, wo sie entscheiden muss.
//
//	DmsDocument.guide {id, search}   Stand: wartender Schritt mit Feldern, Werten, Knöpfen;
//	                                 decision = diesen Schritt beantwortet nur die Person
//	DmsDocument.continue             wie im Formular, dazu
//	    step       der Schritt, der beantwortet wird (inzwischen ein anderer: Fehler)
//	    by_agent   Antwort des Agenten: nur Schritte ohne decision; Aktionen mit „Ändert
//	               Daten“ laufen in diesem Lauf nicht
//	    note       Begründung, steht im Ablauf
//	    confirmed  die Person hat die Werte schon geprüft: Maske ohne eigene Vorschau
//	DmsDocument.back {id, step, by_agent}  zurück zu einer beantworteten Frage (back im Stand)
//
// Entscheidung der Person ist ein Schritt immer dann, wenn er etwas anlegt (Maske), eine
// Ja/Nein-Frage ist oder seine Antwort ohne weitere Frage eine Aktion auslöst, die Daten
// ändert (Ablegen, Verwerfen, Buchen …) – abgelesen am Workflow, dazu der Haken
// agent_confirm am Schritt.

// guideOptions: höchstens so viele Auswahlwerte auf einmal; darüber hilft die Suche.
const guideOptions = 200

type agentKey struct{}

func byAgent(ctx context.Context) bool { v, _ := ctx.Value(agentKey{}).(bool); return v }

// decisionReason: warum der Schritt der Person gehört ("" = der Agent darf antworten).
func (m *Module) decisionReason(ctx context.Context, s *stepDef) string {
	switch {
	case s.AgentConfirm:
		return "am Schritt so eingestellt"
	case s.Kind == kForm:
		return "legt einen neuen Eintrag an"
	case s.Kind == kInput && s.InputType == inYesNo:
		return "Ja/Nein-Frage an die Person"
	}
	seen := map[string]bool{}
	var follow func(step string) string
	follow = func(step string) string {
		if step == "" || seen[step] {
			return ""
		}
		seen[step] = true
		n, err := m.loadStep(ctx, s.Workflow, step)
		if err != nil || userKinds[n.Kind] {
			return ""
		}
		if n.Kind == kAction && n.ChangesData {
			return "danach folgt ohne weitere Frage: " + n.Name
		}
		for _, o := range n.Options {
			if why := follow(o.Next); why != "" {
				return why
			}
		}
		return ""
	}
	for _, o := range s.Options {
		if why := follow(o.Next); why != "" {
			return why
		}
	}
	return ""
}

type guideField struct {
	metamodel.FieldDefinition
	Value string `json:"value"`
}

type guideAnswer struct {
	Step  string `json:"step"`
	Name  string `json:"name"`
	Value string `json:"value"`
	Label string `json:"label"`
	Info  string `json:"info,omitempty"`
}

func (m *Module) guideAction(ctx context.Context, req sdk.Request) (sdk.Response, error) {
	var in struct {
		ID     string `json:"id"`
		Search string `json:"search"`
	}
	if err := sdk.Decode(req.Payload, &in); err != nil {
		return sdk.Response{}, err
	}
	d, err := m.readableDoc(ctx, in.ID)
	if err != nil {
		return sdk.Response{}, err
	}
	out, err := m.guideState(ctx, d.ID, in.Search)
	return sdk.Response{Payload: out}, err
}

// guideState: der Stand des Workflows für den, der ihn führt.
func (m *Module) guideState(ctx context.Context, id, search string) (map[string]any, error) {
	// Die Maske kann die KI fragen und damit den Stand ändern: danach neu lesen.
	st, err := m.documentFormState(ctx, metamodel.FormStateRequest{Mode: "action", Action: "continue", ID: id, Values: map[string]string{"wf_search": search}})
	if err != nil {
		return nil, err
	}
	d, err := m.loadDoc(ctx, id)
	if err != nil {
		return nil, err
	}
	facts := []map[string]string{{"label": "Datei", "value": d.FileName}}
	if d.Inbox != "" {
		facts = append(facts, map[string]string{"label": "Eingangsverzeichnis", "value": firstOf(m.text(ctx,
			`SELECT name FROM dms__inbox WHERE company_code = ? AND code = ?`, d.CC, d.Inbox), d.Inbox)})
	}
	for _, r := range m.overview(ctx, d.ID) { // was die Programmschritte gefunden haben
		if r["status"] != stepOpen && (r["step"] < d.WfStep || d.WfStep == "") && r["info"] != "" && m.recognizes(ctx, d, r["step"]) {
			facts = append(facts, map[string]string{"label": r["name"], "value": r["info"]})
		}
	}
	out := map[string]any{"id": d.ID, "title": firstOf(d.Title, d.Name, d.FileName), "status": d.Status, "status_label": optionLabel(statusOptions, d.Status),
		"wf_status": d.WfStatus, "waiting": d.WfStatus == wfWaiting, "facts": facts, "answers": m.guideAnswers(ctx, d), "back": m.guideBack(ctx, d), "name": d.Name}
	if d.WfStatus != wfWaiting {
		if i := strings.LastIndex(strings.TrimSpace(d.WfLog), "\n"); d.WfStatus == wfFailed {
			out["message"] = strings.TrimSpace(d.WfLog[i+1:])
		}
		return out, nil
	}
	s, err := m.loadStep(ctx, d.WfCode, d.WfStep)
	if err != nil {
		return nil, err
	}
	if s.Kind == kForm && s.Confirm {
		// Die Person hat die Werte im Vorschlag vor sich (confirmed): keine zweite Vorschau.
		c := *s
		c.Confirm = false
		for i, b := range st.Buttons {
			if b.Value == oCreated {
				st.Buttons[i].Label = defaultButtonLabel(&c, oCreated)
			}
		}
		st.Message = strings.ReplaceAll(st.Message, "„Vorschau“ zeigt, was angelegt wird.", "„Anlegen“ legt es an.")
	}
	why := m.decisionReason(ctx, s)
	out["step"], out["step_name"], out["kind"], out["message"] = s.Step, s.Name, s.Kind, st.Message
	out["decision"], out["decision_reason"] = why != "", why
	out["buttons"], out["links"] = st.Buttons, st.Links
	fields, total := m.guideFields(ctx, d, s, st, search)
	out["fields"] = fields
	if total > guideOptions {
		out["options_total"] = total
	}
	out["can_search"] = s.Kind == kSelect && s.SourceKind != srcList
	return out, nil
}

// recognizes: Programmschritt, dessen Hinweis beim Beantworten hilft (Erkennen, Duplikat).
func (m *Module) recognizes(ctx context.Context, d *docRow, step string) bool {
	k := m.text(ctx, `SELECT kind FROM dms__step WHERE workflow = ? AND step = ?`, d.WfCode, step)
	return k == kRecognize || k == kDuplicate
}

// guideFields: Eingaben des wartenden Schritts mit Auswahlwerten und Vorbelegung; total ist
// die Zahl der Auswahlwerte vor dem Kürzen.
func (m *Module) guideFields(ctx context.Context, d *docRow, s *stepDef, st metamodel.FormState, search string) ([]guideField, int) {
	value := func(k string) string {
		if v := st.Fields[k].Value; v != nil {
			return *v
		}
		return ""
	}
	field := func(key string, typ metamodel.FieldType, label string) guideField {
		return guideField{FieldDefinition: metamodel.FieldDefinition{Key: key, Label: label, Type: typ, Required: true, Editable: true, Wide: true}, Value: value(key)}
	}
	switch s.Kind {
	case kForm:
		out := make([]guideField, 0, len(st.Extra))
		for _, f := range st.Extra {
			out = append(out, guideField{FieldDefinition: f, Value: value(f.Key)})
		}
		return out, 0
	case kInput:
		switch s.InputType {
		case inYesNo:
			return []guideField{}, 0
		case inDate:
			return []guideField{field("wf_date", metamodel.TypeDate, s.Name)}, 0
		}
		return []guideField{field("wf_text", metamodel.TypeText, s.Name)}, 0
	}
	key := "wf_choice"
	if s.Multiple && s.SourceKind != srcTree {
		key = "wf_choices"
	}
	f := field(key, metamodel.TypeSelect, s.Name)
	f.Multiple = key == "wf_choices"
	f.Options = st.Fields[key].Options
	if s.SourceKind == srcTree { // alle wählbaren Ablagen auf einmal, mit ihrer übergeordneten
		f.Options, f.Value = m.treeLeaves(ctx, d, search), ""
		cur := m.targetValue(ctx, d, s.targetKey())
		if p := m.proposalFor(ctx, d, s.targetKey()); p != nil {
			cur = p.Value
		}
		for _, o := range f.Options {
			if o.Value == cur {
				f.Value = cur
			}
		}
	}
	total := len(f.Options)
	if total > guideOptions {
		f.Options = f.Options[:guideOptions]
	}
	return []guideField{f}, total
}

func (m *Module) treeLeaves(ctx context.Context, d *docRow, search string) []metamodel.Option {
	by, all, err := m.companyLevels(ctx, d.CC)
	if err != nil {
		return nil
	}
	q := strings.ToLower(strings.TrimSpace(search))
	var out []metamodel.Option
	for _, l := range all {
		if !l.Leaf {
			continue
		}
		label := l.Number + " " + l.Name
		if p := by[l.Parent]; p != nil {
			label += " (in: " + p.Name + ")"
		}
		if q == "" || strings.Contains(strings.ToLower(label), q) {
			out = append(out, metamodel.Option{Value: l.Number, Label: label})
		}
	}
	return out
}

// guideAnswers: was im Ablauf bisher beantwortet ist (Benutzerschritte), mit Bezeichnungen.
func (m *Module) guideAnswers(ctx context.Context, d *docRow) []guideAnswer {
	out := []guideAnswer{}
	for _, r := range m.overview(ctx, d.ID) {
		if r["status"] != stepDone && !(r["status"] == stepSkipped && r["value"] != "") {
			continue
		}
		s, err := m.loadStep(ctx, d.WfCode, r["step"])
		if err != nil || !userKinds[s.Kind] {
			continue
		}
		label := optionLabel(outcomeOptions, r["outcome"])
		if r["value"] != "" {
			label = m.answerLabel(ctx, d, s, r["value"])
		}
		out = append(out, guideAnswer{Step: r["step"], Name: r["name"], Value: r["value"], Label: label, Info: r["info"]})
	}
	return out
}

// answerLabel: Wert eines Ziels zum Lesen – Nummer mit Bezeichnung.
func (m *Module) answerLabel(ctx context.Context, d *docRow, s *stepDef, v string) string {
	with := func(name string) string {
		if name == "" || name == v {
			return v
		}
		return v + " " + name
	}
	switch t, arg := splitTarget(s.targetKey()); t {
	case "doc_category":
		return firstOf(m.text(ctx, `SELECT name FROM dms__doc_category WHERE code = ?`, v), v)
	case "doc_type":
		return firstOf(m.text(ctx, `SELECT name FROM dms__doc_type WHERE code = ?`, v), v)
	case "file_account":
		return with(m.text(ctx, `SELECT a.name FROM dms__account a JOIN dms__company c ON c.plan = a.plan WHERE c.company_code = ? AND a.number = ?`, d.CC, v))
	case "partner_id":
		return with(m.partnerName(ctx, v))
	case "var":
		return firstOf(m.varText(ctx, d.ID, arg+"_label"), v)
	case "ref":
		return shortKey(v, d.CC)
	case "doc_date":
		if len(v) == 10 {
			return v[8:] + "." + v[5:7] + "." + v[:4]
		}
	}
	return v
}

// guideBack: Fragen, zu denen der Agent zurück darf – nur die nach dem letzten Schritt, der
// etwas angelegt oder geändert hat (das nimmt „zurück“ nicht zurück).
func (m *Module) guideBack(ctx context.Context, d *docRow) []map[string]string {
	out := []map[string]string{}
	if d.Status != stInbox || d.WfStatus != wfWaiting {
		return out
	}
	done := map[string]map[string]string{}
	for _, r := range m.overview(ctx, d.ID) {
		done[r["step"]] = r
	}
	t := m.trail(ctx, d.ID)
	for i := 1; i < len(t); i++ {
		r := done[t[i].Step]
		s, err := m.loadStep(ctx, d.WfCode, t[i].Step)
		if err != nil || r == nil {
			continue
		}
		if s.Kind == kForm && r["outcome"] == oCreated || s.Kind == kAction && s.ChangesData && r["outcome"] == oSuccess {
			out = out[:0]
			continue
		}
		if t[i].User && m.decisionReason(ctx, s) == "" {
			out = append(out, map[string]string{"step": t[i].Step, "name": s.Name})
		}
	}
	return out
}

// guideInput: Angaben eines geführten Aufrufs von continue bzw. back.
type guideInput struct {
	Step      string `json:"step"`
	ByAgent   bool   `json:"by_agent"`
	Note      string `json:"note"`
	Confirmed bool   `json:"confirmed"`
}

// guided: prüft einen geführten Aufruf und kennzeichnet ihn im Kontext.
func (m *Module) guided(ctx context.Context, d *docRow, s *stepDef, g guideInput) (context.Context, error) {
	if g.Step != "" && g.Step != s.Step {
		return ctx, crud.Invalid("Das Dokument ist inzwischen bei Schritt %s %s", s.Step, s.Name)
	}
	if !g.ByAgent {
		return ctx, nil
	}
	if why := m.decisionReason(ctx, s); why != "" {
		return ctx, crud.Invalid("Schritt %s %s entscheidet die Person (%s)", s.Step, s.Name, why)
	}
	return context.WithValue(ctx, agentKey{}, true), nil
}

// prepareAction: „Vom Agenten vorbereiten“ – beginnt beim Modul Agent ein Gespräch, das das
// Dokument durch seinen Workflow führt (AgentChat.guide).
func (m *Module) prepareAction(ctx context.Context, req sdk.Request) (sdk.Response, error) {
	d, err := m.writableDoc(ctx, req.Payload, "update")
	if err != nil {
		return sdk.Response{}, err
	}
	if d.Status != stInbox || d.WfStatus != wfWaiting {
		return sdk.Response{}, crud.Invalid("Nur Dokumente im Eingang, deren Workflow auf eine Antwort wartet")
	}
	resp, err := m.services.Call(ctx, agentObject, "guide", map[string]any{"id": docObject + "/" + d.ID})
	if errors.Is(err, sdk.ErrUnimplemented) {
		return sdk.Response{}, crud.Invalid("Das Modul Agent ist nicht installiert")
	}
	return resp, err
}

const agentObject = "AgentChat"
