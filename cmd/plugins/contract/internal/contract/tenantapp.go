package contract

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/coremesh-labs/coremesh-erp/pkg/reportapi"
	"github.com/coremesh-labs/coremesh/pkg/sdk"
	"github.com/coremesh-labs/coremesh/pkg/sdk/crud"
)

// Mieter-App (seit 0.54.0; Mieter_Modul_Konzept.txt): Abrufe des Exports für die
// Sichtarten MIETER_VERTRAG (je Mietverhältnis) und MIETER_OBJEKT (je Gebäude).
//
//   - Contract.tenantKeys {company_code, params} – Mietverhältnisse (aktiv oder gekündigt)
//     der Vertragsarten „in der Mieter-App“ ohne Bezugsvertrag einer solchen Art:
//     {items:[{key, name, partner_id, from, to}]}.
//   - Contract.tenantBuildings {company_code, params} – Gebäude dieser Mietverhältnisse.
//   - Contract.exportTenant {id, umfang, partner, dokumente} – mieter.json (tenant/1);
//     welche Teile hinausgehen, bestimmt der Umfang (teile, jahre).
//   - Contract.participants {id} – Vertragspartner mit Rolle (Bezugsregel BETEILIGTE).
//   - Contract.buildingTenants {id: BuKr|Gebäude} – Partner der Mietverhältnisse im Gebäude.
//
// Seit 0.55.0: nennt die Sicht ein Gebäude (params.building_id), liefern tenantKeys und
// tenantBuildings nur dessen Mietverhältnisse bzw. nur dieses Gebäude (z. B. Haus für Haus einführen).
//
// Verträge mit Bezugsvertrag (z. B. Mietkaution → Mietvertrag) erscheinen im Teil
// „kaution“ ihres Mietverhältnisses, nicht als eigene Karte. Deterministisch: gleicher
// Stand ergibt dieselben Bytes (keine Erzeugungszeit; stand = letzte wirksame Änderung).

const (
	tenantContentType = "application/vnd.coremesh.tenant+json;v=1"
	tenantSchema      = "tenant/1"
	tenantFile        = "mieter.json"
	openEnd           = "9999-12-31"
)

// tenantScope: der Umfang aus dem Export (Teile und Zeitraum der Anpassungen).
type tenantScope struct {
	Code      string   `json:"code"`
	Name      string   `json:"name"`
	Teile     []string `json:"teile"`
	Jahre     int      `json:"jahre"`
	Dokumente bool     `json:"dokumente"`
}

func (s tenantScope) has(part string) bool {
	if len(s.Teile) == 0 {
		return true // kein Umfang gewählt: alles
	}
	for _, t := range s.Teile {
		if t == part {
			return true
		}
	}
	return false
}

func today(ctx context.Context) string {
	if d := crud.KeyDate(ctx); len(d) >= 10 {
		return d[:10]
	}
	return time.Now().Format(time.DateOnly)
}

// tenantContracts: Mietverhältnisse für die App (nicht Entwurf, ohne Bezug auf ein App-Mietverhältnis).
func (m *Module) tenantContracts(ctx context.Context, cc string) ([][]any, error) {
	res, err := m.db.Query(ctx, `SELECT k.contract_id, COALESCE(k.partner_id, ''), k.valid_from, k.valid_to, k.designation
		FROM contract__contract k JOIN contract__contract_type t ON t.company_code = k.company_code AND t.code = k.contract_type
		WHERE k.company_code = ? AND t.tenant_app = ? AND k.status <> ?
		AND NOT EXISTS (SELECT 1 FROM contract__contract p JOIN contract__contract_type pt ON pt.company_code = p.company_code AND pt.code = p.contract_type
			WHERE p.company_code = k.company_code AND p.contract_id = k.parent_contract_id AND pt.tenant_app = ?)
		ORDER BY k.contract_id`, cc, true, statusDraft, true)
	if err != nil {
		return nil, err
	}
	return res.Rows, nil
}

func (m *Module) checkRead(ctx context.Context, cc string) error {
	if ok, err := sdk.CheckAccess(ctx, "Contract", "get", cc); err != nil || !ok {
		return fmt.Errorf("%w: Verträge im Buchungskreis %s lesen", sdk.ErrPermissionDenied, cc)
	}
	return nil
}

// record: Datensatz eines anderen Moduls (nil = nicht lesbar).
func (m *Module) record(ctx context.Context, object, id string) map[string]any {
	resp, err := m.services.Call(ctx, object, "get", map[string]any{"id": id})
	if err != nil {
		return nil
	}
	var r map[string]any
	if sdk.Decode(resp.Payload, &r) != nil {
		return nil
	}
	return r
}

// tenantObject: Hauptobjekt am Stichtag, sonst das zuletzt zugeordnete.
func (m *Module) tenantObject(ctx context.Context, c *contractRow, day string) string {
	if id, err := m.mainObject(ctx, c, day); err == nil {
		return id
	}
	return m.text(ctx, `SELECT object_id FROM contract__object WHERE company_code = ? AND contract_id = ? ORDER BY valid_to DESC, is_main DESC, object_id LIMIT 1`,
		c.CompanyCode, c.ID)
}

// onlyBuilding: Gebäude aus den Angaben der Sicht (leer = alle).
func onlyBuilding(p map[string]any) string {
	params, _ := p["params"].(map[string]any)
	return strings.TrimSpace(crud.Str(params["building_id"]))
}

func (m *Module) tenantKeysAction(ctx context.Context, req sdk.Request) (sdk.Response, error) {
	p, _ := req.Payload.(map[string]any)
	cc := strings.TrimSpace(crud.Str(p["company_code"]))
	only := onlyBuilding(p)
	cache := map[string]string{}
	if err := m.checkRead(ctx, cc); err != nil {
		return sdk.Response{}, err
	}
	m.migrate(ctx)
	rows, err := m.tenantContracts(ctx, cc)
	if err != nil {
		return sdk.Response{}, err
	}
	day := today(ctx)
	items := []any{}
	for _, r := range rows {
		from, _ := crud.ParseDate(r[2])
		to, _ := crud.ParseDate(r[3])
		c := &contractRow{CompanyCode: cc, ID: crud.Str(r[0])}
		name := crud.Str(r[4])
		o := m.tenantObject(ctx, c, minStr(maxStr(day, from), to))
		if only != "" && (o == "" || m.buildingOf(ctx, cc, o, cache) != only) {
			continue
		}
		if o != "" {
			if ro := m.record(ctx, "RentObject", cc+"|"+o); ro != nil {
				name = firstNonEmpty(strings.TrimSpace(crud.Str(ro["designation"])), name)
			}
		}
		it := map[string]any{"key": c.ID, "name": name, "partner_id": crud.Str(r[1]), "from": from}
		if to != "" && to < openEnd {
			it["to"] = to
		}
		items = append(items, it)
	}
	return sdk.Response{Payload: map[string]any{"items": items}}, nil
}

// buildingOf: Gebäude eines Mietobjekts (leer, wenn nicht lesbar).
func (m *Module) buildingOf(ctx context.Context, cc, obj string, cache map[string]string) string {
	if b, ok := cache[obj]; ok {
		return b
	}
	b := ""
	if ro := m.record(ctx, "RentObject", cc+"|"+obj); ro != nil {
		b = strings.TrimSpace(crud.Str(ro["building_id"]))
	}
	cache[obj] = b
	return b
}

func (m *Module) tenantBuildingsAction(ctx context.Context, req sdk.Request) (sdk.Response, error) {
	p, _ := req.Payload.(map[string]any)
	cc := strings.TrimSpace(crud.Str(p["company_code"]))
	if err := m.checkRead(ctx, cc); err != nil {
		return sdk.Response{}, err
	}
	m.migrate(ctx)
	only := onlyBuilding(p)
	rows, err := m.tenantContracts(ctx, cc)
	if err != nil {
		return sdk.Response{}, err
	}
	type span struct{ from, to string }
	spans := map[string]*span{}
	cache := map[string]string{}
	for _, r := range rows {
		from, _ := crud.ParseDate(r[2])
		to, _ := crud.ParseDate(r[3])
		res, err := m.db.Query(ctx, `SELECT DISTINCT object_id FROM contract__object WHERE company_code = ? AND contract_id = ?`, cc, crud.Str(r[0]))
		if err != nil {
			return sdk.Response{}, err
		}
		for _, o := range res.Rows {
			b := m.buildingOf(ctx, cc, crud.Str(o[0]), cache)
			if b == "" || (only != "" && b != only) {
				continue
			}
			s := spans[b]
			if s == nil {
				spans[b] = &span{from, to}
				continue
			}
			s.from, s.to = minStr(s.from, from), maxStr(s.to, to)
		}
	}
	ids := make([]string, 0, len(spans))
	for b := range spans {
		ids = append(ids, b)
	}
	sort.Strings(ids)
	items := []any{}
	for _, b := range ids {
		name := b
		if r := m.record(ctx, "Building", cc+"|"+b); r != nil {
			name = firstNonEmpty(strings.TrimSpace(crud.Str(r["designation"])), b)
		}
		it := map[string]any{"key": b, "name": name, "from": spans[b].from}
		if spans[b].to != "" && spans[b].to < openEnd {
			it["to"] = spans[b].to
		}
		items = append(items, it)
	}
	return sdk.Response{Payload: map[string]any{"items": items}}, nil
}

// partnersOn: Vertragspartner am Stichtag (sonst die zuletzt gültigen).
func (m *Module) partnersOn(ctx context.Context, cc, id, day string) ([][]any, error) {
	q := `SELECT p.role_code, p.partner_id, COALESCE(r.name, p.role_code), p.valid_from, p.valid_to FROM contract__partner p
		LEFT JOIN contract__partner_role r ON r.company_code = p.company_code AND r.role_code = p.role_code
		WHERE p.company_code = ? AND p.contract_id = ? AND p.valid_from <= ? AND p.valid_to >= ? ORDER BY p.role_code, p.partner_id`
	res, err := m.db.Query(ctx, q, cc, id, day, day)
	if err != nil || len(res.Rows) > 0 {
		if err != nil {
			return nil, err
		}
		return res.Rows, nil
	}
	last := m.text(ctx, `SELECT MAX(valid_to) FROM contract__partner WHERE company_code = ? AND contract_id = ?`, cc, id)
	if last == "" {
		return nil, nil
	}
	last = last[:min(10, len(last))]
	res, err = m.db.Query(ctx, q, cc, id, last, last)
	if err != nil {
		return nil, err
	}
	return res.Rows, nil
}

func (m *Module) participantsAction(ctx context.Context, req sdk.Request) (sdk.Response, error) {
	p, _ := req.Payload.(map[string]any)
	c, err := m.contractOfID(ctx, crud.Str(p["id"]))
	if err != nil {
		return sdk.Response{}, err
	}
	if err := m.checkRead(ctx, c.CompanyCode); err != nil {
		return sdk.Response{}, err
	}
	rows, err := m.partnersOn(ctx, c.CompanyCode, c.ID, today(ctx))
	if err != nil {
		return sdk.Response{}, err
	}
	items := []any{}
	for _, r := range rows {
		items = append(items, map[string]any{"rolle": crud.Str(r[0]), "partner_id": crud.Str(r[1])})
	}
	return sdk.Response{Payload: map[string]any{"items": items, "partner_id": c.Partner}}, nil
}

func (m *Module) buildingTenantsAction(ctx context.Context, req sdk.Request) (sdk.Response, error) {
	p, _ := req.Payload.(map[string]any)
	cc, b, ok := strings.Cut(crud.Str(p["id"]), "|")
	if !ok || b == "" {
		return sdk.Response{}, crud.Invalid("Gebäude %q: <Buchungskreis>|<Gebäude> erwartet", crud.Str(p["id"]))
	}
	if err := m.checkRead(ctx, cc); err != nil {
		return sdk.Response{}, err
	}
	m.migrate(ctx)
	rows, err := m.tenantContracts(ctx, cc)
	if err != nil {
		return sdk.Response{}, err
	}
	day := today(ctx)
	cache := map[string]string{}
	seen := map[string]bool{}
	items := []any{}
	for _, r := range rows {
		to, _ := crud.ParseDate(r[3])
		if to != "" && to < day {
			continue // beendet: kein Zugriff mehr auf das Haus
		}
		id := crud.Str(r[0])
		res, err := m.db.Query(ctx, `SELECT DISTINCT object_id FROM contract__object WHERE company_code = ? AND contract_id = ? AND valid_to >= ?`, cc, id, day)
		if err != nil {
			return sdk.Response{}, err
		}
		in := false
		for _, o := range res.Rows {
			if m.buildingOf(ctx, cc, crud.Str(o[0]), cache) == b {
				in = true
				break
			}
		}
		if !in {
			continue
		}
		ps, err := m.partnersOn(ctx, cc, id, day)
		if err != nil {
			return sdk.Response{}, err
		}
		for _, x := range ps {
			k := crud.Str(x[0]) + "|" + crud.Str(x[1])
			if !seen[k] {
				seen[k] = true
				items = append(items, map[string]any{"rolle": crud.Str(x[0]), "partner_id": crud.Str(x[1])})
			}
		}
	}
	return sdk.Response{Payload: map[string]any{"items": items}}, nil
}

// exportTenantAction: mieter.json (tenant/1) eines Mietverhältnisses.
func (m *Module) exportTenantAction(ctx context.Context, req sdk.Request) (sdk.Response, error) {
	var in struct {
		ID        string      `json:"id"`
		Umfang    tenantScope `json:"umfang"`
		Partner   string      `json:"partner"`
		Dokumente []any       `json:"dokumente"`
	}
	if err := sdk.Decode(req.Payload, &in); err != nil {
		return sdk.Response{}, err
	}
	c, err := m.contractOfID(ctx, in.ID)
	if err != nil {
		return sdk.Response{}, err
	}
	if err := m.checkRead(ctx, c.CompanyCode); err != nil {
		return sdk.Response{}, err
	}
	m.migrate(ctx)
	t := &tenantDoc{m: m, c: c, s: in.Umfang, day: today(ctx)}
	if c.ValidTo != "" && t.day > c.ValidTo {
		t.day = c.ValidTo // beendet: Stand zum Vertragsende
	}
	if t.day < c.ValidFrom {
		t.day = c.ValidFrom // noch nicht begonnen: Stand zum Beginn
	}
	t.dec = m.currencyDecimals(ctx, c.Currency)
	data, err := t.build(ctx)
	if err != nil {
		return sdk.Response{}, err
	}
	if in.Umfang.Dokumente && len(in.Dokumente) > 0 {
		data["dokumente"] = in.Dokumente
	}
	title := "Mietverhältnis " + c.ID
	if mo, ok := data["mietobjekt"].(map[string]any); ok && crud.Str(mo["bezeichnung"]) != "" {
		title = "Mietverhältnis " + crud.Str(mo["bezeichnung"])
	}
	return sdk.Response{Payload: map[string]any{"content_type": tenantContentType, "name": tenantFile, "titel": title,
		"datum": crud.Str(data["stand"])[:10], "stand": data["stand"], "partner": c.Partner, "data": data}}, nil
}

// tenantDoc: Aufbau von mieter.json.
type tenantDoc struct {
	m     *Module
	c     *contractRow
	s     tenantScope
	day   string
	dec   int
	stand string // letzte wirksame Änderung (JJJJ-MM-TT)
}

func (t *tenantDoc) touch(d string) {
	if len(d) >= 10 && d[:10] <= t.day && d[:10] > t.stand {
		t.stand = d[:10]
	}
}

func (t *tenantDoc) money(minor int64) map[string]any {
	return map[string]any{"betrag": formatAmount(minor, t.dec), "waehrung": firstNonEmpty(t.c.Currency, "EUR")}
}

func (t *tenantDoc) build(ctx context.Context) (map[string]any, error) {
	m, c := t.m, t.c
	cc := c.CompanyCode
	t.touch(c.ValidFrom)
	if ch := m.text(ctx, `SELECT changed_at FROM contract__contract WHERE company_code = ? AND contract_id = ?`, cc, c.ID); ch != "" {
		t.touch(ch)
	}
	company := reportapi.Company(ctx, m.services, cc)
	data := map[string]any{"schema": tenantSchema, "sprache": "de",
		"quelle": map[string]any{"system": "coremesh", "buchungskreis": map[string]any{"code": cc, "name": crud.Str(company["name"])}}}
	if t.s.Code != "" {
		data["umfang"] = map[string]any{"code": t.s.Code, "name": t.s.Name, "teile": t.s.Teile}
	}
	// Vertrag
	typeName := m.text(ctx, `SELECT name FROM contract__contract_type WHERE company_code = ? AND code = ?`, cc, c.Type)
	v := map[string]any{"nummer": c.ID, "bezeichnung": c.Designation, "art": map[string]any{"code": c.Type, "name": firstNonEmpty(typeName, c.Type)},
		"beginn": c.ValidFrom, "status": statusName(c.Status)}
	if c.ValidTo != "" && c.ValidTo < openEnd {
		v["ende"] = c.ValidTo
	}
	if c.Status == statusTerminated {
		if r, err := m.db.Query(ctx, `SELECT notice_received FROM contract__contract WHERE company_code = ? AND contract_id = ?`, cc, c.ID); err == nil && len(r.Rows) > 0 {
			if d, _ := crud.ParseDate(r.Rows[0][0]); d != "" {
				v["kuendigung"] = map[string]any{"eingang": d, "zum": c.ValidTo}
			}
		}
	}
	data["vertrag"] = v
	// Mieter
	ps, err := m.partnersOn(ctx, cc, c.ID, t.day)
	if err != nil {
		return nil, err
	}
	var mieter []any
	for _, p := range ps {
		t.touch(dateOf(p[3]))
		mieter = append(mieter, map[string]any{"name": m.partnerName(ctx, crud.Str(p[1])), "rolle": map[string]any{"code": crud.Str(p[0]), "name": crud.Str(p[2])}})
	}
	data["mieter"] = orEmpty(mieter)
	// Mietobjekt und Haus
	if obj := m.tenantObject(ctx, c, t.day); obj != "" {
		if ro := m.record(ctx, "RentObject", cc+"|"+obj); ro != nil {
			mo := map[string]any{"id": obj, "bezeichnung": strings.TrimSpace(crud.Str(ro["designation"]))}
			for _, f := range [][3]string{{"floor", "Floor", "geschoss"}, {"location", "Location", "lage"}, {"usage_type", "UsageType", "nutzung"}} {
				if code := strings.TrimSpace(crud.Str(ro[f[0]])); code != "" {
					name := code
					if r := m.record(ctx, f[1], cc+"|"+code); r != nil {
						name = firstNonEmpty(strings.TrimSpace(crud.Str(r["name"])), code)
					}
					mo[f[2]] = map[string]any{"code": code, "name": name}
				}
			}
			if a := strings.TrimSpace(crud.Str(ro["total_area"])); a != "" && a != "0" {
				mo["flaeche"] = map[string]any{"wert": a, "art": strings.TrimSpace(crud.Str(ro["area_type"])), "einheit": "m²"}
			}
			data["mietobjekt"] = mo
			if b := strings.TrimSpace(crud.Str(ro["building_id"])); b != "" {
				g := map[string]any{"id": b}
				if br := m.record(ctx, "Building", cc+"|"+b); br != nil {
					g["name"] = strings.TrimSpace(crud.Str(br["designation"]))
					g["anschrift"] = compactMap(map[string]any{"strasse": strings.TrimSpace(crud.Str(br["street"])),
						"plz": strings.TrimSpace(crud.Str(br["zip"])), "ort": strings.TrimSpace(crud.Str(br["city"]))})
				}
				data["objekt"] = map[string]any{"gebaeude": g}
			}
		}
	}
	if t.s.has("konditionen") {
		k, err := t.conditions(ctx, t.day)
		if err != nil {
			return nil, err
		}
		data["konditionen"] = k
	}
	if t.s.has("anpassungen") {
		a, err := t.adjustments(ctx)
		if err != nil {
			return nil, err
		}
		data["anpassungen"] = orEmpty(a)
	}
	if t.s.has("zahlung") {
		data["zahlung"] = t.payment(ctx, company)
	}
	if t.s.has("kaution") {
		k, err := t.deposits(ctx)
		if err != nil {
			return nil, err
		}
		data["kaution"] = orEmpty(k)
	}
	if t.stand == "" {
		t.stand = "1970-01-01"
	}
	data["stand"] = t.stand + "T00:00:00Z"
	return data, nil
}

func statusName(code string) map[string]any {
	for _, o := range statusOptions {
		if o.Value == code {
			return map[string]any{"code": code, "name": o.Label}
		}
	}
	return map[string]any{"code": code, "name": code}
}

func frequencyName(code string) map[string]any {
	return map[string]any{"code": code, "name": frequencyText(code)}
}

// condLine: laufende Positionen am Stichtag mit Betrag (ohne einmalige).
type condLine struct {
	key, code, name, freq, from string
	amount                      int64
}

func (t *tenantDoc) lines(ctx context.Context, day string) ([]condLine, error) {
	pos, deps, _, err := t.m.positions(ctx, t.c, day)
	if err != nil {
		return nil, err
	}
	res, err := t.m.db.Query(ctx, `SELECT condition_type, COALESCE(object_id, ''), position, frequency, valid_from FROM contract__condition
		WHERE company_code = ? AND contract_id = ? AND valid_from <= ? AND valid_to >= ?`, t.c.CompanyCode, t.c.ID, day, day)
	if err != nil {
		return nil, err
	}
	meta := map[string][2]string{}
	for _, r := range res.Rows {
		from, _ := crud.ParseDate(r[4])
		meta[fmt.Sprint(crud.Str(r[0]), "|", crud.Str(r[1]), "|", toInt(r[2]))] = [2]string{crud.Str(r[3]), from}
	}
	var out []condLine
	main := ""
	for _, p := range pos {
		k := fmt.Sprint(p.ConditionType, "|", p.Object, "|", p.Position)
		mt, ok := meta[k]
		if !ok || monthsPer[mt[0]] == 0 {
			continue
		}
		if main == "" {
			main = mt[0]
		}
		out = append(out, condLine{key: k, code: p.ConditionType, name: p.Name, freq: mt[0], from: mt[1], amount: p.Amount})
	}
	for _, d := range deps {
		if d.Dependent.Effect == "SHARE" || d.Amount == 0 {
			continue
		}
		out = append(out, condLine{key: "dep|" + d.Dependent.Code, code: d.Dependent.Code, name: d.Dependent.Name, freq: main, amount: d.Amount})
	}
	return out, nil
}

func (t *tenantDoc) conditions(ctx context.Context, day string) (map[string]any, error) {
	ls, err := t.lines(ctx, day)
	if err != nil {
		return nil, err
	}
	items := []any{}
	for _, l := range ls {
		t.touch(l.from)
		it := map[string]any{"art": map[string]any{"code": l.code, "name": l.name}, "rhythmus": frequencyName(l.freq)}
		for k, v := range t.money(l.amount) {
			it[k] = v
		}
		if l.from != "" {
			it["ab"] = l.from
		}
		items = append(items, it)
	}
	out := map[string]any{"stichtag": day, "positionen": items}
	gs, _, err := t.m.payGroups(ctx, t.c, day)
	if err != nil {
		return nil, err
	}
	var sums []any
	for _, g := range gs {
		s := map[string]any{"rhythmus": frequencyName(g.Frequency), "faellig": dueDayText(g)}
		for k, v := range t.money(g.Amount) {
			s[k] = v
		}
		sums = append(sums, s)
	}
	out["summen"] = orEmpty(sums)
	return out, nil
}

// adjustments: Änderungen der laufenden Zahlung mit Datum – im Zeitraum des Umfangs
// (jahre; 0 = alle) und künftige, soweit schon erfasst. Wechseltage: Beginn einer
// Kondition bzw. der Tag nach ihrem Ende.
func (t *tenantDoc) adjustments(ctx context.Context) ([]any, error) {
	since := t.c.ValidFrom
	if t.s.Jahre > 0 {
		if d, err := time.Parse(time.DateOnly, t.day); err == nil {
			since = maxStr(since, d.AddDate(-t.s.Jahre, 0, 0).Format(time.DateOnly))
		}
	}
	end := firstNonEmpty(t.c.ValidTo, openEnd)
	res, err := t.m.db.Query(ctx, `SELECT valid_from, valid_to FROM contract__condition WHERE company_code = ? AND contract_id = ?`, t.c.CompanyCode, t.c.ID)
	if err != nil {
		return nil, err
	}
	days := map[string]bool{}
	add := func(d string) {
		if d != "" && d > t.c.ValidFrom && d >= since && d <= end {
			days[d] = true
		}
	}
	for _, r := range res.Rows {
		from, _ := crud.ParseDate(r[0])
		to, _ := crud.ParseDate(r[1])
		add(from)
		if to != "" && to < end {
			add(addDays(to, 1))
		}
	}
	list := make([]string, 0, len(days))
	for d := range days {
		list = append(list, d)
	}
	sort.Sort(sort.Reverse(sort.StringSlice(list))) // neueste zuerst
	var out []any
	for _, d := range list {
		a, err := t.change(ctx, d)
		if err != nil {
			return nil, err
		}
		if a != nil {
			out = append(out, a)
		}
	}
	return out, nil
}

// change: Unterschied der laufenden Positionen zwischen Vortag und Tag; nil = keiner.
func (t *tenantDoc) change(ctx context.Context, at string) (map[string]any, error) {
	before, err := t.lines(ctx, addDays(at, -1))
	if err != nil {
		return nil, err
	}
	after, err := t.lines(ctx, at)
	if err != nil {
		return nil, err
	}
	type pair struct {
		name, code string
		old, new   int64
		hadOld     bool
		hasNew     bool
	}
	byKey := map[string]*pair{}
	var order []string
	for _, l := range before {
		if byKey[l.key] == nil {
			byKey[l.key] = &pair{name: l.name, code: l.code}
			order = append(order, l.key)
		}
		byKey[l.key].old += l.amount
		byKey[l.key].hadOld = true
	}
	for _, l := range after {
		if byKey[l.key] == nil {
			byKey[l.key] = &pair{name: l.name, code: l.code}
			order = append(order, l.key)
		}
		byKey[l.key].new += l.amount
		byKey[l.key].hasNew = true
	}
	var pos []any
	var oldSum, newSum int64
	for _, k := range order {
		p := byKey[k]
		oldSum, newSum = oldSum+p.old, newSum+p.new
		if p.old == p.new && p.hadOld == p.hasNew {
			continue
		}
		pos = append(pos, map[string]any{"art": map[string]any{"code": p.code, "name": p.name},
			"alt": formatAmount(p.old, t.dec), "neu": formatAmount(p.new, t.dec)})
	}
	if len(pos) == 0 {
		return nil, nil
	}
	t.touch(at)
	return map[string]any{"ab": at, "positionen": pos, "summe_alt": formatAmount(oldSum, t.dec), "summe_neu": formatAmount(newSum, t.dec),
		"waehrung": firstNonEmpty(t.c.Currency, "EUR"), "kuenftig": at > t.day}, nil
}

// payment: Zahlweg, Empfänger und Bankverbindung des Buchungskreises, Verwendungszweck.
func (t *tenantDoc) payment(ctx context.Context, company map[string]any) map[string]any {
	m, c := t.m, t.c
	out := map[string]any{"verwendungszweck": m.contractPurpose(ctx, c)}
	res, err := m.db.Query(ctx, `SELECT w.code, w.name, w.uses_mandate, w.standing_order, w.self_transfer, COALESCE(k.mandate_ref, '')
		FROM contract__contract k JOIN contract__payment_method w ON w.company_code = k.company_code AND w.code = k.payment_method
		WHERE k.company_code = ? AND k.contract_id = ?`, c.CompanyCode, c.ID)
	if err == nil && len(res.Rows) > 0 {
		r := res.Rows[0]
		out["zahlweg"] = compactMap(map[string]any{"code": crud.Str(r[0]), "name": crud.Str(r[1]),
			"lastschrift": crud.AsBool(r[2]), "dauerauftrag": crud.AsBool(r[3]), "ueberweisung": crud.AsBool(r[4])})
		if crud.AsBool(r[2]) && crud.Str(r[5]) != "" {
			out["mandat"] = crud.Str(r[5])
		}
	}
	if p, ok := company["partner"].(map[string]any); ok {
		if bp := reportapi.Partner(ctx, m.services, crud.Str(p["id"])); bp != nil {
			out["empfaenger"] = crud.Str(bp["name"])
			if b, ok := bp["bank"].(map[string]any); ok && crud.Str(b["iban"]) != "" {
				out["empfaenger"] = firstNonEmpty(strings.TrimSpace(crud.Str(b["holder"])), crud.Str(bp["name"]))
				out["iban"] = groupIBAN(crud.Str(b["iban"]))
				if s := strings.TrimSpace(crud.Str(b["bic"])); s != "" {
					out["bic"] = s
				}
				if s := strings.TrimSpace(crud.Str(b["name"])); s != "" {
					out["bank"] = s
				}
			}
		}
	}
	if gs, _, err := m.payGroups(ctx, c, t.day); err == nil && len(gs) > 0 {
		g := gs[0]
		out["rhythmus"], out["faellig"] = frequencyName(g.Frequency), dueDayText(g)
		for k, v := range t.money(g.Amount) {
			out[k] = v
		}
	}
	return out
}

// deposits: Verträge mit Bezug auf dieses Mietverhältnis in der App (z. B. Mietkaution) und ihre Konditionen.
func (t *tenantDoc) deposits(ctx context.Context) ([]any, error) {
	m, cc := t.m, t.c.CompanyCode
	res, err := m.db.Query(ctx, `SELECT k.contract_id, k.contract_type, t.name, k.status, k.valid_from, k.valid_to, k.designation
		FROM contract__contract k JOIN contract__contract_type t ON t.company_code = k.company_code AND t.code = k.contract_type
		WHERE k.company_code = ? AND k.parent_contract_id = ? AND t.tenant_app = ? AND k.status <> ? ORDER BY k.valid_from, k.contract_id`,
		cc, t.c.ID, true, statusDraft)
	if err != nil {
		return nil, err
	}
	var out []any
	for _, r := range res.Rows {
		id := crud.Str(r[0])
		from, _ := crud.ParseDate(r[4])
		to, _ := crud.ParseDate(r[5])
		t.touch(from)
		d := map[string]any{"nummer": id, "bezeichnung": crud.Str(r[6]), "art": map[string]any{"code": crud.Str(r[1]), "name": crud.Str(r[2])},
			"status": statusName(crud.Str(r[3])), "beginn": from}
		if to != "" && to < openEnd {
			d["ende"] = to
		}
		cs, err := m.db.Query(ctx, `SELECT k.condition_type, t.name, k.amount, k.frequency, COALESCE(k.installments, 1), k.valid_from, COALESCE(k.condition_kind, '')
			FROM contract__condition k JOIN contract__condition_type t ON t.company_code = k.company_code AND t.code = k.condition_type
			WHERE k.company_code = ? AND k.contract_id = ? ORDER BY k.valid_from, t.sort_order, k.condition_type`, cc, id)
		if err != nil {
			return nil, err
		}
		var lines []any
		var total int64
		for _, x := range cs.Rows {
			a := toInt(x[2])
			if crud.Str(x[3]) == "ONCE" {
				total += a
			}
			l := map[string]any{"art": map[string]any{"code": crud.Str(x[0]), "name": crud.Str(x[1])}, "betrag": formatAmount(a, t.dec),
				"rhythmus": frequencyName(crud.Str(x[3])), "ab": dateOf(x[5])}
			if n := toInt(x[4]); n > 1 {
				l["raten"] = n
			}
			lines = append(lines, l)
		}
		d["positionen"] = orEmpty(lines)
		d["betrag"], d["waehrung"] = formatAmount(total, t.dec), firstNonEmpty(t.c.Currency, "EUR")
		out = append(out, d)
	}
	return out, nil
}

func orEmpty(v []any) []any {
	if v == nil {
		return []any{}
	}
	return v
}

// compactMap: leere Werte (""/false/nil) weglassen; nil, wenn nichts bleibt.
func compactMap(in map[string]any) map[string]any {
	out := map[string]any{}
	for k, v := range in {
		switch x := v.(type) {
		case nil:
		case string:
			if x != "" {
				out[k] = x
			}
		case bool:
			if x {
				out[k] = x
			}
		default:
			out[k] = v
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}
