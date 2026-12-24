//go:build !windows

package tunnel

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"testing"
)

// Started is told the pid of each ssh started with an askpass, and the
// environment it got, and its done hears the end.
func TestStarted(t *testing.T) {
	dir := t.TempDir()
	ssh := filepath.Join(dir, "ssh")
	if err := os.WriteFile(ssh, []byte("#!/bin/sh\necho \"$BITTLE_ASKPASS_TOKEN\" >&2\nexit 0\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	var pid int
	var env []string
	ended := make(chan bool, 1)
	ts, err := New(Options{Dir: dir, SSH: ssh, KnownHosts: filepath.Join(dir, "known"),
		Askpass: func(string) []string { return []string{"BITTLE_ASKPASS_TOKEN=tok"} },
		Started: func(p int, e []string) func(bool) { pid, env = p, e; return func(ok bool) { ended <- ok } }})
	if err != nil {
		t.Fatal(err)
	}
	var stderr bytes.Buffer
	if err := ts.ssh(context.Background(), "", nil, ts.env("me@box"), &stderr); err != nil {
		t.Fatal(err)
	}
	if pid <= 0 || len(env) == 0 || env[len(env)-1] != "BITTLE_ASKPASS_TOKEN=tok" || stderr.String() != "tok\n" {
		t.Errorf("pid %d, env %q, stderr %q", pid, env, stderr.String())
	}
	if ok := <-ended; !ok {
		t.Error("done(false) after a clean exit")
	}
}
