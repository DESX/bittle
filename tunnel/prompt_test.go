package tunnel

import (
	"strings"
	"testing"
)

// TestPromptPrefix: the prompt names the commands with {P}, which the host
// replaces with its prefix, so an application with another prefix tells the
// model a command that is there.
func TestPromptPrefix(t *testing.T) {
	p := Module(nil).Prompt
	if strings.Contains(p, "bittle") {
		t.Errorf("the prompt names bittle: %q", p)
	}
	got := strings.ReplaceAll(p, "{P}", "sophie") // as host's system prompt does
	for _, want := range []string{"`sophie tunnel open TARGET", "`sophie tunnel list|check NAME|close NAME`"} {
		if !strings.Contains(got, want) {
			t.Errorf("no %q in %q", want, got)
		}
	}
	if n := strings.Count(p, "{P} tunnel"); n != 2 {
		t.Errorf("{P} tunnel %d times, want 2: %q", n, p)
	}
}
