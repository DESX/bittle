package kernel

import (
	"strings"
	"testing"
)

var edgeSettings = Settings{Grace: 2, Silence: 9, Retry: 1, WatchdogDefault: 5, WatchdogMin: 1, WatchdogMax: 60, WatchdogProgram: 3}

// machineAt is a Machine restored to st.
func machineAt(d *driver, st State) *Machine {
	m := NewMachine(edgeSettings, d)
	m.Restore(st)
	return m
}

// A message while a job runs brings its first look sooner, never later: the
// grace only shortens the job's timeout.
func TestInboxGraceOnlyShortens(t *testing.T) {
	for _, c := range []struct{ timeout, want int }{
		{20, 12}, // the look was due later: at the end of the grace now
		{11, 11}, // it was due sooner: it stays
		{12, 12},
	} {
		d := &driver{inbox: 1}
		m := machineAt(d, State{OperationalRunning: true, OperationalStartTime: 10, OperationalTimeout: c.timeout})
		m.Inbox(10)
		if got := m.State().OperationalTimeout; got != c.want {
			t.Errorf("timeout %d: %d after a message, want %d", c.timeout, got, c.want)
		}
	}
}

// After an abort, a reply that comes back is dropped without a word: it
// is no program that was not run.
func TestAbortedReplyIsNoNotRun(t *testing.T) {
	d := &driver{}
	m := machineAt(d, State{Inference: Operational, InferenceTimeout: 19})
	m.Abort(10)
	m.InferenceDone("echo late", false, 11)
	if got := strings.Join(d.log, "|"); strings.Contains(got, "not run") {
		t.Errorf("after an abort: %s", got)
	}
}

// A watchdog program that stops for the job while a message waits wakes
// the kernel at once, for the message, instead of at the next look.
func TestStoppedWatchdogWithMessageWakesAtOnce(t *testing.T) {
	for _, c := range []struct{ inbox, want int }{{1, 20}, {0, 27}} {
		d := &driver{inbox: c.inbox}
		m := machineAt(d, State{OperationalRunning: true, OperationalStartTime: 1, WatchdogRunning: true, WatchdogTimeout: 22,
			WatchdogChainStarted: true, WatchdogNextSeconds: 7, WatchdogStop: true})
		m.WatchdogDone(20)
		if got := m.State().OperationalTimeout; got != c.want {
			t.Errorf("inbox %d: the job's timeout is %d, want %d", c.inbox, got, c.want)
		}
	}
}
