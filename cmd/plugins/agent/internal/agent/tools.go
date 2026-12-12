package agent

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"sort"
	"strings"
	"unicode"

	"github.com/coremesh-labs/coremesh/pkg/sdk"
	"github.com/coremesh-labs/coremesh/pkg/sdk/crud"
	"github.com/coremesh-labs/coremesh/pkg/sdk/metamodel"
)

// Werkzeuge des Ausführers: allgemein, nicht je Object. Jeder Aufruf geht über den Host im
// Namen der fragenden Person – was sie in der Oberfläche nicht darf, darf der Agent nicht.
// Der Agent ruft nur lesende Aktionen (list, get, content) auf; ändern kann er nichts.

// domain: ein Modul mit seinen Arbeits-Objects (aus der Registry).
type domain struct {
	Name, Title, Description string
	Objects                  []domainObject
}

type domainObject struct{ Object, Title string }

// world: was ein Lauf von der Registry und den Freigaben braucht.
type world struct {
	domains  []domain          // Module im Blick, ohne gesperrte
	moduleOf map[string]string // Object → Modul
	blocked  []ruleRow
	hidden   map[string]bool
	seen     map[string]string    // „Object/id“ → Titel: kam in einem Werkzeugergebnis vor
	ftss     map[string][2]string // Nummer des Suchtreffers → Object, id des Datensatzes
	changes  []changeSpec         // was der Agent vorschlagen darf: ändern, anlegen (Freigaben)
	defs     map[string]*metamodel.ObjectDefinition
	options  map[string][]metamodel.Option // Object eines Verweises → Werte
}

type ruleRow struct{ Module, Object string }

func (m *Module) loadWorld(ctx context.Context, p *profile) (*world, error) {
	w := &world{moduleOf: map[string]string{}, hidden: map[string]bool{}, seen: map[string]string{}, ftss: map[string][2]string{},
		defs: map[string]*metamodel.ObjectDefinition{}, options: map[string][]metamodel.Option{}}
	res, err := m.db.Query(ctx, `SELECT module, object, effect, hidden_fields, change_fields FROM agent__rule WHERE is_active = ?`, true)
	if err != nil {
		return nil, err
	}
	var changeRules []changeRule
	for _, r := range res.Rows {
		if e := crud.Str(r[2]); e == effectChange || e == effectCreate {
			changeRules = append(changeRules, changeRule{Object: crud.Str(r[1]), Fields: crud.Str(r[4]), Create: e == effectCreate})
		}
		if crud.Str(r[2]) == effectBlocked {
			w.blocked = append(w.blocked, ruleRow{Module: crud.Str(r[0]), Object: crud.Str(r[1])})
		}
		for _, f := range splitList(strings.ToLower(crud.Str(r[3]))) {
			w.hidden[f] = true
		}
	}
	resp, err := m.services.Call(ctx, catalog, "ListModules", map[string]any{})
	if err != nil {
		return nil, fmt.Errorf("Module aus der Registry: %w", err)
	}
	var lm struct {
		Modules []struct {
			Name, Title, Description string
			Available                bool
			Customizing              []string
			Objects                  []struct {
				Object, Title, Menu string
				Available           bool
			}
		}
	}
	if err := sdk.Decode(resp.Payload, &lm); err != nil {
		return nil, err
	}
	for _, mod := range lm.Modules {
		for _, o := range mod.Objects {
			w.moduleOf[o.Object] = mod.Name
		}
		if !mod.Available || (len(p.Modules) > 0 && !slices.Contains(p.Modules, mod.Name)) || w.isBlocked(mod.Name, "") {
			continue
		}
		d := domain{Name: mod.Name, Title: mod.Title, Description: mod.Description}
		for _, o := range mod.Objects {
			if !o.Available || o.Menu == "settings" || slices.Contains(mod.Customizing, o.Object) || w.isBlocked(mod.Name, o.Object) {
				continue
			}
			d.Objects = append(d.Objects, domainObject{Object: o.Object, Title: o.Title})
		}
		if len(d.Objects) > 0 {
			w.domains = append(w.domains, d)
		}
	}
	sort.Slice(w.domains, func(i, j int) bool { return w.domains[i].Name < w.domains[j].Name })
	if p.Level != levelLocal {
		m.loadChanges(ctx, w, changeRules)
	}
	return w, nil
}

func (w *world) isBlocked(module, object string) bool {
	for _, b := range w.blocked {
		if (b.Module == "" || b.Module == module) && (b.Object == "" || b.Object == object) {
			if b.Object == "" || object != "" {
				return true
			}
		}
	}
	return false
}

func (w *world) domain(name string) *domain {
	for i := range w.domains {
		if w.domains[i].Name == name {
			return &w.domains[i]
		}
	}
	return nil
}

// allowed: darf der Agent das Object lesen? Die Suche immer, sonst die Objects der Module im
// Blick, die nicht gesperrt sind – auch außerhalb des Moduls des Schritts: von einer Mail
// zum Zähler, von einem Vorgang zum Dokument.
func (w *world) allowed(object string) error {
	if object == ftssObject {
		return nil
	}
	mod := w.moduleOf[object]
	if mod == "" {
		return fmt.Errorf("Object %q gibt es nicht", object)
	}
	if d := w.domain(mod); d == nil || !slices.ContainsFunc(d.Objects, func(o domainObject) bool { return o.Object == object }) {
		return fmt.Errorf("Object %s (Modul %s) ist für den Agenten nicht freigegeben", object, mod)
	}
	return nil
}

// definition: Metamodell eines Objects (Registry), je Lauf einmal gelesen; nil = unbekannt.
func (m *Module) definition(ctx context.Context, w *world, object string) *metamodel.ObjectDefinition {
	if d, ok := w.defs[object]; ok {
		return d
	}
	w.defs[object] = nil
	resp, err := m.services.Call(ctx, catalog, "GetDefinition", map[string]any{"object": object})
	if err != nil {
		return nil
	}
	var def struct {
		Definition metamodel.ObjectDefinition `json:"definition"`
		Available  bool                       `json:"available"`
	}
	if err := sdk.Decode(resp.Payload, &def); err != nil || !def.Available {
		return nil
	}
	w.defs[object] = &def.Definition
	return w.defs[object]
}

// --- die Werkzeuge ----------------------------------------------------------------------

// toolSearch: Suche über alle Unterlagen (Modul ftss) – Volltext und Bedeutung.
func (m *Module) toolSearch(ctx context.Context, w *world, text string, limit int) (string, []hit, error) {
	if strings.TrimSpace(text) == "" {
		return "", nil, errors.New("Suchtext fehlt")
	}
	resp, err := m.services.Call(ctx, ftssObject, "list", map[string]any{"q": text})
	if err != nil {
		return "", nil, err
	}
	var out struct{ Items []map[string]any }
	if err := sdk.Decode(resp.Payload, &out); err != nil {
		return "", nil, err
	}
	var hits []hit
	var b strings.Builder
	for _, it := range out.Items {
		if len(hits) >= limit {
			break
		}
		obj, key := crud.Str(it["open_object"]), crud.Str(it["entity_key"])
		if obj != "" && w.isBlocked(w.moduleOf[obj], obj) {
			continue
		}
		h := hit{Ftss: crud.Str(it["_id"]), Object: obj, ID: key, Title: crud.Str(it["title"]), Date: crud.Str(it["doc_date"]),
			Excerpt: crud.Str(it["excerpt"]), Found: crud.Str(it["found"])}
		hits = append(hits, h)
		w.see(h.Object, h.ID, h.Title)
		w.see(ftssObject, h.Ftss, h.Title)
		if h.Ftss != "" && h.Object != "" && h.ID != "" {
			w.ftss[h.Ftss] = [2]string{h.Object, h.ID}
		}
		fmt.Fprintf(&b, "- object=%s id=%s ftss=%s | %s | %s | %s\n", h.Object, h.ID, h.Ftss, h.Title, h.Date, clip(h.Excerpt, 200))
	}
	if len(hits) == 0 {
		return "keine Treffer", nil, nil
	}
	return b.String(), hits, nil
}

type hit struct{ Ftss, Object, ID, Title, Date, Excerpt, Found string }

// toolList: Übersicht eines Objects (Aktion list) mit Suchtext und Filtern
// („feld=wert; feld=wert“), höchstens limit Einträge, je Eintrag die Spalten der Übersicht.
func (m *Module) toolList(ctx context.Context, w *world, object, text, filter string, limit int) (string, error) {
	if err := w.allowed(object); err != nil {
		return "", err
	}
	def := m.definition(ctx, w, object)
	var can []string
	if def != nil {
		for _, f := range def.Filters {
			if !w.hidden[strings.ToLower(f)] {
				can = append(can, f)
			}
		}
	}
	q := map[string]any{}
	if strings.TrimSpace(text) != "" {
		q["q"] = text
	}
	for _, part := range strings.FieldsFunc(filter, func(r rune) bool { return r == ';' || r == '\n' }) {
		k, v, ok := strings.Cut(part, "=")
		k, v = strings.TrimSpace(k), strings.Trim(strings.TrimSpace(v), `"`)
		if k == "" && v == "" {
			continue
		}
		if !ok || !slices.Contains(can, k) {
			return "", fmt.Errorf("Filter %q geht bei %s nicht – möglich: %s (Form feld=wert; feld=wert)", strings.TrimSpace(part), object, firstOf(strings.Join(can, ", "), "keine"))
		}
		q[k] = v
	}
	items, note, err := m.listItems(ctx, object, q)
	if err != nil {
		return "", err
	}
	hint := ""
	if len(can) > 0 {
		hint = "(Filter möglich: " + strings.Join(can, ", ") + ")\n"
	}
	if len(items) == 0 {
		return "keine Einträge " + hint, nil
	}
	cols := listColumns(def)
	var b strings.Builder
	b.WriteString(note)
	for i, it := range items {
		if i >= limit {
			fmt.Fprintf(&b, "(%d weitere – Suchtext oder Filter genauer fassen)\n", len(items)-limit)
			break
		}
		id := crud.Str(it["_id"])
		title := crud.Str(it["_label"])
		if title == "" && def != nil && def.TitleField != "" {
			title = crud.Str(it[def.TitleField])
		}
		w.see(object, id, title)
		fmt.Fprintf(&b, "- id=%s | %s\n", id, compact(w, it, cols, 8, 80))
	}
	return b.String() + hint, nil
}

// listItems: Aktion list – und wo sie nichts findet, zwei Nachbesserungen, damit „keine
// Einträge“ stimmt: Filterwerte als volle id (2000|ZA0095) auf den letzten Teil gekürzt; ein
// Suchtext aus mehreren Wörtern (list sucht ihn am Stück) Wort für Wort, beste Treffer zuerst.
func (m *Module) listItems(ctx context.Context, object string, q map[string]any) ([]map[string]any, string, error) {
	call := func(q map[string]any) ([]map[string]any, error) {
		resp, err := m.services.Call(ctx, object, "list", q)
		if err != nil {
			return nil, err
		}
		var out struct{ Items []map[string]any }
		err = sdk.Decode(resp.Payload, &out)
		return out.Items, err
	}
	items, err := call(q)
	if err != nil || len(items) > 0 {
		return items, "", err
	}
	q = maps.Clone(q)
	short := false
	for k, v := range q {
		if i := strings.LastIndex(crud.Str(v), "|"); k != "q" && i >= 0 {
			q[k], short = crud.Str(v)[i+1:], true
		}
	}
	if short {
		if items, err = call(q); err != nil || len(items) > 0 {
			return items, "", err
		}
	}
	var words []string
	for _, x := range strings.FieldsFunc(crud.Str(q["q"]), func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsDigit(r) }) {
		if len([]rune(x)) >= 4 && !slices.Contains(words, x) && len(words) < maxWords {
			words = append(words, x)
		}
	}
	if len(words) == 0 || len(words) == 1 && words[0] == crud.Str(q["q"]) {
		return nil, "", nil
	}
	hits := map[string]int{}
	for _, word := range words {
		q["q"] = word
		found, err := call(q)
		if err != nil {
			return nil, "", err
		}
		for _, it := range found {
			id := crud.Str(it["_id"])
			if hits[id]++; hits[id] == 1 {
				items = append(items, it)
			}
		}
	}
	slices.SortStableFunc(items, func(a, b map[string]any) int { return hits[crud.Str(b["_id"])] - hits[crud.Str(a["_id"])] })
	if len(items) == 0 {
		return nil, "", nil
	}
	return items, "(kein Eintrag mit dem ganzen Suchtext – Treffer nach einzelnen Wörtern, beste zuerst)\n", nil
}

const maxWords = 8

// listColumns: was die Übersicht der Oberfläche zeigt – Felder der mehrzeiligen Darstellung,
// sonst die Spalten; nil = unbekannt.
func listColumns(def *metamodel.ObjectDefinition) []string {
	if def == nil {
		return nil
	}
	var out []string
	add := func(keys ...string) {
		for _, k := range keys {
			if k != "" && !slices.Contains(out, k) {
				out = append(out, k)
			}
		}
	}
	add(def.TitleField)
	if l := def.ListLayout; l != nil {
		add(l.Lead...)
		for _, line := range l.Lines {
			add(line...)
		}
	}
	for _, f := range def.Fields {
		if f.Listable {
			add(f.Key)
		}
	}
	return out
}

// toolShow: ein Eintrag (Aktion get), vertrauliche Felder entfernt.
func (m *Module) toolShow(ctx context.Context, w *world, object, id string, maxChars int) (string, error) {
	if err := w.allowed(object); err != nil {
		return "", err
	}
	if strings.TrimSpace(id) == "" {
		return "", errors.New("id fehlt")
	}
	resp, err := m.services.Call(ctx, object, "get", map[string]any{"id": id})
	if err != nil {
		// Nummer ohne vorderen Teil (z. B. AF-2026-0001 statt 2000|AF-2026-0001): die
		// vollständige Nummer aus den bisherigen Ergebnissen des Laufs nehmen.
		full := w.fullID(object, id)
		if full == "" {
			return "", err
		}
		if resp, err = m.services.Call(ctx, object, "get", map[string]any{"id": full}); err != nil {
			return "", err
		}
		id = full
	}
	var rec map[string]any
	if err := sdk.Decode(resp.Payload, &rec); err != nil {
		return "", err
	}
	if r, ok := rec["record"].(map[string]any); ok {
		rec = r
	}
	w.see(object, id, crud.Str(rec["_label"]))
	if object == ftssObject { // Suchtreffer: der durchsuchte Text
		w.see(crud.Str(rec["open_object"]), crud.Str(rec["entity_key"]), crud.Str(rec["title"]))
		return clip(fmt.Sprintf("object=%s id=%s | %s | %s\n%s", rec["open_object"], rec["entity_key"], crud.Str(rec["title"]),
			crud.Str(rec["doc_date"]), crud.Str(rec["text"])), maxChars), nil
	}
	return clip(compact(w, rec, nil, 60, 400), maxChars) + m.related(ctx, w, object, id, rec), nil
}

// related: was zu dem Eintrag gehört (Abschnitte seiner Detailansicht) – mit dem Filter, der
// es liefert – und ob er eine Datei hat.
func (m *Module) related(ctx context.Context, w *world, object, id string, rec map[string]any) string {
	def := m.definition(ctx, w, object)
	if def == nil {
		return ""
	}
	var parts []string
	file := false
	for _, s := range def.Sections {
		file = file || s.Viewer
		rel := s.Relation
		if rel == nil || w.allowed(rel.Object) != nil {
			continue
		}
		var fs []string
		if len(rel.Match) == 0 {
			fs = append(fs, rel.ForeignKey+"="+id)
		}
		for _, sub := range slices.Sorted(maps.Keys(rel.Match)) {
			fs = append(fs, sub+"="+crud.Str(rec[rel.Match[sub]]))
		}
		for _, k := range slices.Sorted(maps.Keys(rel.Filter)) {
			fs = append(fs, k+"="+rel.Filter[k])
		}
		parts = append(parts, fmt.Sprintf("\n- %s: liste object=%s filter=%s", s.Title, rel.Object, strings.Join(fs, "; ")))
	}
	out := ""
	if file {
		out = "\nDer Eintrag hat eine Datei: ansehen mit object=" + object + " id=" + id
	}
	if len(parts) > 0 {
		out += "\nDazu gehört:" + strings.Join(parts, "")
	}
	return out
}

// compact: „Feld: Wert; …“ ohne interne und vertrauliche Felder, Werte gekürzt. cols: nur
// diese Felder in dieser Reihenfolge (nil = alle, alphabetisch). Schlüssel aus Katalogen
// stehen mit ihrer Bezeichnung: „status: WAIT (wartet auf Rückmeldung)“.
func compact(w *world, rec map[string]any, cols []string, maxFields, maxValue int) string {
	keys := cols
	if keys == nil {
		keys = slices.Sorted(maps.Keys(rec))
	}
	labels, _ := rec["_labels"].(map[string]any)
	var parts []string
	if l := crud.Str(rec["_label"]); l != "" {
		parts = append(parts, l)
	}
	for _, k := range keys {
		v := rec[k]
		if strings.HasPrefix(k, "_") || w.hidden[strings.ToLower(k)] || v == nil {
			continue
		}
		var s string
		switch x := v.(type) {
		case map[string]any, []any:
			continue // Unterlisten nicht
		default:
			s = strings.TrimSpace(fmt.Sprint(x))
		}
		if s == "" || s == "false" {
			continue
		}
		s = clip(strings.Join(strings.Fields(s), " "), maxValue)
		if l := crud.Str(labels[k]); l != "" && l != s {
			s += " (" + clip(l, 80) + ")"
		}
		parts = append(parts, k+": "+s)
		if len(parts) >= maxFields {
			break
		}
	}
	return strings.Join(parts, "; ")
}

func (w *world) see(object, id, title string) {
	if object == "" || id == "" {
		return
	}
	k := object + "/" + id
	if _, ok := w.seen[k]; !ok || w.seen[k] == "" {
		w.seen[k] = title
	}
}

func (w *world) wasSeen(object, id string) (string, bool) {
	t, ok := w.seen[object+"/"+id]
	return t, ok
}

// resolve: Fundstelle, wie das lokale Modell sie nennt, auf einen gesehenen Datensatz
// zurückführen – genau so gesehen; abgeschriebene Ergebniszeile („object=X id=Y ftss=Z“);
// Nummer des Suchtreffers statt der des Datensatzes; Kurznummer (AF-2026-0004 statt
// 2000|AF-2026-0004). Ohne Treffer: unverändert, ok = false.
func (w *world) resolve(object, id string) (string, string, string, bool) {
	object, id = strings.TrimSpace(object), strings.TrimSpace(id)
	if t, ok := w.wasSeen(object, id); ok {
		return object, id, t, true
	}
	if strings.Contains(id, "=") { // abgeschriebene Zeile eines Suchergebnisses
		var o, i, f string
		for _, part := range strings.Fields(id) {
			k, v, _ := strings.Cut(part, "=")
			switch k {
			case "object":
				o = v
			case "id":
				i = v
			case "ftss":
				f = v
			}
		}
		if i != "" {
			if t, ok := w.wasSeen(firstOf(o, object), i); ok {
				return firstOf(o, object), i, t, true
			}
		}
		if f != "" {
			id = f
		}
	}
	if x, ok := w.ftss[id]; ok && (object == "" || object == x[0] || object == ftssObject || !strings.Contains(id, "|")) {
		t, _ := w.wasSeen(x[0], x[1])
		return x[0], x[1], t, true
	}
	if k := w.fullID(object, id); k != "" {
		t, _ := w.wasSeen(object, k)
		return object, k, t, true
	}
	return object, id, "", false
}

// fullID: genau eine bisher gesehene Nummer des Objects, die auf „|id“ endet; sonst "".
func (w *world) fullID(object, id string) string {
	if id == "" || strings.Contains(id, "|") {
		return ""
	}
	found := ""
	for k := range w.seen {
		obj, key, ok := strings.Cut(k, "/")
		if ok && obj == object && strings.HasSuffix(key, "|"+id) {
			if found != "" && found != key {
				return "" // mehrdeutig
			}
			found = key
		}
	}
	return found
}
