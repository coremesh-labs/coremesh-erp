package agent

import (
	"bytes"
	"encoding/base64"
	"fmt"
	"image"
	"image/png"
	"strings"
	"testing"

	"github.com/coremesh-labs/coremesh/pkg/sdk"
	"github.com/coremesh-labs/coremesh/pkg/sdk/metamodel"
)

// meterWorld: Mail mit Foto und PDF, Zähler mit Nummern und Ablesungen; Ausführer KI-Dienst.
func meterWorld(t *testing.T) *env {
	e := setup(t, nil)
	obj := func(o, title string) any { return map[string]any{"object": o, "title": title, "available": true} }
	e.h.modules = []any{
		map[string]any{"name": "mail", "title": "Post", "available": true, "objects": []any{obj("MailMessage", "Posteingang"), obj("MailPart", "Anhänge")}},
		map[string]any{"name": "techobj", "title": "Technik", "available": true, "objects": []any{obj("TechObject", "Geräte"), obj("TechObjectNumber", "Nummern"), obj("MeterReading", "Ablesungen")}},
	}
	b64 := func(s string) string { return base64.StdEncoding.EncodeToString([]byte(s)) }
	def := func(d map[string]any) (any, bool, error) {
		return map[string]any{"available": true, "definition": d}, true, nil
	}
	f := func(key, label, typ string, required bool, lookup string) map[string]any {
		m := map[string]any{"key": key, "label": label, "type": typ, "editable": true, "listable": true, "required": required}
		if lookup != "" {
			m["lookup"] = map[string]any{"object": lookup, "value_field": key, "label_fields": []any{"designation"}, "filters": map[string]any{"company_code": "company_code"}}
		}
		return m
	}
	create := []any{map[string]any{"name": "create", "kind": "create"}}
	e.h.extra = func(call string, p map[string]any) (any, bool, error) {
		switch call {
		case "Catalog.GetDefinition":
			switch p["object"] {
			case "MailMessage":
				return def(map[string]any{"name": "MailMessage", "title": "Posteingang", "filters": []any{"company_code", "msg_id"},
					"list_layout": map[string]any{"lines": []any{[]any{"subject", "von"}, []any{"parts"}}},
					"fields":      []any{f("subject", "Betreff", "text", false, ""), f("von", "Von", "text", false, ""), f("parts", "Anhänge", "number", false, "")},
					"sections": []any{map[string]any{"key": "teile", "title": "Anhänge", "relation": map[string]any{"object": "MailPart", "foreign_key": "msg_id",
						"match": map[string]any{"company_code": "company_code", "msg_id": "msg_id"}}}}})
			case "MailPart":
				return def(map[string]any{"name": "MailPart", "title": "Anhänge", "filters": []any{"company_code", "msg_id"}, "title_field": "name",
					"fields": []any{f("name", "Name", "text", false, "")}, "sections": []any{map[string]any{"key": "a", "title": "Ansicht", "viewer": true}}})
			case "TechObjectNumber":
				return def(map[string]any{"name": "TechObjectNumber", "title": "Nummern", "actions": create, "fields": []any{
					f("company_code", "Buchungskreis", "text", true, "CompanyCode"), f("equipment_id", "Gerät", "text", true, "TechObject"),
					f("number_type", "Nummernart", "text", true, "TechNumberType"), f("number", "Nummer", "text", true, ""), f("note", "Bemerkung", "text", false, "")}})
			}
		case "CompanyCode.list":
			return map[string]any{"items": []any{map[string]any{"company_code": "2000", "designation": "VuV"}}}, true, nil
		case "TechNumberType.list":
			return map[string]any{"items": []any{map[string]any{"number_type": "SERIAL", "designation": "Seriennummer"}, map[string]any{"number_type": "METER", "designation": "Zählernummer"}}}, true, nil
		case "TechObject.list":
			var items []any
			for i := range 60 {
				items = append(items, map[string]any{"_id": fmt.Sprintf("2000|ZA%04d", i), "equipment_id": fmt.Sprintf("ZA%04d", i), "designation": fmt.Sprintf("Zähler %d", i)})
			}
			return map[string]any{"items": items}, true, nil
		case "TechObject.get":
			if p["id"] == "2000|ZA0005" {
				return map[string]any{"_id": p["id"], "designation": "Zähler 5"}, true, nil
			}
			return nil, true, sdk.ErrNotFound
		case "MailMessage.list":
			return map[string]any{"items": []any{map[string]any{"_id": "2000|abc", "company_code": "2000", "msg_id": "abc", "a1": "x", "a2": "x", "a3": "x", "a4": "x", "a5": "x", "a6": "x", "a7": "x", "a8": "x",
				"subject": "Zählernummer", "von": "Wagner", "parts": 1}}}, true, nil
		case "MailMessage.get":
			return map[string]any{"_id": "2000|abc", "company_code": "2000", "msg_id": "abc", "subject": "Zählernummer"}, true, nil
		case "MailPart.list":
			return map[string]any{"items": []any{map[string]any{"_id": "2000|abc|1", "name": "foto.jpg"}}}, true, nil
		case "MailPart.content":
			switch p["id"] {
			case "2000|abc|1":
				return map[string]any{"content": b64("JPEG"), "content_type": "image/jpeg", "file_name": "foto.jpg"}, true, nil
			case "2000|abc|2":
				return map[string]any{"content": b64("MIT TEXT"), "content_type": "application/pdf", "file_name": "text.pdf"}, true, nil
			case "2000|abc|3":
				return map[string]any{"content": b64("SCAN"), "content_type": "application/pdf", "file_name": "scan.pdf"}, true, nil
			}
			return nil, true, sdk.ErrNotFound
		case "DmsDocument.readText":
			if p["content"] == b64("MIT TEXT") {
				return map[string]any{"text": "Der Zähler 260000310 wurde heute eingebaut."}, true, nil
			}
			return map[string]any{"text": "", "message": "Kein Text erkannt (Texterkennung)"}, true, nil
		case "TechObjectNumber.create":
			d := p["data"].(map[string]any)
			return map[string]any{"_id": fmt.Sprintf("2000|%v|%v|%v", d["equipment_id"], d["number_type"], d["number"])}, true, nil
		}
		return nil, false, nil
	}
	e.must(profileObject, "create", map[string]any{"data": map[string]any{"code": "BILD", "name": "Mit Bildern", "level": levelFull, "planner_model": "claude-opus-5-5",
		"executor_kind": execHosted, "executor_model": "claude-haiku-5-5", "modules": "dms, mail, techobj, ftss"}})
	return e
}

const doneStep = `{"aktion":"fertig","object":"","id":"","text":"","filter":"","status":"GEFUNDEN","kurzfassung":"SN 260000310","fundstellen":[{"object":"MailPart","id":"2000|abc|1","titel":"foto.jpg"}],"werte":[]}`

func tool(action, object, id, filter string) string {
	return fmt.Sprintf(`{"aktion":%q,"object":%q,"id":%q,"text":"","filter":%q,"status":"","kurzfassung":"","fundstellen":[],"werte":[]}`, action, object, id, filter)
}

// TestPhotoToNewNumber (0.7.0, Gespräch „Zählernummer vom Foto“): Mail finden, Anhang
// ansehen (Bild geht an den KI-Dienst), neue Nummer am Zähler vorschlagen, Person legt an.
func TestPhotoToNewNumber(t *testing.T) {
	e := meterWorld(t)
	if _, err := e.call(ruleObject, "create", map[string]any{"data": map[string]any{"code": "X", "effect": effectCreate}}); err == nil {
		t.Fatal("Anlegen ohne Object angenommen")
	}
	// nur die Bemerkung genannt – Pflichtfelder kommen von selbst
	e.must(ruleObject, "create", map[string]any{"data": map[string]any{"code": "NUMMER", "module": "techobj", "object": "TechObjectNumber", "effect": effectCreate, "change_fields": "note"}})
	prop := func(eq string) string {
		return fmt.Sprintf(`{"ergebnis_art":"VORSCHLAG","spalten":[],"schritte":[],"abschluss":"ERGEBNIS","aufbereitung":"","antwort":"Seriennummer laut [Foto](MailPart/2000|abc|1).","offen":"","vorschlaege":[{"object":"TechObjectNumber","id":"","felder":[{"feld":"equipment_id","wert":%q},{"feld":"number_type","wert":"Seriennummer"},{"feld":"number","wert":"260000310"},{"feld":"note","wert":"Foto aus Mail"}],"begruendung":"Foto"}]}`, eq)
	}
	e.h.planner = []string{
		`{"ergebnis_art":"VORSCHLAG","spalten":[],"schritte":[{"modul":"mail","ziel":"Mail mit Foto des Zählers finden und ansehen"}],"abschluss":"RUECKFRAGE","aufbereitung":"","antwort":"","offen":"","vorschlaege":[]}`,
		tool("liste", "MailMessage", "", "betreff=x"),
		tool("liste", "MailMessage", "", "company_code=2000"),
		tool("anzeigen", "MailMessage", "2000|abc", ""),
		tool("ansehen", "MailPart", "2000|abc|1", ""),
		doneStep,
		prop("ZA9999"),
		prop("2000|ZA0005"),
	}
	e.must(chatObject, "start", map[string]any{"data": map[string]any{"say_text": "Trage die Nummer vom Foto am Zähler ein", "start_profile": "BILD", "ask_profile": "BILD", "profile": "BILD"}})
	if len(e.h.sent) != 8 {
		t.Fatalf("Aufrufe: %d %v", len(e.h.sent), e.rows(`SELECT kind, title, output FROM agent__step`))
	}
	mustContain(t, fmt.Sprint(e.h.sent[0]["system"]), "Anlegbar", "equipment_id*: Gerät, Text – Verweis auf TechObject", "number_type*: Nummernart, Auswahl – Werte: SERIAL = Seriennummer", "note: Bemerkung", "auch Fotos")
	last := func(i int) string { ms := e.h.sent[i]["messages"].([]any); return fmt.Sprint(ms[len(ms)-1]) }
	mustContain(t, last(2), `Filter "betreff=x" geht bei MailMessage nicht`, "company_code, msg_id")
	mustContain(t, last(3), "subject: Zählernummer; von: Wagner; parts: 1")
	mustContain(t, last(4), "Anhänge: liste object=MailPart filter=company_code=2000; msg_id=abc")
	mustContain(t, last(5), "data:image/jpeg;base64,", "image_url", "foto.jpg")
	mustContain(t, last(7), "ZA9999", "gibt es nicht")
	if n := len(e.h.find("DmsDocument", "readText")); n != 0 {
		t.Errorf("Bild ging erst durch die Texterkennung: %d", n)
	}
	m := e.rows(`SELECT nr, text, refs FROM agent__message WHERE role = 'VORSCHLAG'`)
	if len(m) != 1 {
		t.Fatalf("Vorschläge: %v", m)
	}
	mustContain(t, fmt.Sprint(m[0][1]), "neu anlegen", "Nummern zu ZA0005 · Zähler 5", "- Nummernart: **Seriennummer**", "- Nummer: **260000310**", "- Buchungskreis: **VuV**")
	mustContain(t, fmt.Sprint(m[0][2]), "TechObject", "2000|ZA0005")
	if len(e.h.find("TechObjectNumber", "create")) != 0 {
		t.Fatal("ohne Bestätigung angelegt")
	}
	id := fmt.Sprintf("1|%v", m[0][0])
	var st metamodel.FormState
	resp, err := e.p.Handle(e.ctx, sdk.Request{Object: messageObject, Action: "formState", Payload: metamodel.FormStateRequest{Mode: "action", Action: decideAction, ID: id}})
	if err != nil {
		t.Fatal(err)
	}
	_ = sdk.Decode(resp.Payload, &st)
	mustContain(t, st.Message, "Neuer Eintrag: Nummern zu ZA0005", "angelegt wird mit Ihren Rechten")
	if len(st.Extra) != 5 || st.Extra[1].Lookup == nil || st.Extra[1].Lookup.Filters["company_code"] != "v_company_code" || st.Links[0].URL != "/open/TechObject/2000|ZA0005" {
		t.Fatalf("Maske: %+v", st)
	}
	out := e.must(messageObject, decideAction, map[string]any{"id": id, "button": btnExecute, "data": map[string]any{"v_number": "260000311"}})
	mustContain(t, fmt.Sprint(out["message"]), "Angelegt: Nummern zu ZA0005")
	d := e.h.find("TechObjectNumber", "create")[0]["data"].(map[string]any)
	if d["company_code"] != "2000" || d["equipment_id"] != "ZA0005" || d["number_type"] != "SERIAL" || d["number"] != "260000311" {
		t.Fatalf("create: %v", d)
	}
	mustContain(t, fmt.Sprint(e.rows(`SELECT proposal, text FROM agent__message WHERE role = 'VORSCHLAG'`)), "2000|ZA0005|SERIAL|260000311", "Ausgeführt", "vor dem Ausführen geändert: Nummer")
}

// TestViewFiles: PDF zuerst durch die Texterkennung im Haus, nur ohne Text geht es hinaus;
// der Ausführer im Haus bekommt weder Bilder noch PDF.
func TestViewFiles(t *testing.T) {
	e := meterWorld(t)
	p, err := e.m.loadProfile(e.ctx, "BILD")
	if err != nil {
		t.Fatal(err)
	}
	w, err := e.m.loadWorld(e.ctx, p)
	if err != nil {
		t.Fatal(err)
	}
	r := &run{P: p}
	out, err := e.m.toolView(e.ctx, r, w, "MailPart", "2000|abc|2")
	if err != nil || len(out.Parts) != 0 || !strings.Contains(out.Text, "260000310") {
		t.Fatalf("PDF mit Text: %+v %v", out, err)
	}
	out, err = e.m.toolView(e.ctx, r, w, "MailPart", "2000|abc|3")
	if err != nil || len(out.Parts) != 1 || !strings.Contains(fmt.Sprint(out.Parts), "data:application/pdf;base64,") {
		t.Fatalf("PDF ohne Text: %+v %v", out, err)
	}
	if _, err := e.m.toolView(e.ctx, r, w, "User", "1"); err == nil || !strings.Contains(err.Error(), "nicht freigegeben") {
		t.Errorf("gesperrt: %v", err)
	}
	local := *p
	local.ExecKind = execLocal
	for _, id := range []string{"2000|abc|1", "2000|abc|3"} {
		if out, err := e.m.toolView(e.ctx, &run{P: &local}, w, "MailPart", id); err == nil || len(out.Parts) != 0 {
			t.Errorf("im Haus %s: %+v", id, out)
		}
	}
}

// TestListRetry (0.7.1): mehrere Suchwörter einzeln, Filter mit voller id gekürzt.
func TestListRetry(t *testing.T) {
	e := meterWorld(t)
	p, _ := e.m.loadProfile(e.ctx, "BILD")
	w, err := e.m.loadWorld(e.ctx, p)
	if err != nil {
		t.Fatal(err)
	}
	fixed := e.h.extra
	e.h.extra = func(call string, p map[string]any) (any, bool, error) {
		it := func(ids ...string) (any, bool, error) {
			items := []any{}
			for _, id := range ids {
				items = append(items, map[string]any{"_id": "2000|" + id, "subject": "Betreff " + id})
			}
			return map[string]any{"items": items}, true, nil
		}
		switch {
		case call == "MailMessage.list" && p["q"] == "Foto":
			return it("a", "b")
		case call == "MailMessage.list" && p["q"] == "Zählernummer":
			return it("c", "b")
		case call == "MailMessage.list" && p["msg_id"] == "abc" && p["q"] == nil:
			return it("abc")
		case call == "MailMessage.list":
			return it()
		}
		return fixed(call, p)
	}
	out, err := e.m.toolList(e.ctx, w, "MailMessage", "Foto der Zählernummer", "", 12)
	if err != nil || !strings.Contains(out, "nach einzelnen Wörtern") || strings.Index(out, "Betreff b") > strings.Index(out, "Betreff a") || !strings.Contains(out, "Betreff c") {
		t.Errorf("Wörter: %s %v", out, err)
	}
	if out, err = e.m.toolList(e.ctx, w, "MailMessage", "", "msg_id=2000|abc", 12); err != nil || !strings.Contains(out, "Betreff abc") {
		t.Errorf("volle id: %s %v", out, err)
	}
	if out, _ = e.m.toolList(e.ctx, w, "MailMessage", "Unbekannt", "", 12); !strings.HasPrefix(out, "keine Einträge") {
		t.Errorf("nichts: %s", out)
	}
}

// fitImage: zu große Bilder werden verkleinert, fremde Formate gemeldet.
func TestFitImage(t *testing.T) {
	var b bytes.Buffer
	_ = png.Encode(&b, image.NewGray(image.Rect(0, 0, 9000, 30)))
	out, typ, err := fitImage(b.Bytes(), "image/png")
	if err != nil || typ != "image/jpeg" {
		t.Fatal(typ, err)
	}
	if c, _, err := image.DecodeConfig(bytes.NewReader(out)); err != nil || c.Width != imageSide {
		t.Errorf("Größe: %+v %v", c, err)
	}
	if _, _, err := fitImage([]byte("x"), "image/heic"); err == nil {
		t.Error("HEIC angenommen")
	}
}
