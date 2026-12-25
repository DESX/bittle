//go:build unix

package secret

import (
	"bytes"
	"encoding/json"
	"net"
	"path/filepath"
	"testing"
)

// The askpass gives ssh only what follows the server's "ok": any other
// reply, such as a refusal, gives ssh nothing and fails.
func TestAskpassNeedsOK(t *testing.T) {
	for _, c := range []struct {
		reply string
		ok    bool
	}{
		{"ok\npw", true},
		{"no\npw", false},
		{"OK\npw", false},
		{"okXpw", false},
		{"ok\n", true}, // an empty answer: ssh reads an empty line
		{"ok", false},
	} {
		path := filepath.Join(t.TempDir(), "s")
		l, err := net.Listen("unix", path)
		if err != nil {
			t.Fatal(err)
		}
		go func() {
			conn, err := l.Accept()
			if err != nil {
				return
			}
			defer conn.Close()
			conn.Write([]byte("+"))
			var in call
			json.NewDecoder(conn).Decode(&in)
			conn.Write([]byte(c.reply))
		}()
		var out bytes.Buffer
		got := askpass(path, "tok", "Password: ", &out, nil)
		l.Close()
		if got != c.ok || !c.ok && out.Len() > 0 {
			t.Errorf("reply %q: %v, gave ssh %q", c.reply, got, out.String())
		}
	}
}
