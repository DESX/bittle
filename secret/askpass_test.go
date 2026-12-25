//go:build unix

package secret

import (
	"bytes"
	"encoding/json"
	"net"
	"path/filepath"
	"testing"
	"time"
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

// Tokens bound together do not expire while one of them asks, however long
// the person takes; once none asks, their shared life counts.
func TestBoundTokensLiveWhileOneAsks(t *testing.T) {
	now := time.Now()
	past, later := now.Add(-time.Second), now.Add(time.Second)
	for _, c := range []struct {
		t       ticket
		expired bool
	}{
		{ticket{until: past}, true},
		{ticket{until: later}, false},
		{ticket{until: later, bind: &binding{until: past}}, true},
		{ticket{until: past, bind: &binding{until: later}}, false},
		{ticket{until: past, bind: &binding{until: past, busy: 1}}, false}, // a hop of its chain asks
	} {
		if got := c.t.expired(now); got != c.expired {
			t.Errorf("%+v %+v: expired %v", c.t, c.t.bind, got)
		}
	}
}
