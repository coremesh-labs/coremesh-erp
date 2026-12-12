package agent

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"image"
	"image/color"
	_ "image/gif"
	"image/jpeg"
	_ "image/png"
	"mime"
	"net/http"
	"slices"
	"strings"
	"unicode"

	"github.com/coremesh-labs/coremesh/pkg/sdk"
	"github.com/coremesh-labs/coremesh/pkg/sdk/metamodel"
)

// Werkzeug „ansehen“ (seit 0.7.0): die Datei eines Eintrags – Dokument, Anhang einer Mail –
// über die Aktion content seines Objects, mit den Rechten der Person.
//
//   - Bilder gehen unmittelbar an den KI-Dienst des Ausführers (nur Stufe „Voll“).
//   - Alles andere liest zuerst die Texterkennung des DMS (im Haus). Nur wenn sie bei einem
//     PDF keinen Text findet, geht das PDF selbst an den KI-Dienst.
//
// Was hinausging, steht am Schritt (Ging hinaus).

const (
	dmsObject = "DmsDocument" // Texterkennung: text (abgelegt), readText (andere Dateien)

	minFileText   = 20       // ab so vielen Zeichen gilt der Text als gelesen
	maxFileText   = 8000     // so viel Text einer Datei bekommt der Ausführer
	maxImageBytes = 3600_000 // größere Bilder verkleinern (Grenze des Dienstes: 5 MB Base64)
	maxImageSide  = 7900     // Bildpunkte, Grenze des Dienstes: 8000
	imageSide     = 2400     // Kantenlänge nach dem Verkleinern
	maxPDFBytes   = 20 << 20
)

var imageTypes = []string{"image/jpeg", "image/png", "image/gif", "image/webp"}

// toolOut: Ergebnis eines Werkzeugs – Text, dazu Dateien als Nachrichtenteile (Ai.chat).
type toolOut struct {
	Text  string
	Parts []any
	Max   int // so viel Text bekommt der Ausführer (0 = Vorgabe)
}

func (m *Module) toolView(ctx context.Context, r *run, w *world, object, id string) (toolOut, error) {
	if x, ok := w.ftss[strings.TrimSpace(id)]; ok { // Suchtreffer: der Datensatz dahinter
		object, id = x[0], x[1]
	}
	object, id, _, _ = w.resolve(object, id)
	if err := w.allowed(object); err != nil {
		return toolOut{}, err
	}
	if id == "" {
		return toolOut{}, errors.New("id fehlt")
	}
	resp, err := m.services.Call(ctx, object, metamodel.ContentAction, map[string]any{"id": id})
	if err != nil {
		if errors.Is(err, sdk.ErrUnimplemented) || errors.Is(err, sdk.ErrNotFound) {
			return toolOut{}, fmt.Errorf("%s %s hat keine Datei (%v) – mit anzeigen nachsehen, welche Einträge mit Datei dazugehören", object, id, err)
		}
		return toolOut{}, err
	}
	var c metamodel.Content
	if err := sdk.Decode(resp.Payload, &c); err != nil {
		return toolOut{}, err
	}
	data, err := base64.StdEncoding.DecodeString(c.Content)
	if err != nil || len(data) == 0 {
		return toolOut{}, fmt.Errorf("%s %s: Datei ist leer oder unlesbar", object, id)
	}
	typ, _, _ := mime.ParseMediaType(c.ContentType)
	if typ == "" || typ == "application/octet-stream" {
		typ, _, _ = mime.ParseMediaType(http.DetectContentType(data))
	}
	w.see(object, id, c.FileName)
	head := fmt.Sprintf("Datei %s (%s, %s) von object=%s id=%s", c.FileName, typ, sizeText(len(data)), object, id)

	if strings.HasPrefix(typ, "image/") {
		if !r.hostedExec() {
			return toolOut{}, errors.New(head + ": Bilder kann nur ein Ausführer „KI-Dienst“ ansehen (Einsatzstelle)")
		}
		data, typ, err = fitImage(data, typ)
		if err != nil {
			return toolOut{}, fmt.Errorf("%s: %w", head, err)
		}
		return toolOut{Text: head + " – das Bild liegt bei.", Parts: []any{map[string]any{"type": "image_url",
			"image_url": map[string]any{"url": dataURL(typ, data)}}}}, nil
	}

	text, why := m.fileText(ctx, object, id, c, typ)
	if text != "" {
		return toolOut{Text: head + " – Text:\n" + clip(text, maxFileText), Max: maxFileText + 500}, nil
	}
	if typ != "application/pdf" {
		return toolOut{}, fmt.Errorf("%s: kein lesbarer Text (%s)", head, why)
	}
	if !r.hostedExec() {
		return toolOut{}, fmt.Errorf("%s: kein lesbarer Text (%s); das PDF selbst kann nur ein Ausführer „KI-Dienst“ ansehen", head, why)
	}
	if len(data) > maxPDFBytes {
		return toolOut{}, fmt.Errorf("%s: kein lesbarer Text und zu groß zum Ansehen", head)
	}
	return toolOut{Text: head + " – ohne lesbaren Text (" + clip(why, 200) + "), das PDF liegt bei.", Parts: []any{map[string]any{"type": "file",
		"file": map[string]any{"filename": c.FileName, "file_data": dataURL(typ, data)}}}}, nil
}

// fileText: Text einer Datei aus dem Haus – beim abgelegten Dokument der schon erkannte,
// sonst über die Texterkennung des DMS. Ohne Text: der Grund.
func (m *Module) fileText(ctx context.Context, object, id string, c metamodel.Content, typ string) (string, string) {
	var out struct{ Text, Message string }
	if object == dmsObject {
		if resp, err := m.services.Call(ctx, dmsObject, "text", map[string]any{"id": id}); err == nil && sdk.Decode(resp.Payload, &out) == nil && hasText(out.Text) {
			return strings.TrimSpace(out.Text), ""
		}
	}
	out.Text, out.Message = "", ""
	resp, err := m.services.Call(ctx, dmsObject, "readText", map[string]any{"content": c.Content, "content_type": typ, "file_name": c.FileName})
	if err != nil {
		return "", "Texterkennung: " + err.Error()
	}
	if err := sdk.Decode(resp.Payload, &out); err != nil {
		return "", err.Error()
	}
	if !hasText(out.Text) {
		return "", firstOf(out.Message, "kein Text erkannt")
	}
	return strings.TrimSpace(out.Text), ""
}

// hasText: genug Buchstaben und Ziffern, um als gelesen zu gelten.
func hasText(s string) bool {
	n := 0
	for _, r := range s {
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			if n++; n >= minFileText {
				return true
			}
		}
	}
	return false
}

func dataURL(typ string, data []byte) string {
	return "data:" + typ + ";base64," + base64.StdEncoding.EncodeToString(data)
}

func sizeText(n int) string {
	if n >= 1<<20 {
		return strings.Replace(fmt.Sprintf("%.1f MB", float64(n)/(1<<20)), ".", ",", 1)
	}
	return fmt.Sprintf("%d KB", (n+1023)/1024)
}

// fitImage: Bild in einer Form und Größe, die der KI-Dienst annimmt.
func fitImage(data []byte, typ string) ([]byte, string, error) {
	known := slices.Contains(imageTypes, typ)
	cfg, _, cfgErr := image.DecodeConfig(bytes.NewReader(data))
	if known && len(data) <= maxImageBytes && (cfgErr != nil || max(cfg.Width, cfg.Height) <= maxImageSide) {
		return data, typ, nil
	}
	if cfgErr != nil || cfg.Width*cfg.Height > 120_000_000 {
		return nil, "", fmt.Errorf("Bildformat %s oder Größe nicht lesbar (möglich: JPEG, PNG, GIF, WebP)", typ)
	}
	src, _, err := image.Decode(bytes.NewReader(data))
	if err != nil {
		return nil, "", fmt.Errorf("Bild nicht lesbar: %v", err)
	}
	var b bytes.Buffer
	if err := jpeg.Encode(&b, shrink(src, imageSide), &jpeg.Options{Quality: 88}); err != nil {
		return nil, "", err
	}
	return b.Bytes(), "image/jpeg", nil
}

// shrink: verkleinert auf höchstens side Bildpunkte je Kante (Mittelwert der Quellpunkte).
func shrink(src image.Image, side int) image.Image {
	sb := src.Bounds()
	sw, sh := sb.Dx(), sb.Dy()
	f := max(1, float64(max(sw, sh))/float64(side))
	dw, dh := max(1, int(float64(sw)/f)), max(1, int(float64(sh)/f))
	dst := image.NewRGBA(image.Rect(0, 0, dw, dh))
	for y := range dh {
		y0, y1 := y*sh/dh, max((y+1)*sh/dh, y*sh/dh+1)
		for x := range dw {
			x0, x1 := x*sw/dw, max((x+1)*sw/dw, x*sw/dw+1)
			var r, g, b, n uint64
			for sy := y0; sy < y1; sy++ {
				for sx := x0; sx < x1; sx++ {
					pr, pg, pb, _ := src.At(sb.Min.X+sx, sb.Min.Y+sy).RGBA()
					r, g, b, n = r+uint64(pr), g+uint64(pg), b+uint64(pb), n+1
				}
			}
			dst.SetRGBA(x, y, color.RGBA{R: uint8(r / n >> 8), G: uint8(g / n >> 8), B: uint8(b / n >> 8), A: 255})
		}
	}
	return dst
}
