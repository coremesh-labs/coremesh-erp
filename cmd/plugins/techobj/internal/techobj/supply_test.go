package techobj

import (
	"strings"
	"testing"

	"github.com/coremesh-labs/coremesh/pkg/sdk"
	"github.com/coremesh-labs/coremesh/pkg/sdk/metamodel"
)

// TestAssignContract: Vertrag zuordnen, Versorgerwechsel, Auswahl nach Vertragsart, Anzeige am
// Messpunkt und Hinweis in der Übersicht, wenn ein Vertrag fehlt oder endet.
func TestAssignContract(t *testing.T) {
	e := setup(t)
	e.fixtures()
	mk := func(object string, d map[string]any) {
		d["company_code"] = "1000"
		e.create(object, d)
	}
	for id, from := range map[string]string{"VE-1": "2020-01-01", "VE-2": "2025-04-01"} {
		e.h.objects["Contract|1000|"+id]["valid_from"], e.h.objects["Contract|1000|"+id]["valid_to"] = from, "9999-12-31"
	}
	e.h.lists = map[string][]map[string]any{"Contract": {}}
	for _, id := range []string{"VE-1", "VE-2", "MV-1"} {
		c := e.h.objects["Contract|1000|"+id]
		c["company_code"] = "1000"
		e.h.lists["Contract"] = append(e.h.lists["Contract"], c)
	}
	mk("TechObjectType", map[string]any{"object_class": "ZAEHLER", "designation": "Stromzähler", "medium": "STROM"})
	for i, own := range []string{"VERSORGER", "EIGEN"} {
		n := []string{"1", "2"}[i]
		mk("TechObject", map[string]any{"type_id": "GT0001", "designation": "Zähler " + n, "ownership": own, "valid_from": "2020-01-01"})
		mk("MeterPoint", map[string]any{"designation": "Strom " + n, "medium": "STROM", "valid_from": "2020-01-01"})
		mk("MeterInstallation", map[string]any{"point_id": "MP000" + n, "equipment_id": "ZA000" + n, "valid_from": "2020-01-01"})
	}
	mk("MeterPointRelation", map[string]any{"parent_id": "MP0001", "child_id": "MP0002", "relation_type": "SUB", "valid_from": "2020-01-01"})
	overview := func() string {
		t.Helper()
		return tableText(e.must("TechObject", "overview", map[string]any{"data": map[string]any{"ov_company": "1000"}}))
	}
	if o := overview(); strings.Count(o, "kein Vertrag zugeordnet") != 1 {
		t.Fatalf("Vertrag fehlt nur am Zähler des Versorgers:\n%s", o)
	}
	resp, err := e.p.Handle(e.ctx, sdk.Request{Object: "MeterPoint", Action: "formState", Payload: metamodel.FormStateRequest{Mode: "action", Action: "assignContract", ID: "1000|MP0001", Values: map[string]string{}}})
	if err != nil {
		t.Fatal(err)
	}
	if o := resp.Payload.(metamodel.FormState).Fields["ct_contract"].Options; len(o) != 2 || o[0].Value != "VE-1" {
		t.Fatalf("Auswahl: %v", o)
	}
	assign := func(data map[string]any) (map[string]any, error) {
		return e.call("MeterPoint", "assignContract", map[string]any{"id": "1000|MP0001", "data": data})
	}
	if _, err := assign(map[string]any{"ct_contract": "VE-1"}); err != nil {
		t.Fatal(err)
	}
	_, err = assign(map[string]any{"ct_contract": "VE-1"})
	expect(t, err, sdk.ErrInvalidArgument, "schon zugeordnet")
	_, err = assign(map[string]any{"ct_contract": "VE-2", "ct_from": "2020-01-01"})
	expect(t, err, sdk.ErrInvalidArgument, "gleicher Beginn")
	_, err = assign(map[string]any{"ct_contract": "VE-9"})
	expect(t, err, sdk.ErrInvalidArgument, "unbekannter Vertrag")
	// Versorgerwechsel: ab Beginn des neuen Vertrags, der alte endet am Tag davor
	r, err := assign(map[string]any{"ct_contract": "VE-2"})
	if err != nil || !strings.Contains(str(r["message"]), "bisher VE-1 bis 31.03.2025") {
		t.Fatalf("Wechsel: %v %v", r, err)
	}
	if c := str(e.must("MeterPoint", "get", map[string]any{"id": "1000|MP0001"})["contract"]); c != "Vertrag VE-2 Fernwärme Walpurgis" {
		t.Fatalf("Vertrag: %q", c)
	}
	if c := str(e.must("MeterPoint", "get", map[string]any{"id": "1000|MP0002"})["contract"]); c != "über MP0001 Strom 1" {
		t.Fatalf("Unterzähler: %q", c)
	}
	if o := overview(); strings.Contains(o, "Vertrag") {
		t.Fatalf("nichts offen:\n%s", o)
	}
	e.h.objects["Contract|1000|VE-2"]["valid_to"] = "2025-12-31"
	if o := overview(); !strings.Contains(o, "ist am 31.12.2025 beendet") {
		t.Fatalf("beendet:\n%s", o)
	}
}

func TestReferenceOf(t *testing.T) {
	r := map[string]any{"customer_number": "", "external_number": "VE-X"}
	if v := referenceOf(r, "customer_number, external_number"); v != "VE-X" {
		t.Fatal(v)
	}
	r["customer_number"] = "4711"
	if v := referenceOf(r, "customer_number,external_number"); v != "4711" {
		t.Fatal(v)
	}
}
