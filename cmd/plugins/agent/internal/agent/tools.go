package agent

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sort"
	"strings"

	"github.com/coremesh-labs/coremesh/pkg/sdk"
	"github.com/coremesh-labs/coremesh/pkg/sdk/crud"
)

// Werkzeuge des Ausführers: allgemein, nicht je Object. Jeder Aufruf geht über den Host im
// Namen der fragenden Person – was sie in der Oberfläche nicht darf, darf der Agent nicht.
// Der Agent ruft nur lesende Aktionen (list, get) auf; ändern kann er nichts.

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
	changes  []changeSpec         // was der Agent zum Ändern vorschlagen darf (Freigaben)
}

type ruleRow struct{ Module, Object string }

func (m *Module) loadWorld(ctx context.Context, p *profile) (*world, error) {
	w := &world{moduleOf: map[string]string{}, hidden: map[string]bool{}, seen: map[string]string{}, ftss: map[string][2]string{}}
	res, err := m.db.Query(ctx, `SELECT module, object, effect, hidden_fields, change_fields FROM agent__rule WHERE is_active = ?`, true)
	if err != nil {
		return nil, err
	}
	var changeRules [][2]string // Object, Felder
	for _, r := range res.Rows {
		if crud.Str(r[2]) == effectChange {
			changeRules = append(changeRules, [2]string{crud.Str(r[1]), crud.Str(r[4])})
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

// allowed: darf ein Schritt im Modul dom das Object lesen? (Suche immer; sonst nur Objects
// des Moduls, nicht gesperrt.)
func (w *world) allowed(dom *domain, object string) error {
	if object == ftssObject {
		return nil
	}
	if dom == nil || !slices.ContainsFunc(dom.Objects, func(o domainObject) bool { return o.Object == object }) {
		mod := w.moduleOf[object]
		if mod == "" {
			var names []string
			if dom != nil {
				for _, o := range dom.Objects {
					names = append(names, o.Object)
				}
			}
			return fmt.Errorf("Object %q gibt es nicht – in diesem Modul: %s", object, firstOf(strings.Join(names, ", "), "nur suchen"))
		}
		return fmt.Errorf("Object %s gehört zum Modul %s, dieser Schritt arbeitet im Modul %s", object, mod, nameOf(dom))
	}
	return nil
}

func nameOf(d *domain) string {
	if d == nil {
		return "–"
	}
	return d.Name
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

// toolList: Übersicht eines Objects mit Suchtext (Aktion list), höchstens limit Einträge.
func (m *Module) toolList(ctx context.Context, w *world, dom *domain, object, text string, limit int) (string, error) {
	if err := w.allowed(dom, object); err != nil {
		return "", err
	}
	q := map[string]any{}
	if strings.TrimSpace(text) != "" {
		q["q"] = text
	}
	resp, err := m.services.Call(ctx, object, "list", q)
	if err != nil {
		return "", err
	}
	var out struct{ Items []map[string]any }
	if err := sdk.Decode(resp.Payload, &out); err != nil {
		return "", err
	}
	if len(out.Items) == 0 {
		return "keine Einträge", nil
	}
	var b strings.Builder
	for i, it := range out.Items {
		if i >= limit {
			fmt.Fprintf(&b, "(%d weitere – Suchtext genauer fassen)\n", len(out.Items)-limit)
			break
		}
		id := crud.Str(it["_id"])
		w.see(object, id, crud.Str(it["_label"]))
		fmt.Fprintf(&b, "- id=%s | %s\n", id, compact(w, it, 8, 60))
	}
	return b.String(), nil
}

// toolShow: ein Eintrag (Aktion get), vertrauliche Felder entfernt.
func (m *Module) toolShow(ctx context.Context, w *world, dom *domain, object, id string, maxChars int) (string, error) {
	if err := w.allowed(dom, object); err != nil {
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
	return clip(compact(w, rec, 60, 400), maxChars), nil
}

// compact: „Feld: Wert; …“ ohne interne und vertrauliche Felder, Werte gekürzt.
func compact(w *world, rec map[string]any, maxFields, maxValue int) string {
	keys := make([]string, 0, len(rec))
	for k := range rec {
		keys = append(keys, k)
	}
	sort.Strings(keys)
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
		parts = append(parts, k+": "+clip(strings.Join(strings.Fields(s), " "), maxValue))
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
