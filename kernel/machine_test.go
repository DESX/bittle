package kernel

import (
	"fmt"
	"strings"
	"testing"
)

// driver writes down what the kernel asks of it.
type driver struct {
	log   []string
	inbox int
}

func (d *driver) note(f string, a ...any) { d.log = append(d.log, fmt.Sprintf(f, a...)) }
func (d *driver) Infer(k Kind)            { d.note("infer %v", k) }
func (d *driver) Resend()                 { d.note("resend") }
func (d *driver) KillInference()          { d.note("kill inference") }
func (d *driver) NewContext(n string)     { d.note("new context %s", n) }
func (d *driver) RunOperational(p string) { d.note("run %s", p) }
func (d *driver) RunWatchdog(p string)    { d.note("watchdog %s", p) }
func (d *driver) RunMonitor()             { d.note("monitor") }
func (d *driver) NotRun(p string)         { d.note("not run %s", p) }
func (d *driver) KillOperational()        { d.note("kill job") }
func (d *driver) KillWatchdog()           { d.note("kill watchdog") }
func (d *driver) InboxEmpty() bool        { return d.inbox == 0 }
func (d *driver) ContextFull() bool       { return false }
func (d *driver) Idle()                   { d.note("idle") }

// The exported names drive the same kernel: a job, a look that lets it go on,
// the end. And a state kept and restored is the same state.
func TestMachine(t *testing.T) {
	d := &driver{inbox: 1}
	m := NewMachine(Settings{Grace: 2, Silence: 9, Retry: 1, WatchdogDefault: 5, WatchdogMin: 1, WatchdogMax: 60, WatchdogProgram: 3}, d)
	m.Inbox(0)
	d.inbox = 0
	m.InferenceDone("sleep 30", false, 1)
	if m.Next() != 6 || m.Expire(5) {
		t.Fatalf("next %d", m.Next())
	}
	m.Stop(false, 2)
	for now := 2; now <= 6; now++ {
		for m.Expire(now) {
		}
	}
	m.WatchdogDone(6)
	m.InferencePet(7)
	m.InferenceDone("bittle-ok", false, 7)
	m.Stop(true, 7)
	m.WatchdogDone(7)
	kept := m.State()
	again := NewMachine(Settings{}, d)
	again.Restore(kept)
	if again.State() != kept || !kept.OperationalRunning || kept.OperationalTimeout != 12 {
		t.Errorf("state %+v", kept)
	}
	m.OperationalDone(9)
	want := "infer operational|run sleep 30|monitor|infer watchdog|watchdog bittle-ok|idle"
	if got := strings.Join(d.log, "|"); got != want {
		t.Errorf("got  %s\nwant %s", got, want)
	}
}
