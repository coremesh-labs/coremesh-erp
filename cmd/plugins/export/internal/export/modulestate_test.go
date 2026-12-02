package export

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"
)

// TestModuleState (0.22.0): Der Stand der Meldungen steht in der Startdatei des Teilnehmers;
// unverändert wird nicht neu geschrieben; antwortet das Fachmodul nicht, gilt der letzte
// Stand; neue Kennungen gehen einmal als Push an sein Gerät, beim ersten Mal nur gemerkt.
func TestModuleState(t *testing.T) {
	e := faust(t)
	var got [][]byte
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		got = append(got, b)
		w.WriteHeader(http.StatusCreated)
	}))
	defer srv.Close()
	old := pushClient
	pushClient = srv.Client()
	defer func() { pushClient = old }()

	dir := filepath.Join(t.TempDir(), "ablage")
	e.m.cfg.KeyFile = filepath.Join(t.TempDir(), "keys", "master.key")
	e.at("2026-11-08")
	e.create(targetObject, map[string]any{"company_code": "1000", "code": "APP", "name": "Ablage der App", "kind": targetStore, "path": dir,
		"public_url": "https://faust.local:8443/files/ablage", "pwa_url": "https://faust.local:8443/app/"})
	r := e.create(participantObject, map[string]any{"company_code": "1000", "name": "Gretchen", "partner_id": "4712", "target": "APP"})
	e.create(partRoleObject, map[string]any{"company_code": "1000", "participant_id": r["participant_id"], "role_no": 1, "role": "MIETER"})
	dev := newDevice(t, dir, e.must(participantObject, "setup", map[string]any{"id": "1000|TN-2026-0001"}))
	pd := newPushDevice(t)
	abo, _ := json.Marshal(pd.sub(srv.URL + "/push/abc"))
	if _, err := e.m.db.Exec(e.ctx, "UPDATE export__device SET push_sub = ? WHERE participant_id = 'TN-2026-0001'", string(abo)); err != nil {
		t.Fatal(err)
	}
	type start struct {
		Fassung int
		Stand   map[string]map[string]struct {
			Meldungen []map[string]any
		}
	}
	read := func() start {
		t.Helper()
		var s start
		if _, err := dev.read("i/"+dev.link.Start, &s); err != nil {
			t.Fatal(err)
		}
		return s
	}
	answer := func(status string, push ...any) {
		e.h.status = map[string]any{"stand": map[string]any{"archiv_tage": 30, "meldungen": []any{map[string]any{"id": "g1", "status": status}}},
			"meldungen": append([]any{}, push...)}
	}
	msg := func(id string) map[string]any { return map[string]any{"id": id, "titel": "Erledigt: Fleck", "text": "Danke"} }

	e.m.storeTick(e.ctx) // Fachmodul antwortet nicht: ohne Stand
	if s := read(); len(s.Stand) != 0 {
		t.Fatalf("Stand ohne Antwort: %+v", s)
	}
	answer("VORGANG", msg("g1:VORGANG")) // erste Antwort: nur merken
	e.m.storeTick(e.ctx)
	s := read()
	if m := s.Stand["melden"]["MELDUNG"].Meldungen; len(m) != 1 || m[0]["status"] != "VORGANG" {
		t.Fatalf("Stand: %+v", s)
	}
	if len(got) != 0 {
		t.Fatalf("Push beim ersten Stand: %d", len(got))
	}
	if e.h.statusIn["participant_id"] != "TN-2026-0001" || e.h.statusIn["company_code"] != "1000" {
		t.Fatalf("Aufruf: %v", e.h.statusIn)
	}
	e.m.storeTick(e.ctx)
	if n := read().Fassung; n != s.Fassung {
		t.Fatalf("ohne Änderung neu geschrieben: %d → %d", s.Fassung, n)
	}
	saved := e.h.status
	e.h.status = nil // Fachmodul fällt aus: alles bleibt
	e.m.storeTick(e.ctx)
	if n := read(); n.Fassung != s.Fassung || len(n.Stand["melden"]["MELDUNG"].Meldungen) != 1 {
		t.Fatalf("Ausfall: %+v", n)
	}
	e.h.status = saved
	answer("ERLEDIGT", msg("g1:ERLEDIGT"))
	e.m.storeTick(e.ctx)
	e.m.storeTick(e.ctx)
	if n := read(); n.Stand["melden"]["MELDUNG"].Meldungen[0]["status"] != "ERLEDIGT" {
		t.Fatalf("neuer Stand: %+v", n)
	}
	if len(got) != 1 {
		t.Fatalf("Push: %d", len(got))
	}
	var p map[string]any
	if err := json.Unmarshal(pd.decrypt(t, got[0]), &p); err != nil || p["modul"] != "melden" || p["titel"] != "Erledigt: Fleck" {
		t.Fatalf("Push-Inhalt: %v %v", p, err)
	}
}
