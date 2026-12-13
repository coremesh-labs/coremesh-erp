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
//
// Seit 0.7.0 auch neue Einträge (Freigabe „Anlegen mit Bestätigung“, Aktion create), z. B.
// die Seriennummer eines Zählers oder einen Ablesewert; Vorschlag ohne id.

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

var propStates = []metamodel.Option{{Value: propOpen, Label: "offen"}, {Value: propDone, Label: "ausgeführt"}, {Value: propDiscarded, Label: "verworfen"}, {Value: propStale, Label: "überholt"}}

// changeRule: eine Freigabe zum Ändern oder Anlegen.
type changeRule struct {
	Object, Fields string
	Create         bool
}

// changeSpec: ein Object, dessen Felder der Agent vorschlagen darf – Änderungen vorhandener
// Datensätze oder (Create) neue.
type changeSpec struct {
	Module, Object, Title string
	TitleField            string // Feld mit der Bezeichnung des Datensatzes
	Create                bool
	Fields                []metamodel.FieldDefinition
	// Known: Werte eines Verweises, der zu viele für eine Auswahlliste hat (Feld → Werte);
	// Parents: Felder, die auf ein Arbeits-Object zeigen (z. B. das Gerät) → Object.
	Known   map[string][]metamodel.Option
	Parents map[string]string
}

// maxSelect: bis zu so vielen Werten wird ein Verweis zur Auswahlliste (und steht im Plan).
const maxSelect = 40

func (w *world) changeSpec(object string, create bool) *changeSpec {
	for i := range w.changes {
		if w.changes[i].Create == create && strings.EqualFold(w.changes[i].Object, object) {
			return &w.changes[i]
		}
	}
	return nil
}

// loadChanges: Freigaben „Ändern/Anlegen mit Bestätigung“ mit den Felddefinitionen des
// Objects (Registry); Verweise auf Kataloge werden zu Auswahllisten. Nur Objects der Module
// im Blick, nie vertrauliche Felder. Beim Anlegen kommen die Pflichtfelder von selbst dazu.
func (m *Module) loadChanges(ctx context.Context, w *world, rules []changeRule) {
	for _, r := range rules {
		obj := strings.TrimSpace(r.Object)
		mod := w.moduleOf[obj]
		if mod == "" || w.domain(mod) == nil || w.isBlocked(mod, obj) {
			continue
		}
		def := m.definition(ctx, w, obj)
		if def == nil {
			m.log.WarnContext(ctx, "Freigabe zum Ändern: Object unbekannt", "object", obj)
			continue
		}
		if r.Create && !slices.ContainsFunc(def.Actions, func(a metamodel.ActionConfig) bool { return a.Kind == metamodel.KindCreate }) {
			m.log.WarnContext(ctx, "Freigabe zum Anlegen: Object lässt sich nicht anlegen", "object", obj)
			continue
		}
		spec := changeSpec{Module: mod, Object: obj, Title: def.Title, TitleField: def.TitleField, Create: r.Create,
			Known: map[string][]metamodel.Option{}, Parents: map[string]string{}}
		keys := splitList(strings.ToLower(r.Fields))
		if r.Create {
			for _, f := range def.Fields {
				if f.Required && f.Editable && !f.ActionOnly && !f.FilterOnly && !slices.Contains(keys, f.Key) {
					keys = append(keys, f.Key)
				}
			}
			at := func(key string) int { // Reihenfolge der Maske des Objects
				return slices.IndexFunc(def.Fields, func(f metamodel.FieldDefinition) bool { return f.Key == key })
			}
			slices.SortStableFunc(keys, func(a, b string) int { return at(a) - at(b) })
		}
		for _, key := range keys {
			i := slices.IndexFunc(def.Fields, func(f metamodel.FieldDefinition) bool { return f.Key == key })
			if i < 0 || w.hidden[key] || !def.Fields[i].Editable {
				continue
			}
			f := def.Fields[i]
			if f.Lookup != nil && len(f.Options) == 0 {
				if w.allowed(f.Lookup.Object) == nil {
					spec.Parents[key] = f.Lookup.Object
				}
				switch opts := m.lookupOptions(ctx, w, f.Lookup); {
				case len(opts) > maxSelect:
					spec.Known[key] = opts
				case len(opts) > 0:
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
func (m *Module) lookupOptions(ctx context.Context, w *world, l *metamodel.Lookup) []metamodel.Option {
	key := l.Object + "." + l.ValueField + "." + strings.Join(l.LabelFields, ",")
	if opts, ok := w.options[key]; ok {
		return opts
	}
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
	w.options[key] = opts
	return opts
}

// plannerChanges: was der Planer zum Ändern und Anlegen vorschlagen darf.
func plannerChanges(w *world) string {
	var b strings.Builder
	for _, create := range []bool{false, true} {
		head := "\nÄnderbar – nur als Vorschlag, den die Person bestätigt (Feldschlüssel: Bezeichnung, Art):\n"
		if create {
			head = "\nAnlegbar – neue Einträge, nur als Vorschlag, den die Person bestätigt (* = Pflichtfeld):\n"
		}
		for _, c := range w.changes {
			if c.Create != create {
				continue
			}
			b.WriteString(head)
			head = ""
			fmt.Fprintf(&b, "- %s (%s, Modul %s):\n", c.Object, c.Title, c.Module)
			for _, f := range c.Fields {
				star := ""
				if create && f.Required {
					star = "*"
				}
				fmt.Fprintf(&b, "  - %s%s: %s, %s", f.Key, star, f.Label, kindText(f))
				if len(f.Options) > 0 {
					var vs []string
					for _, o := range f.Options {
						vs = append(vs, o.Value+" = "+o.Label)
					}
					b.WriteString(" – Werte: " + strings.Join(vs, "; "))
				}
				if f.Lookup != nil {
					fmt.Fprintf(&b, " – Verweis auf %s (dessen %s)", f.Lookup.Object, firstOf(f.Lookup.ValueField, "id"))
				}
				if f.Help != "" {
					b.WriteString(" – " + clip(f.Help, 160))
				}
				b.WriteString("\n")
			}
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
	ID      string       `json:"id"`               // neuer Eintrag: leer, nach dem Ausführen seine id
	New     bool         `json:"new,omitempty"`    // Eintrag anlegen statt ändern
	Parent  *msgRef      `json:"parent,omitempty"` // neuer Eintrag: wozu er gehört (z. B. das Gerät)
	Label   string       `json:"label"`            // Bezeichnung des Datensatzes
	Title   string       `json:"title"`            // Bezeichnung des Objects
	Reason  string       `json:"reason,omitempty"`
	Changes []propChange `json:"changes"`
	Run     int64        `json:"run,omitempty"`
	By      string       `json:"by,omitempty"`
	At      string       `json:"at,omitempty"`
	Guide   *guideProp   `json:"guide,omitempty"` // Schritt eines geführten Ablaufs (guide.go)
}

type propChange struct {
	Field   string                    `json:"field"`
	Label   string                    `json:"label"`
	Old     string                    `json:"old"`
	New     string                    `json:"new"`
	NewText string                    `json:"new_text,omitempty"` // Bezeichnung des Verweises
	Done    string                    `json:"done,omitempty"`     // ausgeführter Wert (falls geändert)
	Def     metamodel.FieldDefinition `json:"def"`
	OldText string                    `json:"-"`
}

// checkProposals: nur freigegebene Objects und Felder, Datensatz vorhanden, Werte gültig.
func (m *Module) checkProposals(ctx context.Context, r *run, w *world, in []proposalIn) ([]proposal, []string) {
	var out []proposal
	var errs []string
	for _, p := range in {
		if strings.TrimSpace(p.ID) == "" {
			if spec := w.changeSpec(p.Object, true); spec != nil {
				pr, es := m.checkNew(ctx, r, w, spec, p)
				if errs = append(errs, es...); len(es) == 0 {
					out = append(out, pr)
				}
				continue
			}
		}
		spec := w.changeSpec(p.Object, false)
		if spec == nil {
			var ok []string
			for _, c := range w.changes {
				ok = append(ok, c.Object+map[bool]string{true: " (anlegen, ohne id)", false: " (ändern)"}[c.Create])
			}
			errs = append(errs, fmt.Sprintf("%s: %s ist nicht freigegeben (freigegeben: %s)", p.Object,
				map[bool]string{true: "Anlegen", false: "Ändern"}[strings.TrimSpace(p.ID) == ""], firstOf(strings.Join(ok, ", "), "nichts")))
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

// checkNew: neuer Eintrag – nur freigegebene Felder, Pflichtfelder gefüllt, Verweise vorhanden.
func (m *Module) checkNew(ctx context.Context, r *run, w *world, spec *changeSpec, p proposalIn) (proposal, []string) {
	var errs []string
	given := map[string]string{}
	for _, f := range p.Fields {
		i := slices.IndexFunc(spec.Fields, func(d metamodel.FieldDefinition) bool { return strings.EqualFold(d.Key, strings.TrimSpace(f.Field)) })
		if i < 0 {
			var keys []string
			for _, d := range spec.Fields {
				keys = append(keys, d.Key)
			}
			errs = append(errs, fmt.Sprintf("%s: Feld %q ist nicht freigegeben (erlaubt: %s)", spec.Object, f.Field, strings.Join(keys, ", ")))
			continue
		}
		given[spec.Fields[i].Key] = f.Value
	}
	pr := proposal{Object: spec.Object, New: true, Label: "neuer Eintrag", Title: spec.Title, Reason: strings.TrimSpace(p.Reason), Run: r.ID}
	for _, def := range spec.Fields {
		raw := strings.TrimSpace(given[def.Key])
		known := spec.Known[def.Key]
		if i := strings.LastIndex(raw, "|"); i >= 0 && (known != nil || def.Lookup != nil || spec.Parents[def.Key] != "") {
			raw = raw[i+1:] // id des Datensatzes statt des Schlüssels (2000|ZA0095)
		}
		if raw == "" && def.Required && len(def.Options) == 1 {
			raw = def.Options[0].Value // nur ein Wert möglich (z. B. ein Buchungskreis)
		}
		if raw == "" {
			if def.Required {
				errs = append(errs, fmt.Sprintf("%s: Pflichtfeld %s (%s) fehlt", spec.Object, def.Key, def.Label))
			}
			continue
		}
		v, err := normValue(def, raw)
		if err != nil {
			errs = append(errs, fmt.Sprintf("%s: %v", spec.Object, err))
			continue
		}
		c := propChange{Field: def.Key, Label: def.Label, New: v, Def: def}
		if known != nil {
			i := slices.IndexFunc(known, func(o metamodel.Option) bool { return strings.EqualFold(o.Value, v) })
			if i < 0 {
				errs = append(errs, fmt.Sprintf("%s: %s %q gibt es nicht", spec.Object, def.Label, v))
				continue
			}
			c.New, c.NewText = known[i].Value, known[i].Label
		}
		pr.Changes = append(pr.Changes, c)
		if obj := spec.Parents[def.Key]; obj != "" && pr.Parent == nil {
			name := strings.TrimSpace(firstOf(c.NewText, showValue(def, c.New)))
			if name != c.New {
				name = c.New + " · " + name
			}
			pr.Label = "zu " + name
			if id := m.parentID(ctx, w, obj, given["company_code"], c.New, spec); id != "" {
				pr.Parent = &msgRef{Object: obj, ID: id, Label: name}
			}
		}
	}
	return pr, errs
}

// parentID: id des Datensatzes, zu dem der neue Eintrag gehört (Schlüssel des Verweises, ggf.
// mit Buchungskreis davor); "" = nicht gefunden.
func (m *Module) parentID(ctx context.Context, w *world, object, cc, key string, spec *changeSpec) string {
	if id := w.fullID(object, key); id != "" {
		return id
	}
	if i := slices.IndexFunc(spec.Fields, func(f metamodel.FieldDefinition) bool { return f.Key == "company_code" }); cc == "" && i >= 0 && len(spec.Fields[i].Options) == 1 {
		cc = spec.Fields[i].Options[0].Value
	}
	for _, id := range []string{cc + "|" + key, key} {
		if _, err := m.readRecord(ctx, object, id); err == nil {
			w.see(object, id, "")
			return id
		}
	}
	return ""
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
	if p.Guide != nil {
		return guideText(p, state)
	}
	var b strings.Builder
	if p.New {
		fmt.Fprintf(&b, "**Vorschlag: neu anlegen** · %s %s\n\n", p.Title, p.Label)
	} else {
		fmt.Fprintf(&b, "**Vorschlag** · %s %s\n\n", p.Title, p.Label)
	}
	for _, c := range p.Changes {
		if p.New {
			fmt.Fprintf(&b, "- %s: **%s**\n", c.Label, mdEscape(c.newText(state)))
			continue
		}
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

// newText: Wert eines neuen Eintrags zum Lesen (Verweis mit Bezeichnung).
func (c propChange) newText(state string) string {
	v := c.New
	if state == propDone {
		v = c.Done
	}
	if c.NewText != "" && v == c.New && c.NewText != v {
		return v + " · " + c.NewText
	}
	return showValue(c.Def, v)
}

// historyText: der Vorschlag mit Ausgang für den Planer (Verlauf des Gesprächs).
func (p proposal) historyText(state string) string {
	if p.Guide != nil {
		return p.guideHistory(state)
	}
	var cs []string
	for _, c := range p.Changes {
		if p.New {
			cs = append(cs, fmt.Sprintf("%s (%s): %s", c.Label, c.Field, c.newText(state)))
			continue
		}
		v := c.New
		if state == propDone {
			v = c.Done
		}
		cs = append(cs, fmt.Sprintf("%s (%s): %s → %s", c.Label, c.Field, showValue(c.Def, c.Old), showValue(c.Def, v)))
	}
	out := map[string]string{propDone: "von der Person ausgeführt " + whenText(p.At), propDiscarded: "von der Person verworfen " + whenText(p.At)}[state]
	if p.New {
		return fmt.Sprintf("Vorschlag, neu anzulegen: %s (%s) %s, %s: %s", p.Object, p.Title, p.Label, firstOf(strings.TrimSpace(out), "noch offen, nicht ausgeführt"), strings.Join(cs, "; "))
	}
	return fmt.Sprintf("Vorschlag zu %s/%s (%s), %s: %s", p.Object, p.ID, p.Label, firstOf(strings.TrimSpace(out), "noch offen, nicht ausgeführt"), strings.Join(cs, "; "))
}

// drift: was sich am Datensatz seit dem Vorschlag geändert hat.
func (m *Module) drift(ctx context.Context, p proposal) []string {
	if p.New {
		return nil // ob es den Eintrag schon gibt, prüft das Fachmodul beim Anlegen
	}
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
		var refs []msgRef
		switch {
		case !p.New:
			refs = []msgRef{{Object: p.Object, ID: p.ID, Label: firstOf(shortRef(source{Object: p.Object, ID: p.ID, Title: p.Label}), p.Label)}}
		case p.Parent != nil:
			refs = []msgRef{*p.Parent}
		}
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
		return metamodel.FormState{Message: "Dieser Vorschlag ist schon " + map[string]string{propDone: "ausgeführt", propDiscarded: "verworfen", propStale: "überholt"}[state] + "."}, nil
	}
	if p.Guide != nil {
		return m.guideForm(ctx, p, req.Values)
	}
	var was []string
	for _, c := range p.Changes {
		was = append(was, c.Label+" "+showValue(c.Def, c.Old))
	}
	var msg strings.Builder
	if ds := m.drift(ctx, p); len(ds) > 0 {
		msg.WriteString("Achtung, seit dem Vorschlag geändert: " + strings.Join(ds, "; ") + ". ")
	}
	st := metamodel.FormState{Fields: map[string]metamodel.FieldState{},
		Buttons: []metamodel.FormButton{
			{Value: btnExecute, Label: "Ausführen", Primary: true},
			{Value: btnDiscard, Label: "Verwerfen", NoValidate: true, Confirm: "Vorschlag verwerfen?"},
		}}
	if p.New {
		fmt.Fprintf(&msg, "Neuer Eintrag: %s %s. Werte bei Bedarf ändern, dann „Ausführen“ – angelegt wird mit Ihren Rechten.", p.Title, p.Label)
		if p.Parent != nil {
			st.Links = []metamodel.FormLink{{Label: p.Parent.Label + " öffnen", URL: "/open/" + p.Parent.Object + "/" + p.Parent.ID}}
		}
	} else {
		fmt.Fprintf(&msg, "%s %s – bisher: %s. ", p.Title, p.Label, strings.Join(was, " · "))
		msg.WriteString("Werte bei Bedarf ändern, dann „Ausführen“ – geändert wird mit Ihren Rechten.")
		st.Links = []metamodel.FormLink{{Label: p.Title + " " + p.Label + " öffnen", URL: "/open/" + p.Object + "/" + p.ID}}
	}
	st.Message = msg.String()
	for _, c := range p.Changes {
		def := c.Def
		def.Key, def.Editable, def.ActionOnly, def.Listable = fieldPrefix+c.Field, true, true, false
		def.ShowIf, def.RequiredIf, def.Trigger = nil, nil, false
		def.Lookup = prefixLookup(def.Lookup, p.Changes)
		st.Extra = append(st.Extra, def)
		v := c.New
		st.Fields[def.Key] = metamodel.FieldState{Value: &v}
	}
	return st, nil
}

// prefixLookup: Verweis für die Maske des Vorschlags – Filter zeigen auf deren Felder.
func prefixLookup(l *metamodel.Lookup, changes []propChange) *metamodel.Lookup {
	if l == nil || len(l.Filters) == 0 {
		return l
	}
	out := *l
	out.Filters = map[string]string{}
	for k, src := range l.Filters {
		if strings.HasPrefix(src, "=") {
			out.Filters[k] = src
		} else if slices.ContainsFunc(changes, func(c propChange) bool { return c.Field == src }) {
			out.Filters[k] = fieldPrefix + src
		}
	}
	return &out
}

// decideAction: Ausführen (update bzw. create des Objects im Namen der Person) oder Verwerfen.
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
	if p.Guide != nil {
		return m.guideDecide(ctx, chat, nr, p, owner, d)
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
	action, in, verb := "update", map[string]any{"id": p.ID, "data": data}, "Ausgeführt"
	if p.New {
		action, in, verb = "create", map[string]any{"data": data}, "Angelegt"
	}
	resp, err := m.services.Call(ctx, p.Object, action, in)
	if err != nil {
		m.logDecision(ctx, p, "FEHLER", "Ausführen nicht möglich", err.Error())
		return sdk.Response{}, fmt.Errorf("%w: %s %s – %v", sdk.ErrInvalidArgument, p.Title, p.Label, err)
	}
	if p.New { // id des neuen Eintrags (für den Verlauf und das Protokoll)
		var rec map[string]any
		if sdk.Decode(resp.Payload, &rec) == nil {
			p.ID = firstOf(crud.Str(rec["_id"]), crud.Str(rec["id"]))
		}
	}
	if err := m.closeProposal(ctx, chat, nr, p, propDone, owner); err != nil {
		return sdk.Response{}, err
	}
	m.logDecision(ctx, p, "AUSGEFUEHRT", "Vorschlag ausgeführt von "+user, strings.Join(done, "\n"))
	return sdk.Response{Payload: map[string]any{"message": verb + ": " + p.Title + " " + p.Label + " – " + strings.Join(done, "; "), "open": open}}, nil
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
