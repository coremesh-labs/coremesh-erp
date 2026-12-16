package mail

import (
	"context"
	"strings"

	"github.com/coremesh-labs/coremesh/pkg/sdk/crud"

	"github.com/coremesh-labs/coremesh-erp/pkg/mailbox"
)

// Geschäftspartner zu Mailadressen (seit 0.3.4):
//
//   - die genaue Adresse aus der Kommunikation des Partners (Kategorie E-Mail);
//   - sonst die Domain, wenn sie zu genau einem Partner gehört (info@firma.de hinterlegt,
//     Mail von mitarbeiterin@firma.de) – nicht bei den allgemeinen Maildiensten des
//     Postfachs (gmail.com, gmx.de …) und nur, wenn „nur über die genaue Adresse“ aus ist.
//
// Der Abruf ordnet damit neue Mails zu und holt offene ohne Partner nach (Partner bzw.
// Adresse inzwischen angelegt); die Masken schlagen den Partner auch live vor.

type partnerIdx struct {
	email  map[string]string // Adresse → Partner
	domain map[string]string // Domain → Partner ("" = mehrere Partner)
}

func (m *Module) partnerIdx(ctx context.Context) *partnerIdx {
	x := &partnerIdx{email: m.partnerIndex(ctx), domain: map[string]string{}}
	for e, bp := range x.email {
		d := domainOf(e)
		if d == "" {
			continue
		}
		if cur, ok := x.domain[d]; ok && cur != bp {
			x.domain[d] = ""
		} else if !ok {
			x.domain[d] = bp
		}
	}
	return x
}

func domainOf(email string) string {
	if i := strings.LastIndexByte(email, '@'); i >= 0 {
		return strings.ToLower(strings.TrimSpace(email[i+1:]))
	}
	return ""
}

// find: Partner zur Adresse und wie er gefunden wurde („ist Geschäftspartner“ bzw.
// „Domain … gehört zu Geschäftspartner …“).
func (x *partnerIdx) find(b *box, email string) (string, string) {
	e := strings.ToLower(strings.TrimSpace(email))
	if x == nil || e == "" {
		return "", ""
	}
	if bp := x.email[e]; bp != "" {
		return bp, email + " ist Geschäftspartner"
	}
	if b == nil || b.PartnerExactOnly {
		return "", ""
	}
	d := domainOf(e)
	if d == "" || b.PublicDomains[d] {
		return "", ""
	}
	if bp := x.domain[d]; bp != "" {
		return bp, "Domain " + d + " von " + email + " gehört zu Geschäftspartner " + bp
	}
	return "", ""
}

// relevance: Eingang – Absender ist Partner; Gesendet – ein Empfänger ist Partner
// (genaue Adressen vor Domains).
func relevance(b *box, dir string, from mailbox.Address, to []mailbox.Address, x *partnerIdx) (string, string) {
	if dir == dirOut {
		var bp, why string
		for _, a := range to {
			p, r := x.find(b, a.Email)
			if p != "" && !strings.HasPrefix(r, "Domain") {
				return p, "Empfänger " + r
			}
			if p != "" && bp == "" {
				bp, why = p, "Empfänger: "+r
			}
		}
		return bp, why
	}
	if p, r := x.find(b, from.Email); p != "" {
		if strings.HasPrefix(r, "Domain") {
			return p, "Absender: " + r
		}
		return p, "Absender " + r
	}
	return "", ""
}

// rowPartner: Partner einer Mail der Liste jetzt (für die Masken).
func rowPartner(b *box, row *msgRow, x *partnerIdx) string {
	to, _ := mailbox.ParseAddresses(row.Recipients)
	p, _ := relevance(b, row.Dir, mailbox.Address{Email: row.SenderEmail}, to, x)
	return p
}

// matchOpen: offene Mails des Postfachs ohne Partner, deren Adresse inzwischen zu einem
// Partner gehört → relevant.
func (m *Module) matchOpen(ctx context.Context, b *box, x *partnerIdx, handlings []*mailHandling) (int, error) {
	res, err := m.db.Query(ctx, `SELECT msg_id, direction, COALESCE(sender_email, ''), COALESCE(recipients, ''), COALESCE(cc, '') FROM mail__message
		WHERE company_code = ? AND mailbox = ? AND status = ? AND partner_id IS NULL`, b.CC, b.Code, stOpen)
	if err != nil {
		return 0, err
	}
	n := 0
	for _, r := range res.Rows {
		to, _ := mailbox.ParseAddresses(crud.Str(r[3]) + ", " + crud.Str(r[4]))
		p, why := relevance(b, crud.Str(r[1]), mailbox.Address{Email: crud.Str(r[2])}, to, x)
		if p == "" {
			continue
		}
		if _, err := m.db.Exec(ctx, `UPDATE mail__message SET partner_id = ?, status = ?, reason = ? WHERE company_code = ? AND msg_id = ? AND partner_id IS NULL`,
			p, stRelevant, why, b.CC, crud.Str(r[0])); err != nil {
			return n, err
		}
		if err := m.proposeParts(ctx, handlings, b.CC, crud.Str(r[0]), crud.Str(r[1]), p); err != nil {
			return n, err
		}
		n++
	}
	return n, nil
}

// publicDomains: Liste „Allgemeine Maildienste“ des Postfachs.
func publicDomains(s string) map[string]bool {
	out := map[string]bool{}
	for _, d := range strings.FieldsFunc(s, func(r rune) bool { return r == ',' || r == ';' || r == ' ' || r == '\n' }) {
		if d = strings.ToLower(strings.TrimPrefix(strings.TrimSpace(d), "@")); d != "" {
			out[d] = true
		}
	}
	return out
}
