package templating

import (
	"context"
	"embed"
	"fmt"
	"io/fs"
	"path"
	"strings"

	"github.com/coremesh-labs/coremesh/pkg/sdk"
	"github.com/coremesh-labs/coremesh/pkg/sdk/crud"
)

// Beispiele: Kette latex-basis (Dokument) ← latex-brief (Briefe, Schleife über
// letters) ← brief-beispiel (Inhalt), latex-basis ← dokument-beispiel, dazu
// html-beispiel und bilder-beispiel (Logo). Vorlagen BRIEF, DOKUMENT (beide
// PDF) und UEBERSICHT (HTML), je ein Auftrag mit „Nicht löschen“.
// Briefe (seit 0.5.0): latex-basis ← letter-class ← letter (LETTER,
// SERIAL_LETTER) ← settlement-letter (SETTLEMENT_LETTER) ← settlement-letter-umlagen;
// letter ← cost-sheet (COST_SHEET, seit 0.6.0).
// Berichte (seit 0.6.2): latex-bericht ← bericht-tabelle (BERICHT, Modul script).
// Anlage V (seit 0.7.0): latex-basis ← anlage-v (ANLAGE_V, Hochformat, eine Seite je Objekt).
// Mieteinnahmen (seit 0.8.0): latex-bericht ← mieteinnahmen (MIETEINNAHMEN, quer, je Mieter und Monat).
// Vertragsdokument (seit 0.10.0): latex-basis ← contract-document (CONTRACT_DOCUMENT, Klauseln als Markdown).
// Auftragsschreiben (seit 0.12.0): letter ← order-letter (ORDER_LETTER, Modul procurement, Textbausteine als Markdown).
// Vorgang (seit 0.13.0): latex-basis ← process-sheet (PROCESS_SHEET, Modul process, Texte als Markdown, Teilvorgänge).
// Protokoll (seit 0.14.0): latex-basis ← protocol-sheet (PROTOCOL_SHEET, Modul inspection, Formular und Unterschriften).
// App-Einladung (seit 0.18.0): letter ← app-invitation (APP_INVITATION, Modul export, Link bzw. Code mit QR-Code).
// Heizkosten (seit 0.15.0): latex-basis ← heatcost-statement (HEATCOST_STATEMENT, Modul heatcost, doppelseitig, mehrere Nutzer); seit 0.16.0 als Brief: letter ← heatcost-statement; seit 0.17.0 Verbrauchsinformation letter ← heatcost-info (HEATCOST_INFO).

//go:embed examples
var exampleFS embed.FS

type exampleBundle struct{ Code, Name, Kind, Parent, Description string }

var exampleBundles = []exampleBundle{
	{"latex-basis", "LaTeX-Grundgerüst", kindTemplate, "", "Dokumentklasse, Pakete und Dokument; Blöcke documentclass, preamble, body"},
	{"latex-brief", "Briefe (KOMA-Script scrlttr2)", kindTemplate, "latex-basis", "Absender, Schleife über die Briefe (letters), Blöcke letter und logo"},
	{"brief-beispiel", "Beispiel: Brief neue Vorauszahlungen", kindTemplate, "latex-brief", "Inhalt des Briefs mit Tabelle der Beträge und Logo"},
	{"dokument-beispiel", "Beispiel: Dokument Wirtschaftsplan", kindTemplate, "latex-basis", "Kopf- und Fußzeile mit Logo, Abschnitte mit Tabellen"},
	{"html-beispiel", "Beispiel: HTML-Mieterliste", kindTemplate, "", "Seite mit Block content und Tabelle"},
	{"bilder-beispiel", "Beispiel: Bilder", kindBinary, "", "Logo für die PDF-Beispiele"},
	{"latex-bericht", "Berichte im Querformat", kindTemplate, "latex-basis", "Kopfzeile Name des Geschäftspartners zum Buchungskreis, Fußzeile Seite und Anschrift; Block report"},
	{"vertraege-pdf", "Vertragsübersicht (PDF)", kindTemplate, "latex-bericht", "Je Zeitraum gleicher Konditionen, nach Mietobjekt gruppiert, mit Summen"},
	{"vertraege-excel", "Vertragsübersicht (Excel)", kindTemplate, "", "Excel-XML (SpreadsheetML): ein Blatt je Zeitraum, eine Zeile je Kondition, Summen"},
	{"journal-pdf", "Journal (PDF)", kindTemplate, "latex-bericht", "Belege mit Positionen, Summen je Monat und gesamt"},
	{"bericht-tabelle", "Bericht als Tabelle (PDF)", kindTemplate, "latex-bericht",
		"Berichte aus „Skripte und Berichte“: Titel, Untertitel, Spalten mit Breite, Abschnitte mit Zwischensumme, Zeilenart (fett, Linie), Einrückung"},
	{"anlage-v", "Einkünfte aus Vermietung je Objekt (Hochformat)", kindTemplate, "latex-basis",
		"Bericht ANLAGE_V: je Objekt eine Seite, Kopf mit Inhaber, Finanzamt, Steuernummer; Posten mit Ausweis (Einheit, Vertrag, Konto) und Ergebnis"},
	{"mieteinnahmen", "Mieteinnahmen je Mieter (quer)", kindTemplate, "latex-bericht",
		"Bericht MIETEINNAHMEN: je Objekt Mieter mit Kaltmiete, NK, Abrechnung, Gesamt (Ist); je Monat Kaltmiete, NK, Gesamt untereinander"},
	{"journal-csv", "Journal (CSV)", kindTemplate, "", "Eine Zeile je Position; Semikolon, Dezimalkomma, UTF-8 mit BOM"},
	{"tilgungsplan-pdf", "Tilgungsplan (PDF)", kindTemplate, "latex-bericht", "Kopf mit Vertrag und Summen, je Fälligkeit Zins, Tilgung, Rate, Restschuld"},
	{"letter-class", "Briefe: Dokumentklasse (scrlttr2)", kindTemplate, "latex-basis",
		"Kopf- und Fußzeilen erste und Folgeseiten (HeaderLine…/FootLine…FirstPage/FollowPage), LettersBlock ruft je Brief LetterBlock"},
	{"letter", "Brief und Serienbrief", kindTemplate, "letter-class",
		"LetterBlock gegliedert: AbsenderLine, Adresse (4 Zeilen), OrtDatum, Betreff, Anrede, Inhalt, Gruss, Signatur, Anlagen, Anhang"},
	{"settlement-letter", "Abrechnungsschreiben (allgemein)", kindTemplate, "letter",
		"Datenformat opcost.settlement/1: Einleitung, Uebersicht, Zahlung, Schluss, Aufstellung mit Rechenweg, Hinweise (leer)"},
	{"settlement-letter-umlagen", "Abrechnungsschreiben „Abrechnung Umlagen“", kindTemplate, "settlement-letter",
		"Konkrete Formulierungen: Betreff, Einleitung, Zahlung, Schluss und allgemeine Hinweise"},
	{"contract-document", "Vertragsdokument", kindTemplate, "latex-basis",
		"Datenformat contract.document/1: Kopf (Parteien), Paragraphen und Absätze aus den Vertragsklauseln (Markdown), Unterschriften, Fußzeile mit Vertragsart, Nummer, Partnern, Fassung und Seite x von y"},
	{"cost-sheet", "Kostenaufstellung (Brief)", kindTemplate, "letter",
		"Datenformat opcost.costs/1: Einleitung, Uebersicht je Gruppe, Schluss, Belegliste, Rechnungskopien aus dem DMS"},
	{"order-letter", "Auftragsschreiben (Brief)", kindTemplate, "letter",
		"Datenformat procurement.order/1: Betreff mit Leistung, Objekt und Angebot, Bezugszeile, Einleitung, Positionen, Vereinbarungen mit Kontakten, Schluss"},
	{"process-sheet", "Vorgang (Druck)", kindTemplate, "latex-basis",
		"Datenformat process.sheet/1: je Vorgang Kopfdaten, Beschreibung, Bezüge, Schritte, Partner, Texte (Markdown) und Verlauf; Teilvorgänge folgen"},
	{"protocol-sheet", "Übergabe- und Begehungsprotokoll", kindTemplate, "latex-basis",
		"Datenformat inspection.protocol/1: Kopf, Anwesende, Zustand je Raum und Bauteil, Zählerstände, Schlüssel und Prüfliste, Mängel, Bemerkungen, Unterschriften; blank = Formular zum Ausfüllen vor Ort"},
	{"heatcost-info", "Verbrauchsinformation (§ 6a HeizkostenV)", kindTemplate, "letter",
		"Datenformat heatcost.info/1: je Nutzer ein Brief mit dem Verbrauch des Monats in kWh bzw. m³, Vormonat, Vorjahresmonat, Durchschnittsnutzer, Balken, Herleitung der Umrechnung und Kontakten"},
	{"app-invitation", "Einladung zur App", kindTemplate, "letter",
		"Datenformat export.invitation/1: je Brief Einladungscode (Text und QR-Code; Link per Mail oder getrennter Post) bzw. Einladungslink (Text und QR-Code), Schritte, Hinweis „ein Gerät“, gültig bis, Kontakt; Aktenfassung ohne Code"},
	{"loan-statement", "Jahresaufstellung Darlehen (Brief)", kindTemplate, "letter",
		"Datenformat contract.loan_statement/1: Zinsen, Tilgung und Restschuld eines Jahres an die Partner des Darlehens; endfällig als kurze Tabelle, sonst je Fälligkeit mit Zahlungstag"},
	{"heatcost-statement", "Einzelabrechnung Heizkosten", kindTemplate, "letter",
		"Datenformat heatcost.statement/2: je Nutzer ein Brief an die Mieter (ohne Mieter: Bezeichnung des Nutzers), Zeiträume mit Tagen und Gradtagen, Kosten auf einen Blick, Kostenaufstellung, Warmwasser, Aufteilung, Ihre Abrechnung mit Zeitfaktor, Verbrauchswerte, CO2-Kosten, Angaben nach § 6a, Erläuterungen mit Gradtagszahlen, Anlage Rechenweg; jeder Brief beginnt auf einer ungeraden Seite"},
}

type exampleDef struct {
	Code, Name, Target, Bundle, Binary, FileName, Description string
	Debug                                                     bool
	Usage, Sample                                             string // Sample: Datei der Beispieldaten (leer = Code)
}

var exampleDefs = []exampleDef{
	{"BRIEF", "Beispiel: Brief (PDF)", targetPDF, "brief-beispiel", "bilder-beispiel", "Brief.pdf", "Zwei Briefe in einem PDF; Kette brief-beispiel → latex-brief → latex-basis", false, "", ""},
	{"DOKUMENT", "Beispiel: Dokument (PDF)", targetPDF, "dokument-beispiel", "bilder-beispiel", "Wirtschaftsplan.pdf", "Dokument mit Kopf- und Fußzeile; Debug: Quelltext und Protokolle am Auftrag", true, "", ""},
	{"UEBERSICHT", "Beispiel: Mieterliste (HTML)", targetHTML, "html-beispiel", "", "Mieterliste.html", "HTML-Seite mit Tabelle", false, "", ""},
	{"VERTRAEGE", "Vertragsübersicht (PDF, quer)", targetPDF, "vertraege-pdf", "", "Vertragsuebersicht.pdf",
		"Report der Vertragsverwaltung: je Zeitraum, nach Mietobjekt, mit Zwischensummen", false, usageContractReport, ""},
	{"VERTRAEGE_XLS", "Vertragsübersicht (Excel)", targetXML, "vertraege-excel", "", "Vertragsuebersicht.xml",
		"Report der Vertragsverwaltung als Excel-Tabelle (XML, öffnet Excel und LibreOffice)", false, usageContractReport, "VERTRAEGE"},
	{"JOURNAL", "Journal (PDF, quer)", targetPDF, "journal-pdf", "", "Journal.pdf",
		"Journal der Buchhaltung: Belege mit Positionen in der gewählten Reihenfolge", false, usageJournal, ""},
	{"JOURNAL_CSV", "Journal (CSV)", targetCSV, "journal-csv", "", "Journal.csv",
		"Journal der Buchhaltung als CSV (eine Zeile je Position)", false, usageJournal, "JOURNAL"},
	{"TILGUNGSPLAN", "Tilgungsplan (PDF, quer)", targetPDF, "tilgungsplan-pdf", "", "Tilgungsplan.pdf",
		"Tilgungsplan eines Darlehensvertrags (Aktion „Tilgungsplan“ am Vertrag)", false, usageLoanSchedule, ""},
	{"BERICHT", "Bericht (PDF, quer)", targetPDF, "bericht-tabelle", "", "Bericht.pdf",
		"Allgemeine Vorlage der Berichte in „Skripte und Berichte“ (Feld Vorlage am Bericht)", false, usageScriptReport, ""},
	{"ANLAGE_V", "Einkünfte aus Vermietung und Verpachtung (PDF)", targetPDF, "anlage-v", "", "AnlageV.pdf",
		"Bericht ANLAGE_V in „Skripte und Berichte“: Überschussrechnung je Objekt für die Steuererklärung", false, usageScriptReport, ""},
	{"MIETEINNAHMEN", "Mieteinnahmen je Mieter (PDF, quer)", targetPDF, "mieteinnahmen", "", "Mieteinnahmen.pdf",
		"Bericht MIETEINNAHMEN in „Skripte und Berichte“: Einnahmen nach Zahlungseingang je Objekt, Mieter und Monat", false, usageScriptReport, ""},
	{"LETTER", "Brief (PDF)", targetPDF, "letter", "", "Brief.pdf",
		"Ein Brief; Text aus den Daten, Absender mit Kopf- und Fußzeile, Unterschrift aus files", false, usageLetter, ""},
	{"SERIAL_LETTER", "Serienbrief (PDF)", targetPDF, "letter", "", "Serienbrief.pdf",
		"Je Eintrag in letters ein Brief; gemeinsame Angaben gelten für alle", false, usageLetter, ""},
	{"SETTLEMENT_LETTER", "Abrechnungsschreiben (PDF)", targetPDF, "settlement-letter", "", "Abrechnung.pdf",
		"Je Mieter ein Abrechnungsschreiben mit Aufstellung (allgemeine Texte)", false, usageSettlement, ""},
	{"SETTLEMENT_LETTER_UMLAGEN", "Abrechnungsschreiben „Abrechnung Umlagen“ (PDF)", targetPDF, "settlement-letter-umlagen", "", "Abrechnung.pdf",
		"Je Mieter ein Abrechnungsschreiben mit eigenen Formulierungen und allgemeinen Hinweisen", false, usageSettlement, "SETTLEMENT_LETTER"},
	{"CONTRACT_DOCUMENT", "Vertragsdokument (PDF)", targetPDF, "contract-document", "", "Vertrag.pdf",
		"Vertrag aus den Vertragsklauseln (Modul contract, „Vertragsdokument (PDF) …“ am Vertrag)", false, usageContractDoc, ""},
	{"COST_SHEET", "Kostenaufstellung (PDF)", targetPDF, "cost-sheet", "", "Kostenaufstellung.pdf",
		"Schreiben an den Empfänger des Regelwerks (z. B. Messdienst): Kosten je Gruppe, Belegliste, Rechnungskopien", false, usageCosts, ""},
	{"ORDER_LETTER", "Auftragsschreiben (PDF)", targetPDF, "order-letter", "", "Auftrag.pdf",
		"Auftrag an einen Lieferanten (Modul procurement, „Erteilen …“ am Auftrag): Textbausteine, Positionen, Vereinbarungen mit Kontakten", false, usageOrder, ""},
	{"PROCESS_SHEET", "Vorgang (PDF)", targetPDF, "process-sheet", "", "Vorgang.pdf",
		"Druck eines Vorgangs (Modul process, „Drucken …“ am Vorgang), wahlweise mit Teilvorgängen und Verlauf", false, usageProcess, ""},
	{"PROTOCOL_SHEET", "Übergabe- und Begehungsprotokoll (PDF)", targetPDF, "protocol-sheet", "", "Protokoll.pdf",
		"Wohnungsübergabe und Begehung (Modul inspection, „Protokoll drucken …“): Formular für vor Ort, Vorschau, Abschluss mit Unterschriften", false, usageProtocol, ""},
	{"HEATCOST_INFO", "Verbrauchsinformation (PDF)", targetPDF, "heatcost-info", "", "Verbrauchsinformation.pdf",
		"Monatliche Verbrauchsinformation nach § 6a HeizkostenV (Modul heatcost, „Drucken …“ an der Verbrauchsinformation), je Nutzer ein Brief", false, usageHeatCostInfo, ""},
	{"APP_INVITATION", "Einladung zur App (PDF)", targetPDF, "app-invitation", "", "Einladung.pdf",
		"Einladung der Teilnehmer der Sichten (Modul export, „Einladen …“): Brief mit dem Einladungscode, bei zwei Briefen auch der Brief mit dem Link", false, usageAppInvitation, ""},
	{"LOAN_STATEMENT", "Jahresaufstellung Darlehen (PDF)", targetPDF, "loan-statement", "", "Jahresaufstellung.pdf",
		"Brief an die Partner eines Darlehens (Modul contract, „Jahresaufstellung …“ am Vertrag): Zinsen, Tilgung, Restschuld des Jahres", false, usageLoanStatement, ""},
	{"HEATCOST_STATEMENT", "Einzelabrechnung Heizkosten (PDF)", targetPDF, "heatcost-statement", "", "Heizkostenabrechnung.pdf",
		"Einzelabrechnungen der Heiz- und Hausnebenkosten (Modul heatcost, „Einzelabrechnungen drucken …“), mehrere Nutzer in einem Druck, doppelseitig", false, usageHeatCost, ""},
}

// Verwendungen: Vorlagen für den Report der Vertragsverwaltung bzw. das Journal der Buchhaltung.
const (
	usageContractReport = "CONTRACT_REPORT"
	usageJournal        = "JOURNAL"
	usageLoanSchedule   = "LOAN_SCHEDULE"
	usageLoanStatement  = "LOAN_STATEMENT"
	usageLetter         = "LETTER"
	usageSettlement     = "OPCOST_SETTLEMENT"
	usageCosts          = "OPCOST_COSTS"
	usageScriptReport   = "SCRIPT_REPORT"
	usageContractDoc    = "CONTRACT_DOCUMENT"
	usageOrder          = "PURCHASE_ORDER"
	usageProcess        = "PROCESS_SHEET"
	usageProtocol       = "PROTOCOL_SHEET"
	usageHeatCost       = "HEATCOST_STATEMENT"
	usageHeatCostInfo   = "HEATCOST_INFO"
	usageAppInvitation  = "APP_INVITATION"
)

func exampleFiles(code string) ([]zipFile, error) {
	var out []zipFile
	root := path.Join("examples", code)
	err := fs.WalkDir(exampleFS, root, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		b, err := exampleFS.ReadFile(p)
		if err != nil {
			return err
		}
		out = append(out, zipFile{Name: strings.TrimPrefix(p, root+"/"), Data: b})
		return nil
	})
	sortFiles(out)
	return out, err
}

func (m *Module) examplesAction(ctx context.Context, req sdk.Request) (sdk.Response, error) {
	var in struct {
		Data struct {
			Company string `json:"job_company"`
			Update  any    `json:"ex_update"`
			Bundle  string `json:"ex_bundle"`
		} `json:"data"`
	}
	if err := sdk.Decode(req.Payload, &in); err != nil {
		return sdk.Response{}, err
	}
	msg, err := m.setupExamples(ctx, strings.TrimSpace(in.Data.Company), crud.AsBool(in.Data.Update), strings.TrimSpace(in.Data.Bundle))
	if err != nil {
		return sdk.Response{}, err
	}
	return sdk.Response{Payload: map[string]any{"message": msg}}, nil
}

func (m *Module) examplesCommand(ctx context.Context, req sdk.Request) (sdk.Response, error) {
	var in struct {
		Company string `json:"company"`
		Update  any    `json:"update"`
		Bundle  string `json:"bundle"`
	}
	if err := sdk.Decode(req.Payload, &in); err != nil {
		return sdk.Response{}, err
	}
	msg, err := m.setupExamples(ctx, strings.TrimSpace(in.Company), crud.AsBool(in.Update), strings.TrimSpace(in.Bundle))
	if err != nil {
		return sdk.Response{}, err
	}
	return sdk.Response{Payload: map[string]any{"message": msg}}, nil
}

// setupExamples legt fehlende Beispiel-Bundles und -Vorlagen an und je Vorlage
// einen Auftrag mit „Nicht löschen“ (falls es keinen gibt). Vorhandene Bundles
// bleiben, außer update: dann bekommen sie den Inhalt dieser Version (eigene
// Änderungen daran gehen verloren; Vorlagen und eigene Bundles bleiben); only = nur dieses
// Bundle aktualisieren (seit 0.18.1).
func (m *Module) setupExamples(ctx context.Context, cc string, update bool, only string) (string, error) {
	if cc == "" {
		return "", crud.Invalid("Buchungskreis fehlt")
	}
	if err := requireWrite(ctx, defObject, "create", ""); err != nil {
		return "", err
	}
	var created []string
	for _, b := range exampleBundles {
		files, err := exampleFiles(b.Code)
		if err != nil {
			return "", err
		}
		if m.text(ctx, `SELECT code FROM template__bundle WHERE code = ?`, b.Code) != "" {
			if update && (only == "" || only == b.Code) {
				if err := m.setBundleFiles(ctx, b.Code, files); err != nil {
					return "", err
				}
				created = append(created, "Bundle "+b.Code+" aktualisiert")
			}
			continue
		}
		if _, err := m.set.Entity(bundleObject).Create(ctx, map[string]any{"data": map[string]any{"code": b.Code, "name": b.Name, "kind": b.Kind,
			"parent": nilIfEmpty(b.Parent), "description": b.Description}}); err != nil {
			return "", fmt.Errorf("Bundle %s: %w", b.Code, err)
		}
		if err := m.setBundleFiles(ctx, b.Code, files); err != nil {
			return "", err
		}
		created = append(created, "Bundle "+b.Code)
	}
	// erst alle Vorlagen, dann die Aufträge (die im Hintergrund schreiben)
	samples := map[string]string{}
	for _, d := range exampleDefs {
		sample, err := exampleFS.ReadFile("examples/data/" + firstOf(d.Sample, d.Code) + ".yaml")
		if err != nil {
			return "", err
		}
		samples[d.Code] = string(sample)
		if m.text(ctx, `SELECT code FROM template__definition WHERE code = ? AND language = ?`, d.Code, "de") != "" {
			continue
		}
		if _, err := m.set.Entity(defObject).Create(ctx, map[string]any{"data": map[string]any{"code": d.Code, "language": "de", "name": d.Name,
			"target": d.Target, "template_bundle": d.Bundle, "binary_bundle": nilIfEmpty(d.Binary), "file_name": d.FileName, "debug": d.Debug,
			"description": d.Description, "sample_data": string(sample), "usage": nilIfEmpty(d.Usage)}}); err != nil {
			return "", fmt.Errorf("Vorlage %s: %w", d.Code, err)
		}
		created = append(created, "Vorlage "+d.Code)
	}
	var jobs []string
	for _, d := range exampleDefs {
		if m.text(ctx, `SELECT job_number FROM template__job WHERE template = ? AND language = ? AND company_code = ? AND keep = ?`, d.Code, "de", cc, true) != "" {
			continue
		}
		data, err := parseData(samples[d.Code])
		if err != nil {
			return "", err
		}
		nr, err := m.render(ctx, renderRequest{Template: d.Code, Language: "de", CompanyCode: cc, Data: data, Keep: true})
		if err != nil {
			return "", fmt.Errorf("Auftrag %s: %w", d.Code, err)
		}
		jobs = append(jobs, nr+" ("+d.Code+")")
	}
	msg := "Aufträge mit „Nicht löschen“: " + strings.Join(jobs, ", ")
	if len(jobs) == 0 {
		msg = "Beispielaufträge gibt es schon"
	}
	if len(created) > 0 {
		msg = "Angelegt: " + strings.Join(created, ", ") + ". " + msg
	}
	return msg + ". PDF: Der erste Lauf lädt die TeX-Pakete und dauert einige Minuten.", nil
}
