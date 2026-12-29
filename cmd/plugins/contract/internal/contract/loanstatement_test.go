package contract

import "testing"

// loanContract: Darlehen DA mit zwei Darlehensgebern, Kondition und gebuchten Sollstellungen direkt in der DB.
func (e *env) loanContract(repayment string, prior any, postings [][]any) string {
	e.t.Helper()
	e.partner("UH1", "Schwerdtlein", "CREDITOR")
	c := e.create("Contract", map[string]any{"company_code": "1000", "contract_type": "DA", "designation": "Privatdarlehen",
		"partner_id": "INS", "valid_from": "2025-01-01", "signed_date": "2014-07-01"})["contract_id"].(string)
	for _, p := range []string{"INS", "UH1"} {
		if _, err := e.h.db.Exec(`INSERT INTO contract__partner (company_code, contract_id, role_code, partner_id, valid_from, valid_to, share)
			VALUES ('1000', ?, 'CREDITOR', ?, '2025-01-01', '9999-12-31', 50)`, c, p); err != nil && p == "UH1" {
			e.t.Fatal(err)
		}
	}
	if _, err := e.h.db.Exec(`INSERT INTO contract__loan (company_code, contract_id, valid_from, valid_to, principal, disbursement_date, takeover,
		repayment_type, interest_rate, installment, frequency, due_day, day_count, loan_account, interest_account, interest_type, principal_type,
		special_type, disbursement_type, original_amount, prior_installments, purpose)
		VALUES ('1000', ?, '2025-01-01', '9999-12-31', 1500000, '2025-01-01', true, ?, '3', NULL, 'YEARLY', 31, '30/360', '356000', '7320',
		'DZ', 'DT', 'DS', 'AZ', NULL, ?, 'zur Kauffinanzierung')`, c, repayment, prior); err != nil {
		e.t.Fatal(err)
	}
	for i, p := range postings { // due, Konditionsart, Betrag, Beleg
		if _, err := e.h.db.Exec(`INSERT INTO contract__posting (company_code, contract_id, condition_type, object_id, position, period_from, sequence,
			kind, billing_period, period_to, due_date, amount, currency, account_number, status, draft_id, document_id, document_number, run_id, recorded_at)
			VALUES ('1000', ?, ?, '', 1, ?, ?, 'ORIGINAL', ?, ?, ?, ?, 'EUR', '7320', 'POSTED', 'X', 'X', ?, 'R', '2026-12-29T00:00:00Z')`,
			c, p[1], p[0], i, p[0], p[0], p[0], p[2], p[3]); err != nil {
			e.t.Fatal(err)
		}
	}
	return c
}

// Endfälliges Darlehen: nur Zinsen, Nummer nach den Raten vor der Übernahme, Zahlungstag aus dem
// Ausgleich, Restschuld aus dem Darlehenskonto, Ablage im DMS mit Bezug zum Vertrag.
func TestLoanStatementBullet(t *testing.T) {
	e := setup(t)
	e.basics()
	c := e.loanContract("BULLET", 11, [][]any{{"2026-12-31", "DZ", 45000, "1000001532"}})
	e.h.balances = map[string]int64{"356000": -1500000}
	e.h.openItems = []any{map[string]any{"document_number": "1000001532", "posting_date": "2026-12-31", "open_minor": 0,
		"clearings": []any{map[string]any{"against_payment": true, "against_posting_date": "2026-12-30"}}}}
	r := e.must("Contract", loanStatementAction, map[string]any{"id": "1000|" + c,
		"data": map[string]any{"yr_year": 2026, "yr_date": "2026-12-29", "yr_store": true}})
	if e.h.rendered["template"] != "LOAN_STATEMENT" || r["download"] == nil {
		t.Fatalf("Vorlage: %v %v", e.h.rendered, r)
	}
	d := e.h.rendered["data"].(map[string]any)
	loan := d["loan"].(map[string]any)
	rows := d["rows"].([]any)
	row := rows[0].(map[string]any)
	if loan["interest_only"] != true || loan["amount"] != 15000.0 || loan["balance_end"] != 15000.0 || loan["balance_start"] != 15000.0 ||
		len(rows) != 1 || row["no"] != int64(12) || row["interest"] != 450.0 || row["paid_on"] != "2026-12-30" || d["open"] != 0 {
		t.Fatalf("Daten: %v %v", loan, rows)
	}
	if ps := d["recipient"].(map[string]any)["persons"].([]any); len(ps) != 2 {
		t.Fatalf("Empfänger: %v", ps)
	}
	if len(e.h.stored) != 1 || e.h.stored[0]["doc_type"] != "LETTER" || e.h.stored[0]["doc_date"] != "2026-12-29" {
		t.Fatalf("DMS: %v", e.h.stored)
	}
}

// Annuität: Kapital am Jahresanfang = Ende + Tilgung, je Rate Rest, offene Rate ohne Zahlungstag.
func TestLoanStatementAnnuity(t *testing.T) {
	e := setup(t)
	e.basics()
	c := e.loanContract("ANNUITY", nil, [][]any{
		{"2026-01-01", "DZ", 10140, "D1"}, {"2026-01-01", "DT", 10860, "D1"},
		{"2026-02-01", "DZ", 10121, "D2"}, {"2026-02-01", "DT", 10879, "D2"}})
	e.h.balances = map[string]int64{"356000": -6061961}
	e.h.openItems = []any{
		map[string]any{"document_number": "D0", "posting_date": "2026-01-01", "open_minor": 0, "clearings": []any{map[string]any{"against_payment": false, "against_posting_date": "2026-01-01"}}},
		map[string]any{"document_number": "D1", "posting_date": "2026-01-01", "open_minor": 0, "clearings": []any{map[string]any{"against_payment": true, "against_posting_date": "2026-01-02"}}},
		map[string]any{"document_number": "D2", "posting_date": "2026-02-01", "open_minor": 21000},
		map[string]any{"document_number": "Z1", "posting_date": "2026-01-02", "payment": true, "open_minor": 0}}
	e.must("Contract", loanStatementAction, map[string]any{"id": "1000|" + c, "data": map[string]any{"yr_year": 2026}})
	d := e.h.rendered["data"].(map[string]any)
	loan, tot := d["loan"].(map[string]any), d["totals"].(map[string]any)
	rows := d["rows"].([]any)
	r0, r1 := rows[0].(map[string]any), rows[1].(map[string]any)
	if loan["interest_only"] != false || loan["balance_start"] != 60837.0 || loan["balance_end"] != 60619.61 ||
		r0["no"] != int64(1) || r0["capital"] != 60837.0 || r0["balance"] != 60728.4 || r0["payment"] != 210.0 || r0["paid_on"] != "2026-01-02" ||
		r1["paid_on"] != "" || tot["interest"] != 202.61 || tot["repayment"] != 217.39 || d["open"] != 1 {
		t.Fatalf("Daten: %v %v %v", loan, tot, rows)
	}
	if len(e.h.stored) != 0 {
		t.Fatalf("ohne Ablage: %v", e.h.stored)
	}
}
