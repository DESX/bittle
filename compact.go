package bittle

import (
	"context"
	"strings"
	"time"

	"github.com/desx/bittle/internal/shell"
	"github.com/desx/bittle/internal/store"
)

const (
	// documentMarker is the last line of a complete session document.
	documentMarker = "=== END OF SESSION DOCUMENT ==="
	documentDraft  = "session.new.md"
	documentFile   = "session.md"
	maxDocument    = 4 << 20
)

// compactNow replaces the conversation by the session document: the agent
// rewrites the document in one script, and the next prompt starts a new model
// session from it. A document without its marker line gets one retry.
func (s *session) compactNow(ctx context.Context) error {
	set := s.settings()
	ask := fill(set["prompts.compaction"], "cmd", s.e.cfg.Prefix, "doc", shell.Quote(s.folder+"/"+documentDraft), "marker", documentMarker)
	why := ""
	for try := 0; try < 2; try++ {
		// An old draft must not pass for the new one.
		err := s.withConn(ctx, func(c *shell.Conn) error { return c.WriteFile(ctx, documentDraft, "", false) })
		if err != nil {
			return &trouble{"run context: " + err.Error()}
		}
		s.mu.Lock()
		upTo := s.consumed // messages wait for the new conversation
		s.mu.Unlock()
		t, err := s.newTurn("compact", -1, s.promptText(nil, ask), nil, upTo)
		if err != nil {
			return err
		}
		rep, err := s.think(ctx, t)
		if err != nil {
			s.endTurn(t)
			return err
		}
		if rep.problem != "" {
			s.endTurn(t)
			s.hold(rep.problem)
			why = "the reply could not be run"
			continue
		}
		_, _, err = s.aside(ctx, t, rep.script, max(set.duration("watchdog.w1"), 10*time.Second), set.num("output.watchdog"))
		s.endTurn(t)
		if err != nil {
			return err
		}
		var text string
		err = s.withConn(ctx, func(c *shell.Conn) (err error) {
			text, _, err = c.ReadFile(ctx, documentDraft, maxDocument)
			return err
		})
		if err != nil {
			return &trouble{"run context: " + err.Error()}
		}
		body, ok := strings.CutSuffix(strings.TrimSpace(text), documentMarker)
		if body = strings.TrimSpace(body); !ok || body == "" {
			s.hold("[automated] The document is not complete: its last line is not " + documentMarker + " . It may have been cut off; make it shorter.")
			why = "the document had no marker line at its end"
			continue
		}
		err = s.withConn(ctx, func(c *shell.Conn) error { return c.WriteFile(ctx, documentFile, body+"\n", false) })
		if err != nil {
			return &trouble{"run context: " + err.Error()}
		}
		if _, err := s.append("contexts", map[string]any{"first": store.Len(s.e.w.Latest(), s.path+".turns"), "document": body}); err != nil {
			return err
		}
		s.conv, s.held, s.document, s.compact = nil, nil, body, false
		s.mu.Lock()
		s.used = 0
		s.mu.Unlock()
		return nil
	}
	return &trouble{"compaction failed twice: " + why}
}
