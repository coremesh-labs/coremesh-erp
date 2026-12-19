package mail

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/base64"
	"fmt"
	"io"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/coremesh-labs/coremesh/pkg/sdk"
	"github.com/coremesh-labs/coremesh/pkg/sdk/crud"

	"github.com/coremesh-labs/coremesh-erp/pkg/mailbox"
)

// Füllen des Arbeitsfensters (Konzept 2): je Ordner bis zur Größe des Fensters offene
// Mails – unter den noch nicht entschiedenen die neuesten zuerst (absteigende UID), also
// erst Neues, dann Älteres. Bekannt ist eine Mail über ihre UID im Ordner (bei gleicher
// UIDVALIDITY) bzw. über die Kennung des Anbieters (Gmail X-GM-MSGID: dieselbe Mail in
// mehreren Labels, neue UIDVALIDITY). Geladen werden nur die Kennungen des Ordners und
// die Mails, die ins Fenster kommen. Seit 0.24.0 kommt Neues immer dazu, auch über die
// Größe des Fensters hinaus; das Fenster begrenzt nur das Nachladen älterer Mails.

const (
	decOpen       = "OPEN"
	decDone       = "DONE"
	decIrrelevant = "IRRELEVANT"
	decDuplicate  = "DUPLICATE"
	decGone       = "GONE" // seit 0.3.1: im Postfach nicht mehr vorhanden (dort gelöscht bzw. verschoben)

	delNone   = "NONE"
	delMarked = "MARKED"
	delDone   = "DONE"
	delFailed = "FAILED"
	delMove   = "MOVE"  // seit 0.9.3: zum Verschieben in den Ordner für Abgelegtes vorgemerkt
	delMoved  = "MOVED" // verschoben

	stOpen     = "OPEN"
	stRelevant = "RELEVANT"

	dirIn  = "IN"
	dirOut = "OUT"

	fetchBatch  = 50
	maxFillTime = 10 * time.Minute
)

type fillResult struct {
	New, Duplicate, Failed int
	Ruled, Own             int // seit 0.3.0: per Regel entschieden; aus dem Postausgang gesendet
	Gone                   int // seit 0.3.1: aus der Liste, weil im Postfach nicht mehr vorhanden
	Partners               int // seit 0.3.4: offenen Mails Partner nachgetragen
	Replies                int // seit 0.10.0: Antworten zum Vorgang abgelegt
	MDNs                   int // seit 0.19.1: Lesebestätigungen den gesendeten Mails zugeordnet
	Folders                []string
	Errors                 []string
}

func (r fillResult) text() string {
	s := fmt.Sprintf("%d neu in der Liste", r.New)
	if r.Duplicate > 0 {
		s += fmt.Sprintf(", %d doppelt (in einem anderen Ordner)", r.Duplicate)
	}
	if r.Ruled > 0 {
		s += fmt.Sprintf(", %d per Regel aussortiert", r.Ruled)
	}
	if r.Partners > 0 {
		s += fmt.Sprintf(", %d mit Geschäftspartner nachgetragen", r.Partners)
	}
	if r.Gone > 0 {
		s += fmt.Sprintf(", %d aus der Liste (im Postfach nicht mehr vorhanden)", r.Gone)
	}
	if r.Own > 0 {
		s += fmt.Sprintf(", %d aus dem Postausgang (schon verarbeitet)", r.Own)
	}
	if r.Replies > 0 {
		s += fmt.Sprintf(", %d Antwort(en) zum Vorgang abgelegt", r.Replies)
	}
	if r.MDNs > 0 {
		s += fmt.Sprintf(", %d Lesebestätigung(en) zugeordnet", r.MDNs)
	}
	if len(r.Folders) > 0 {
		s += " – " + strings.Join(r.Folders, ", ")
	}
	if len(r.Errors) > 0 {
		s += "; Fehler: " + strings.Join(r.Errors, "; ")
	}
	return s
}

func (m *Module) fillAction(ctx context.Context, req sdk.Request) (sdk.Response, error) {
	var in recordInput
	if err := sdk.Decode(req.Payload, &in); err != nil {
		return sdk.Response{}, err
	}
	cc, code, err := splitKey(in.ID, "Postfach")
	if err != nil {
		return sdk.Response{}, err
	}
	if err := requireWrite(ctx, mailboxObject, "update", cc); err != nil {
		return sdk.Response{}, err
	}
	res, err := m.fillAndMove(ctx, cc, code)
	if err != nil {
		return sdk.Response{}, err
	}
	return sdk.Response{Payload: map[string]any{"message": "Postfach " + code + ": " + res.text()}}, nil
}

// fill: Fenster aller Ordner eines Postfachs auffüllen; Ergebnis am Postfach.
// fillAndMove: abrufen, danach (seit 0.9.3) Abgelegtes in den Ordner für Abgelegtes.
func (m *Module) fillAndMove(ctx context.Context, cc, code string) (fillResult, error) {
	res, err := m.fill(ctx, cc, code)
	if err != nil {
		return res, err
	}
	b, e := m.loadBox(ctx, cc, code, false)
	if e == nil {
		if n, e := m.fileReplies(ctx, b); e != nil {
			m.log.Warn("Antworten ablegen", "mailbox", cc+"|"+code, "error", e)
		} else if n > 0 {
			m.log.Info(fmt.Sprintf("%s: %d Antwort(en) zum Vorgang abgelegt", code, n))
			res.Replies = n
		}
	}
	// seit 0.19.1: Lesebestätigungen bei jedem Abruf zuordnen und ablegen – auch beim Abruf von
	// Hand (vorher nur im Takt des Zeitgebers; Postfächer ohne Abruftakt blieben liegen)
	if n, e := m.scanMDN(ctx); e != nil {
		m.log.Warn("Lesebestätigungen zuordnen", "mailbox", cc+"|"+code, "error", e)
	} else {
		res.MDNs = n
	}
	if e == nil && b.AfterFile == afterMove && b.DeleteAllowed {
		if n, failed, e := m.moveFiled(ctx, cc, code); e != nil {
			m.log.Warn("Abgelegtes verschieben", "mailbox", cc+"|"+code, "error", e)
		} else if n > 0 || failed > 0 {
			m.log.Info(fmt.Sprintf("%s: %d Mail(s) nach %s verschoben, %d fehlgeschlagen", code, n, b.FileFolder, failed))
		}
	}
	return res, nil
}

func (m *Module) fill(ctx context.Context, cc, code string) (fillResult, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var res fillResult
	b, err := m.loadBox(ctx, cc, code, true)
	if err == nil {
		err = m.fillBox(ctx, b, &res)
	}
	result := res.text()
	if err != nil {
		result = "Fehler: " + strings.TrimPrefix(err.Error(), sdk.ErrInvalidArgument.Error()+": ")
	}
	if _, e := m.db.Exec(ctx, "UPDATE mail__mailbox SET last_fill_at = ?, last_result = ? WHERE company_code = ? AND code = ?", m.stamp(), result, cc, code); e != nil && err == nil {
		err = e
	}
	return res, err
}

func (m *Module) fillBox(ctx context.Context, b *box, res *fillResult) error {
	s, err := m.connect(ctx, b)
	if err != nil {
		return err
	}
	defer s.Close()
	fs, err := s.Folders(ctx)
	if err != nil {
		return crud.Invalid("Postfach %s: Ordner nicht lesbar – %v", b.Code, err)
	}
	use, missing := resolveFolders(fs, b.Folders)
	for _, f := range missing {
		res.Errors = append(res.Errors, "Ordner "+f+" nicht gefunden")
	}
	// Gesendet zuerst: eine Mail an sich selbst liegt auch im Posteingang – sie gilt als gesendet.
	sort.SliceStable(use, func(i, j int) bool { return use[i].Role == mailbox.RoleSent && use[j].Role != mailbox.RoleSent })
	fc := &fillCtx{partners: m.partnerIdx(ctx)}
	if _, fc.handling, err = m.handlings(ctx, b.CC); err != nil {
		return err
	}
	if n, err := m.matchOpen(ctx, b, fc.partners, fc.handling); err != nil {
		res.Errors = append(res.Errors, "Partner nachtragen: "+err.Error())
	} else {
		res.Partners = n
	}
	if fc.rules, err = m.rules(ctx, b.CC); err != nil {
		return err
	}
	deadline := m.now().Add(maxFillTime)
	for _, f := range use {
		n, err := m.fillFolder(ctx, s, b, f, fc, res, deadline)
		if err != nil {
			res.Errors = append(res.Errors, f.Display+": "+err.Error())
			continue
		}
		res.Folders = append(res.Folders, fmt.Sprintf("%s %d", f.Display, n))
	}
	return nil
}

// fillCtx: beim Abruf einmal geladen – Partner je Mailadresse, Regeln.
type fillCtx struct {
	partners *partnerIdx
	handling []*mailHandling // seit 0.4.0: Verfahren mit Mustern (Vorschlag je Anhang)
	rules    []mailRule
}

func (m *Module) fillFolder(ctx context.Context, s mailbox.Session, b *box, f mailbox.Folder, fc *fillCtx, res *fillResult, deadline time.Time) (int, error) {
	st, err := s.Open(ctx, f.Name)
	if err != nil {
		return 0, err
	}
	open, err := m.one(ctx, "SELECT COUNT(*) FROM mail__seen WHERE company_code = ? AND mailbox = ? AND folder = ? AND decision = ?", b.CC, b.Code, f.Name, decOpen)
	if err != nil {
		return 0, err
	}
	uids, err := s.UIDs(ctx, time.Time{})
	if err != nil {
		return 0, err
	}
	gone, err := m.dropGone(ctx, b, f, st.Validity, uids)
	if err != nil {
		return 0, err
	}
	res.Gone += gone
	need := b.Window - toInt(open[0]) + gone
	if !b.Since.IsZero() {
		if uids, err = s.UIDs(ctx, b.Since); err != nil {
			return 0, err
		}
	}
	known := map[uint32]bool{}
	var maxSeen uint32
	kr, err := m.db.Query(ctx, "SELECT uid FROM mail__seen WHERE company_code = ? AND mailbox = ? AND folder = ? AND uid_validity = ?", b.CC, b.Code, f.Name, int64(st.Validity))
	if err != nil {
		return 0, err
	}
	for _, r := range kr.Rows {
		u := uint32(toInt(r[0]))
		known[u] = true
		maxSeen = max(maxSeen, u)
	}
	// seit 0.24.0: Neues (UID über der höchsten bekannten) kommt immer in die Liste, auch wenn
	// das Fenster voll ist – sonst blieben aktuelle Rechnungen liegen, bis jemand aufräumt. Das
	// Fenster begrenzt nur das Nachladen älterer Mails. Neues in aufsteigender Folge: bricht
	// der Abruf ab (Zeit), holt der nächste den Rest, nichts rutscht unter die Grenze.
	var fresh, older []uint32
	for i := len(uids) - 1; i >= 0; i-- {
		switch u := uids[i]; {
		case known[u]:
		case maxSeen > 0 && u > maxSeen:
			fresh = append(fresh, u)
		default:
			older = append(older, u)
		}
	}
	slices.Reverse(fresh)
	added := 0
	if len(fresh) > 0 {
		n, err := m.fetchInto(ctx, s, b, f, st.Validity, fresh, -1, fc, res, deadline)
		added += n
		need -= n
		if err != nil {
			return added, err
		}
	}
	if need > 0 && len(older) > 0 {
		n, err := m.fetchInto(ctx, s, b, f, st.Validity, older, need, fc, res, deadline)
		added += n
		if err != nil {
			return added, err
		}
	}
	return added, nil
}

// fetchInto: Mails der Kandidaten in der gegebenen Reihenfolge laden, bis limit neue in der
// Liste stehen (limit < 0: alle). Doppelte, per Regel entschiedene und eigene zählen nicht.
func (m *Module) fetchInto(ctx context.Context, s mailbox.Session, b *box, f mailbox.Folder, validity uint32, cand []uint32, limit int, fc *fillCtx, res *fillResult, deadline time.Time) (int, error) {
	asc := len(cand) > 1 && cand[0] < cand[1]
	added := 0
	for len(cand) > 0 && limit != 0 && m.now().Before(deadline) {
		n := min(len(cand), fetchBatch)
		if limit > 0 {
			n = min(n, max(limit+limit/2, 10))
		}
		batch := cand[:n]
		cand = cand[n:]
		items, err := s.Items(ctx, batch)
		if err != nil {
			return added, err
		}
		sort.Slice(items, func(i, j int) bool { return (items[i].UID < items[j].UID) == asc })
		for _, it := range items {
			if limit == 0 {
				break
			}
			dup, err := m.knownElsewhere(ctx, b, f, validity, it)
			if err != nil {
				return added, err
			}
			if dup {
				res.Duplicate++
				continue
			}
			raw, err := s.Fetch(ctx, it.UID)
			if err != nil {
				return added, err
			}
			outcome, err := m.addMail(ctx, b, f, validity, it, raw, fc)
			if err != nil {
				return added, err
			}
			switch outcome {
			case addDuplicate:
				res.Duplicate++
				continue
			case addRuled:
				res.Ruled++
				continue
			case addOwn:
				res.Own++
				continue
			}
			if limit > 0 {
				limit--
			}
			added++
			res.New++
		}
	}
	return added, nil
}

// knownElsewhere: Mail über die Kennung des Anbieters schon bekannt? Im selben Ordner
// (neue UIDVALIDITY): Kennungen nachziehen; in einem anderen Ordner: als doppelt merken.
func (m *Module) knownElsewhere(ctx context.Context, b *box, f mailbox.Folder, validity uint32, it mailbox.Item) (bool, error) {
	if it.ProviderID == "" {
		return false, nil
	}
	r, err := m.one(ctx, "SELECT seen_id, folder FROM mail__seen WHERE company_code = ? AND mailbox = ? AND provider_id = ? AND decision <> ? ORDER BY first_seen_at",
		b.CC, b.Code, it.ProviderID, decDuplicate)
	if err != nil || r == nil {
		return false, err
	}
	if crud.Str(r[1]) == f.Name {
		_, err := m.db.Exec(ctx, "UPDATE mail__seen SET uid = ?, uid_validity = ? WHERE company_code = ? AND seen_id = ?", int64(it.UID), int64(validity), b.CC, r[0])
		return true, err
	}
	return true, m.insertSeen(ctx, map[string]any{"company_code": b.CC, "seen_id": crud.NewID(), "mailbox": b.Code, "folder": f.Name, "folder_role": nilIfEmpty(f.Role),
		"uid_validity": int64(validity), "uid": int64(it.UID), "provider_id": it.ProviderID, "decision": decDuplicate, "duplicate_of": r[0],
		"mail_date": it.Date.UTC().Format(time.RFC3339), "first_seen_at": m.stamp()})
}

func (m *Module) insertSeen(ctx context.Context, rec map[string]any) error {
	return m.insertRow(ctx, "mail__seen", rec)
}

func (m *Module) insertRow(ctx context.Context, table string, rec map[string]any) error {
	cols := make([]string, 0, len(rec))
	for k := range rec {
		cols = append(cols, k)
	}
	sort.Strings(cols)
	args := make([]any, len(cols))
	for i, c := range cols {
		args[i] = rec[c]
	}
	_, err := m.db.Exec(ctx, "INSERT INTO "+table+" ("+strings.Join(cols, ", ")+") VALUES (?"+strings.Repeat(", ?", len(cols)-1)+")", args...)
	return err
}

// addMail: Mail zerlegen und ins Fenster legen (Gedächtnis, Mail, weitergeleitete, Teile).
// false: über die Message-ID schon aus einem anderen Ordner bekannt (ohne Gmail-Kennung).
// Ergebnis von addMail.
const (
	addNew       = "NEW"
	addDuplicate = "DUPLICATE"
	addRuled     = "RULE"
	addOwn       = "OWN"
)

func (m *Module) addMail(ctx context.Context, b *box, f mailbox.Folder, validity uint32, it mailbox.Item, raw []byte, fc *fillCtx) (string, error) {
	partners := fc
	pm, perr := mailbox.Parse(raw, mailbox.Options{})
	if perr != nil {
		pm = &mailbox.Mail{Subject: "(Mail nicht lesbar: " + perr.Error() + ")", Raw: raw}
	}
	seenID := crud.NewID()
	date := pm.Date
	if date.IsZero() {
		date = it.Date
	}
	dupOf := ""
	if it.ProviderID == "" && pm.MessageID != "" {
		r, err := m.one(ctx, "SELECT seen_id FROM mail__seen WHERE company_code = ? AND mailbox = ? AND message_ident = ? AND folder <> ? AND decision <> ?",
			b.CC, b.Code, pm.MessageID, f.Name, decDuplicate)
		if err != nil {
			return "", err
		}
		if r != nil {
			dupOf = crud.Str(r[0])
		}
	}
	seen := map[string]any{"company_code": b.CC, "seen_id": seenID, "mailbox": b.Code, "folder": f.Name, "folder_role": nilIfEmpty(f.Role),
		"uid_validity": int64(validity), "uid": int64(it.UID), "provider_id": nilIfEmpty(it.ProviderID), "message_ident": nilIfEmpty(pm.MessageID),
		"mail_date": date.UTC().Format(time.RFC3339), "sender": nilIfEmpty(pm.From.String()), "subject": nilIfEmpty(pm.Subject),
		"decision": decOpen, "first_seen_at": m.stamp()}
	if dupOf != "" {
		seen["decision"], seen["duplicate_of"] = decDuplicate, dupOf
		return addDuplicate, m.insertSeen(ctx, seen)
	}
	// aus dem Postausgang gesendet: gleich verarbeitet (DMS und Vorgang hat das Senden erledigt)
	if pm.MessageID != "" {
		r, err := m.one(ctx, "SELECT out_id, COALESCE(process_id, ''), COALESCE(contract_id, ''), COALESCE(document_id, '') FROM mail__outgoing WHERE company_code = ? AND message_ident = ? AND status = ?",
			b.CC, pm.MessageID, outSent)
		if err != nil {
			return "", err
		}
		if r != nil {
			var refs []string
			if p := crud.Str(r[1]); p != "" {
				refs = append(refs, "Process "+p)
			}
			if c := crud.Str(r[2]); c != "" {
				refs = append(refs, "Contract "+c)
			}
			seen["decision"], seen["reason"], seen["refs"], seen["documents"] = decDone, "gesendet aus dem Postausgang ("+crud.Str(r[0])+")",
				nilIfEmpty(strings.Join(refs, ", ")), nilIfEmpty(crud.Str(r[3]))
			seen["decided_at"] = m.stamp()
			if err := m.insertSeen(ctx, seen); err != nil {
				return "", err
			}
			_, _ = m.db.Exec(ctx, "UPDATE mail__outgoing SET seen_id = ? WHERE company_code = ? AND out_id = ?", seenID, b.CC, crud.Str(r[0]))
			return addOwn, nil
		}
	}
	// Regeln: irrelevant (und löschen) gleich ins Gedächtnis, relevant markieren
	var ruleHit *mailRule
	if r := matchRule(fc.rules, b.Code, f.Role, pm); r != nil {
		ruleHit = r
		m.ruleHit(ctx, b.CC, r.Code)
		if r.Result != resRelevant {
			seen["decision"], seen["reason"], seen["decided_at"] = decIrrelevant, "Regel "+r.Name, m.stamp()
			if r.Result == resDelete {
				seen["delete_status"], seen["delete_reason"] = delMarked, "Regel "+r.Name
			}
			return addRuled, m.insertSeen(ctx, seen)
		}
	}
	gz, err := gzipB64(raw)
	if err != nil {
		return "", err
	}
	return addNew, m.db.InTx(ctx, nil, func(ctx context.Context) error {
		if err := m.insertSeen(ctx, seen); err != nil {
			return err
		}
		dir := dirIn
		if f.Role == mailbox.RoleSent {
			dir = dirOut
		}
		outer := crud.NewID()
		extra := map[string]any{"raw_gz": gz, "size": len(raw)}
		if ruleHit != nil {
			extra["status"], extra["reason"] = stRelevant, "Regel "+ruleHit.Name
		}
		if err := m.insertMessage(ctx, b, f, seenID, outer, "", "", dir, pm, partners, extra); err != nil {
			return err
		}
		if ruleHit != nil {
			if err := m.ruleHandling(ctx, b.CC, outer, *ruleHit); err != nil {
				return err
			}
		}
		return m.insertForwarded(ctx, b, f, seenID, outer, "", pm, partners)
	})
}

func (m *Module) insertForwarded(ctx context.Context, b *box, f mailbox.Folder, seenID, parent, path string, pm *mailbox.Mail, partners *fillCtx) error {
	for i, inner := range pm.Forwarded {
		p := fmt.Sprint(i)
		if path != "" {
			p = path + "." + p
		}
		id := crud.NewID()
		kind := "ATTACHED"
		if inner.Inline {
			kind = "INLINE"
		}
		if err := m.insertMessage(ctx, b, f, seenID, id, parent, p, dirIn, inner, partners, map[string]any{"forward_kind": kind}); err != nil {
			return err
		}
		if err := m.insertForwarded(ctx, b, f, seenID, id, p, inner, partners); err != nil {
			return err
		}
	}
	return nil
}

func (m *Module) insertMessage(ctx context.Context, b *box, f mailbox.Folder, seenID, id, parent, path, dir string, pm *mailbox.Mail, fc *fillCtx, extra map[string]any) error {
	var to, cc []string
	for _, a := range pm.To {
		to = append(to, a.String())
	}
	for _, a := range pm.Cc {
		cc = append(cc, a.String())
	}
	partner, reason := relevance(b, dir, pm.From, append(append([]mailbox.Address{}, pm.To...), pm.Cc...), fc.partners)
	status := stOpen
	if partner != "" {
		status = stRelevant
	}
	rec := map[string]any{"company_code": b.CC, "msg_id": id, "seen_id": seenID, "mailbox": b.Code, "folder": f.Name, "folder_role": nilIfEmpty(f.Role),
		"parent_id": nilIfEmpty(parent), "fwd_path": nilIfEmpty(path), "status": status, "direction": dir, "fetched_at": m.stamp(),
		"sender_name": nilIfEmpty(pm.From.Name), "sender_email": nilIfEmpty(pm.From.Email), "recipients": nilIfEmpty(strings.Join(to, ", ")),
		"cc": nilIfEmpty(strings.Join(cc, ", ")), "subject": nilIfEmpty(pm.Subject), "body": nilIfEmpty(pm.Text), "partner_id": nilIfEmpty(partner),
		"reason": nilIfEmpty(reason), "message_ident": nilIfEmpty(pm.MessageID), "in_reply_to": nilIfEmpty(pm.InReplyTo),
		"from_html": pm.FromHTML, "newsletter": pm.Newsletter, "parts": len(pm.Parts), "forwarded": len(pm.Forwarded)}
	if !pm.Date.IsZero() {
		rec["mail_date"] = pm.Date.UTC().Format(time.RFC3339)
	}
	for k, v := range extra {
		rec[k] = v
	}
	if err := m.insertRow(ctx, "mail__message", rec); err != nil {
		return err
	}
	if pm.Inline { // Teile gehören zur äußeren Mail
		return nil
	}
	roles := m.senderRoles(ctx, fc.handling, dir, partner)
	for _, p := range pm.Parts {
		small := p.Inline && strings.HasPrefix(p.ContentType, "image/") && p.Size <= b.InlineKB*1024
		take := !small && p.ContentType != "message/rfc822" && !b.skipFile(p.Name, p.ContentType)
		hd := ""
		if take {
			if h := proposeHandling(fc.handling, p.Name, roles); h != nil {
				hd, take = h.Code, h.Kind != hdSkip
			}
		}
		if err := m.insertRow(ctx, "mail__part", map[string]any{"company_code": b.CC, "msg_id": id, "part_no": p.No, "name": p.Name,
			"content_type": nilIfEmpty(p.ContentType), "content_id": nilIfEmpty(p.ContentID), "size": p.Size, "inline": p.Inline,
			"take": take, "workflow": b.DmsInbox != "" && !p.Inline && !strings.HasPrefix(p.ContentType, "image/"),
			"handling": nilIfEmpty(hd)}); err != nil {
			return err
		}
	}
	return nil
}

// partnerIndex: Mailadresse → Partner (Kommunikationsarten der Kategorie EMAIL). Ohne
// Partnermodul leer.
func (m *Module) partnerIndex(ctx context.Context) map[string]string {
	out := map[string]string{}
	types, err := m.list(ctx, "PartnerCommType", map[string]any{}, 1000)
	if err != nil {
		return out
	}
	for _, t := range types {
		if !strings.EqualFold(crud.Str(t["category_code"]), "EMAIL") {
			continue
		}
		contacts, err := m.list(ctx, "PartnerContact", map[string]any{"comm_type_code": crud.Str(t["code"])}, 100000)
		if err != nil {
			continue
		}
		for _, c := range contacts {
			e := strings.ToLower(strings.TrimSpace(crud.Str(c["value"])))
			if e != "" && out[e] == "" {
				out[e] = crud.Str(c["bp_id"])
			}
		}
	}
	return out
}

func gzipB64(b []byte) (string, error) {
	var buf bytes.Buffer
	w := gzip.NewWriter(&buf)
	if _, err := w.Write(b); err != nil {
		return "", err
	}
	if err := w.Close(); err != nil {
		return "", err
	}
	return base64.StdEncoding.EncodeToString(buf.Bytes()), nil
}

func gunzipB64(s string) ([]byte, error) {
	b, err := base64.StdEncoding.DecodeString(s)
	if err != nil {
		return nil, err
	}
	r, err := gzip.NewReader(bytes.NewReader(b))
	if err != nil {
		return nil, err
	}
	defer r.Close()
	return io.ReadAll(r)
}

// dropGone: offene Mails der Liste, die es im Ordner nicht mehr gibt (im Postfach bzw. in
// Gmail gelöscht, archiviert oder verschoben), verlassen die Liste; im Gedächtnis „im
// Postfach nicht mehr vorhanden“. Nur bei gleicher UIDVALIDITY.
func (m *Module) dropGone(ctx context.Context, b *box, f mailbox.Folder, validity uint32, uids []uint32) (int, error) {
	have := make(map[uint32]bool, len(uids))
	for _, u := range uids {
		have[u] = true
	}
	res, err := m.db.Query(ctx, "SELECT seen_id, uid FROM mail__seen WHERE company_code = ? AND mailbox = ? AND folder = ? AND uid_validity = ? AND decision = ?",
		b.CC, b.Code, f.Name, int64(validity), decOpen)
	if err != nil {
		return 0, err
	}
	n := 0
	for _, r := range res.Rows {
		if have[uint32(toInt(r[1]))] {
			continue
		}
		row := &msgRow{CC: b.CC, Seen: crud.Str(r[0])}
		if err := m.closeSeen(ctx, row, map[string]any{"decision": decGone, "reason": "im Postfach nicht mehr vorhanden"}); err != nil {
			return n, err
		}
		n++
	}
	return n, nil
}
