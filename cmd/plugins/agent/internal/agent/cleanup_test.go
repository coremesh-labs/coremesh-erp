package agent

import (
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/coremesh-labs/coremesh/pkg/sdk"
)

// oldChat: Gespräch mit einem Lauf, der einen Vorschlag ausgeführt hat.
func (e *env) oldChat(id int, updated time.Time, keep bool, user string) {
	e.t.Helper()
	ts := updated.UTC().Format(time.RFC3339)
	for _, q := range []struct {
		q string
		a []any
	}{
		{`INSERT INTO agent__chat (id, title, profile, user_id, status, keep, created_at, updated_at) VALUES (?, 'Titel', 'FRAGE', ?, ?, ?, ?, ?)`, []any{id, user, chatReady, keep, ts, ts}},
		{`INSERT INTO agent__run (id, profile, user_id, question, answer, result_json, status, cost_eur, started_at) VALUES (?, 'FRAGE', ?, 'Geheim?', 'Geheim.', '{}', 'FERTIG', 0.5, ?)`, []any{id * 10, user, ts}},
		{`INSERT INTO agent__message (chat, nr, role, text, created_at) VALUES (?, 1, 'SIE', 'Geheim?', ?)`, []any{id, ts}},
		{`INSERT INTO agent__message (chat, nr, role, text, run, created_at) VALUES (?, 2, 'AGENT', 'Geheim.', ?, ?)`, []any{id, id * 10, ts}},
		{`INSERT INTO agent__step (run, line_no, actor, kind, title, created_at) VALUES (?, 1, 'SYSTEM', 'PLAN', 'geheim', ?)`, []any{id * 10, ts}},
		{`INSERT INTO agent__step (run, line_no, actor, kind, title, created_at) VALUES (?, 2, 'SYSTEM', ?, 'Vorschlag ausgeführt', ?)`, []any{id * 10, stepExecuted, ts}},
		{`INSERT INTO agent__source (run, line_no, object, entry_id) VALUES (?, 1, 'Process', 'x')`, []any{id * 10}},
	} {
		if _, err := e.db.Exec(q.q, q.a...); err != nil {
			e.t.Fatal(err)
		}
	}
}

func (e *env) count(q string) string { e.t.Helper(); return fmt.Sprint(e.rows(q)[0][0]) }

// TestRemoveChat (0.6.0): weg sind alle Inhalte, es bleiben Kosten und ausgeführte Änderungen.
func TestRemoveChat(t *testing.T) {
	e := setup(t, nil)
	e.oldChat(1, time.Now(), true, "tester")
	e.oldChat(2, time.Now(), false, "tester")
	e.oldChat(3, time.Now(), false, "andere")

	e.db.Exec(`UPDATE agent__chat SET status = ? WHERE id = 1`, chatBusy)
	if _, err := e.call(chatObject, removeAction, map[string]any{"id": "1"}); !errors.Is(err, sdk.ErrFailedPrecondition) {
		t.Errorf("arbeitendes Gespräch: %v", err)
	}
	e.db.Exec(`UPDATE agent__chat SET status = ? WHERE id = 1`, chatReady)
	e.must(chatObject, removeAction, map[string]any{"id": "1"})
	for q, want := range map[string]string{
		`SELECT COUNT(*) FROM agent__chat`:                                                         "2",
		`SELECT COUNT(*) FROM agent__message WHERE chat = 1`:                                       "0",
		`SELECT COUNT(*) FROM agent__message`:                                                      "4",
		`SELECT COUNT(*) FROM agent__source`:                                                       "2",
		`SELECT COUNT(*) FROM agent__step WHERE run = 10`:                                          "1",
		`SELECT kind FROM agent__step WHERE run = 10`:                                              stepExecuted,
		`SELECT COUNT(*) FROM agent__step`:                                                         "5",
		`SELECT question FROM agent__run WHERE id = 10`:                                            "(Gespräch 1 gelöscht)",
		`SELECT COALESCE(answer, '-') || COALESCE(result_json, '-') FROM agent__run WHERE id = 10`: "--",
		`SELECT SUM(cost_eur) FROM agent__run`:                                                     "1.5",
	} {
		if got := e.count(q); got != want {
			t.Errorf("%s: %s statt %s", q, got, want)
		}
	}
	if _, err := e.call(chatObject, removeAction, map[string]any{"id": "1"}); !errors.Is(err, sdk.ErrNotFound) {
		t.Errorf("zweimal: %v", err)
	}

	// fremde Gespräche: weder öffnen noch aufbewahren noch löschen
	e.h.deny[profileObject+".update"] = true
	for action, p := range map[string]map[string]any{"get": {}, "update": {"data": map[string]any{"keep": true}}, removeAction: {}} {
		p["id"] = "3"
		if _, err := e.call(chatObject, action, p); err == nil {
			t.Errorf("fremdes Gespräch: %s möglich", action)
		}
	}
	for o, id := range map[string]string{messageObject: "3|1", stepObject: "30|1", sourceObject: "30|1", runObject: "30"} {
		if _, err := e.call(o, "get", map[string]any{"id": id}); !errors.Is(err, sdk.ErrPermissionDenied) {
			t.Errorf("%s %s einer anderen Person: %v", o, id, err)
		}
	}
	e.must(messageObject, "get", map[string]any{"id": "2|1"})
	e.must(chatObject, "update", map[string]any{"id": "2", "data": map[string]any{"keep": true}})
	if got := e.count(`SELECT COUNT(*) FROM agent__chat WHERE keep = 1 AND id = 2 AND title = 'Titel'`); got != "1" {
		t.Error("Aufbewahren nicht gespeichert")
	}
}

// TestCleanup: Frist der Einsatzstelle, Vorgabe 90 Tage, 0 = nie, Haken „Aufbewahren“.
func TestCleanup(t *testing.T) {
	day := 24 * time.Hour
	for name, c := range map[string]struct {
		days any
		want string
	}{"leer": {nil, "[2 3]"}, "0 = nie": {0, "[1 2 3]"}, "30 Tage": {30, "[2]"}} {
		e := setup(t, nil)
		e.db.Exec(`UPDATE agent__profile SET keep_days = ? WHERE code = 'FRAGE'`, c.days)
		e.oldChat(1, time.Now().Add(-100*day), false, "a")
		e.oldChat(2, time.Now().Add(-100*day), true, "b")
		e.oldChat(3, time.Now().Add(-80*day), false, "c")
		e.must(setupObject, cleanupAction, map[string]any{})
		var got []any
		for _, r := range e.rows(`SELECT id FROM agent__chat ORDER BY id`) {
			got = append(got, r[0])
		}
		if fmt.Sprint(got) != c.want {
			t.Errorf("%s: %v statt %s", name, got, c.want)
		}
	}
	// zwischen Auswahl und Löschen kam eine Nachricht: bleibt
	e := setup(t, nil)
	e.oldChat(1, time.Now(), false, "a")
	if ok, err := e.m.removeChat(e.ctx, 1, time.Now().Add(-day).UTC().Format(time.RFC3339)); ok || err != nil {
		t.Errorf("gelöscht trotz neuer Nachricht: %v %v", ok, err)
	}
	if _, err := e.call(profileObject, "update", map[string]any{"id": "FRAGE", "data": map[string]any{"code": "FRAGE", "name": "x", "level": levelFull, "keep_days": -1}}); err == nil {
		t.Error("negative Frist angenommen")
	}
}
