package llm

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"net/http"
	"regexp"
	"strings"
	"time"

	"github.com/coremesh-labs/coremesh/pkg/sdk"
	"github.com/coremesh-labs/coremesh/pkg/sdk/metamodel"
)

// --- Schnittstelle Llm --------------------------------------------------------------------

// pick: Server des genannten Modells oder des ersten aktiven Modells des Zwecks.
func (m *Module) pick(ctx context.Context, code, purpose string) (*runner, error) {
	if code != "" {
		r := m.runner(code)
		if r == nil {
			return nil, fmt.Errorf("%w: Modell %s läuft nicht (inaktiv oder unbekannt)", sdk.ErrUnavailable, code)
		}
		if r.cfg().Purpose != purpose {
			return nil, fmt.Errorf("%w: Modell %s ist nicht für %s", sdk.ErrInvalidArgument, code, purpose)
		}
		return r, nil
	}
	xs, err := m.models(ctx)
	if err != nil {
		return nil, err
	}
	for _, x := range xs {
		if x.Active && x.Purpose == purpose {
			if r := m.runner(x.Code); r != nil {
				return r, nil
			}
		}
	}
	return nil, fmt.Errorf("%w: kein aktives Modell für %s", sdk.ErrUnavailable, purpose)
}

func requireUse(ctx context.Context) error {
	ok, err := sdk.CheckAccess(ctx, modelObject, "read", "")
	if err != nil {
		return err
	}
	if !ok {
		return fmt.Errorf("%w: Sprachmodell nicht erlaubt", sdk.ErrPermissionDenied)
	}
	return nil
}

// call: POST an den Server (mit Platz in der Warteschlange des Modells).
func (r *runner) call(ctx context.Context, path string, in, out any) error {
	base, key, ok := r.endpoint()
	if !ok {
		st, msg := r.status()
		if msg != "" {
			st += ": " + msg
		}
		return fmt.Errorf("%w: Modell %s ist nicht bereit (%s)", sdk.ErrUnavailable, r.cfg().Code, st)
	}
	select {
	case r.slots <- struct{}{}:
		defer func() { <-r.slots }()
	case <-ctx.Done():
		return ctx.Err()
	}
	body, err := json.Marshal(in)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, base+path, bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+key)
	resp, err := (&http.Client{Timeout: 15 * time.Minute}).Do(req)
	if err != nil {
		return fmt.Errorf("%w: %v", sdk.ErrUnavailable, err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(io.LimitReader(resp.Body, 256<<20))
	if resp.StatusCode != http.StatusOK {
		msg := strings.TrimSpace(string(b))
		var e struct {
			Error struct {
				Message string `json:"message"`
			} `json:"error"`
		}
		if json.Unmarshal(b, &e) == nil && e.Error.Message != "" {
			msg = e.Error.Message
		}
		if resp.StatusCode == http.StatusBadRequest {
			return fmt.Errorf("%w: %s", sdk.ErrInvalidArgument, msg)
		}
		return fmt.Errorf("%w: %s %s", sdk.ErrUnavailable, resp.Status, msg)
	}
	return json.Unmarshal(b, out)
}

type embedIn struct {
	Model string   `json:"model"`
	Texts []string `json:"texts"`
	Text  string   `json:"text"`
	// Query: Texte sind Suchanfragen (mit der Anweisung des Modells davor).
	Query bool `json:"query"`
}

// embedAction: Texte → Vektoren (Länge 1, Reihenfolge wie die Texte).
func (m *Module) embedAction(ctx context.Context, req sdk.Request) (sdk.Response, error) {
	if err := requireUse(ctx); err != nil {
		return sdk.Response{}, err
	}
	var in embedIn
	if err := sdk.Decode(req.Payload, &in); err != nil {
		return sdk.Response{}, fmt.Errorf("%w: %v", sdk.ErrInvalidArgument, err)
	}
	if in.Text != "" {
		in.Texts = append(in.Texts, in.Text)
	}
	if len(in.Texts) == 0 {
		return sdk.Response{}, fmt.Errorf("%w: texts fehlt", sdk.ErrInvalidArgument)
	}
	r, err := m.pick(ctx, in.Model, purposeEmbed)
	if err != nil {
		return sdk.Response{}, err
	}
	vecs, err := r.embed(ctx, in.Texts, in.Query)
	if err != nil {
		return sdk.Response{}, err
	}
	dim := 0
	if len(vecs) > 0 {
		dim = len(vecs[0])
	}
	return sdk.Response{Payload: map[string]any{"model": r.cfg().Code, "dim": dim, "vectors": vecs}}, nil
}

func (r *runner) embed(ctx context.Context, texts []string, query bool) ([][]float32, error) {
	x := r.cfg()
	input := make([]string, len(texts))
	for i, t := range texts {
		if query {
			t = x.Prefix + t
		}
		input[i] = t
	}
	var out struct {
		Data []struct {
			Index     int       `json:"index"`
			Embedding []float64 `json:"embedding"`
		} `json:"data"`
	}
	if err := r.call(ctx, "/v1/embeddings", map[string]any{"model": x.Code, "input": input}, &out); err != nil {
		return nil, err
	}
	vecs := make([][]float32, len(texts))
	for _, d := range out.Data {
		if d.Index < 0 || d.Index >= len(vecs) {
			return nil, fmt.Errorf("Antwort des Servers: Index %d außerhalb", d.Index)
		}
		vecs[d.Index] = normalize(d.Embedding)
	}
	for i, v := range vecs {
		if v == nil {
			return nil, fmt.Errorf("Antwort des Servers: Vektor %d fehlt", i)
		}
	}
	return vecs, nil
}

func normalize(v []float64) []float32 {
	var s float64
	for _, x := range v {
		s += x * x
	}
	n := math.Sqrt(s)
	out := make([]float32, len(v))
	for i, x := range v {
		if n > 0 {
			out[i] = float32(x / n)
		} else {
			out[i] = float32(x)
		}
	}
	return out
}

type message struct {
	Role    string `json:"role"`
	Content string `json:"content"`
}

type chatIn struct {
	Model    string    `json:"model"`
	System   string    `json:"system"`
	Prompt   string    `json:"prompt"`
	Messages []message `json:"messages"`
	// MaxTokens: Länge der Antwort höchstens (Standard 1024).
	MaxTokens   int      `json:"max_tokens"`
	Temperature *float64 `json:"temperature"`
	// Schema: JSON-Schema; die Antwort ist dann JSON nach diesem Schema.
	Schema map[string]any `json:"json_schema"`
	// Thinking: Denkmodus (Qwen3, Qwen3.5) – genauer, aber deutlich langsamer. Standard aus.
	Thinking bool `json:"thinking"`
	// Images: Bilder zur letzten Frage (nur Modelle mit Bilddatei), Inhalt Base64.
	Images []image `json:"images"`
}

type image struct {
	Data        string `json:"data"`
	ContentType string `json:"content_type"`
}

var thinkRe = regexp.MustCompile(`(?s)<think>.*?</think>\s*`)

// chatAction: Nachrichten → Antwort des Modells.
func (m *Module) chatAction(ctx context.Context, req sdk.Request) (sdk.Response, error) {
	if err := requireUse(ctx); err != nil {
		return sdk.Response{}, err
	}
	var in chatIn
	if err := sdk.Decode(req.Payload, &in); err != nil {
		return sdk.Response{}, fmt.Errorf("%w: %v", sdk.ErrInvalidArgument, err)
	}
	msgs := []message{}
	if in.System != "" {
		msgs = append(msgs, message{Role: "system", Content: in.System})
	}
	msgs = append(msgs, in.Messages...)
	if in.Prompt != "" {
		msgs = append(msgs, message{Role: "user", Content: in.Prompt})
	}
	if len(msgs) == 0 || msgs[len(msgs)-1].Role == "system" {
		return sdk.Response{}, fmt.Errorf("%w: prompt oder messages fehlt", sdk.ErrInvalidArgument)
	}
	r, err := m.pick(ctx, in.Model, purposeChat)
	if err != nil {
		return sdk.Response{}, err
	}
	// Nachrichten für den Server; Bilder hängen an der letzten Frage.
	body := make([]map[string]any, len(msgs))
	for i, x := range msgs {
		body[i] = map[string]any{"role": x.Role, "content": x.Content}
	}
	if len(in.Images) > 0 {
		if r.cfg().MMFile == "" {
			return sdk.Response{}, fmt.Errorf("%w: Modell %s liest keine Bilder (keine Bilddatei)", sdk.ErrInvalidArgument, r.cfg().Code)
		}
		last := body[len(body)-1]
		if last["role"] != "user" {
			return sdk.Response{}, fmt.Errorf("%w: Bilder brauchen eine Frage (prompt)", sdk.ErrInvalidArgument)
		}
		parts := []map[string]any{{"type": "text", "text": last["content"]}}
		for _, im := range in.Images {
			ct := im.ContentType
			if !strings.HasPrefix(ct, "image/") {
				return sdk.Response{}, fmt.Errorf("%w: Bild: content_type %q (nur image/…)", sdk.ErrInvalidArgument, ct)
			}
			parts = append(parts, map[string]any{"type": "image_url", "image_url": map[string]any{"url": "data:" + ct + ";base64," + im.Data}})
		}
		last["content"] = parts
	}
	if in.MaxTokens <= 0 {
		in.MaxTokens = 1024
	}
	code := r.cfg().Code
	req2 := map[string]any{"model": code, "messages": body, "max_tokens": in.MaxTokens,
		"chat_template_kwargs": map[string]any{"enable_thinking": in.Thinking}}
	if in.Temperature != nil {
		req2["temperature"] = *in.Temperature
	}
	if in.Schema != nil {
		req2["response_format"] = map[string]any{"type": "json_schema", "json_schema": map[string]any{"name": "result", "schema": in.Schema}}
	}
	var out struct {
		Choices []struct {
			Message struct {
				Content string `json:"content"`
			} `json:"message"`
			FinishReason string `json:"finish_reason"`
		} `json:"choices"`
		Usage map[string]any `json:"usage"`
	}
	start := time.Now()
	if err := r.call(ctx, "/v1/chat/completions", req2, &out); err != nil {
		return sdk.Response{}, err
	}
	if len(out.Choices) == 0 {
		return sdk.Response{}, fmt.Errorf("%w: leere Antwort", sdk.ErrUnavailable)
	}
	text := strings.TrimSpace(thinkRe.ReplaceAllString(out.Choices[0].Message.Content, ""))
	res := map[string]any{"model": code, "text": text, "finish_reason": out.Choices[0].FinishReason,
		"usage": out.Usage, "seconds": math.Round(time.Since(start).Seconds()*10) / 10}
	if in.Schema != nil {
		var v any
		if err := json.Unmarshal([]byte(text), &v); err == nil {
			res["result"] = v
		}
	}
	return sdk.Response{Payload: res}, nil
}

// statusAction: Zustand aller Modelle.
func (m *Module) statusAction(ctx context.Context, _ sdk.Request) (sdk.Response, error) {
	if err := requireUse(ctx); err != nil {
		return sdk.Response{}, err
	}
	xs, err := m.models(ctx)
	if err != nil {
		return sdk.Response{}, err
	}
	list := []map[string]any{}
	for _, x := range xs {
		st, msg := m.stateOf(x.Code, x.Active)
		list = append(list, map[string]any{"code": x.Code, "name": x.Name, "purpose": x.Purpose, "active": x.Active, "state": st, "message": msg})
	}
	return sdk.Response{Payload: map[string]any{"models": list}}, nil
}

// restartAction: „Neu starten“ am Modell.
func (m *Module) restartAction(ctx context.Context, req sdk.Request) (sdk.Response, error) {
	var in struct {
		ID string `json:"id"`
	}
	if err := sdk.Decode(req.Payload, &in); err != nil || in.ID == "" {
		return sdk.Response{}, fmt.Errorf("%w: id fehlt", sdk.ErrInvalidArgument)
	}
	go m.restart(in.ID)
	return sdk.Response{Payload: map[string]any{"message": "Modell " + in.ID + " wird neu gestartet"}}, nil
}

// dashboardAction: je aktivem Modell eine Kachel mit seinem Zustand; an der Startkachel
// nur Fehler.
func (m *Module) dashboardAction(ctx context.Context, _ sdk.Request) (sdk.Response, error) {
	xs, err := m.models(ctx)
	if err != nil {
		return sdk.Response{}, err
	}
	var out metamodel.DashboardResponse
	var errs int64
	for _, x := range xs {
		if !x.Active {
			continue
		}
		st, msg := m.stateOf(x.Code, true)
		f := metamodel.DashboardFigure{Label: stateLabel(st), Count: 1, Text: msg, Object: modelObject}
		switch st {
		case stError:
			f.Tone = metamodel.ToneDanger
			errs++
		case stDownload, stStart, stLoad:
			f.Tone = metamodel.ToneAttention
		}
		out.Tiles = append(out.Tiles, metamodel.DashboardTile{Key: x.Code, Title: x.Name, Icon: "icon-cpu", Object: modelObject,
			Figures: []metamodel.DashboardFigure{f}})
	}
	if errs > 0 {
		out.Summary = append(out.Summary, metamodel.DashboardFigure{Label: "Fehler", LabelKey: Name + ".dashboard.error", Count: errs,
			Tone: metamodel.ToneDanger, Object: modelObject})
	}
	return sdk.Response{Payload: out}, nil
}

func stateLabel(st string) string {
	switch st {
	case stReady:
		return "bereit"
	case stDownload:
		return "lädt herunter"
	case stStart:
		return "startet"
	case stError:
		return "Fehler"
	case stOff:
		return "aus"
	}
	return "lädt"
}
