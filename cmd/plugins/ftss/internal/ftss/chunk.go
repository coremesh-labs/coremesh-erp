package ftss

import (
	"crypto/sha256"
	"fmt"
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"
)

// Zerlegung in Abschnitte (seit 0.2.6)
//
// Ein Abschnitt endet möglichst an einem Satzende oder Absatz, nicht mitten im Satz;
// die Überlappung zum nächsten Abschnitt besteht aus ganzen Sätzen. Nur wo im erlaubten
// Bereich kein Satzende vorkommt (Tabellen, Kontoauszüge, Texterkennung ohne Satzzeichen,
// sehr lange Sätze), wird wie früher nach Wörtern geschnitten.
//
// Jeder Abschnitt beginnt mit dem Titel des Eintrags und – falls erkannt – mit dem Weg
// der Überschriften, unter denen er steht („§ 3 Miete › 3.2 Nebenkosten“). So kennt auch
// ein Abschnitt aus der Mitte eines Vertrags seinen Zusammenhang.
//
// Dazu kommt bei Einträgen mit mehreren Abschnitten ein Abschnitt für das ganze Dokument
// (seq -1: Titel und Anfang des Texts bis doc_chars Zeichen) – eine Frage kann so auf das
// Dokument als Ganzes passen, auch wenn kein einzelner Abschnitt passt.
//
// Abschnitte tragen den Schlüssel ihrer Zerlegung (chunker.key: Verfahren + Einstellungen).
// Ändert sich einer davon, werden die Einträge nach und nach neu zerlegt und gerechnet –
// Eintrag für Eintrag, die alten Vektoren bleiben bis dahin in Gebrauch.

// chunkAlgo: Fassung des Verfahrens (hochzählen, wenn sich die Zerlegung ändert).
const chunkAlgo = "2"

// chunker: Einstellungen der Zerlegung.
type chunker struct {
	words, overlap, maxChars int
	docChars                 int // Abschnitt für das ganze Dokument; <= 0: keiner
	abbr                     map[string]bool
	abbrList                 string
}

// defaultAbbreviations: Vorgabe für abbreviations (Abkürzungen mit Punkt, die kein Satzende
// sind; klein geschrieben, ohne Punkt). Einzelne Buchstaben („M.“) und Zahlen („1.“, „30.“)
// gelten ohnehin nicht als Satzende.
const defaultAbbreviations = "abs abschn allg art bzgl bzw ca dgl dipl dr evtl fa ff fr frl gem ggf hr hrn inkl insb " +
	"jh jr kfz lfd lt max min mio mrd nr nrn pkt prof rd rp sog str tel u.a usw vgl vs ziff zt zzgl " +
	"etc ing mag mwst obj pos stk tsd whg zi"

func newChunker(words, overlap, maxChars, docChars int, abbreviations string) *chunker {
	if words <= 0 {
		words = 200
	}
	if overlap < 0 || overlap >= words {
		overlap = words / 5
	}
	if maxChars <= 0 {
		maxChars = 1500
	}
	c := &chunker{words: words, overlap: overlap, maxChars: maxChars, docChars: docChars, abbr: map[string]bool{}}
	for _, a := range strings.Fields(strings.ToLower(abbreviations)) {
		c.abbr[strings.TrimSuffix(a, ".")] = true
	}
	c.abbrList = abbreviations
	return c
}

// key: Schlüssel der Zerlegung – ändert er sich, werden die Abschnitte neu gebildet.
func (c *chunker) key() string {
	h := sha256.Sum256([]byte(c.abbrList))
	return fmt.Sprintf("%s/%d/%d/%d/%d/%x", chunkAlgo, c.words, c.overlap, c.maxChars, c.docChars, h[:4])
}

// word: ein Wort des Texts mit der Stärke der Grenze davor (0 keine, 1 Teilsatz ; :,
// 2 Satz, 3 Absatz/Überschrift) und dem Weg der Überschriften, unter dem es steht.
type word struct {
	s      string
	before int
	path   string
}

var (
	// Überschrift: Nummer + kurzer Text („1.3 Nebenkosten“, „§ 3 Miete“, „IV. Kosten“).
	headRe = regexp.MustCompile(`^(§+\s*\d+[a-z]?|(?:Art\.|Artikel|Ziff\.|Ziffer|Abschnitt|Kapitel)\s*\d+[a-z]?|\d{1,2}(?:\.\d{1,2}){0,3}\.?|[IVX]{1,5}\.)(?:\s+(\S.*))?$`)
	numRe  = regexp.MustCompile(`^[\d.,/:'’-]+$`)
	// Zeilenanfang mit Aufzählung: Grenze (Satz), keine Überschrift.
	itemRe = regexp.MustCompile(`^(?:[-–•*]|\d{1,2}(?:\.\d{1,2}){0,3}[.)]?|[a-z]\))\s`)
)

// heading: Überschrift einer Zeile (Ebene, Text) oder ok=false. next ist die folgende
// Zeile (Name zu einem allein stehenden „§ 1“). Ebene 1: §, Artikel, Abschnitt, Kapitel,
// römische Zahl; Nummern „3.“, „3.2“ zählen ihre Stufen (unter einem § eine Ebene tiefer,
// siehe wordsOf).
func heading(line, next string) (level int, text string, usedNext, ok bool) {
	line = strings.Join(strings.Fields(line), " ")
	if line == "" || utf8.RuneCountInString(line) > 80 {
		return 0, "", false, false
	}
	m := headRe.FindStringSubmatch(line)
	if m == nil {
		return 0, "", false, false
	}
	num, name := m[1], m[2]
	switch {
	case strings.HasPrefix(num, "§"), strings.HasPrefix(num, "Art"), strings.HasPrefix(num, "Abschnitt"), strings.HasPrefix(num, "Kapitel"):
		level = 1
	case strings.HasPrefix(num, "Ziff"):
		level = 2
	case strings.HasSuffix(num, ".") && strings.Trim(num, "IVX.") == "":
		level = 1
	default:
		level = strings.Count(strings.TrimSuffix(num, "."), ".") + 1
	}
	if name == "" {
		// „§ 1“ allein: Name aus der nächsten kurzen Zeile; reine Zahlen („7.1.0“) sind keine Überschrift.
		if level == 1 && !unicode.IsDigit([]rune(num)[0]) {
			n := strings.Join(strings.Fields(next), " ")
			if n != "" && utf8.RuneCountInString(n) <= 60 && !strings.ContainsAny(n[len(n)-1:], ".,;:") {
				return level, num + " " + n, true, true
			}
			return level, num, false, true
		}
		return 0, "", false, false
	}
	r := []rune(name)
	// Überschriften sind kurz und ohne Satzzeichen am Ende („2. Der Vermieter rechnet …
	// ab.“ ist ein nummerierter Satz).
	if !unicode.IsUpper(r[0]) || len(strings.Fields(name)) > 8 || strings.ContainsAny(name[len(name)-1:], ",;.!?") {
		return 0, "", false, false
	}
	if unicode.IsDigit([]rune(num)[0]) {
		// „1. Juli 2024“, „30. April“ sind keine Überschriften.
		if lead, _, _ := strings.Cut(strings.TrimSuffix(num, "."), "."); len(lead) > 2 || monthName(strings.Fields(name)[0]) {
			return 0, "", false, false
		}
		// einfache Nummer („2.“): kurz und ohne Zahlen – sonst ein nummerierter Punkt
		// („1. Die Grundmiete beträgt monatlich EUR 440,00“)
		if !strings.Contains(strings.TrimSuffix(num, "."), ".") && (len(strings.Fields(name)) > 5 || strings.ContainsAny(name, "0123456789")) {
			return 0, "", false, false
		}
	}
	return level, num + " " + name, false, true
}

func monthName(w string) bool {
	switch strings.ToLower(strings.Trim(w, ".,")) {
	case "januar", "februar", "märz", "april", "mai", "juni", "juli", "august", "september", "oktober", "november", "dezember",
		"jan", "feb", "mär", "apr", "jun", "jul", "aug", "sep", "sept", "okt", "nov", "dez":
		return true
	}
	return false
}

// sentenceEnd: Wort beendet einen Satz (2), einen Teilsatz (1) oder nichts (0).
func (c *chunker) sentenceEnd(w string) int {
	t := strings.TrimRight(w, `")»“”'’)]`)
	if t == "" {
		return 0
	}
	switch t[len(t)-1] {
	case '!', '?':
		return 2
	case ';', ':':
		return 1
	case '.':
	default:
		return 0
	}
	if strings.HasSuffix(t, "...") || strings.HasSuffix(t, "…") {
		return 2
	}
	core := strings.TrimLeft(strings.TrimSuffix(t, "."), `"(„»“'[`)
	if core == "" || numRe.MatchString(core) || utf8.RuneCountInString(core) == 1 {
		return 0 // „1.“, „30.“, „1.3.2.“, „M.“
	}
	if c.abbr[strings.ToLower(core)] {
		return 0
	}
	if strings.Contains(core, ".") && utf8.RuneCountInString(core) <= 6 {
		return 0 // „u.a.“, „z.B.“, „d.h.“
	}
	return 2
}

// words: Text → Wörter mit Grenzen und Überschriften. Überlange „Wörter“ werden
// zerteilt (sonst würde ein Abschnitt zu groß für das Modell).
func (c *chunker) wordsOf(text string) []word {
	piece := max(20, c.maxChars/10)
	lines := strings.Split(text, "\n")
	var out []word
	type head struct {
		level int
		text  string
		at    int // Wort, bei dem die Überschrift steht
	}
	// Eine Überschrift gilt höchstens so viele Wörter weit (Abschnitte ohne erkannte
	// eigene Überschrift, z. B. „§ 2“ von der Texterkennung als „82“ gelesen, sollen
	// keinen falschen Zusammenhang erben): Ebene 1 drei, tiefere eineinhalb Abschnitte.
	reach := func(h head) int {
		if h.level <= 1 {
			return 3 * c.words
		}
		return c.words * 3 / 2
	}
	pathAt := func(stack []head, pos int) string {
		var ps []string
		for _, h := range stack {
			if pos-h.at > reach(h) {
				continue
			}
			ps = append(ps, h.text)
		}
		return clipRunes(strings.Join(ps, " › "), 200)
	}
	var stack []head
	blank := false
	for i := 0; i < len(lines); i++ {
		line := strings.TrimSpace(lines[i])
		if line == "" {
			blank = true
			continue
		}
		next := ""
		if i+1 < len(lines) {
			next = lines[i+1]
		}
		before := 0
		if blank || len(out) == 0 {
			before = 3
		}
		blank = false
		if lv, h, usedNext, ok := heading(line, next); ok {
			if unicode.IsDigit([]rune(h)[0]) && len(stack) > 0 && !unicode.IsDigit([]rune(stack[0].text)[0]) {
				lv++ // Nummern unter § / Artikel / römischer Zahl
			}
			for len(stack) > 0 && stack[len(stack)-1].level >= lv {
				stack = stack[:len(stack)-1]
			}
			stack = append(stack, head{lv, h, len(out)})
			before = 3
			if usedNext {
				line += " " + strings.TrimSpace(next)
				i++
			}
		} else if itemRe.MatchString(line) {
			before = max(before, 2)
		}
		path := pathAt(stack, len(out))
		for j, f := range strings.FieldsFunc(line, unicode.IsSpace) {
			b := 0
			if j == 0 {
				b = before
			}
			r := []rune(f)
			for len(r) > piece {
				out = append(out, word{s: string(r[:piece]), before: b, path: path})
				r, b = r[piece:], 0
			}
			out = append(out, word{s: string(r), before: b, path: path})
		}
	}
	// Satzenden als Grenze vor dem folgenden Wort.
	for i := 0; i+1 < len(out); i++ {
		if e := c.sentenceEnd(out[i].s); e > out[i+1].before {
			out[i+1].before = e
		}
	}
	return out
}

// split zerlegt Titel und Text in Abschnitte; der erste Rückgabewert ist der Abschnitt
// für das ganze Dokument ("" = keiner, z. B. bei nur einem Abschnitt).
func (c *chunker) split(title, text string) (doc string, chunks []string) {
	title = clipRunes(strings.TrimSpace(title), 200)
	ws := c.wordsOf(text)
	if len(ws) == 0 {
		if title == "" {
			return "", nil
		}
		return "", []string{title}
	}
	head := func(path string) string {
		switch {
		case title == "" && path == "":
			return ""
		case path == "" || path == title:
			return title + "\n"
		case title == "":
			return path + "\n"
		}
		return title + "\n" + path + "\n"
	}
	for start := 0; start < len(ws); {
		// harte Grenze: Wortzahl und Zeichen
		end, chars := start, 0
		for end < len(ws) && end-start < c.words && (end == start || chars+1+utf8.RuneCountInString(ws[end].s) <= c.maxChars) {
			chars += 1 + utf8.RuneCountInString(ws[end].s)
			end++
		}
		// weiche Grenze: das letzte starke Satz-/Absatzende in der zweiten Hälfte
		cut := end
		if end < len(ws) {
			best, at := 0, 0
			for i := end; i > start+(end-start)/2; i-- {
				if b := ws[i].before; b > best {
					best, at = b, i
					if b >= 2 {
						break // Satz- oder Absatzende: das letzte nehmen
					}
				}
			}
			if best >= 1 {
				cut = at
			}
		}
		var sb strings.Builder
		for i := start; i < cut; i++ {
			if i > start {
				sb.WriteByte(' ')
			}
			sb.WriteString(ws[i].s)
		}
		chunks = append(chunks, head(ws[start].path)+sb.String())
		if cut >= len(ws) {
			break
		}
		// Überlappung: ab einem Satzanfang etwa overlap Wörter vor dem Schnitt; ohne
		// Satzanfang dort nach Wörtern (sauberer Schnitt am Satzende: ohne Überlappung).
		ov := min(c.overlap, (cut-start)/5)
		next := -1
		lo := max(start+1, cut-2*ov)
		for i := lo; i < cut; i++ {
			if ws[i].before >= 2 && (next < 0 || abs(i-(cut-ov)) < abs(next-(cut-ov))) {
				next = i
			}
		}
		switch {
		case next > start:
		case ws[cut].before >= 2:
			next = cut
		default:
			next = max(start+1, cut-ov)
		}
		start = next
	}
	if c.docChars > 0 && len(chunks) > 1 {
		var sb strings.Builder
		n := 0
		for _, w := range ws {
			l := utf8.RuneCountInString(w.s) + 1
			if n+l > c.docChars {
				break
			}
			if n > 0 {
				sb.WriteByte(' ')
			}
			sb.WriteString(w.s)
			n += l
		}
		doc = head("") + sb.String()
	}
	return doc, chunks
}

func abs(x int) int {
	if x < 0 {
		return -x
	}
	return x
}
