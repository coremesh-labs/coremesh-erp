package dms

import (
	"testing"
	"time"
)

// Ein gespeicherter Fehler der KI wird beim nächsten Öffnen erneut versucht
// (frühestens nach aiRetryAfter); Erfolg, Vorschau und frische Fehler nicht.
func TestAIRetryDue(t *testing.T) {
	now := time.Date(2026, 11, 9, 20, 0, 0, 0, time.UTC)
	at := func(d time.Duration) string { return now.Add(-d).Format(time.RFC3339) }
	cases := []struct {
		name string
		st   *aiState
		want bool
	}{
		{"kein Stand", nil, false},
		{"Erfolg", &aiState{Status: "DONE", At: at(time.Hour)}, false},
		{"alter Fehler ohne Zeitpunkt", &aiState{Status: "ERROR"}, true},
		{"Fehler älter als Frist", &aiState{Status: "ERROR", At: at(aiRetryAfter)}, true},
		{"frischer Fehler", &aiState{Status: "ERROR", At: at(time.Second)}, false},
		{"Vorschau offen", &aiState{Status: "ERROR", Pending: map[string]any{"a": 1}}, false},
	}
	for _, c := range cases {
		if got := c.st.retryDue(now); got != c.want {
			t.Errorf("%s: %v, erwartet %v", c.name, got, c.want)
		}
	}
}
