package mailbox

import (
	"net/mail"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// splitForwarded: Weitergeleitete Nachrichten im Text (z. B. Gmail „---------- Forwarded
// message ---------“ bzw. „Weitergeleitete Nachricht“) werden eigene Mails mit dem Kopf
// aus den Zeilen „Von:/From:“, „Datum:/Date:“, „Betreff:/Subject:“, „An:/To:“, „Cc:“.
// Der Text davor bleibt der Text der äußeren Mail.
func splitForwarded(text string, markers []string, depth int) (string, []*Mail) {
	lines := strings.Split(text, "\n")
	for i, l := range lines {
		if !isMarker(l, markers) {
			continue
		}
		outer := strings.TrimSpace(strings.Join(lines[:i], "\n"))
		inner := &Mail{Inline: true}
		j := i + 1
		for ; j < len(lines); j++ {
			line := strings.TrimSpace(lines[j])
			if line == "" {
				if inner.From.Email != "" || inner.Subject != "" {
					break
				}
				continue
			}
			k, v, ok := strings.Cut(line, ":")
			if !ok {
				break
			}
			v = strings.TrimSpace(v)
			switch strings.ToLower(strings.TrimSpace(k)) {
			case "von", "from":
				if a := addresses(v); len(a) > 0 {
					inner.From = a[0]
					if inner.From.Name == "" {
						if n, _, ok := strings.Cut(v, "<"); ok {
							inner.From.Name = strings.Trim(strings.TrimSpace(n), `"`)
						}
					}
				}
			case "datum", "date", "gesendet", "sent":
				inner.Date = looseDate(v)
			case "betreff", "subject":
				inner.Subject = v
			case "an", "to":
				inner.To = addresses(v)
			case "cc":
				inner.Cc = addresses(v)
			default:
				j-- // keine Kopfzeile mehr
				goto body
			}
		}
	body:
		rest := strings.Join(lines[min(j+1, len(lines)):], "\n")
		var nested []*Mail
		if depth+1 < maxDepth {
			rest, nested = splitForwarded(rest, markers, depth+1)
		}
		inner.Text = cleanText(rest)
		inner.Forwarded = nested
		return outer, []*Mail{inner}
	}
	return text, nil
}

func isMarker(line string, markers []string) bool {
	l := strings.ToLower(strings.Trim(strings.TrimSpace(line), "- "))
	if l == "" {
		return false
	}
	for _, m := range markers {
		if l == strings.ToLower(strings.Trim(strings.TrimSpace(m), "- ")) {
			return true
		}
	}
	return false
}

var (
	months = map[string]time.Month{"jan": 1, "januar": 1, "january": 1, "feb": 2, "februar": 2, "february": 2, "mär": 3, "mar": 3, "märz": 3,
		"march": 3, "apr": 4, "april": 4, "mai": 5, "may": 5, "jun": 6, "juni": 6, "june": 6, "jul": 7, "juli": 7, "july": 7, "aug": 8,
		"august": 8, "sep": 9, "sept": 9, "september": 9, "okt": 10, "oct": 10, "oktober": 10, "october": 10, "nov": 11, "november": 11,
		"dez": 12, "dec": 12, "dezember": 12, "december": 12}
	deDate  = regexp.MustCompile(`(\d{1,2})\.\s*(\p{L}+)\.?\s+(\d{4})`)          // 3. Nov. 2026
	enDate  = regexp.MustCompile(`(\p{L}+)\.?\s+(\d{1,2}),?\s+(\d{4})`)          // Nov 3, 2026
	numDate = regexp.MustCompile(`(\d{1,2})\.(\d{1,2})\.(\d{4})`)                // 03.11.2026
	clock   = regexp.MustCompile(`(\d{1,2}):(\d{2})(?::\d{2})?\s*([AaPp][Mm])?`) // 10:15, 10:15 AM
)

// looseDate: Datum aus einer Kopfzeile einer weitergeleiteten Mail (RFC 5322 oder
// die Schreibweisen von Gmail auf Deutsch und Englisch); Ortszeit; leer = Nullzeit.
func looseDate(s string) time.Time {
	if t, err := mail.ParseDate(s); err == nil {
		return t
	}
	var y, d int
	var mon time.Month
	if m := numDate.FindStringSubmatch(s); m != nil {
		d, _ = strconv.Atoi(m[1])
		mm, _ := strconv.Atoi(m[2])
		y, _ = strconv.Atoi(m[3])
		mon = time.Month(mm)
	} else if m := deDate.FindStringSubmatch(s); m != nil && months[strings.ToLower(m[2])] != 0 {
		d, _ = strconv.Atoi(m[1])
		y, _ = strconv.Atoi(m[3])
		mon = months[strings.ToLower(m[2])]
	} else if m := enDate.FindStringSubmatch(s); m != nil && months[strings.ToLower(m[1])] != 0 {
		d, _ = strconv.Atoi(m[2])
		y, _ = strconv.Atoi(m[3])
		mon = months[strings.ToLower(m[1])]
	} else {
		return time.Time{}
	}
	h, mi := 0, 0
	if c := clock.FindStringSubmatch(s); c != nil {
		h, _ = strconv.Atoi(c[1])
		mi, _ = strconv.Atoi(c[2])
		switch strings.ToLower(c[3]) {
		case "pm":
			if h < 12 {
				h += 12
			}
		case "am":
			if h == 12 {
				h = 0
			}
		}
	}
	if mon < 1 || mon > 12 || d < 1 || d > 31 {
		return time.Time{}
	}
	return time.Date(y, mon, d, h, mi, 0, 0, time.Local)
}
