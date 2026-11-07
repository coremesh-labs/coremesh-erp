package mail

import (
	"context"
	"fmt"
	"sort"
	"strings"

	"github.com/coremesh-labs/coremesh/pkg/sdk"
	"github.com/coremesh-labs/coremesh/pkg/sdk/crud"
	"github.com/coremesh-labs/coremesh/pkg/sdk/metamodel"

	"github.com/coremesh-labs/coremesh-erp/pkg/mailbox"
)

// Regeln vorschlagen (seit 0.3.1, Konzept 7 „Lernen“): Aus den Entscheidungen im Gedächtnis
// und der offenen Liste entstehen Vorschläge – Regeln mit Begründung, die erst nach
// „Übernehmen“ gelten (proposal = OPEN; verworfen: REJECTED und inaktiv). Der
// Anwender übernimmt sie (dann gelten sie und wirken gleich auf die Liste) oder verwirft
// sie (dann kommen sie nicht wieder). Nichts wird still gelernt.
//
//   - Absender: mindestens „ab … Mails“ irrelevant bzw. offen, davon mindestens eine schon
//     irrelevant, keine zugeordnet → irrelevant (überwiegend mit Löschen → und löschen).
//   - Domain: mehrere Absender derselben Domain wie oben, keine Mail der Domain zugeordnet
//     und kein Geschäftspartner mit dieser Domain → irrelevant.
//   - Absender ohne Partner mit mindestens „ab …“ zugeordneten Mails und keiner
//     irrelevanten → relevant.
//   - Newsletter: mindestens „ab …“ offene Newsletter, noch keine Newsletter-Regel.

const (
	propOpen     = "OPEN"
	propRejected = "REJECTED"
)

var proposalOptions = []metamodel.Option{
	{Value: propOpen, Label: "Vorschlag", Tone: metamodel.ToneAttention},
	{Value: propRejected, Label: "verworfen", Tone: metamodel.ToneMuted},
}

type senderStat struct {
	email                     string
	irr, del, done, open, out int
}

func (m *Module) suggestAction(ctx context.Context, req sdk.Request) (sdk.Response, error) {
	var in recordInput
	if err := sdk.Decode(req.Payload, &in); err != nil {
		return sdk.Response{}, err
	}
	cc := strings.TrimSpace(crud.Str(in.Data["sg_company"]))
	if cc == "" {
		return sdk.Response{}, crud.Invalid("Buchungskreis auswählen")
	}
	if err := requireWrite(ctx, ruleObject, "create", cc); err != nil {
		return sdk.Response{}, err
	}
	min := toInt(in.Data["sg_min"])
	if min < 2 {
		min = 3
	}
	made, err := m.suggestRules(ctx, cc, min)
	if err != nil {
		return sdk.Response{}, err
	}
	if len(made) == 0 {
		return sdk.Response{Payload: map[string]any{"message": "Keine neuen Vorschläge"}}, nil
	}
	rows := make([]any, 0, len(made))
	for _, s := range made {
		rows = append(rows, []any{s[0], s[1]})
	}
	return sdk.Response{Payload: map[string]any{"message": fmt.Sprintf("%d Vorschläge – in der Liste der Regeln „Übernehmen“ bzw. „Verwerfen“ (Filter Vorschlag)", len(made)),
		"table": map[string]any{"columns": []any{"Regel", "Begründung"}, "rows": rows}}}, nil
}

// suggestRules: legt Vorschläge an; Ergebnis [Name, Begründung].
func (m *Module) suggestRules(ctx context.Context, cc string, min int) ([][2]string, error) {
	stats := map[string]*senderStat{}
	stat := func(email string) *senderStat {
		s := stats[email]
		if s == nil {
			s = &senderStat{email: email}
			stats[email] = s
		}
		return s
	}
	res, err := m.db.Query(ctx, `SELECT COALESCE(sender, ''), decision, delete_status, COALESCE(folder_role, '') FROM mail__seen
		WHERE company_code = ? AND decision IN (?, ?, ?)`, cc, decIrrelevant, decDone, decOpen)
	if err != nil {
		return nil, err
	}
	for _, r := range res.Rows {
		if crud.Str(r[3]) == mailbox.RoleSent {
			continue // Absender sind wir selbst
		}
		l, _ := mailbox.ParseAddresses(crud.Str(r[0]))
		if len(l) == 0 {
			continue
		}
		s := stat(l[0].Email)
		switch crud.Str(r[1]) {
		case decIrrelevant:
			s.irr++
			if d := crud.Str(r[2]); d == delMarked || d == delDone {
				s.del++
			}
		case decDone:
			s.done++
		case decOpen:
			s.open++
		}
	}
	partners := m.partnerIndex(ctx)
	partnerDomains := map[string]bool{}
	for e := range partners {
		_, d, _ := strings.Cut(e, "@")
		partnerDomains[d] = true
	}
	rules, err := m.rules(ctx, cc)
	if err != nil {
		return nil, err
	}
	known := map[string]bool{} // criterion|value aller Regeln, auch Vorschläge und verworfene
	kr, err := m.db.Query(ctx, "SELECT criterion, COALESCE(value, '') FROM mail__rule WHERE company_code = ?", cc)
	if err != nil {
		return nil, err
	}
	for _, r := range kr.Rows {
		known[crud.Str(r[0])+"|"+strings.ToLower(crud.Str(r[1]))] = true
	}
	covered := func(email string) bool {
		return matchRule(rules, "", mailbox.RoleInbox, &mailbox.Mail{From: mailbox.Address{Email: email}}) != nil
	}
	var made [][2]string
	add := func(crit, value, result, reason string) error {
		if known[crit+"|"+value] {
			return nil
		}
		known[crit+"|"+value] = true
		rec := map[string]any{"company_code": cc, "criterion": crit, "value": value, "result": result}
		if err := m.checkRule(ctx, rec, nil); err != nil {
			return nil // z. B. ungültige Adresse – kein Vorschlag
		}
		// Vorschlag: sichtbar in der Liste (aktiv), gilt aber erst nach „Übernehmen“
		rec["is_active"], rec["proposal"], rec["proposal_reason"] = true, propOpen, reason
		if err := m.insertRow(ctx, "mail__rule", rec); err != nil {
			return err
		}
		made = append(made, [2]string{crud.Str(rec["name"]), reason})
		return nil
	}
	emails := make([]string, 0, len(stats))
	for e := range stats {
		emails = append(emails, e)
	}
	sort.Strings(emails)
	// Domains zuerst: deckt eine Domain mehrere Absender, entfällt der Vorschlag je Absender
	byDomain := map[string][]*senderStat{}
	for _, e := range emails {
		_, d, _ := strings.Cut(e, "@")
		byDomain[d] = append(byDomain[d], stats[e])
	}
	domains := make([]string, 0, len(byDomain))
	for d := range byDomain {
		domains = append(domains, d)
	}
	sort.Strings(domains)
	domainDone := map[string]bool{}
	for _, d := range domains {
		ss := byDomain[d]
		irr, open, done, senders := 0, 0, 0, 0
		for _, s := range ss {
			irr, open, done = irr+s.irr, open+s.open, done+s.done
			if s.irr > 0 {
				senders++
			}
		}
		if senders < 2 || done > 0 || irr+open < min || partnerDomains[d] || d == "" {
			continue
		}
		if err := add(critDomain, d, resIrrelevant, fmt.Sprintf("%d Absender, %d Mails irrelevant, %d offen, keine zugeordnet", len(ss), irr, open)); err != nil {
			return made, err
		}
		domainDone[d] = true
	}
	for _, e := range emails {
		s := stats[e]
		_, d, _ := strings.Cut(e, "@")
		if domainDone[d] || covered(e) {
			continue
		}
		switch {
		case s.irr > 0 && s.done == 0 && s.irr+s.open >= min && partners[e] == "":
			result := resIrrelevant
			if s.del*2 >= s.irr {
				result = resDelete
			}
			if err := add(critSender, e, result, fmt.Sprintf("%d Mails irrelevant (davon %d zum Löschen), %d offen, keine zugeordnet", s.irr, s.del, s.open)); err != nil {
				return made, err
			}
		case s.done >= min && s.irr == 0 && partners[e] == "":
			if err := add(critSender, e, resRelevant, fmt.Sprintf("%d Mails zugeordnet, keine irrelevant – kein Geschäftspartner (ggf. „Partner anlegen …“)", s.done)); err != nil {
				return made, err
			}
		}
	}
	if r, err := m.one(ctx, "SELECT COUNT(*) FROM mail__message WHERE company_code = ? AND newsletter = ? AND parent_id IS NULL", cc, true); err == nil && r != nil {
		if n := toInt(r[0]); n >= min {
			if err := add(critNewsletter, "", resIrrelevant, fmt.Sprintf("%d offene Newsletter in der Liste", n)); err != nil {
				return made, err
			}
		}
	}
	return made, nil
}

// acceptAction: Vorschlag übernehmen – Regel aktiv und gleich auf die Liste angewandt.
func (m *Module) acceptAction(ctx context.Context, req sdk.Request) (sdk.Response, error) {
	cc, code, err := m.proposalKey(ctx, req)
	if err != nil {
		return sdk.Response{}, err
	}
	if _, err := m.db.Exec(ctx, "UPDATE mail__rule SET is_active = ?, proposal = NULL, changed_at = ?, changed_by = ? WHERE company_code = ? AND code = ?",
		true, m.stamp(), nilIfEmpty(userOf(ctx)), cc, code); err != nil {
		return sdk.Response{}, err
	}
	all, err := m.rules(ctx, cc)
	if err != nil {
		return sdk.Response{}, err
	}
	for _, r := range all {
		if r.Code == code {
			n, err := m.applyRule(ctx, cc, r, "")
			if err != nil {
				return sdk.Response{}, err
			}
			return sdk.Response{Payload: map[string]any{"message": fmt.Sprintf("Regel %s gilt; %d Mail(s) der Liste", r.Name, n)}}, nil
		}
	}
	return sdk.Response{Payload: map[string]any{"message": "Regel gilt"}}, nil
}

func (m *Module) rejectAction(ctx context.Context, req sdk.Request) (sdk.Response, error) {
	cc, code, err := m.proposalKey(ctx, req)
	if err != nil {
		return sdk.Response{}, err
	}
	_, err = m.db.Exec(ctx, "UPDATE mail__rule SET proposal = ?, is_active = ?, changed_at = ? WHERE company_code = ? AND code = ?", propRejected, false, m.stamp(), cc, code)
	return sdk.Response{Payload: map[string]any{"message": "Vorschlag verworfen – er kommt nicht wieder"}}, err
}

func (m *Module) proposalKey(ctx context.Context, req sdk.Request) (string, string, error) {
	var in recordInput
	if err := sdk.Decode(req.Payload, &in); err != nil {
		return "", "", err
	}
	cc, code, err := splitKey(in.ID, "Regel")
	if err != nil {
		return "", "", err
	}
	if err := requireWrite(ctx, ruleObject, "update", cc); err != nil {
		return "", "", err
	}
	r, err := m.one(ctx, "SELECT COALESCE(proposal, '') FROM mail__rule WHERE company_code = ? AND code = ?", cc, code)
	if err != nil {
		return "", "", err
	}
	if r == nil || crud.Str(r[0]) != propOpen {
		return "", "", crud.Invalid("Regel %s ist kein offener Vorschlag", code)
	}
	return cc, code, nil
}
