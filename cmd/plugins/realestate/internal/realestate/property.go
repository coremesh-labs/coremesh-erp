package realestate

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/coremesh-labs/coremesh-erp/pkg/reportapi"
	"github.com/coremesh-labs/coremesh/pkg/sdk"
	"github.com/coremesh-labs/coremesh/pkg/sdk/crud"
)

// Objektdaten des Hauses für die Mieter-App (seit 0.6.0; Mieter_Modul_Konzept.txt):
//
//   - Building.exportProperty {id: BuKr|Gebäude, umfang, partner, dokumente} – objekt.json
//     (property/1): Gebäude mit Anschrift und Wirtschaftseinheit, Verwaltung (Partner des
//     Buchungskreises), Ansprechpartner und Notdienst aus den wirksamen Partnern des
//     Gebäudes (Rollen mit „in der Mieter-App“ bzw. „Notdienst“, Reihenfolge der Rollen),
//     Aushänge aus den Vorgängen (Process.notices; ohne Vorgangsmodul keine).
//
// Deterministisch: kein Erzeugungszeitpunkt; stand = letzte wirksame Änderung.

const (
	propertyContentType = "application/vnd.coremesh.property+json;v=1"
	propertySchema      = "property/1"
	propertyFile        = "objekt.json"
)

type propertyScope struct {
	Code  string   `json:"code"`
	Name  string   `json:"name"`
	Teile []string `json:"teile"`
}

func (s propertyScope) has(part string) bool {
	if len(s.Teile) == 0 {
		return true
	}
	for _, t := range s.Teile {
		if t == part {
			return true
		}
	}
	return false
}

func (m *Module) exportPropertyAction(ctx context.Context, req sdk.Request) (sdk.Response, error) {
	var in struct {
		ID        string        `json:"id"`
		Umfang    propertyScope `json:"umfang"`
		Dokumente []any         `json:"dokumente"`
	}
	if err := sdk.Decode(req.Payload, &in); err != nil {
		return sdk.Response{}, err
	}
	cc, id, ok := strings.Cut(in.ID, "|")
	if !ok || id == "" {
		return sdk.Response{}, crud.Invalid("Gebäude %q: <Buchungskreis>|<Gebäude> erwartet", in.ID)
	}
	if ok, err := sdk.CheckAccess(ctx, "Building", "read", cc); err != nil || !ok {
		return sdk.Response{}, fmt.Errorf("%w: keine Berechtigung für Building.read im Buchungskreis %s", sdk.ErrPermissionDenied, cc)
	}
	res, err := m.db.Query(ctx, `SELECT b.designation, COALESCE(b.street, ''), COALESCE(b.zip, ''), COALESCE(b.city, ''), b.entity_id, COALESCE(e.designation, '')
		FROM realestate__building b LEFT JOIN realestate__business_entity e ON e.company_code = b.company_code AND e.entity_id = b.entity_id
		WHERE b.company_code = ? AND b.building_id = ?`, cc, id)
	if err != nil {
		return sdk.Response{}, err
	}
	if len(res.Rows) == 0 {
		return sdk.Response{}, fmt.Errorf("%w: Gebäude %s im Buchungskreis %s", sdk.ErrNotFound, id, cc)
	}
	r := res.Rows[0]
	day := crud.KeyDate(ctx)
	if len(day) >= 10 {
		day = day[:10]
	} else {
		day = time.Now().Format(time.DateOnly)
	}
	stand := ""
	touch := func(d string) {
		if len(d) >= 10 && d[:10] <= day && d[:10] > stand {
			stand = d[:10]
		}
	}
	company := reportapi.Company(ctx, m.services, cc)
	entity := crud.Str(r[4])
	g := map[string]any{"id": id, "name": crud.Str(r[0]), "wirtschaftseinheit": map[string]any{"id": entity, "name": crud.Str(r[5])}}
	if a := compact(map[string]any{"strasse": crud.Str(r[1]), "plz": crud.Str(r[2]), "ort": crud.Str(r[3])}); a != nil {
		g["anschrift"] = a
	}
	data := map[string]any{"schema": propertySchema, "sprache": "de", "gebaeude": g,
		"quelle": map[string]any{"system": "coremesh", "buchungskreis": map[string]any{"code": cc, "name": crud.Str(company["name"])}}}
	if in.Umfang.Code != "" {
		data["umfang"] = map[string]any{"code": in.Umfang.Code, "name": in.Umfang.Name, "teile": in.Umfang.Teile}
	}
	if p, ok := company["partner"].(map[string]any); ok && in.Umfang.has("ansprechpartner") {
		if c := m.contactOf(ctx, crud.Str(p["id"])); c != nil {
			data["verwaltung"] = c // Partner des Buchungskreises
		}
	}
	if in.Umfang.has("ansprechpartner") || in.Umfang.has("notdienst") {
		flags, err := m.roleFlags(ctx, cc)
		if err != nil {
			return sdk.Response{}, err
		}
		ps, err := m.EffectivePartners(ctx, cc, id, day)
		if err != nil {
			return sdk.Response{}, err
		}
		contacts, emergency := []any{}, []any{}
		for _, p := range ps {
			f, ok := flags[p.Role]
			if !ok || p.Contract != "" {
				continue // nur Objektpartner, keine Vertragspartner (Mieter)
			}
			c := m.contactOf(ctx, p.Partner)
			if c == nil {
				continue
			}
			c["rolle"] = map[string]any{"code": p.Role, "name": p.RoleName}
			touch(p.ValidFrom)
			if f[0] && in.Umfang.has("ansprechpartner") {
				contacts = append(contacts, c)
			}
			if f[1] && in.Umfang.has("notdienst") {
				emergency = append(emergency, c)
			}
		}
		if in.Umfang.has("ansprechpartner") {
			data["ansprechpartner"] = contacts
		}
		if in.Umfang.has("notdienst") {
			data["notdienst"] = emergency
		}
	}
	if in.Umfang.has("hinweise") {
		hs := []any{}
		if resp, err := m.services.Call(ctx, "Process", "notices", map[string]any{"company_code": cc, "objects": []string{id, entity}, "date": day}); err == nil {
			var out struct {
				Items []any  `json:"items"`
				Stand string `json:"stand"`
			}
			if sdk.Decode(resp.Payload, &out) == nil {
				if out.Items != nil {
					hs = out.Items
				}
				touch(out.Stand)
			}
		}
		data["hinweise"] = hs
	}
	if stand == "" {
		stand = "1970-01-01"
	}
	data["stand"] = stand + "T00:00:00Z"
	if len(in.Dokumente) > 0 {
		data["dokumente"] = in.Dokumente
	}
	return sdk.Response{Payload: map[string]any{"content_type": propertyContentType, "name": propertyFile, "titel": "Haus " + crud.Str(r[0]),
		"datum": stand, "stand": data["stand"], "data": data}}, nil
}

// roleFlags: Rollen mit „in der Mieter-App“ bzw. „Notdienst“ → [Ansprechpartner, Notdienst].
func (m *Module) roleFlags(ctx context.Context, cc string) (map[string][2]bool, error) {
	res, err := m.db.Query(ctx, `SELECT role_code, tenant_app, emergency FROM realestate__partner_role WHERE company_code = ? AND is_active = ? AND (tenant_app = ? OR emergency = ?)`,
		cc, true, true, true)
	if err != nil {
		return nil, err
	}
	out := map[string][2]bool{}
	for _, r := range res.Rows {
		out[crud.Str(r[0])] = [2]bool{crud.AsBool(r[1]), crud.AsBool(r[2])}
	}
	return out, nil
}

// contactOf: Name, Telefon, Mobil, E-Mail eines Geschäftspartners (nil = nicht lesbar).
func (m *Module) contactOf(ctx context.Context, id string) map[string]any {
	p := reportapi.Partner(ctx, m.services, id)
	if p == nil {
		return nil
	}
	c := map[string]any{"name": crud.Str(p["name"])}
	if k, ok := p["contact"].(map[string]any); ok {
		phone, mobile := strings.TrimSpace(crud.Str(k["PHONE"])), strings.TrimSpace(crud.Str(k["MOBILE"]))
		if phone != "" {
			c["telefon"] = phone
		}
		if mobile != "" && mobile != phone {
			c["mobil"] = mobile
		}
		if s := strings.TrimSpace(crud.Str(k["EMAIL"])); s != "" {
			c["email"] = s
		}
	}
	return c
}

// compact: leere Texte weglassen; nil, wenn nichts bleibt.
func compact(in map[string]any) map[string]any {
	out := map[string]any{}
	for k, v := range in {
		if s := strings.TrimSpace(crud.Str(v)); s != "" {
			out[k] = s
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}
