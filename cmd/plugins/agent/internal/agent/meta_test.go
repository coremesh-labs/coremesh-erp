package agent

import (
	"bytes"
	"encoding/json"
	"os"
	"strings"
	"testing"

	"github.com/coremesh-labs/coremesh/pkg/sdk"
	"github.com/coremesh-labs/coremesh/pkg/sdk/metamodel"
)

// texts sammelt alle Übersetzungsschlüssel des Moduls mit dem deutschen Text.
func texts(t *testing.T, d metamodel.DescribeResponse) map[string]string {
	t.Helper()
	out := map[string]string{}
	for _, o := range d.Objects {
		out[o.TitleKey] = o.Title
		for _, f := range o.Fields {
			out[f.LabelKey] = f.Label
			if f.ShortKey != "" {
				out[f.ShortKey] = f.Short
			}
			if f.HelpKey != "" {
				out[f.HelpKey] = f.Help
			}
			for _, opt := range f.Options {
				out[opt.LabelKey] = opt.Label
			}
		}
		for _, s := range o.Sections {
			out[s.TitleKey] = s.Title
		}
		if o.Authorization != nil {
			for _, a := range o.Authorization.Actions {
				if strings.HasPrefix(a.LabelKey, Name+".") {
					out[a.LabelKey] = a.Label
				}
			}
		}
		for _, a := range o.Actions {
			if (a.Kind == metamodel.KindCustom || !standardLabels[a.Label]) && !strings.HasPrefix(a.LabelKey, "core.") {
				out[a.LabelKey] = a.Label
				if a.ConfirmKey != "" {
					out[a.ConfirmKey] = a.Confirm
				}
			}
		}
	}
	for _, m := range d.Modules {
		out[m.TitleKey], out[m.DescriptionKey] = m.Title, m.Description
		if a := m.RecordAction; a != nil {
			out[a.LabelKey] = a.Label
		}
		for _, o := range m.Objects {
			if o.SectionKey != "" {
				out[o.SectionKey] = o.Section
			}
		}
	}
	return out
}

func describe(t *testing.T) metamodel.DescribeResponse {
	e := setup(t, nil)
	resp, err := e.p.Handle(e.ctx, sdk.Request{Object: sdk.ObjectCatalog, Action: sdk.ActionDescribe})
	if err != nil {
		t.Fatal(err)
	}
	return resp.Payload.(metamodel.DescribeResponse)
}

// TestDumpGermanTexts schreibt i18n/de.json aus dem Metamodell (AGENT_DUMP_I18N=1).
func TestDumpGermanTexts(t *testing.T) {
	if os.Getenv("AGENT_DUMP_I18N") == "" {
		t.Skip("nur mit AGENT_DUMP_I18N=1")
	}
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	if err := enc.Encode(texts(t, describe(t))); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile("i18n/de.json", buf.Bytes(), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestMetamodelTranslations(t *testing.T) {
	d := describe(t)
	for _, o := range d.Objects {
		if err := o.Validate(); err != nil {
			t.Error(err)
		}
	}
	keys := texts(t, d)
	for _, loc := range metamodel.Locales {
		for k := range keys {
			if d.Translations[loc][k] == "" {
				t.Errorf("%s: %s fehlt", loc, k)
			}
		}
		for k := range d.Translations[loc] {
			if _, ok := keys[k]; !ok {
				t.Errorf("%s: verwaister Schlüssel %s", loc, k)
			}
		}
	}
}

var standardLabels = map[string]bool{"Übersicht": true, "Anzeigen": true, "Neu": true, "Bearbeiten": true, "Inaktivieren": true, "Beenden …": true}
