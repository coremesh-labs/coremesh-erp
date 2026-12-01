package process

import (
	"fmt"
	"strings"
	"testing"
)

// TestSubProcessFromTemplate: „Teilvorgang anlegen …“ – Maske aus dem Vorgang,
// Bezüge, offene Schritte und Partner in Rollen übernommen.
func TestSubProcessFromTemplate(t *testing.T) {
	e := setup(t)
	e.at("2026-11-08")
	e.h.partners["BP-FAUST"] = "Heinrich Faust"
	e.h.partners["BP-WAGNER"] = "Wagner"
	e.h.partners["BP-VALENTIN"] = "Valentin"
	e.h.refs["RentObject|1000|AK-01"] = true
	e.create(processObject, map[string]any{"company_code": "1000", "process_type": "SCHADEN", "subject": "Sanierung Studierzimmer",
		"description": "Dach, Elektro und Maler; Bauzeit bis Ostern.", "partner_id": "BP-FAUST", "object_id": "AK-01", "follow_up": "2026-11-20"})
	e.create(partnerObject, map[string]any{"company_code": "1000", "process_id": "SM-2026-0001", "role_code": "CRAFTSMAN", "partner_id": "BP-WAGNER"})
	open0 := len(e.steps("SM-2026-0001"))
	e.must(stepObject, "done", map[string]any{"id": "1000|SM-2026-0001|10"})

	st := e.must(processObject, "formState", map[string]any{"mode": "action", "action": actSubProcess, "id": "1000|SM-2026-0001", "values": map[string]string{}})
	fields := fmt.Sprint(st["fields"])
	for _, want := range []string{"Sanierung Studierzimmer", "Dach, Elektro und Maler", "SCHADEN", "BP-FAUST", "2026-11-20"} {
		if !strings.Contains(fields, want) {
			t.Fatalf("Maske ohne %q: %s", want, fields)
		}
	}
	r := e.must(processObject, actSubProcess, map[string]any{"id": "1000|SM-2026-0001", "data": map[string]any{"sub_type": "SCHADEN",
		"sub_subject": "Sanierung Studierzimmer – Elektro", "sub_description": "Leitungen erneuern.", "sub_partner": "BP-VALENTIN", "sub_follow_up": "2026-11-20"}})
	if !strings.Contains(fmt.Sprint(r["message"]), "SM-2026-0002") {
		t.Fatalf("Meldung: %v", r)
	}
	c := e.get("SM-2026-0002")
	if c["parent_id"] != "SM-2026-0001" || c["object_id"] != "AK-01" || c["partner_id"] != "BP-VALENTIN" || c["description"] != "Leitungen erneuern." {
		t.Fatalf("Teilvorgang: %v", c)
	}
	if n := len(e.steps("SM-2026-0002")); n != open0-1 {
		t.Fatalf("Schritte: %d statt %d", n, open0-1)
	}
	if n := e.count("SELECT COUNT(*) FROM process__partner WHERE process_id = 'SM-2026-0002' AND role_code = 'CRAFTSMAN'"); n != 1 {
		t.Fatalf("Partner in Rollen: %d", n)
	}
	// ohne Übernahme: Schrittvorlage, keine Partner
	e.must(processObject, actSubProcess, map[string]any{"id": "1000|SM-2026-0001", "data": map[string]any{"sub_type": "SCHADEN",
		"sub_subject": "Sanierung – Maler", "sub_follow_up": "2026-11-20", "sub_no_steps": true, "sub_no_partners": true}})
	if n := len(e.steps("SM-2026-0003")); n != open0 {
		t.Fatalf("Schrittvorlage: %d statt %d", n, open0)
	}
	if n := e.count("SELECT COUNT(*) FROM process__partner WHERE process_id = 'SM-2026-0003'"); n != 0 {
		t.Fatalf("Partner ohne Übernahme: %d", n)
	}
}

// TestProcessMail: „E-Mail schreiben …“ – Maske mit Partner, Betreff und Bezügen; Entwurf mit Vorgang.
func TestProcessMail(t *testing.T) {
	e := setup(t)
	e.at("2026-11-08")
	e.h.partners["BP-VALENTIN"] = "Valentin"
	e.h.refs["RentObject|1000|AK-01"] = true
	e.h.records = map[string]map[string]any{"RentObject|1000|AK-01": {"designation": "Studierzimmer"}}
	e.create(processObject, map[string]any{"company_code": "1000", "process_type": "SCHADEN", "subject": "Dach undicht",
		"partner_id": "BP-VALENTIN", "object_id": "AK-01"})
	st := e.must(processObject, "formState", map[string]any{"mode": "action", "action": actMail, "id": "1000|SM-2026-0001", "values": map[string]string{}})
	fields := fmt.Sprint(st["fields"])
	for _, want := range []string{"SM-2026-0001 Dach undicht", "BP-VALENTIN", "Studierzimmer (AK-01)"} {
		if !strings.Contains(fields, want) {
			t.Fatalf("Maske ohne %q: %s", want, fields)
		}
	}
	r := e.must(processObject, actMail, map[string]any{"id": "1000|SM-2026-0001", "data": map[string]any{"mail_partners": "BP-VALENTIN",
		"mail_subject": "SM-2026-0001 Dach undicht", "mail_body": "Guten Tag"}})
	if len(e.h.composed) != 1 || e.h.composed[0]["process_id"] != "SM-2026-0001" || fmt.Sprint(e.h.composed[0]["partner_ids"]) != "[BP-VALENTIN]" {
		t.Fatalf("Entwurf: %v", e.h.composed)
	}
	if nav, _ := r["navigate"].(map[string]any); nav["object"] != "MailOutgoing" {
		t.Fatalf("Navigation: %v", r)
	}
}

// TestProcessMailTenants (0.20.0): Mieter des Gebäudes zum Ankreuzen, „Alle Mieter ankreuzen“
// schaltet die Blindkopie ein; der Entwurf geht mit allen Partnern und bcc an den Postausgang.
func TestProcessMailTenants(t *testing.T) {
	e := setup(t)
	e.at("2026-11-08")
	e.h.partners["BP-VALENTIN"] = "Valentin"
	e.h.partners["BP-FROSCH"] = "Frosch"
	e.h.partners["BP-BRANDER"] = "Brander"
	e.h.records = map[string]map[string]any{"RentObject|1000|AK-01": {"designation": "Studierzimmer", "building_id": "AUERB"}}
	e.create(processObject, map[string]any{"company_code": "1000", "process_type": "SCHADEN", "subject": "Wasser abgestellt",
		"partner_id": "BP-VALENTIN", "object_id": "AK-01"})
	fs := func(values map[string]string) map[string]any {
		st := e.must(processObject, "formState", map[string]any{"mode": "action", "action": actMail, "id": "1000|SM-2026-0001", "values": values})
		return st["fields"].(map[string]any)
	}
	f := fs(map[string]string{})
	if o := fmt.Sprint(f["mail_partners"]); !strings.Contains(o, "Frosch – Mieter") || !strings.Contains(o, "Brander – Mieter") ||
		fmt.Sprint(f["mail_partners"].(map[string]any)["value"]) != "BP-VALENTIN" {
		t.Fatalf("Auswahl: %s", o)
	}
	f = fs(map[string]string{"mail_subject": "x", "mail_partners": "BP-VALENTIN", "mail_tenants": "true"})
	if v := fmt.Sprint(f["mail_partners"].(map[string]any)["value"]); v != "BP-VALENTIN,BP-FROSCH,BP-BRANDER" ||
		fmt.Sprint(f["mail_bcc"].(map[string]any)["value"]) != "true" {
		t.Fatalf("alle Mieter: %v", f)
	}
	e.must(processObject, actMail, map[string]any{"id": "1000|SM-2026-0001", "data": map[string]any{"mail_partners": []any{"BP-FROSCH", "BP-BRANDER"},
		"mail_partner": "BP-VALENTIN", "mail_bcc": true, "mail_subject": "SM-2026-0001 Wasser abgestellt", "mail_body": "Guten Tag"}})
	if c := e.h.composed; len(c) != 1 || fmt.Sprint(c[0]["partner_ids"]) != "[BP-FROSCH BP-BRANDER BP-VALENTIN]" || c[0]["bcc"] != true {
		t.Fatalf("Entwurf: %v", c)
	}
}
