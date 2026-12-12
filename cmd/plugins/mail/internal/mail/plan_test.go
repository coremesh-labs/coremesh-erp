package mail

import (
	"fmt"
	"strings"
	"testing"
)

// Seit 0.6.0: Zuordnen merkt vor (Mail bleibt in der Liste, Ablage steht an ihr), Ablegen führt aus.
func TestPlanThenFile(t *testing.T) {
	w := newWorld(t, 100)
	w.must(mailboxObject, "fill", map[string]any{"id": "2000|FAUST"})
	w.h.processes = append(w.h.processes, map[string]any{"process_id": "SM-2026-0001", "process_type": "SCHADEN"})
	id := w.msgID("Zählerstand Wohnung 3")
	if _, err := w.call(messageObject, "file", map[string]any{"id": id}); err == nil || !strings.Contains(err.Error(), "Noch nichts vorgemerkt") {
		t.Fatalf("Ablegen ohne Vormerkung: %v", err)
	}
	if _, err := w.call(messageObject, "assign", map[string]any{"id": id, "data": map[string]any{}}); err == nil {
		t.Fatal("ohne Vorgang vorgemerkt")
	}
	r := w.must(messageObject, "assign", map[string]any{"id": id, "data": map[string]any{"sel_process": "SM-2026-0001", "sel_contract": "MV-0003"}})
	if !strings.Contains(r["message"].(string), "Vorgang SM-2026-0001") {
		t.Fatalf("Meldung: %v", r["message"])
	}
	if len(w.h.stored) != 0 || len(w.h.entries) != 0 {
		t.Fatal("Vormerken hat schon abgelegt")
	}
	if l := w.str("SELECT plan_label FROM mail__message WHERE subject = 'Zählerstand Wohnung 3'"); !strings.Contains(l, "Vorgang SM-2026-0001") || !strings.Contains(l, "Vertrag MV-0003") {
		t.Fatalf("Ablage an der Mail: %q", l)
	}
	// Maske derselben Aktion: vorbelegt
	st := w.formState(messageObject, "assign", id, nil)
	if v := st.Fields["sel_contract"].Value; v == nil || *v != "MV-0003" || !strings.Contains(st.Message, "Vorgemerkt") {
		t.Fatalf("Maske: %+v / %s", st.Fields["sel_contract"], st.Message)
	}
	w.must(messageObject, "unplan", map[string]any{"id": id})
	if n := w.count("SELECT COUNT(*) FROM mail__message WHERE subject = 'Zählerstand Wohnung 3' AND plan_action IS NULL"); n != 1 {
		t.Fatal("Vormerkung nicht aufgehoben")
	}
	w.must(messageObject, "assign", map[string]any{"id": id, "data": map[string]any{"sel_process": "SM-2026-0001"}})
	w.must(messageObject, "file", map[string]any{"id": id})
	if len(w.h.entries) != 1 || w.count("SELECT COUNT(*) FROM mail__message WHERE subject = 'Zählerstand Wohnung 3'") != 0 {
		t.Fatal("nicht abgelegt")
	}
}

// Seit 0.6.1: Vertrag und Partner aus dem Vorgang – in der Maske (leere Felder) und beim Ablegen.
func TestProcessDefaults(t *testing.T) {
	w := newWorld(t, 100)
	w.must(mailboxObject, "fill", map[string]any{"id": "2000|FAUST"})
	w.h.processes = append(w.h.processes, map[string]any{"process_id": "SM-2026-0002", "process_type": "SCHADEN", "contract_id": "MV-0003", "partner_id": "4711"})
	id := w.msgID("Weinprobe")
	st := w.formState(messageObject, "assign", id, map[string]string{"sel_process": "SM-2026-0002"})
	if v := st.Fields["sel_contract"].Value; v == nil || *v != "MV-0003" {
		t.Fatalf("Vertrag aus dem Vorgang: %+v", st.Fields["sel_contract"])
	}
	st = w.formState(messageObject, "assign", id, map[string]string{"sel_process": "SM-2026-0002", "sel_contract": "MV-0001"})
	if _, ok := st.Fields["sel_contract"]; ok {
		t.Fatal("gewählter Vertrag überschrieben")
	}
	r := w.must(messageObject, "assign", map[string]any{"id": id, "data": map[string]any{"sel_process": "SM-2026-0002"}})
	if !strings.Contains(r["message"].(string), "(aus dem Vorgang)") {
		t.Fatalf("Ablage: %v", r["message"])
	}
	w.must(messageObject, "file", map[string]any{"id": id})
	found := false
	for _, s := range w.h.stored {
		if strings.Contains(fmt.Sprint(s), "MV-0003") {
			found = true
		}
	}
	if !found {
		t.Fatalf("Mail nicht am Vertrag des Vorgangs: %v", w.h.stored)
	}
}

// Seit 0.6.2: Vorgang/Vertrag als Felder, Partner aus dem Vertrag, Häkchen aus bleibt aus,
// Vertrag des Vorgangs auch beim erneuten Öffnen der Maske.
func TestPlanFields(t *testing.T) {
	w := newWorld(t, 100)
	w.must(mailboxObject, "fill", map[string]any{"id": "2000|FAUST"})
	w.h.processes = append(w.h.processes, map[string]any{"process_id": "TB-2026-0009", "process_type": "MIETTAGEBUCH", "contract_id": "MV-0003"})
	id := w.msgID("Weinprobe")
	w.must(messageObject, "assign", map[string]any{"id": id, "data": map[string]any{"sel_process": "TB-2026-0009", "sel_delete": false}})
	if s := w.str("SELECT plan_process || '|' || plan_contract || '|' || COALESCE(partner_id, '') FROM mail__message WHERE subject = 'Weinprobe'"); s != "TB-2026-0009|MV-0003|4712" {
		t.Fatalf("Felder an der Mail: %s", s)
	}
	st := w.formState(messageObject, "assign", id, nil)
	if v := st.Fields["sel_contract"].Value; v == nil || *v != "MV-0003" {
		t.Fatalf("Vertrag beim erneuten Öffnen: %+v", st.Fields["sel_contract"])
	}
	if v := st.Fields["sel_delete"].Value; v != nil {
		t.Fatalf("Häkchen löschen vorbelegt: %q", *v)
	}
}

// seit 0.6.4: „Neuer Vorgang …“ legt den Vorgang gleich an und merkt die Mail ihm zugeordnet vor.
func TestPlanNewProcessCreatesNow(t *testing.T) {
	w := newWorld(t, 100)
	w.must(mailboxObject, "fill", map[string]any{"id": "2000|FAUST"})
	id := w.msgID("Weinprobe")
	before := len(w.h.processes)
	r := w.must(messageObject, "newProcess", map[string]any{"id": id, "data": map[string]any{"sel_type": "SCHADEN", "sel_subject": "Fass in Auerbachs Keller"}})
	if len(w.h.processes) != before+1 {
		t.Fatalf("Vorgang nicht angelegt: %v", r["message"])
	}
	if !strings.Contains(r["message"].(string), "angelegt") {
		t.Fatalf("Meldung: %v", r["message"])
	}
	if s := w.str("SELECT plan_action || '|' || COALESCE(plan_process, '') FROM mail__message WHERE subject = 'Weinprobe'"); !strings.HasPrefix(s, "assign|") || s == "assign|" {
		t.Fatalf("Vormerkung: %s", s)
	}
	if len(w.h.stored) != 0 {
		t.Fatal("schon abgelegt")
	}
	w.must(messageObject, "file", map[string]any{"id": id})
	if len(w.h.processes) != before+1 || len(w.h.entries) != 1 {
		t.Fatalf("beim Ablegen: %d Vorgänge, %d Verlauf", len(w.h.processes), len(w.h.entries))
	}
}

// Seit 0.20.0: Stand „vorgemerkt“, passende Aktionen und Filter „Vorgemerkt“ der Liste.
func TestStageAndPlannedFilter(t *testing.T) {
	w := newWorld(t, 100)
	w.must(mailboxObject, "fill", map[string]any{"id": "2000|FAUST"})
	w.h.processes = append(w.h.processes, map[string]any{"process_id": "SM-2026-0001", "process_type": "SCHADEN"})
	id := w.msgID("Zählerstand Wohnung 3")
	get := func() map[string]any { return w.must(messageObject, "get", map[string]any{"id": id}) }
	if r := get(); r["stage"] != r["status"] || fmt.Sprint(r["_hidden_actions"]) != "[file unplan]" {
		t.Fatalf("offen: %v %v", r["stage"], r["_hidden_actions"])
	}
	w.must(messageObject, "assign", map[string]any{"id": id, "data": map[string]any{"sel_process": "SM-2026-0001"}})
	if r := get(); r["stage"] != stPlanned || r["_hidden_actions"] != nil {
		t.Fatalf("vorgemerkt: %v %v", r["stage"], r["_hidden_actions"])
	}
	list := func(q map[string]any) int {
		return len(w.must(messageObject, "list", map[string]any{"query": q})["items"].([]any))
	}
	all, yes, no := list(map[string]any{}), list(map[string]any{"planned": "true"}), list(map[string]any{"planned": "false"})
	if yes != 1 || no != all-1 {
		t.Fatalf("Filter: alle %d, vorgemerkt %d, übrige %d", all, yes, no)
	}
}
