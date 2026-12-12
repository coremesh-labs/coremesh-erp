package agent

// Gespräche löschen (seit 0.6.0): von Hand („Löschen …“) oder selbsttätig, wenn ein Gespräch
// länger ruht als keep_days seiner Einsatzstelle und nicht „Aufbewahren“ trägt. Mit dem
// Gespräch verschwinden Nachrichten, Schritte, Fundstellen und die Texte der Läufe; vom Lauf
// bleiben Zeit, Token und Kosten (Budget, Auswertung) und die ausgeführten Änderungen.

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/coremesh-labs/coremesh/pkg/sdk"
	"github.com/coremesh-labs/coremesh/pkg/sdk/crud"
)

const (
	setupObject   = "AgentSetup" // Service für den Zeitgeber
	cleanupAction = "cleanup"
	removeAction  = "remove"

	defaultKeepDays = 90
	cleanupEvery    = 6 * time.Hour
	cleanupFirst    = 2 * time.Minute

	stepExecuted = "AUSGEFUEHRT" // Schritt: Vorschlag ausgeführt (logDecision) – bleibt
)

// ownRecord: Läufe und Gespräche öffnet und ändert nur die eigene Person (oder wer
// Einsatzstellen pflegen darf) – wie ownRuns in der Übersicht.
func (m *Module) ownRecord(ctx context.Context, _ string, rec crud.Record) error {
	w, a, _, err := m.ownRuns(ctx)
	if err != nil || w == "" {
		return err
	}
	if crud.Str(rec["user_id"]) != crud.Str(a[0]) {
		return fmt.Errorf("%w: gehört einer anderen Person", sdk.ErrPermissionDenied)
	}
	return nil
}

// ownChild: dasselbe für Nachrichten, Schritte und Fundstellen – über Gespräch bzw. Lauf (key).
func (m *Module) ownChild(key, table string) func(context.Context, string, crud.Record) error {
	return func(ctx context.Context, action string, rec crud.Record) error {
		res, err := m.db.Query(ctx, `SELECT user_id FROM `+table+` WHERE id = ?`, rec[key])
		if err != nil {
			return err
		}
		if len(res.Rows) == 0 {
			return nil
		}
		return m.ownRecord(ctx, action, crud.Record{"user_id": res.Rows[0][0]})
	}
}

// chatRemoveAction: „Löschen …“.
func (m *Module) chatRemoveAction(ctx context.Context, req sdk.Request) (sdk.Response, error) {
	d := flat(req.Payload)
	id, err := strconv.ParseInt(strings.TrimSpace(crud.Str(d["id"])), 10, 64)
	if err != nil {
		return sdk.Response{}, fmt.Errorf("%w: Gespräch %q", sdk.ErrInvalidArgument, d["id"])
	}
	if _, err := m.ownChat(ctx, id); err != nil {
		return sdk.Response{}, err
	}
	ok, err := m.removeChat(ctx, id, "")
	if err != nil {
		return sdk.Response{}, err
	}
	if !ok {
		return sdk.Response{}, fmt.Errorf("%w: Der Agent arbeitet noch – erst „Anhalten“", sdk.ErrFailedPrecondition)
	}
	return sdk.Response{Payload: map[string]any{"message": "Gespräch gelöscht"}}, nil
}

// removeChat löscht ein Gespräch; false = es arbeitet gerade (oder before ist gesetzt und es
// gab inzwischen eine Nachricht bzw. den Haken „Aufbewahren“).
func (m *Module) removeChat(ctx context.Context, id int64, before string) (bool, error) {
	done := false
	err := m.db.InTx(ctx, nil, func(ctx context.Context) error {
		q, args := `DELETE FROM agent__chat WHERE id = ? AND status <> ?`, []any{id, chatBusy}
		if before != "" {
			q, args = q+` AND updated_at < ? AND COALESCE(keep, ?) = ?`, append(args, before, false, false)
		}
		res, err := m.db.Exec(ctx, q, args...)
		if err != nil || res.RowsAffected == 0 {
			return err
		}
		const runs = `(SELECT run FROM agent__message WHERE chat = ? AND run IS NOT NULL)`
		for _, x := range []struct {
			q string
			a []any
		}{
			{`DELETE FROM agent__source WHERE run IN ` + runs, []any{id}},
			{`DELETE FROM agent__step WHERE kind <> ? AND run IN ` + runs, []any{stepExecuted, id}},
			{`UPDATE agent__run SET question = ?, answer = NULL, result_json = NULL, message = NULL WHERE id IN ` + runs,
				[]any{"(Gespräch " + strconv.FormatInt(id, 10) + " gelöscht)", id}},
			{`DELETE FROM agent__message WHERE chat = ?`, []any{id}},
		} {
			if _, err := m.db.Exec(ctx, x.q, x.a...); err != nil {
				return err
			}
		}
		done = true
		return nil
	})
	return done && err == nil, err
}

// cleanupAction: AgentSetup.cleanup – alte Gespräche löschen.
func (m *Module) cleanupAction(ctx context.Context, _ sdk.Request) (sdk.Response, error) {
	n, err := m.cleanup(ctx, time.Now())
	if err != nil {
		return sdk.Response{}, err
	}
	return sdk.Response{Payload: map[string]any{"deleted_chats": n, "message": fmt.Sprintf("%d Gespräche gelöscht", n)}}, nil
}

func (m *Module) cleanup(ctx context.Context, at time.Time) (int, error) {
	res, err := m.db.Query(ctx, `SELECT c.id, c.updated_at, p.keep_days FROM agent__chat c
		LEFT JOIN agent__profile p ON p.code = c.profile WHERE c.status <> ? AND COALESCE(c.keep, ?) = ? ORDER BY c.id`, chatBusy, false, false)
	if err != nil {
		return 0, err
	}
	n := 0
	for _, r := range res.Rows {
		days := defaultKeepDays
		if r[2] != nil && crud.Str(r[2]) != "" {
			days = toInt(r[2])
		}
		before := at.UTC().AddDate(0, 0, -days).Format(time.RFC3339)
		if days <= 0 || crud.Str(r[1]) >= before {
			continue
		}
		ok, err := m.removeChat(ctx, int64(toInt(r[0])), before)
		if err != nil {
			return n, err
		}
		if ok {
			n++
		}
	}
	if n > 0 {
		m.log.InfoContext(ctx, "alte Gespräche gelöscht", "anzahl", n)
	}
	return n, nil
}

// Zeitgeber: kurz nach dem Start, dann alle 6 Stunden. Außerhalb einer Anfrage nimmt der
// Host Datenbank und Dienste nur in einer eigenen Systemanfrage an (ingress: true).
func (m *Module) startTimer() {
	if m.cfg.Sync {
		return // Tests
	}
	stop := make(chan struct{})
	m.stop = stop
	m.wg.Add(1)
	go func() {
		defer m.wg.Done()
		t := time.NewTimer(cleanupFirst)
		defer t.Stop()
		for {
			select {
			case <-stop:
				return
			case <-t.C:
				ctx := sdk.WithCall(context.Background(), sdk.CallContext{RequestID: "agent-timer-" + crud.NewID(), Metadata: map[string]string{"ingress": Name}})
				if _, err := m.services.Call(ctx, setupObject, cleanupAction, map[string]any{}); err != nil {
					m.log.Warn("Aufräumen der Gespräche", "err", err)
				}
				t.Reset(cleanupEvery)
			}
		}
	}()
}

func (m *Module) stopTimer() {
	if m.stop != nil {
		close(m.stop)
		m.wg.Wait()
		m.stop = nil
	}
}
