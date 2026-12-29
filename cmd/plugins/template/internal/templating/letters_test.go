package templating

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// exampleTex: LaTeX-Quelltext einer Beispielvorlage über die Kette ihrer Bundles
// mit den Beispieldaten (ohne Datenbank).
func exampleTex(t *testing.T, code string) string {
	t.Helper()
	var def *exampleDef
	for i := range exampleDefs {
		if exampleDefs[i].Code == code {
			def = &exampleDefs[i]
		}
	}
	if def == nil {
		t.Fatalf("Vorlage %s fehlt", code)
	}
	parent := map[string]string{}
	for _, b := range exampleBundles {
		parent[b.Code] = b.Parent
	}
	var chain []string
	for c := def.Bundle; c != ""; c = parent[c] {
		chain = append([]string{c}, chain...)
	}
	var files []tmplFile
	for _, c := range chain {
		fs, err := exampleFiles(c)
		if err != nil {
			t.Fatal(err)
		}
		for _, f := range fs {
			files = append(files, tmplFile{Bundle: c, Name: f.Name, Text: string(f.Data)})
		}
	}
	sample, err := exampleFS.ReadFile("examples/data/" + firstOf(def.Sample, def.Code) + ".yaml")
	if err != nil {
		t.Fatal(err)
	}
	data, err := parseData(string(sample))
	if err != nil {
		t.Fatal(err)
	}
	bin := map[string]bool{}
	extra, err := dataFiles(data)
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range extra {
		bin[f.Name] = true
		if dir := os.Getenv("OC_DUMP_TEX"); dir != "" {
			_ = os.WriteFile(filepath.Join(dir, f.Name), f.Data, 0o644)
		}
	}
	tex, err := execute(engineInput{Target: targetPDF, Language: "de", Job: "J1", Delims: [2]string{"<<", ">>"}, Files: files, Binaries: bin,
		Today: time.Date(2026, 3, 29, 0, 0, 0, 0, time.UTC), Data: data})
	if err != nil {
		t.Fatalf("%s: %v", code, err)
	}
	if strings.Contains(tex, "<no value>") || strings.Contains(tex, "<<") {
		t.Errorf("%s: Reste im Quelltext:\n%s", code, tex)
	}
	if dir := os.Getenv("OC_DUMP_TEX"); dir != "" {
		_ = os.WriteFile(filepath.Join(dir, code+".tex"), []byte(tex), 0o644)
	}
	return tex
}

// Briefe: Blöcke der Dokumentklasse, Gliederung des Briefs, Serienbrief mit
// Unterschrift, Abrechnungsschreiben mit Übersicht, Aufstellung und Hinweisen.
func TestLetterTemplates(t *testing.T) {
	tex := exampleTex(t, "LETTER")
	mustContain(t, tex, `{scrlttr2}`, `\setkomavar{firsthead}{{\Huge\itshape Erika Beispiel}}`, `IBAN: DE00 0000`, `erika.beispiel@example.org`,
		`\setkomavar{backaddress}{Erika Beispiel, Musterweg 1, 12345 Musterstadt}`, `\begin{letter}{Herr Max Mustermann\\Lindenallee 5\\12345 Musterstadt}`,
		`\opening{Sehr geehrter Herr Mustermann,}`, `\setkomavar{date}{15. November 2026}`, `\setkomavar{place}{Musterstadt}`, `\closing{Mit freundlichen Grüßen}`,
		`\cfoot{Seite \thepage}`)
	if strings.Contains(tex, `\includegraphics`) {
		t.Error("ohne Unterschrift kein Bild")
	}

	tex = exampleTex(t, "SERIAL_LETTER")
	if strings.Count(tex, `\begin{letter}`) != 2 {
		t.Errorf("zwei Briefe erwartet:\n%s", tex)
	}
	mustContain(t, tex, `Frau Monika Muster und Herr Peter Muster\\Lindenallee 5`, `\opening{Sehr geehrte Frau Muster, sehr geehrter Herr Muster,}`,
		`Beispiel GmbH\\z. Hd. Frau Schulz\\Lindenallee 7`, `\opening{Sehr geehrte Damen und Herren,}`,
		`\includegraphics[height=2cm,angle=-10,smash=br,align=t,vshift=0.5cm]{unterschrift.png}`, `\setplength{sigbeforevskip}{2mm}`,
		`\usepackage{graphbox}`)

	tex = exampleTex(t, "SETTLEMENT_LETTER")
	mustContain(t, tex, `\setkomavar{subject}{Abrechnung Betriebs- und Heizkosten 2025\\Objekt: Lindenallee 5 – 12345 Musterstadt}`,
		`Betriebskosten & 1.332,70 & 1.320,00 & 12,70 & Forderung`, `\textbf{Gesamt} & 4.493,55 & 4.200,00 & 293,55 & Forderung`,
		`Bitte überweisen Sie 293,55 Euro auf das unten angegebene Konto bis zum 30.04.2026.`,
		`Ihr Guthaben von 506,45 Euro überweisen wir auf die uns bekannte Bankverbindung:`,
		`Für die Überweisung Ihres Guthabens von 506,45 Euro teilen Sie uns bitte Ihre Bankverbindung (Kontoinhaber, IBAN) mit.`,
		`Hausmeister & 2.070,60 & 107,30 m² / 747,60 m² $\times$ 365 / 365 Tage & 0,144 & 297,18`,
		`Warmwasser- und Heizkosten & & gesonderte Abrechnung & & 3.160,85`, `\textbf{Betriebskosten} & & insgesamt & & \textbf{1.332,70}`)
	if strings.Contains(tex, "Jobcenter") {
		t.Error("allgemeine Vorlage ohne Hinweise")
	}

	tex = exampleTex(t, "SETTLEMENT_LETTER_UMLAGEN")
	mustContain(t, tex, `\setkomavar{subject}{Abrechnung Umlagen 2025\\Objekt: Lindenallee 5 – 12345 Musterstadt}`,
		`für die gemietete Wohnung „Lindenallee 5 – 12345 Musterstadt“ angefallen sind`, `Ihr Abrechnungszeitraum ist 01.01.2025 bis 31.12.2025.`,
		`Bitte überweisen Sie den offenen Betrag in Höhe von 293,55 Euro auf das unten angegebene Konto bis zum 30.04.2026.`,
		`dem Jobcenter bzw. dem Sozialamt vorgelegt`, `Übersicht der Kosten und Vorauszahlungen`)
	mustContain(t, tex, `Wir überweisen das Guthaben in Höhe von 506,45 Euro bis zum 30.04.2026 an die uns bekannte Bankverbindung:`,
		`IBAN: & DE11 1111 1111 1111 1111 11`, `Kontoinhaber: & Monika Muster`, `Haben Sie inzwischen eine andere Bankverbindung, teilen Sie uns das bitte mit.`,
		`Bitte teilen Sie uns dazu Ihre Bankverbindung (Kontoinhaber, IBAN) mit.`, `506,45 & Guthaben`)
}

// Kostenaufstellung: Übersicht je Gruppe mit Zwischensumme, Belegliste, Rechnungskopie.
func TestCostSheetTemplate(t *testing.T) {
	tex := exampleTex(t, "COST_SHEET")
	mustContain(t, tex, `\usepackage{pdfpages}`, `\setkomavar{subject}{Unterlagen Messdienst 2025\\Objekt: Lindenallee 5 – 12345 Musterstadt}`,
		`\begin{letter}{Muster Messdienst GmbH\\Zählerweg 3\\54321 Messstadt}`, `\opening{Sehr geehrte Damen und Herren,}`,
		`\multicolumn{2}{@{}l}{\textbf{Heizungsbetrieb}}`, `\textit{Zwischensumme} & \textit{512,40}`, `\textbf{Gesamt} & \textbf{4.959,06}`,
		`Heizungsbetrieb & 512,40`, `Kopien der Rechnungen liegen bei`, `\encl{Belegliste\\Rechnungskopien (1)}`,
		`ER-2025-00012\,* & Stadtwerke Musterstadt (4711-2025): Erdgas 2025, 52.380 kWh & 4.210,50`,
		`Ohne Kopie: Beleg 1000000123 (kein PDF im DMS).`, `\includepdf[pages=-,pagecommand={\thispagestyle{empty}}]{anlage-01.pdf}`)
	if strings.Contains(tex, `\textbf{Wartung Heizung}`) { // Konto ohne Belege nicht in der Belegliste
		t.Error("Belegliste mit leerem Konto")
	}
}

// TestAnlageVExample: Vorlage ANLAGE_V – je Objekt eine Seite mit Kopf des Inhabers.
func TestAnlageVExample(t *testing.T) {
	tex := exampleTex(t, "ANLAGE_V")
	for _, want := range []string{"Finanzamt Musterstadt I", "Steuernummer 231/000/00000", "12345 / 678 / 90123",
		"Wohnung OG rechts \\& Garage", "2,00 \\% von 77.409", "\\clearpage", "Verlust"} {
		if !strings.Contains(tex, want) {
			t.Errorf("ANLAGE_V: %q fehlt", want)
		}
	}
}

// TestMieteinnahmenExample: Vorlage MIETEINNAHMEN – Übersicht je Mieter und Monatstabelle.
func TestMieteinnahmenExample(t *testing.T) {
	tex := exampleTex(t, "MIETEINNAHMEN")
	for _, want := range []string{"Summe Objekt", "+ 150,00 (Nachzahlung 2026)", "Max Mustermann\\newline EG links", "Einnahmen und Kosten", "\\leftskip=2em Abschreibungen auf Gebäude & 6221 & 2.400,00", "11.352,40", "\\makecell[tr]{700,00\\\\200,00\\\\\\textbf{900,00}}", "Mär"} {
		if !strings.Contains(tex, want) {
			t.Errorf("MIETEINNAHMEN: %q fehlt", want)
		}
	}
}

// TestContractDocumentExample: Vorlage CONTRACT_DOCUMENT – Parteien, Paragraphen aus
// Markdown, Unterschrift je Mieter, Fußzeile mit Fassung und Seitenzahl.
func TestContractDocumentExample(t *testing.T) {
	tex := exampleTex(t, "CONTRACT_DOCUMENT")
	for _, want := range []string{"{\\Large\\bfseries MIETVERTRAG}", "\\textbf{Max Mustermann}, geb. am 01.04.1985", "als Mieter",
		"wird folgender Mietvertrag geschlossen:", "\\section*{\\S\\,1 Mieträume}", "\\item[2.] Die Wohnung ist eine \\textbf{freifinanzierte} Wohnung.",
		"\\begin{itemize}\n\\item 3 Zimmern", "\\section*{\\S\\,2 Untervermietung}", "Mieter (Petra Muster)",
		"Wohnraummiete · MV-2026-0030 · Mustermann, Muster · Fassung vom 22.10.2026", "Seite \\thepage{} von \\pageref{LastPage}"} {
		if !strings.Contains(tex, want) {
			t.Errorf("CONTRACT_DOCUMENT: %q fehlt", want)
		}
	}
}

// Auftragsschreiben: Betreff mit Leistung, Objekt und Angebot, Bezugszeile, Positionen
// mit Alternativposition in Klammern, Vereinbarungen mit Kontaktblock.
func TestOrderLetterExample(t *testing.T) {
	tex := exampleTex(t, "ORDER_LETTER")
	mustContain(t, tex, `\usepackage{enumitem}`,
		`\setkomavar{subject}{Auftragserteilung\\Leistung: Sanierung Bad\\Objekt: Brockenstraße 1 – 12345 Musterstadt – Wohnung 1. OG links 1. Obergeschoss\\Bezug: Ihr Angebot 2026-0815 vom 22.10.2026}`,
		`\setkomavar{yourmail}{22.10.2026}`, `\setkomavar{myref}{AU-2026-1}`, `\begin{letter}{Sanitär Altmayer\\Walpurgisstraße 7\\12345 Musterstadt}`,
		`1.050 \,(Alt.) & Duschabtrennung Gleittür, Kunstglas & 1 St & 1.239,83 & (1.239,83) \\`, `1.060 & Duschabtrennung Pendeltür, Echtglas & 1 St & 1.239,83 & 1.239,83 \\`,
		`Summe netto} & 6.717,37`, `\textbf{Summe brutto (EUR)}} & \textbf{7.993,67}`,
		`\begin{enumerate}[leftmargin=*,label=\arabic*.]`, `\textbf{Alternativposition 1.060}`,
		`\multicolumn{2}{@{}l}{\textbf{Brander \& Siebel GmbH}} \\`, `Telefon: & 0123 98765 \\`, `Mobil: & 0170 1234567 \\`,
		`Bitte bestätigen Sie den Auftrag kurz per E-Mail.`, `\encl{Beauftragte Leistungen}`,
		`\textbf{Beauftragte Leistungen} (Angebot 2026-0815 vom 22.10.2026)`)
	if i, j := strings.Index(tex, `\end{enumerate}`), strings.Index(tex, `\begin{longtable}`); i < 0 || j < i {
		t.Error("Positionen als Anlage nach den Vereinbarungen erwartet")
	}
}

// Vorgang: Kopf, Teilvorgang mit Ebene, Texte als Markdown, Schritte und Verlauf.
func TestProcessSheetExample(t *testing.T) {
	tex := exampleTex(t, "PROCESS_SHEET")
	mustContain(t, tex, `{\Large\bfseries Vorgang EE-2026-0001}`, `\section*{EE-2026-0001 – Belegprüfung HGA 2025}`,
		`\section*{› Teilvorgang AF-2026-0003 – Belege Hausmeister}`, `Wartet auf & Mephisto Verwaltungs GmbH \\`,
		`\subsection*{Anmerkung}`, `{\bfseries Auffälligkeiten}`, `\item Hausmeister \textbf{deutlich} über Vorjahr`,
		`Hausmeister & 4.200,00 & 5.900,00`, `\begin{enumerate}`, `\emph{verwaltung@example.org}`,
		`2 & Belege anfordern {\footnotesize(Verwalter)} & 10.11.2026 & offen &  \\`,
		`21.10.2026 & Notiz & Abrechnung gesichtet,\newline{}`, `Hausverwaltung Auerbach · Vorgang EE-2026-0001 mit Teilvorgängen`)
}

// Protokoll: Kopf, Räume mit Mangel, Zählerstände, Prüfliste, Unterschriften.
func TestProtocolSheetExample(t *testing.T) {
	tex := exampleTex(t, "PROTOCOL_SHEET")
	mustContain(t, tex, `{\Large\bfseries Wohnungsübergabe Auszug WE01 Whg. Gretchen 1. OG – Margarete Gretchen}`,
		`Protokoll & UA-2026-0001 & Datum & 30.12.2026 \\`, `Mieter & Margarete Gretchen \\`,
		`\multicolumn{4}{@{}l}{\textbf{Flur}} \\*`, `Türen & 1 × Wohnungstür & beschädigt / defekt & \textbf{Mangel} Schloss klemmt \\`,
		`Kaltwasser Küche & 4711 & Küche, unter der Spüle & 123,5 {\footnotesize(31.12.2025)} & 140,25 m³ \\`,
		`Wohnungsschlüssel & 3 Stück \\`, `\section*{Mängel}`,
		`1 & Flur, Wände & 8 Dübellöcher nicht verschlossen. & Mieter & 13.01.2027 \\`, `2 & Flur, Türen & beschädigt / defekt Schloss klemmt &  &  \\`, `Leipzig, den 30.12.2026`,
		`{\small Margarete Gretchen (Mieter)}`, `Faust Hausverwaltung · Wohnungsübergabe Auszug UA-2026-0001`)
}

func TestHeatCostStatementExample(t *testing.T) {
	tex := exampleTex(t, "HEATCOST_STATEMENT")
	mustContain(t, tex, `{scrlttr2}`, `\hkoddpage`, `\renewcommand{\hklast}{hk-end-1}`, `\label{\hklast}`,
		`\setkomavar{subject}{Heiz- und Warmwasserkostenabrechnung 2025 – EG links}`, `Frau Margarete Gretchen`, `\opening{Sehr geehrte Frau Gretchen,}`,
		`\begin{letter}{Leerstand\\Auerbachs Hof 1\\04109 Leipzig}`, `Nutzer-Nr. & 1.3 \\`, `\textbf{Ihr Nutzungszeitraum} & \textbf{01.01.2025} & \textbf{30.04.2025} & \textbf{120} & \textbf{530,000}`,
		`30,00 \% Grundkosten & 2.095,30 & 516,830 m² & 4,054138 & 52,740 m² & 530,000/1000 & 113,32 \\`, `Nutzerwechselgebühr\,* &`,
		`Abzug CO2-Kostenanteil Vermieter (30,00 \%) & -227,41 €`, `\hksub{Gradtagszahlen}`, `Tabelle: VDI 2067 / DIN 4713`, `8 × Nutzerwechselgebühr & 142,80 €`, `Beleg: Abrechnung Wagner Messdienst vom 24.03.2026`, `Juni & 30 & 13,043`,
		`Ihr Verbrauch je m² liegt 20,8 \% über dem Durchschnitt`, `davon Ihr Anteil & \textbf{44,11 €}`, `Seite \thepage{} von \pageref{\hklast}`)
}

func TestHeatCostInfoExample(t *testing.T) {
	tex := exampleTex(t, "HEATCOST_INFO")
	mustContain(t, tex, `{scrlttr2}`, `\setkomavar{subject}{Verbrauchsinformation Oktober 2026 – DG rechts}`, `\opening{Sehr geehrte Frau Gretchen,}`,
		`& \textbf{Oktober 2026} & September 2026 & Oktober 2025 & Durchschnitt \\`, `Verbrauchseinheiten Heizkostenverteiler (kWh)`, `Nutzer im Haus
(Liegenschaft Auerbachs Hof 1–8)`, `\textbf{182}`,
		`{\footnotesize +200,0\,\%}`, `{\footnotesize -17,6\,\%}`, `Kaltwasser (m³)`, `{\footnotesize keine Werte}`,
		`\textcolor{viMonth}{\rule{49mm}{2.2mm}}`, `von 52,60 m²`, `ersetzt nicht die jährliche Heizkostenabrechnung`, `www.verbraucherzentrale-energieberatung.de`)
}

func TestAppInvitationExample(t *testing.T) {
	tex := exampleTex(t, "APP_INVITATION")
	mustContain(t, tex, `{scrlttr2}`, `\setkomavar{subject}{Ihre Einladung zur App – Einladungscode}`, `\opening{Sehr geehrte Frau Gretchen,}`,
		`{\LARGE\ttfamily 7KQ4-M9TX-2HPA}\par`, `\includegraphics[width=32mm]{code-1.png}`, `per E-Mail an gretchen@example.org geschickt`,
		`Die Einladung gilt für \textbf{ein Gerät}`, `\textbf{29. November 2026}`, `telefonisch unter 0341 123456 oder per E-Mail an faust@faust.example`,
		`\setkomavar{subject}{Ihre Einladung zur App – Einladungslink}`, `\includegraphics[width=32mm]{link-2.png}`, `den Einladungscode erhalten Sie mit getrennter Post`,
		`QR-Code im Brief mit dem Einladungslink scannen`,
		// seit 0.18.1: Meldung nach dem Einrichten
		`\setkomavar{subject}{Ihre App wurde eingerichtet}`, `am 10. November 2026 um 18:42~Uhr wurde unsere App mit Ihrer Einladung eingerichtet (Gerät: Handy).`,
		`\textbf{Waren Sie es nicht}`)
}

// Jahresaufstellung Darlehen: Betreff, Vertrag mit Zweck, Raten mit Nummer und Zahlungstag,
// offene Rate, Darlehensstand.
func TestLoanStatementExample(t *testing.T) {
	tex := exampleTex(t, "LOAN_STATEMENT")
	mustContain(t, tex, `{scrlttr2}`, `\setkomavar{subject}{Aufstellung Zinsen und Tilgung 2026}`,
		`\opening{Sehr geehrte Frau Schwerdtlein, sehr geehrter Herr Famulus,}`,
		`entsprechend dem Darlehensvertrag vom 10.05.2018 über 70.000,00 Euro zur Kauffinanzierung des Objekts Brockenstraße 1 in 12345 Musterstadt ergeben sich für das Kalenderjahr 2026 folgende Zinsen:`,
		`92 & 01.01.2026 & 60.837,00 & 210,00 & 101,40 & 108,60 & 60.728,40 & 02.01.2026 \\`,
		`95 & 01.04.2026 & 60.510,64 & 210,00 & 100,85 & 109,15 & 60.401,49 & offen \\`,
		`Gesamt & 31.12.2026 & & 840,00 & 404,49 & 435,51 & & \\`,
		`Darlehensstand: am 01.01.2026 60.837,00 Euro, getilgt im Jahr 435,51 Euro, Restschuld am 31.12.2026 60.401,49 Euro.`,
		`noch nicht gezahlt`)
}
