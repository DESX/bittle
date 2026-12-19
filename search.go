package bittle

import (
	"context"
	"strings"
	"time"

	trak "github.com/desx/trak/go"
)

// Hit is one place where a text was found.
type Hit struct {
	Session string    `json:"session"`
	Where   string    `json:"where"` // such as turns.40.prompt
	Time    time.Time `json:"time"`
	Context string    `json:"context"`
}

// Search finds text in the sessions, newest first, ignoring case. in limits
// it to one session. Settings are left out: their prompts match everything.
func (e *Engine) Search(ctx context.Context, text, in string, limit int) ([]Hit, error) {
	q := trak.Query{Text: text, Fold: true, Under: "sessions"}
	if in != "" {
		p, err := e.sessionPath(in)
		if err != nil {
			return nil, err
		}
		q.Under = p
	}
	out := []Hit{}
	err := e.w.Search(ctx, q, func(h trak.Hit) bool {
		f := strings.SplitN(h.Leaf, ".", 3) // sessions, number, rest
		if len(f) < 3 || strings.HasPrefix(f[2], "settings.") || f[2] == "mark" {
			return true
		}
		out = append(out, Hit{Session: "s" + f[1], Where: f[2], Time: h.Time, Context: oneLine(h.Context, 300)})
		return len(out) < limit
	})
	return out, err
}
