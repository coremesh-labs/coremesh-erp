package mailbox

import (
	"strings"

	"golang.org/x/net/html"
)

// HTMLToText: lesbarer Text aus HTML – Absätze, Zeilenumbrüche, Listen und
// Tabellenzeilen bleiben, Formatierung entfällt. Skripte, Stile und externe
// Inhalte werden nie geladen; Bilder erscheinen als [Bild: alt], wenn sie einen
// Alternativtext haben.
func HTMLToText(s string) string {
	z := html.NewTokenizer(strings.NewReader(s))
	var b strings.Builder
	skip, pre := 0, 0
	cell := false
	nl := func(n int) {
		cur := b.String()
		have := len(cur) - len(strings.TrimRight(cur, "\n"))
		if len(strings.TrimSpace(cur)) == 0 {
			return
		}
		for ; have < n; have++ {
			b.WriteByte('\n')
		}
	}
	for {
		tt := z.Next()
		switch tt {
		case html.ErrorToken:
			return b.String()
		case html.TextToken:
			if skip > 0 {
				continue
			}
			t := string(z.Text())
			if pre == 0 {
				t = strings.Join(strings.Fields(t), " ")
				if t == "" {
					continue
				}
				cur := b.String()
				if cur != "" && !strings.HasSuffix(cur, "\n") && !strings.HasSuffix(cur, " ") && !strings.HasSuffix(cur, "- ") {
					b.WriteByte(' ')
				}
			}
			b.WriteString(t)
		case html.StartTagToken, html.SelfClosingTagToken, html.EndTagToken:
			name, hasAttr := z.TagName()
			tag := string(name)
			end := tt == html.EndTagToken
			switch tag {
			case "script", "style", "head", "title", "noscript", "template":
				if tt == html.StartTagToken {
					skip++
				} else if end && skip > 0 {
					skip--
				}
			case "br":
				if skip == 0 {
					b.WriteByte('\n')
				}
			case "p", "div", "h1", "h2", "h3", "h4", "h5", "h6", "blockquote", "table", "ul", "ol", "section", "article",
				"header", "footer", "hr", "center", "address", "dl":
				nl(2)
			case "pre":
				nl(2)
				if end {
					pre--
				} else if tt == html.StartTagToken {
					pre++
				}
			case "li":
				if !end {
					nl(1)
					b.WriteString("- ")
				}
			case "tr":
				nl(1)
				cell = false
			case "td", "th":
				if !end {
					if cell {
						b.WriteString(" | ")
					}
					cell = true
				}
			case "dt", "dd":
				nl(1)
			case "img":
				if hasAttr && skip == 0 {
					for {
						k, v, more := z.TagAttr()
						if string(k) == "alt" && strings.TrimSpace(string(v)) != "" {
							if cur := b.String(); cur != "" && !strings.HasSuffix(cur, "\n") && !strings.HasSuffix(cur, " ") {
								b.WriteByte(' ')
							}
							b.WriteString("[Bild: " + strings.TrimSpace(string(v)) + "] ")
						}
						if !more {
							break
						}
					}
				}
			}
		}
	}
}
