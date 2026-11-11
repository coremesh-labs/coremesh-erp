// Package dashkit baut den Status eines Moduls (metamodel.DashboardResponse) aus
// gezählten Zeilen: eine Kachel je Gruppe (z. B. Bankkonto, Eingangsverzeichnis,
// Postfach) mit denselben Zahlen, die Summen für die Kachel der Startseite.
package dashkit

import (
	"context"
	"sort"
	"strings"

	"github.com/coremesh-labs/coremesh/pkg/sdk"
	"github.com/coremesh-labs/coremesh/pkg/sdk/metamodel"
)

// Figure beschreibt eine Zahl: Key ist der Schlüssel im Text-Katalog des Moduls
// ("<modul>.dashboard.<Key>"), Query der Filter der Liste zusätzlich zur Gruppe.
type Figure struct {
	Key   string
	Tone  string
	Query map[string]string
}

// Row ist eine gezählte Zeile: N Datensätze der Gruppe im Buchungskreis CC, die zu
// den Zahlen Figures zählen.
type Row struct {
	CC, Group, GroupName string
	Sort                 int64
	Figures              []string
	N                    int64
}

// Spec beschreibt das Dashboard eines Moduls.
type Spec struct {
	Module       string            // Namensraum des Moduls
	Texts        map[string]string // "<modul>.dashboard.<Key>" → deutscher Text
	Object       string            // Liste, in die Kacheln und Zahlen führen
	AccessObject string            // Recht <AccessObject>.read je Buchungskreis (leer = Object)
	GroupParam   string            // Filter der Liste für die Gruppe, z. B. "account_id"
	BaseQuery    map[string]string // Filter jeder Zahl und Kachel, z. B. status=INBOX
	Icon         string
	Figures      []Figure
}

// Label liefert Text und Übersetzungsschlüssel einer Beschriftung.
func (s Spec) Label(key string) (string, string) {
	k := s.Module + ".dashboard." + key
	return s.Texts[k], k
}

// NewFigure baut eine Zahl mit Beschriftung aus dem Text-Katalog.
func (s Spec) NewFigure(key string, n int64, tone, object string, query map[string]string) metamodel.DashboardFigure {
	label, k := s.Label(key)
	return metamodel.DashboardFigure{Label: label, LabelKey: k, Count: n, Tone: tone, Object: object, Query: query}
}

// Access prüft das Leserecht je Buchungskreis und merkt sich das Ergebnis.
type Access struct {
	ctx  context.Context
	seen map[string]bool
	Err  error
}

// NewAccess erzeugt die Prüfung für einen Aufruf.
func NewAccess(ctx context.Context) *Access { return &Access{ctx: ctx, seen: map[string]bool{}} }

// Read: darf der Benutzer object im Buchungskreis cc lesen?
func (a *Access) Read(object, cc string) bool {
	k := object + "|" + cc
	ok, seen := a.seen[k]
	if !seen {
		var err error
		if ok, err = sdk.CheckAccess(a.ctx, object, "read", cc); err != nil {
			a.Err, ok = err, false
		}
		a.seen[k] = ok
	}
	return ok
}

// Build zählt die Zeilen, die der Benutzer lesen darf: Summary = Summen je Zahl,
// Tiles = eine Kachel je Gruppe (nach Sort, dann Name).
func (s Spec) Build(ctx context.Context, rows []Row) (metamodel.DashboardResponse, error) {
	acc := NewAccess(ctx)
	object := s.AccessObject
	if object == "" {
		object = s.Object
	}
	type group struct {
		code, name string
		sort       int64
		n          map[string]int64
	}
	total := map[string]int64{}
	groups := map[string]*group{}
	for _, r := range rows {
		if !acc.Read(object, r.CC) {
			continue
		}
		g := groups[r.Group]
		if g == nil {
			g = &group{code: r.Group, name: r.GroupName, sort: r.Sort, n: map[string]int64{}}
			if g.name == "" {
				g.name = r.Group
			}
			groups[r.Group] = g
		}
		for _, f := range r.Figures {
			g.n[f] += r.N
			total[f] += r.N
		}
	}
	if acc.Err != nil {
		return metamodel.DashboardResponse{}, acc.Err
	}
	query := func(extra map[string]string, grp string) map[string]string {
		out := map[string]string{}
		for k, v := range s.BaseQuery {
			out[k] = v
		}
		for k, v := range extra {
			out[k] = v
		}
		if grp != "" && s.GroupParam != "" {
			out[s.GroupParam] = grp
		}
		return out
	}
	figures := func(n map[string]int64, grp string) []metamodel.DashboardFigure {
		out := make([]metamodel.DashboardFigure, 0, len(s.Figures))
		for _, f := range s.Figures {
			out = append(out, s.NewFigure(f.Key, n[f.Key], f.Tone, s.Object, query(f.Query, grp)))
		}
		return out
	}
	resp := metamodel.DashboardResponse{Summary: figures(total, "")}
	list := make([]*group, 0, len(groups))
	for _, g := range groups {
		list = append(list, g)
	}
	sort.Slice(list, func(i, j int) bool {
		if list[i].sort != list[j].sort {
			return list[i].sort < list[j].sort
		}
		return strings.ToLower(list[i].name) < strings.ToLower(list[j].name)
	})
	for _, g := range list {
		resp.Tiles = append(resp.Tiles, metamodel.DashboardTile{Key: g.code, Title: g.name, Icon: s.Icon, Object: s.Object,
			Query: query(nil, g.code), Figures: figures(g.n, g.code)})
	}
	return resp, nil
}
