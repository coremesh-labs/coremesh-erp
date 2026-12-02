package export

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/coremesh-labs/coremesh/pkg/sdk"
	"github.com/coremesh-labs/coremesh/pkg/sdk/crud"
)

// Stand für Module (seit 0.22.0): Was ein Modul über den Rückkanal schickt, bekommt eine
// Antwort. Die Nachrichtenart nennt einen Systemaufruf („Stand für die App“, z. B.
// ProcessReport.appStatus); der Export ruft ihn beim Veröffentlichen je Teilnehmer:
//
//	{company_code, participant_id, partner_id, objects: [Objekte, die er in der App sieht]}
//	→ {stand: beliebig (JSON), meldungen: [{id, titel, text}]}
//
// Der Stand steht in der Startdatei (stand.<Modul>.<Nachrichtenart>), nur für diesen
// Teilnehmer lesbar. Neue Kennungen in meldungen gehen als Push an seine Geräte (beim ersten
// Mal nur gemerkt). Antwortet das Fachmodul nicht, gilt der zuletzt veröffentlichte Stand.

type moduleState map[string]map[string]json.RawMessage

// statusCall: Aufruf der Nachrichtenart; leer = Vorschlag der mitgelieferten Art, „-“ = keiner.
func (m *Module) statusCall(ctx context.Context, cc, art string) (obj, act string, err error) {
	r, err := m.one(ctx, "SELECT COALESCE(status_call, '') FROM export__message_type WHERE company_code = ? AND code = ? AND is_active = ?", cc, art, true)
	if err != nil || r == nil {
		return "", "", err
	}
	call := strings.TrimSpace(crud.Str(r[0]))
	if call == "" {
		for _, d := range msgTypeDefaults {
			if d["code"] == art {
				call = crud.Str(d["status_call"])
			}
		}
	}
	obj, act, ok := strings.Cut(call, ".")
	if !ok {
		return "", "", nil
	}
	return obj, act, nil
}

// moduleStateOf: Stand aller Module des Teilnehmers; merkt ihn und neue Push-Meldungen vor.
func (m *Module) moduleStateOf(ctx context.Context, cc, pid string, mods []*modRow, has map[string]bool, objects []string) (moduleState, error) {
	row, err := m.one(ctx, "SELECT COALESCE(module_state, ''), push_ids, COALESCE(push_pending, ''), COALESCE(partner_id, '') FROM export__participant WHERE company_code = ? AND participant_id = ?", cc, pid)
	if err != nil || row == nil {
		return nil, err
	}
	old, known, pending := moduleState{}, map[string][]string{}, []pushMsg{}
	_ = json.Unmarshal([]byte(crud.Str(row[0])), &old)
	_ = json.Unmarshal([]byte(crud.Str(row[1])), &known)
	_ = json.Unmarshal([]byte(crud.Str(row[2])), &pending)
	if objects == nil {
		objects = []string{}
	}
	out, ids := moduleState{}, map[string][]string{}
	for _, mr := range mods {
		if !has[mr.id] {
			continue
		}
		for _, art := range mr.back {
			obj, act, err := m.statusCall(ctx, cc, art)
			if err != nil {
				return nil, err
			}
			if obj == "" || act == "" {
				continue
			}
			key := mr.id + "." + art
			set := func(j json.RawMessage) {
				if out[mr.id] == nil {
					out[mr.id] = map[string]json.RawMessage{}
				}
				out[mr.id][art] = j
			}
			var ans struct {
				Stand     any       `json:"stand"`
				Meldungen []pushMsg `json:"meldungen"`
			}
			resp, err := m.services.Call(ctx, obj, act, map[string]any{"company_code": cc, "participant_id": pid, "partner_id": crud.Str(row[3]), "objects": objects})
			if err == nil {
				err = sdk.Decode(resp.Payload, &ans)
			}
			if err != nil || ans.Stand == nil { // der letzte Stand gilt weiter
				if err != nil && !errors.Is(err, sdk.ErrUnimplemented) {
					m.log.Warn("Stand für die App nicht gelesen", "participant", cc+"|"+pid, "call", obj+"."+act, "error", err)
				}
				if j, ok := old[mr.id][art]; ok {
					set(j)
				}
				if k, ok := known[key]; ok {
					ids[key] = k
				}
				continue
			}
			j, err := json.Marshal(ans.Stand)
			if err != nil {
				return nil, err
			}
			set(j)
			prev, seenBefore := known[key]
			seen := map[string]bool{}
			for _, k := range prev {
				seen[k] = true
			}
			ids[key] = []string{}
			for _, p := range ans.Meldungen {
				ids[key] = append(ids[key], p.ID)
				if seenBefore && !seen[p.ID] {
					p.Modul = mr.id
					pending = append(pending, p)
				}
			}
		}
	}
	js := func(v any, empty bool) any {
		if empty {
			return nil
		}
		b, _ := json.Marshal(v)
		return string(b)
	}
	_, err = m.db.Exec(ctx, "UPDATE export__participant SET module_state = ?, push_ids = ?, push_pending = ? WHERE company_code = ? AND participant_id = ?",
		js(out, len(out) == 0), js(ids, len(ids) == 0), js(pending, len(pending) == 0), cc, pid)
	if len(out) == 0 {
		out = nil
	}
	return out, err
}

// sendStatePushes: vorgemerkte Meldungen zum Stand an die Geräte des Teilnehmers – nach dem
// Schreiben der Startdateien, damit die App beim Antippen den neuen Stand findet.
func (m *Module) sendStatePushes(ctx context.Context, t *storeTgt) (int, error) {
	res, err := m.db.Query(ctx, "SELECT participant_id, push_pending FROM export__participant WHERE company_code = ? AND target = ? AND push_pending IS NOT NULL", t.cc, t.code)
	if err != nil || len(res.Rows) == 0 {
		return 0, err
	}
	subject, sent := pushSubject(t), 0
	for _, r := range res.Rows {
		pid := crud.Str(r[0])
		var pending []pushMsg
		_ = json.Unmarshal([]byte(crud.Str(r[1])), &pending)
		var notes []string
		if subject != "" && len(pending) > 0 {
			k, err := m.vapidKey(ctx, t.cc, t.code)
			if err != nil {
				return sent, err
			}
			devs, err := m.db.Query(ctx, `SELECT d.participant_id, d.device_no, d.push_sub FROM export__device d
				JOIN export__participant p ON p.company_code = d.company_code AND p.participant_id = d.participant_id
				WHERE d.company_code = ? AND d.participant_id = ? AND p.status = ? AND d.status = ? AND d.push_sub IS NOT NULL`, t.cc, pid, tnActive, devActive)
			if err != nil {
				return sent, err
			}
			if k != nil {
				n, nn := m.pushDevices(ctx, t, k, subject, devs.Rows, pending)
				sent, notes = sent+n, nn
			}
		}
		if len(notes) > 0 {
			m.log.Warn("Push zum Stand: "+strings.Join(notes, "; "), "participant", fmt.Sprintf("%s|%s", t.cc, pid))
		}
		if _, err := m.db.Exec(ctx, "UPDATE export__participant SET push_pending = NULL WHERE company_code = ? AND participant_id = ?", t.cc, pid); err != nil {
			return sent, err
		}
	}
	return sent, nil
}
