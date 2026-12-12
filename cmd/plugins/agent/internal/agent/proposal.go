package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/coremesh-labs/coremesh/pkg/sdk"
	"github.com/coremesh-labs/coremesh/pkg/sdk/crud"
	"github.com/coremesh-labs/coremesh/pkg/sdk/metamodel"
	"github.com/coremesh-labs/coremesh/pkg/sdk/uievents"
)

// Vorschläge (Stufe 3 des Dialog-Konzepts): Der Planer schlägt Änderungen vor, die Person
// bestätigt sie im Gespräch. Erlaubt ist nur, was eine Freigabe „Ändern mit Bestätigung“
// nennt (Object und Felder). Ausgeführt wird die normale Aktion update des Objects im Namen
// der Person – mit ihren Rechten und allen Prüfungen des Fachmoduls. Der Agent selbst
// ändert nie etwas.

const (
	roleProposal = "VORSCHLAG"

	propOpen      = "OFFEN"
	propDone      = "AUSGEFUEHRT"
	propDiscarded = "VERWORFEN"

	decideAction = "decide"
	btnExecute   = "execute"
	btnDiscard   = "discard"

	fieldPrefix = "v_" // Felder des Vorschlags im Formular „Vorschlag prüfen …“
)

var propStates = []metamodel.Option{{Value: propOpen, Label: "offen"}, {Value: propDone, Label: "ausgeführt"}, {Value: propDiscarded, Label: "verworfen"}}

// changeSpec: ein Object, dessen Felder der Agent zum Ändern vorschlagen darf.
type changeSpec struct {
	Module, Object, Title string
	TitleField            string // Feld mit der Bezeichnung des Datensatzes
	Fields                []metamodel.FieldDefinition
}

func (w *world) changeSpec(object string) *changeSpec {
	for i := range w.changes {
		if strings.EqualFold(w.changes[i].Object, object) {
			return &w.changes[i]
		}
	}
	return nil
}

// loadChanges: Freigaben „Ändern mit Bestätigung“ mit den Felddefinitionen des Objects
// (Katalog); Verweise auf Kataloge werden zu Auswahllisten. Nur Objects der Module im
// Blick, nie vertrauliche Felder.
func (m *Module) loadChanges(ctx context.Context, w *world, rules [][2]string) {
	for _, r := range rules {
		obj := strings.TrimSpace(r[0])
		mod := w.moduleOf[obj]
		if mod == "" || w.domain(mod) == nil || w.isBlocked(mod, obj) {
			continue
		}
		resp, err := m.services.Call(ctx, catalog, "GetDefinition", map[string]any{"object": obj})
		if err != nil {
			m.log.WarnContext(ctx, "Freigabe zum Ändern: Object unbekannt", "object", obj, "err", err)
			continue
		}
		var def struct {
			Definition metamodel.ObjectDefinition `json:"definition"`
			Available  bool                       `json:"available"`
		}
		if err := sdk.Decode(resp.Payload, &def); err != nil || !def.Available {
			continue
		}
		spec := changeSpec{Module: mod, Object: obj, Title: def.Definition.Title, TitleField: def.Definition.TitleField}
		for _, key := range splitList(strings.ToLower(r[1])) {
			i := slices.IndexFunc(def.Definition.Fields, func(f metamodel.FieldDefinition) bool { return f.Key == key })
			if i < 0 || w.hidden[key] || !def.Definition.Fields[i].Editable {
				continue
			}
			f := def.Definition.Fields[i]
			if f.Lookup != nil && len(f.Options) == 0 {
				if opts := m.lookupOptions(ctx, f.Lookup); len(opts) > 0 {
					f.Type, f.Options, f.Lookup = metamodel.TypeSelect, opts, nil
				}
			}
			spec.Fields = append(spec.Fields, f)
		}
		if len(spec.Fields) > 0 {
			w.changes = append(w.changes, spec)
		}
	}
}

// lookupOptions: Werte eines Katalogs (Verweis) als Auswahl, je Wert einmal.
func (m *Module) lookupOptions(ctx context.Context, l *metamodel.Lookup) []metamodel.Option {
	resp, err := m.services.Call(ctx, l.Object, "list", map[string]any{})
	if err != nil {
		return nil
	}
	var out struct{ Items []map[string]any }
	if sdk.Decode(resp.Payload, &out) != nil {
		return nil
	}
	var opts []metamodel.Option
	for _, it := range out.Items {
		v := crud.Str(it[firstOf(l.ValueField, "id")])
		if v == "" || slices.ContainsFunc(opts, func(o metamodel.Option) bool { return o.Value == v }) {
			continue
		}
		var label []string
		for _, f := range l.LabelFields {
			if s := crud.Str(it[f]); s != "" {
				label = append(label, s)
			}
		}
		opts = append(opts, metamodel.Option{Value: v, Label: firstOf(strings.Join(label, " "), v)})
	}
	return opts
}

// plannerChanges: was der Planer zum Ändern vorschlagen darf.
func plannerChanges(w *world) string {
	if len(w.changes) == 0 {
		return ""
	}
	var b strings.Builder
	b.WriteString("\nÄnderbar – nur als Vorschlag, den die Person bestätigt (Feldschlüssel: Bezeichnung, Art):\n")
	for _, c := range w.changes {
		fmt.Fprintf(&b, "- %s (%s, Modul %s):\n", c.Object, c.Title, c.Module)
		for _, f := range c.Fields {
			fmt.Fprintf(&b, "  - %s: %s, %s", f.Key, f.Label, kindText(f))
			if len(f.Options) > 0 {
				var vs []string
				for _, o := range f.Options {
					vs = append(vs, o.Value+" = "+o.Label)
				}
				b.WriteString(" – Werte: " + strings.Join(vs, "; "))
			}
			if f.Help != "" {
				b.WriteString(" – " + clip(f.Help, 160))
			}
			b.WriteString("\n")
		}
	}
	return b.String()
}

func kindText(f metamodel.FieldDefinition) string {
	switch f.Type {
	case metamodel.TypeSelect:
		return "Auswahl"
	case metamodel.TypeDate:
		return "Datum (JJJJ-MM-TT)"
	case metamodel.TypeNumber:
		return "Zahl"
	case metamodel.TypeBoolean:
		return "ja/nein"
	}
	return "Text"
}

// --- Vorschlag des Planers und Prüfung -----------------------------------------------------

type proposalIn struct {
	Object string          `json:"object"`
	ID     string          `json:"id"`
	Fields []proposalField `json:"felder"`
	Reason string          `json:"begruendung"`
}

type proposalField struct {
	Field string `json:"feld"`
	Value string `json:"wert"`
}

var proposalSchema = map[string]any{"type": "array", "items": map[string]any{"type": "object",
	"properties": map[string]any{
		"object": map[string]any{"type": "string"},
		"id":     map[string]any{"type": "string"},
		"felder": map[string]any{"type": "array", "items": map[string]any{"type": "object",
			"properties": map[string]any{"feld": map[string]any{"type": "string"}, "wert": map[string]any{"type": "string"}},
			"required":   []string{"feld", "wert"}, "additionalProperties": false}},
		"begruendung": map[string]any{"type": "string"},
	},
	"required": []string{"object", "id", "felder", "begruendung"}, "additionalProperties": false}}

// proposal: ein geprüfter Vorschlag – so steht er an der Nachricht (Spalte proposal).
type proposal struct {
	Object  string       `json:"object"`
	ID      string       `json:"id"`
	Label   string       `json:"label"` // Bezeichnung des Datensatzes
	Title   string       `json:"title"` // Bezeichnung des Objects
	Reason  string       `json:"reason,omitempty"`
	Changes []propChange `json:"changes"`
	Run     int64        `json:"run,omitempty"`
	By      string       `json:"by,omitempty"`
	At      string       `json:"at,omitempty"`
}

type propChange struct {
	Field   string                    `json:"field"`
	Label   string                    `json:"label"`
	Old     string                    `json:"old"`
	New     string                    `json:"new"`
	Done    string                    `json:"done,omitempty"` // ausgeführter Wert (falls geändert)
	Def     metamodel.FieldDefinition `json:"def"`
	OldText string                    `json:"-"`
}

// checkProposals: nur freigegebene Objects und Felder, Datensatz vorhanden, Werte gültig.
func (m *Module) checkProposals(ctx context.Context, r *run, w *world, in []proposalIn) ([]proposal, []string) {
	var out []proposal
	var errs []string
	for _, p := range in {
		spec := w.changeSpec(p.Object)
		if spec == nil {
			var ok []string
			for _, c := range w.changes {
				ok = append(ok, c.Object)
			}
			errs = append(errs, fmt.Sprintf("%s: Ändern ist nicht freigegeben (freigegeben: %s)", p.Object, firstOf(strings.Join(ok, ", "), "nichts")))
			continue
		}
		obj, id, _, _ := w.resolve(spec.Object, p.ID)
		rec, id, err := m.getRecord(ctx, w, obj, id)
		if err != nil {
			errs = append(errs, fmt.Sprintf("%s %s: Datensatz nicht gefunden (%v) – id genau wie in der Fundstelle angeben", obj, p.ID, err))
			continue
		}
		pr := proposal{Object: obj, ID: id, Label: recordLabel(rec, spec.TitleField, id), Title: spec.Title, Reason: strings.TrimSpace(p.Reason), Run: r.ID}
		bad := false
		for _, f := range p.Fields {
			i := slices.IndexFunc(spec.Fields, func(d metamodel.FieldDefinition) bool { return strings.EqualFold(d.Key, strings.TrimSpace(f.Field)) })
			if i < 0 {
				var keys []string
				for _, d := range spec.Fields {
					keys = append(keys, d.Key)
				}
				errs = append(errs, fmt.Sprintf("%s: Feld %q ist nicht freigegeben (erlaubt: %s)", obj, f.Field, strings.Join(keys, ", ")))
				bad = true
				continue
			}
			def := spec.Fields[i]
			v, err := normValue(def, f.Value)
			if err != nil {
				errs = append(errs, fmt.Sprintf("%s: %v", obj, err))
				bad = true
				continue
			}
			old := recordValue(def, rec)
			if old == v {
				continue // steht schon so
			}
			pr.Changes = append(pr.Changes, propChange{Field: def.Key, Label: def.Label, Old: old, New: v, Def: def})
		}
		if bad {
			continue
		}
		if len(pr.Changes) == 0 {
			errs = append(errs, fmt.Sprintf("%s %s: nichts zu ändern – die Werte stehen schon so", obj, pr.Label))
			continue
		}
		out = append(out, pr)
	}
	return out, errs
}

// recordLabel: Bezeichnung des Datensatzes – Nummer (letzter Teil des Schlüssels) und Titel.
func recordLabel(rec map[string]any, titleField, id string) string {
	if l := crud.Str(rec["_label"]); l != "" {
		return l
	}
	short := id
	if i := strings.LastIndex(id, "|"); i >= 0 {
		short = id[i+1:]
	}
	if t := strings.TrimSpace(crud.Str(rec[titleField])); titleField != "" && t != "" && t != short {
		return short + " · " + clip(t, 120)
	}
	return short
}

// getRecord: Datensatz lesen (Nummer ohne vorderen Teil aus den Ergebnissen ergänzt).
func (m *Module) getRecord(ctx context.Context, w *world, object, id string) (map[string]any, string, error) {
	if strings.TrimSpace(id) == "" {
		return nil, "", errors.New("id fehlt")
	}
	rec, err := m.readRecord(ctx, object, id)
	if err != nil {
		full := w.fullID(object, id)
		if full == "" {
			return nil, "", err
		}
		if rec, err = m.readRecord(ctx, object, full); err != nil {
			return nil, "", err
		}
		id = full
	}
	return rec, id, nil
}

// normValue: Wert nach der Art des Felds (Auswahl: Schlüssel oder Bezeichnung).
func normValue(def metamodel.FieldDefinition, v string) (string, error) {
	v = strings.TrimSpace(v)
	switch def.Type {
	case metamodel.TypeSelect:
		if v == "" && !def.Required {
			return "", nil
		}
		for _, o := range def.Options {
			if strings.EqualFold(o.Value, v) || strings.EqualFold(o.Label, v) {
				return o.Value, nil
			}
		}
		var vs []string
		for _, o := range def.Options {
			vs = append(vs, o.Value)
		}
		return "", fmt.Errorf("%s: Wert %q gibt es nicht (erlaubt: %s)", def.Label, v, strings.Join(vs, ", "))
	case metamodel.TypeDate:
		if v == "" {
			return "", nil
		}
		for _, layout := range []string{"2006-01-02", "02.01.2006", "2.1.2006"} {
			if t, err := time.Parse(layout, v); err == nil {
				return t.Format("2006-01-02"), nil
			}
		}
		return "", fmt.Errorf("%s: %q ist kein Datum (JJJJ-MM-TT)", def.Label, v)
	case metamodel.TypeNumber:
		if v == "" {
			return "", nil
		}
		if _, err := strconv.ParseFloat(strings.ReplaceAll(v, ",", "."), 64); err != nil {
			return "", fmt.Errorf("%s: %q ist keine Zahl", def.Label, v)
		}
		return strings.ReplaceAll(v, ",", "."), nil
	case metamodel.TypeBoolean:
		switch strings.ToLower(v) {
		case "true", "ja", "1":
			return "true", nil
		case "false", "nein", "0", "":
			return "false", nil
		}
		return "", fmt.Errorf("%s: %q ist nicht ja/nein", def.Label, v)
	}
	return v, nil
}

// showValue: Wert zum Lesen (Bezeichnung der Auswahl, Datum TT.MM.JJJJ, leer = –).
func showValue(def metamodel.FieldDefinition, v string) string {
	if strings.TrimSpace(v) == "" {
		return "–"
	}
	for _, o := range def.Options {
		if o.Value == v {
			return o.Label
		}
	}
	if def.Type == metamodel.TypeDate {
		if t, err := time.Parse("2006-01-02", v[:min(len(v), 10)]); err == nil {
			return t.Format("02.01.2006")
		}
	}
	if def.Type == metamodel.TypeBoolean {
		return map[string]string{"true": "ja", "false": "nein"}[v]
	}
	return v
}

// --- Im Gespräch ---------------------------------------------------------------------------

// proposalText: der Vorschlag als Nachricht (Markdown), mit Ausgang, wenn entschieden.
func proposalText(p proposal, state string) string {
	var b strings.Builder
	fmt.Fprintf(&b, "**Vorschlag** · %s %s\n\n", p.Title, p.Label)
	for _, c := range p.Changes {
		fmt.Fprintf(&b, "- %s: %s → **%s**\n", c.Label, showValue(c.Def, c.Old), mdEscape(showValue(c.Def, firstOf(c.Done, c.New))))
	}
	if p.Reason != "" {
		fmt.Fprintf(&b, "\n*Begründung:* %s\n", mdEscape(p.Reason))
	}
	switch state {
	case propDone:
		fmt.Fprintf(&b, "\n✔ **Ausgeführt** %s", whenText(p.At))
		var changed []string
		for _, c := range p.Changes {
			if c.Done != "" && c.Done != c.New {
				changed = append(changed, c.Label)
			}
		}
		if len(changed) > 0 {
			b.WriteString(" – vor dem Ausführen geändert: " + strings.Join(changed, ", "))
		}
	case propDiscarded:
		fmt.Fprintf(&b, "\n✘ **Verworfen** %s", whenText(p.At))
	default:
		b.WriteString("\nNoch nicht ausgeführt – „Vorschlag prüfen …“ zeigt die Werte zum Ändern, Ausführen oder Verwerfen.")
	}
	return b.String()
}

// historyText: der Vorschlag mit Ausgang für den Planer (Verlauf des Gesprächs).
func (p proposal) historyText(state string) string {
	var cs []string
	for _, c := range p.Changes {
		v := c.New
		if state == propDone {
			v = c.Done
		}
		cs = append(cs, fmt.Sprintf("%s (%s): %s → %s", c.Label, c.Field, showValue(c.Def, c.Old), showValue(c.Def, v)))
	}
	out := map[string]string{propDone: "von der Person ausgeführt " + whenText(p.At), propDiscarded: "von der Person verworfen " + whenText(p.At)}[state]
	return fmt.Sprintf("Vorschlag zu %s/%s (%s), %s: %s", p.Object, p.ID, p.Label, firstOf(strings.TrimSpace(out), "noch offen, nicht ausgeführt"), strings.Join(cs, "; "))
}

// drift: was sich am Datensatz seit dem Vorschlag geändert hat.
func (m *Module) drift(ctx context.Context, p proposal) []string {
	rec, err := m.readRecord(ctx, p.Object, p.ID)
	if err != nil {
		return nil // Lesen nicht möglich: update meldet es
	}
	var out []string
	for _, c := range p.Changes {
		if cur := recordValue(c.Def, rec); cur != c.Old {
			out = append(out, fmt.Sprintf("%s ist jetzt „%s“ (beim Vorschlag: „%s“)", c.Label, showValue(c.Def, cur), showValue(c.Def, c.Old)))
		}
	}
	return out
}

// recordValue: heutiger Wert eines Felds (Datum ohne Uhrzeit).
func recordValue(def metamodel.FieldDefinition, rec map[string]any) string {
	v := crud.Str(rec[def.Key])
	if def.Type == metamodel.TypeDate && len(v) > 10 {
		v = v[:10]
	}
	return v
}

func whenText(at string) string {
	if t, err := time.Parse(time.RFC3339, at); err == nil {
		return "am " + t.Local().Format("02.01.2006 15:04")
	}
	return ""
}

func mdEscape(s string) string {
	return strings.NewReplacer("*", "\\*", "_", "\\_", "`", "\\`", "[", "\\[", "]", "\\]").Replace(s)
}

// addProposals: je Vorschlag eine Nachricht mit „Vorschlag prüfen …“.
func (m *Module) addProposals(ctx context.Context, r *run) {
	for _, p := range r.proposals {
		b, _ := json.Marshal(p)
		refs := []msgRef{{Object: p.Object, ID: p.ID, Label: firstOf(shortRef(source{Object: p.Object, ID: p.ID, Title: p.Label}), p.Label)}}
		if _, err := m.insertMessage(ctx, r.Chat, r.User, message{Role: roleProposal, Text: proposalText(p, propOpen), Refs: refs, Run: r.ID, Proposal: string(b), State: propOpen}); err != nil {
			m.log.WarnContext(ctx, "Vorschlag nicht in das Gespräch geschrieben", "chat", r.Chat, "err", err)
		}
	}
}

// decorateMessage: „Vorschlag prüfen …“ nur an offenen Vorschlägen.
func decorateMessage(_ context.Context, rec crud.Record) error {
	if crud.Str(rec["role"]) != roleProposal || crud.Str(rec["proposal_state"]) != propOpen {
		rec["_hidden_actions"] = []any{decideAction}
	}
	return nil
}

// openProposal: Vorschlag einer Nachricht der eigenen Gespräche.
func (m *Module) openProposal(ctx context.Context, id string) (chat, nr int64, p proposal, state string, owner string, err error) {
	parts := strings.Split(id, "|")
	if len(parts) != 2 {
		return 0, 0, p, "", "", fmt.Errorf("%w: Nachricht %q", sdk.ErrInvalidArgument, id)
	}
	chat, nr = int64(toInt(parts[0])), int64(toInt(parts[1]))
	c, err := m.ownChat(ctx, chat)
	if err != nil {
		return 0, 0, p, "", "", err
	}
	res, err := m.db.Query(ctx, `SELECT proposal, proposal_state FROM agent__message WHERE chat = ? AND nr = ? AND role = ?`, chat, nr, roleProposal)
	if err != nil {
		return 0, 0, p, "", "", err
	}
	if len(res.Rows) == 0 {
		return 0, 0, p, "", "", fmt.Errorf("%w: Nachricht %s ist kein Vorschlag", sdk.ErrNotFound, id)
	}
	if err := json.Unmarshal([]byte(crud.Str(res.Rows[0][0])), &p); err != nil {
		return 0, 0, p, "", "", fmt.Errorf("Vorschlag %s unlesbar: %w", id, err)
	}
	return chat, nr, p, crud.Str(res.Rows[0][1]), c.user, nil
}

// proposalForm: Maske von „Vorschlag prüfen …“ – die Werte zum Ändern, Ausführen oder Verwerfen.
func (m *Module) proposalForm(ctx context.Context, req metamodel.FormStateRequest) (metamodel.FormState, error) {
	if req.Mode != "action" || req.Action != decideAction {
		return metamodel.FormState{}, nil
	}
	_, _, p, state, _, err := m.openProposal(ctx, req.ID)
	if err != nil {
		return metamodel.FormState{}, err
	}
	if state != propOpen {
		return metamodel.FormState{Message: "Dieser Vorschlag ist schon " + map[string]string{propDone: "ausgeführt", propDiscarded: "verworfen"}[state] + "."}, nil
	}
	var was []string
	for _, c := range p.Changes {
		was = append(was, c.Label+" "+showValue(c.Def, c.Old))
	}
	var msg strings.Builder
	if ds := m.drift(ctx, p); len(ds) > 0 {
		msg.WriteString("Achtung, seit dem Vorschlag geändert: " + strings.Join(ds, "; ") + ". ")
	}
	fmt.Fprintf(&msg, "%s %s – bisher: %s. ", p.Title, p.Label, strings.Join(was, " · "))
	msg.WriteString("Werte bei Bedarf ändern, dann „Ausführen“ – geändert wird mit Ihren Rechten.")
	st := metamodel.FormState{Message: msg.String(), Fields: map[string]metamodel.FieldState{},
		Links: []metamodel.FormLink{{Label: p.Title + " " + p.Label + " öffnen", URL: "/open/" + p.Object + "/" + p.ID}},
		Buttons: []metamodel.FormButton{
			{Value: btnExecute, Label: "Ausführen", Primary: true},
			{Value: btnDiscard, Label: "Verwerfen", NoValidate: true, Confirm: "Vorschlag verwerfen?"},
		}}
	for _, c := range p.Changes {
		def := c.Def
		def.Key, def.Editable, def.ActionOnly, def.Listable = fieldPrefix+c.Field, true, true, false
		def.ShowIf, def.RequiredIf, def.Trigger = nil, nil, false
		st.Extra = append(st.Extra, def)
		v := c.New
		st.Fields[def.Key] = metamodel.FieldState{Value: &v}
	}
	return st, nil
}

// decideAction: Ausführen (update des Objects im Namen der Person) oder Verwerfen.
func (m *Module) decideHandler(ctx context.Context, req sdk.Request) (sdk.Response, error) {
	d := flat(req.Payload)
	id := crud.Str(d["id"])
	chat, nr, p, state, owner, err := m.openProposal(ctx, id)
	if err != nil {
		return sdk.Response{}, err
	}
	if state != propOpen {
		return sdk.Response{}, fmt.Errorf("%w: Vorschlag ist schon %s", sdk.ErrFailedPrecondition, strings.ToLower(state))
	}
	user := sdk.CallFromContext(ctx).UserID
	p.By, p.At = user, now()
	open := map[string]any{"object": chatObject, "id": strconv.FormatInt(chat, 10)}
	if crud.Str(d["button"]) == btnDiscard {
		if err := m.closeProposal(ctx, chat, nr, p, propDiscarded, owner); err != nil {
			return sdk.Response{}, err
		}
		m.logDecision(ctx, p, "VERWORFEN", "Vorschlag verworfen von "+user, "")
		return sdk.Response{Payload: map[string]any{"message": "Vorschlag verworfen.", "open": open}}, nil
	}
	data := map[string]any{}
	var done []string
	for i, c := range p.Changes {
		v := c.New
		if x, ok := d[fieldPrefix+c.Field]; ok {
			v = crud.Str(x)
		}
		nv, err := normValue(c.Def, v)
		if err != nil {
			return sdk.Response{}, fmt.Errorf("%w: %v", sdk.ErrInvalidArgument, err)
		}
		data[c.Field] = nv
		p.Changes[i].Done = nv
		done = append(done, c.Label+": "+showValue(c.Def, nv))
	}
	if _, err := m.services.Call(ctx, p.Object, "update", map[string]any{"id": p.ID, "data": data}); err != nil {
		m.logDecision(ctx, p, "FEHLER", "Ausführen nicht möglich", err.Error())
		return sdk.Response{}, fmt.Errorf("%w: %s %s – %v", sdk.ErrInvalidArgument, p.Title, p.Label, err)
	}
	if err := m.closeProposal(ctx, chat, nr, p, propDone, owner); err != nil {
		return sdk.Response{}, err
	}
	m.logDecision(ctx, p, "AUSGEFUEHRT", "Vorschlag ausgeführt von "+user, strings.Join(done, "\n"))
	return sdk.Response{Payload: map[string]any{"message": "Ausgeführt: " + p.Title + " " + p.Label + " – " + strings.Join(done, "; "), "open": open}}, nil
}

// closeProposal: Ausgang an der Nachricht vermerken, offene Seiten neu laden.
func (m *Module) closeProposal(ctx context.Context, chat, nr int64, p proposal, state, owner string) error {
	b, _ := json.Marshal(p)
	res, err := m.db.Exec(ctx, `UPDATE agent__message SET proposal = ?, proposal_state = ?, text = ? WHERE chat = ? AND nr = ? AND proposal_state = ?`,
		string(b), state, proposalText(p, state), chat, nr, propOpen)
	if err != nil {
		return err
	}
	if res.RowsAffected == 0 {
		return fmt.Errorf("%w: Vorschlag wurde gerade schon entschieden", sdk.ErrFailedPrecondition)
	}
	_, _ = m.db.Exec(ctx, `UPDATE agent__chat SET updated_at = ? WHERE id = ?`, now(), chat)
	m.push(ctx, uievents.Event{Object: chatObject, ID: strconv.FormatInt(chat, 10), Kind: uievents.Refresh, Seq: time.Now().UnixMilli(),
		Users: nonEmpty(owner)})
	return nil
}

// logDecision: Entscheidung der Person im Protokoll des Laufs, der den Vorschlag machte.
func (m *Module) logDecision(ctx context.Context, p proposal, kind, title, output string) {
	if p.Run == 0 {
		return
	}
	wctx := context.WithoutCancel(ctx)
	m.mu.Lock()
	defer m.mu.Unlock()
	res, err := m.db.Query(wctx, `SELECT COALESCE(MAX(line_no), 0) FROM agent__step WHERE run = ?`, p.Run)
	if err != nil || len(res.Rows) == 0 {
		return
	}
	if _, err := m.db.Exec(wctx, `INSERT INTO agent__step (run, line_no, actor, kind, title, input, output, tokens_in, tokens_out, duration_ms, created_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, 0, 0, 0, ?)`, p.Run, toInt(res.Rows[0][0])+1, actorSystem, kind, clip(title+": "+p.Title+" "+p.Label, 300),
		nilIfEmpty(p.Object+"/"+p.ID), nilIfEmpty(output), now()); err != nil {
		m.log.WarnContext(wctx, "Entscheidung nicht protokolliert", "run", p.Run, "err", err)
	}
}
