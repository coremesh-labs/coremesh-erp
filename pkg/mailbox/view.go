package mailbox

import (
	"bytes"
	"encoding/base64"
	"io"
	"mime"
	"mime/multipart"
	"net/mail"
	"net/textproto"
	"strings"
)

// HTMLView: HTML-Teil einer selbst erzeugten Nachricht (Outgoing.Build) mit den
// eingebetteten Bildern als data:-Adressen; leer = ohne HTML-Teil. Nicht bereinigt –
// nur abgeschottet anzeigen.
func HTMLView(raw []byte) string {
	msg, err := mail.ReadMessage(bytes.NewReader(raw))
	if err != nil {
		return ""
	}
	doc, images := "", map[string]string{}
	var walk func(h textproto.MIMEHeader, body io.Reader, depth int)
	walk = func(h textproto.MIMEHeader, body io.Reader, depth int) {
		typ, params, err := mime.ParseMediaType(h.Get("Content-Type"))
		if err != nil || depth > maxDepth+5 {
			return
		}
		if strings.HasPrefix(typ, "multipart/") {
			mr := multipart.NewReader(body, params["boundary"])
			for {
				p, err := mr.NextRawPart()
				if err != nil {
					return
				}
				walk(p.Header, p, depth+1)
			}
		}
		data, _ := io.ReadAll(decodeCTE(h.Get("Content-Transfer-Encoding"), body))
		cid := trimID(h.Get("Content-Id"))
		switch {
		case typ == "text/html" && doc == "":
			doc = string(data)
		case strings.HasPrefix(typ, "image/") && cid != "":
			images[cid] = "data:" + typ + ";base64," + base64.StdEncoding.EncodeToString(data)
		}
	}
	walk(textproto.MIMEHeader(msg.Header), msg.Body, 0)
	for cid, src := range images {
		doc = strings.ReplaceAll(doc, "cid:"+cid, src)
	}
	return doc
}
