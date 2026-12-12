package mail

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/coremesh-labs/coremesh/pkg/sdk"
	"github.com/coremesh-labs/coremesh/pkg/sdk/crud"
	"github.com/coremesh-labs/coremesh/pkg/sdk/metamodel"
	"github.com/coremesh-labs/coremesh/pkg/sdk/module"
)

// Zur Kenntnis (seit 0.11.0): Mails, die der Abruf selbst abgelegt hat (Antworten auf
// Mails mit Vorgang), verlassen den Posteingang, stehen aber hier, bis jemand sie zur
// Kenntnis nimmt. „Zur Kenntnis genommen“ nimmt auch am Vorgang die Marke „neuer
// Eingang“ weg (Process.seen).

const (
	ackNew  = "NEW"
	ackSeen = "SEEN"
	// reactionKey: interne Angabe an assign – ohne Zutun abgelegt (Text der Reaktion).
	reactionKey = "_reaction"
	// quietKey: interne Angabe an assign – keine Marke am Vorgang (Lesebestätigung).
	quietKey = "_quiet"
	// defaultNewsDays: von Hand abgelegte Mails bis zu diesem Alter sind am Vorgang „neu“ (Einstellung am Postfach).
	defaultNewsDays = 30
)

func (m *Module) notice() *crud.Entity {
	return &crud.Entity{
		Object: noticeObject, Title: "Zur Kenntnis (selbst abgelegt)", Icon: "icon-bell", Table: "mail__seen", Section: "Posteingang", ReadOnly: true,
		Keys: []string{"company_code", "seen_id"}, Order: "company_code, mail_date DESC, seen_id", TitleField: "subject",
		Filters: []string{"company_code", "mailbox", "ack_process"}, Search: []string{"sender", "subject", "refs"},
		ListScope: func(ctx context.Context) (string, []any, bool, error) {
			return "ack_status = ?", []any{ackNew}, false, nil
		},
		// seit 0.21.0: mehrzeilig wie der Posteingang
		ListLayout: &metamodel.ListLayout{Lead: []string{"datum"},
			Lines:  [][]string{{"sender"}, {"subject"}, {"ack_process"}, {"reason"}},
			Labels: []string{"ack_process", "reason"}},
		Fields: []crud.Field{
			{Key: "company_code", Label: "Buchungskreis", Short: "BuKr", Type: tText, ReadOnly: true, Lookup: lookupCC},
			{Key: "seen_id", Label: "ID", Type: tText, ReadOnly: true},
			{Key: "datum", Label: "Datum", Type: tText, ReadOnly: true, Virtual: true, Listable: true},
			{Key: "sender", Label: "Von", Type: tText, ReadOnly: true, Listable: true},
			{Key: "subject", Label: "Betreff", Type: tText, ReadOnly: true, Listable: true, Wide: true},
			{Key: "ack_process", Label: "Vorgang", Type: tText, ReadOnly: true, Listable: true, Lookup: lookupProcess,
				Help: "Hierhin hat der Abruf die Mail abgelegt; Text und Anhänge stehen im Verlauf und in den Dokumenten des Vorgangs."},
			{Key: "reason", Label: "Grund", Type: tText, ReadOnly: true, Listable: true},
			{Key: "delete_status", Label: "Im Postfach", Short: "Postfach", Type: tSel, ReadOnly: true, Options: deleteOptions},
			{Key: "documents", Label: "Dokumente im DMS", Type: tText, ReadOnly: true},
			{Key: "decided_at", Label: "Abgelegt am", Type: tText, ReadOnly: true},
			{Key: "mailbox", Label: "Postfach", Type: tText, ReadOnly: true, Lookup: lookupMailbox},
			{Key: "mail_date", Label: "Datum (UTC)", Type: tText, ReadOnly: true},
		},
		Actions: []crud.Action{
			{ActionConfig: metamodel.ActionConfig{Name: "ack", Label: "Zur Kenntnis genommen", Icon: "icon-check", Record: true, Bulk: true}, Handle: m.ackAction},
		},
		Decorate: func(ctx context.Context, rec crud.Record) error {
			if t, err := time.Parse(time.RFC3339, crud.Str(rec["mail_date"])); err == nil {
				rec["datum"] = germanTime(t)
			}
			return nil
		},
		Routes: map[string]module.HandlerFunc{"ackProcess": m.ackProcessAction},
		Access: access(),
	}
}

// manualReaction: Text der Marke „neuer Eingang“ für eine von Hand abgelegte Mail; leer = keine
// (gesendet, weitergeleitet enthalten oder älter als am Postfach eingestellt).
func (m *Module) manualReaction(b *box, row *msgRow) string {
	if row.Dir != dirIn || row.Parent != "" || b.NewsDays <= 0 || row.Date.IsZero() || m.now().Sub(row.Date) > time.Duration(b.NewsDays)*24*time.Hour {
		return ""
	}
	return "E-Mail von " + firstNonEmpty(row.SenderName, row.SenderEmail) + ": " + row.Subject
}

// ackProcessAction: MailNotice.ackProcess {company_code, process_id} – Systemaufruf: am
// Vorgang zur Kenntnis genommen, dann auch hier.
func (m *Module) ackProcessAction(ctx context.Context, req sdk.Request) (sdk.Response, error) {
	var in struct {
		CC      string `json:"company_code"`
		Process string `json:"process_id"`
	}
	if err := sdk.Decode(req.Payload, &in); err != nil {
		return sdk.Response{}, err
	}
	if in.CC == "" || in.Process == "" {
		return sdk.Response{}, crud.Invalid("Buchungskreis und Vorgang nötig")
	}
	if err := requireWrite(ctx, seenObject, "mark", in.CC); err != nil {
		return sdk.Response{}, err
	}
	return sdk.Response{Payload: map[string]any{"message": "zur Kenntnis genommen"}}, m.ackProcess(ctx, in.CC, in.Process)
}

func (m *Module) ackProcess(ctx context.Context, cc, process string) error {
	_, err := m.db.Exec(ctx, "UPDATE mail__seen SET ack_status = ?, ack_at = ?, ack_by = ? WHERE company_code = ? AND ack_process = ? AND ack_status = ?",
		ackSeen, m.stamp(), nilIfEmpty(userOf(ctx)), cc, process, ackNew)
	return err
}

// ackAction: MailNotice.ack {id} – zur Kenntnis genommen, am Vorgang ebenso.
func (m *Module) ackAction(ctx context.Context, req sdk.Request) (sdk.Response, error) {
	var in recordInput
	if err := sdk.Decode(req.Payload, &in); err != nil {
		return sdk.Response{}, err
	}
	cc, sid, err := splitKey(in.ID, "Mail")
	if err != nil {
		return sdk.Response{}, err
	}
	if err := requireWrite(ctx, seenObject, "mark", cc); err != nil {
		return sdk.Response{}, err
	}
	r, err := m.one(ctx, "SELECT COALESCE(ack_process, ''), COALESCE(subject, '') FROM mail__seen WHERE company_code = ? AND seen_id = ? AND ack_status = ?", cc, sid, ackNew)
	if err != nil {
		return sdk.Response{}, err
	}
	if r == nil {
		return sdk.Response{Payload: map[string]any{"message": "schon zur Kenntnis genommen"}}, nil
	}
	if _, err := m.db.Exec(ctx, "UPDATE mail__seen SET ack_status = ?, ack_at = ?, ack_by = ? WHERE company_code = ? AND seen_id = ?",
		ackSeen, m.stamp(), nilIfEmpty(userOf(ctx)), cc, sid); err != nil {
		return sdk.Response{}, err
	}
	msg := fmt.Sprintf("„%s“ zur Kenntnis genommen", crud.Str(r[1]))
	if p := crud.Str(r[0]); p != "" && m.available(ctx, "Process") {
		// am Vorgang nur, wenn keine weitere selbst abgelegte Mail dazu offen ist
		if open, err := m.one(ctx, "SELECT COUNT(*) FROM mail__seen WHERE company_code = ? AND ack_process = ? AND ack_status = ?", cc, p, ackNew); err == nil && toInt(open[0]) == 0 {
			if _, err := m.services.Call(ctx, "Process", "seen", map[string]any{"id": cc + "|" + p}); err != nil {
				m.log.Debug("Vorgang zur Kenntnis", "process", p, "error", err)
			} else {
				msg += " – auch am Vorgang " + p
			}
		}
	}
	return sdk.Response{Payload: map[string]any{"message": strings.TrimSpace(msg)}}, nil
}
