package export

import (
	"context"
	"encoding/json"
	"strings"

	"github.com/coremesh-labs/coremesh-erp/pkg/cm1"
	"github.com/coremesh-labs/coremesh/pkg/sdk/crud"
)

// Zusatzangaben je Dokument (seit 0.15.0): Die Sichtart nennt Systemaufrufe der Fachmodule
// (info_calls, z. B. BankTransaction.documentPayments, JournalReference.documents). Jeder
// bekommt {company_code, dokumente: [{id, refs: ["Object|Schlüssel", …]}]} (Bezüge aus dem DMS)
// und liefert {items: {<Dokument>: [Angabe, …]}}; die Angaben stehen im Index der Ablage am
// Element („angaben“, z. B. Zahlung aus dem Kontoauszug, Buchungssatz). Ändern sie sich ohne
// neues Dokument (z. B. Zahlung später gebucht), schreibt der Zeitgeber den Index neu
// (refreshDocInfo; Prüfsumme info_hash am Dataset). Ein Aufruf, der scheitert, fehlt nur.

func (m *Module) infoCalls(ctx context.Context, cc, viewType string) []string {
	r, err := m.one(ctx, "SELECT COALESCE(info_calls, '') FROM export__view_type WHERE company_code = ? AND code = ?", cc, viewType)
	if err != nil || r == nil {
		return nil
	}
	var out []string
	for _, c := range strings.Split(crud.Str(r[0]), ",") {
		if c = strings.TrimSpace(c); strings.Contains(c, ".") {
			out = append(out, c)
		}
	}
	return out
}

// docInfo: Angaben je Dokument aus den Aufrufen der Sichtart; nil ohne Aufrufe.
func (m *Module) docInfo(ctx context.Context, cc, viewType string, docIDs []string) map[string][]any {
	calls := m.infoCalls(ctx, cc, viewType)
	if len(calls) == 0 || len(docIDs) == 0 {
		return nil
	}
	want := map[string]bool{}
	for _, id := range docIDs {
		want[id] = true
	}
	refs := map[string][]string{}
	resp, err := m.services.Call(ctx, "DmsDocumentRef", "list", map[string]any{"query": map[string]any{}})
	if err != nil {
		m.log.Warn("Zusatzangaben: Bezüge nicht gelesen", "error", err)
		return nil
	}
	p, _ := resp.Payload.(map[string]any)
	items, _ := p["items"].([]any)
	for _, x := range items {
		r, _ := x.(map[string]any)
		id := crud.Str(r["document_id"])
		if !want[id] || (r["is_active"] != nil && !crud.AsBool(r["is_active"])) {
			continue
		}
		refs[id] = append(refs[id], crud.Str(r["object"])+"|"+crud.Str(r["object_key"]))
	}
	var docs []any
	for _, id := range docIDs {
		if len(refs[id]) > 0 {
			docs = append(docs, map[string]any{"id": id, "refs": refs[id]})
		}
	}
	out := map[string][]any{}
	if len(docs) == 0 {
		return out
	}
	for _, c := range calls {
		obj, act, _ := strings.Cut(c, ".")
		resp, err := m.services.Call(ctx, obj, act, map[string]any{"company_code": cc, "dokumente": docs})
		if err != nil {
			m.log.Warn("Zusatzangaben: Aufruf gescheitert", "call", c, "error", err)
			continue
		}
		p, _ := resp.Payload.(map[string]any)
		got, _ := p["items"].(map[string]any)
		for id, v := range got {
			if l, ok := v.([]any); ok && want[id] {
				out[id] = append(out[id], l...)
			}
		}
	}
	return out
}

func infoHash(info map[string][]any) string {
	if len(info) == 0 {
		return ""
	}
	b, _ := json.Marshal(info) // Schlüssel sortiert
	return cm1.Hash(b)
}

// refreshDocInfo: Angaben der gelieferten Datasets eines Ziels neu bestimmen; bei Änderung
// den Index (neue Fassung) neu schreiben. Anzahl neu geschriebener Indexe.
func (m *Module) refreshDocInfo(ctx context.Context, cc, code string) (int, error) {
	res, err := m.db.Query(ctx, `SELECT d.dataset_id, d.store_id, COALESCE(d.view_type, ''), COALESCE(d.info_hash, ''), d.store_index FROM export__dataset d
		JOIN export__view_type t ON t.company_code = d.company_code AND t.code = d.view_type
		WHERE d.company_code = ? AND d.store_target = ? AND COALESCE(d.store_version, 0) > 0 AND d.status <> ? AND COALESCE(t.info_calls, '') <> ''
		AND d.store_index IS NOT NULL`, cc, code, dsDeleted)
	if err != nil || len(res.Rows) == 0 {
		return 0, err
	}
	t, err := m.storeTarget(ctx, cc, code)
	if err != nil {
		return 0, err
	}
	n := 0
	for _, r := range res.Rows {
		dsID, storeID, vt, old := crud.Str(r[0]), crud.Str(r[1]), crud.Str(r[2]), crud.Str(r[3])
		var idx dsIndex
		if err := json.Unmarshal([]byte(crud.Str(r[4])), &idx); err != nil {
			continue
		}
		files, err := m.db.Query(ctx, `SELECT path, document_id FROM export__store_file WHERE company_code = ? AND target = ? AND dataset_id = ? AND kind = ?
			AND document_id IS NOT NULL AND deleted_at IS NULL`, cc, code, dsID, fileData)
		if err != nil {
			return n, err
		}
		docOf := map[string]string{}
		for _, f := range files.Rows {
			docOf[crud.Str(f[0])] = crud.Str(f[1])
		}
		var ids []string
		for _, e := range idx.Elemente {
			if d := docOf[e.Ref]; d != "" && !isObject(d) {
				ids = append(ids, d)
			}
		}
		info := m.docInfo(ctx, cc, vt, ids)
		if info == nil {
			continue
		}
		h := infoHash(info)
		if h == old {
			continue
		}
		for i := range idx.Elemente {
			idx.Elemente[i].Angaben = info[docOf[idx.Elemente[i].Ref]]
		}
		if err := m.rewriteIndex(ctx, t, dsID, storeID, &idx); err != nil {
			return n, err
		}
		if _, err := m.db.Exec(ctx, "UPDATE export__dataset SET info_hash = ? WHERE company_code = ? AND dataset_id = ?", nilIfEmpty(h), cc, dsID); err != nil {
			return n, err
		}
		n++
	}
	return n, nil
}

// rewriteIndex: Index mit dem jetzigen Schlüssel des Datasets als neue Fassung schreiben.
func (m *Module) rewriteIndex(ctx context.Context, t *storeTgt, dsID, storeID string, idx *dsIndex) error {
	w, err := t.writer()
	if err != nil {
		return err
	}
	sk, err := m.serverKeys(ctx)
	if err != nil {
		return err
	}
	key, err := m.currentDatasetKey(ctx, t.cc, dsID, storeID)
	if err != nil {
		return err
	}
	rcpt, err := cm1.Recipient(key.public)
	if err != nil {
		return err
	}
	idx.Fassung++
	idx.Geliefert = m.stamp()
	ij, _ := json.Marshal(idx)
	ip := "i/" + storeID
	b, err := cm1.Seal(cm1.Header{Kind: cm1.KindDataset, Path: ip, Key: key.name, ContentType: cm1.TypeDataset, Packing: cm1.PackGzip}, ij, rcpt, sk.signer, m.now())
	if err != nil {
		return err
	}
	if err := w.put(ip, b); err != nil {
		return err
	}
	if err := m.recordFile(ctx, t, ip, fileDataset, dsID, "", "", key.name, cm1.TypeDataset, "", int64(len(b))); err != nil {
		return err
	}
	_, err = m.db.Exec(ctx, "UPDATE export__dataset SET store_version = ?, store_at = ?, store_index = ? WHERE company_code = ? AND dataset_id = ?",
		idx.Fassung, idx.Geliefert, string(ij), t.cc, dsID)
	return err
}
