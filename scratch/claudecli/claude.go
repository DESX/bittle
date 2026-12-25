// Package claudecli is a host.Model over the claude command line.
package claudecli

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"strings"

	"github.com/desx/bittle/host"
)

type Model struct{ Name string }

func (m Model) Chat(ctx context.Context, r host.Request, part func(string)) (host.Reply, error) {
	var b strings.Builder
	for _, x := range r.Messages {
		fmt.Fprintf(&b, "<%s>\n%s\n</%s>\n", x.Role, x.Text, x.Role)
	}
	b.WriteString("Write the next assistant reply only: a bash program, without tags or fences.")
	cmd := exec.CommandContext(ctx, "claude", "-p", "--model", m.Name, "--tools", "", "--strict-mcp-config",
		"--setting-sources", "", "--no-session-persistence", "--system-prompt", r.System)
	cmd.Dir = os.TempDir()
	cmd.Stdin = strings.NewReader(b.String())
	out, err := cmd.Output()
	if err != nil {
		return host.Reply{}, fmt.Errorf("claude: %w: %.200s", err, out)
	}
	text := strings.TrimSpace(string(out))
	part(text)
	return host.Reply{Text: text}, nil
}
