//go:build linux

package secret

import (
	"os"
	"strings"
	"syscall"
	"testing"
	"time"
)

// execLaterEnv makes the test binary, started as a child, wait as long as
// it says and then exec its arguments, or never exec if it says "never":
// a child seen by Bind before its exec, as exec.Cmd.Start can leave one on
// a loaded machine, made to last.
const execLaterEnv = "SECRET_TEST_EXEC_LATER"

func init() {
	after, ok := os.LookupEnv(execLaterEnv)
	if !ok {
		return
	}
	var env []string
	for _, kv := range os.Environ() {
		if !strings.HasPrefix(kv, execLaterEnv+"=") {
			env = append(env, kv)
		}
	}
	if after == "never" {
		time.Sleep(10 * time.Second)
		os.Exit(3)
	}
	d, _ := time.ParseDuration(after)
	time.Sleep(d)
	err := syscall.Exec(os.Args[1], os.Args[1:], env)
	println("exec:", err.Error())
	os.Exit(4)
}

// TestBindBeforeExec binds the token to a child that still runs this
// program when Bind is called, and execs the fake ssh only later.
func TestBindBeforeExec(t *testing.T) {
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	defer func(w time.Duration) { execWait = w }(execWait)
	execWait = time.Second
	for _, c := range []struct {
		name, after string
		bound       bool
	}{
		{"exec at once", "0s", true},
		{"exec after Bind was called", "300ms", true},
		{"exec after Bind gave up", "1500ms", false},
		{"no exec at all", "never", false},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := newRig(t)
			env, done := r.Env(Target{User: "bob", Host: "127.0.0.1"})
			defer done(false)
			cmd, out, errs := r.start(append([]string{execLaterEnv + "=" + c.after}, env...), false,
				self, "/bin/sh", r.script(), "Password: ")
			defer cmd.Process.Kill()
			_, err := r.Bind(env, cmd.Process.Pid)
			if !c.bound {
				if c.after == "never" {
					cmd.Process.Kill()
				}
				if err == nil || cmd.Wait() == nil || out.Len() > 0 || len(r.Pending()) > 0 {
					t.Fatalf("a child that ran no ssh in time was bound: %v; logs: %s", err, r.logText())
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			q := r.waiting()
			r.post("/answer", q.ID, "pw")
			if err := cmd.Wait(); err != nil || out.String() != "pw\n" {
				t.Fatalf("%v %q %s; logs: %s", err, out, errs, r.logText())
			}
		})
	}
}
