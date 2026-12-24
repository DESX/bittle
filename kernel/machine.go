package kernel

// Machine runs the kernel for code outside this package. kernel.go keeps its
// own, private names; this file only translates them. Everything a Machine
// does happens in the call that delivers an event: like Session, it is not
// safe for use by more than one goroutine at a time.
type Machine struct {
	s Session
}

// Kind is what an inference is for.
type Kind int

const (
	None        Kind = NONE
	Operational Kind = OPERATIONAL
	Watchdog    Kind = WATCHDOG
	Compaction  Kind = COMPACTION
)

func (k Kind) String() string { return [...]string{"none", "operational", "watchdog", "compaction"}[k] }

// Settings are the kernel's limits, in the unit of now below (host uses
// milliseconds; the names say seconds because kernel.go's do).
type Settings struct {
	Grace           int // a job may run this long before a waiting message brings a look
	Silence         int // an inference may go this long without a piece
	Retry           int // the pause before a failed request is sent again
	WatchdogDefault int // the first look at a job
	WatchdogMin     int // the least the model can set
	WatchdogMax     int // the most the model can set
	WatchdogProgram int // the longest a watchdog program may run
}

// Driver is the host: what the kernel asks of the code around it. Its
// methods are called from inside the event methods below, and must not call
// them back; report what follows as a new event, later.
type Driver interface {
	Infer(kind Kind)         // ask the model; report InferenceDone, and InferencePet for each piece
	Resend()                 // ask again what the last Infer asked, after a failure
	KillInference()          // end the request that is out; InferenceDone follows
	NewContext(notes string) // replace the conversation by these notes
	RunOperational(program string)
	RunWatchdog(program string)
	RunMonitor()           // a fixed, quick look at the job's output; report WatchdogDone
	NotRun(program string) // a reply that came too late to be run
	KillOperational()      // OperationalDone follows
	KillWatchdog()         // WatchdogDone follows
	InboxEmpty() bool      // false while a message waits for an answer
	ContextFull() bool
	Idle()
}

// NewMachine makes the kernel of one session.
func NewMachine(set Settings, d Driver) *Machine {
	return &Machine{s: Session{host: bridge{d}, config: Config{
		inbox_grace_seconds:       set.Grace,
		inference_silence_seconds: set.Silence,
		inference_retry_seconds:   set.Retry,
		watchdog_default_seconds:  set.WatchdogDefault,
		watchdog_min_seconds:      set.WatchdogMin,
		watchdog_max_seconds:      set.WatchdogMax,
		watchdog_program_seconds:  set.WatchdogProgram,
	}}}
}

// The events. now is the time in whole units of Settings, from any fixed
// start: host gives milliseconds since 1970.

func (m *Machine) Inbox(now int)           { m.s.step(Event{kind: INBOX}, now) }
func (m *Machine) Abort(now int)           { m.s.step(Event{kind: ABORT}, now) }
func (m *Machine) InferencePet(now int)    { m.s.step(Event{kind: INFERENCE_PET}, now) }
func (m *Machine) OperationalDone(now int) { m.s.step(Event{kind: OPERATIONAL_DONE}, now) }
func (m *Machine) WatchdogDone(now int)    { m.s.step(Event{kind: WATCHDOG_DONE}, now) }
func (m *Machine) Stop(fromWatchdog bool, now int) {
	m.s.step(Event{kind: STOP, from_watchdog: fromWatchdog}, now)
}
func (m *Machine) Kill(fromWatchdog bool, now int) {
	m.s.step(Event{kind: KILL, from_watchdog: fromWatchdog}, now)
}

func (m *Machine) InferenceDone(text string, failed bool, now int) {
	m.s.step(Event{kind: INFERENCE_DONE, text: text, failed: failed}, now)
}

func (m *Machine) SetWatchdog(seconds int, fromWatchdog bool, now int) {
	m.s.step(Event{kind: SET_WATCHDOG, seconds: seconds, from_watchdog: fromWatchdog}, now)
}

// Next is the earliest time a timer is due, 0 if none is set.
func (m *Machine) Next() int {
	next := 0
	for _, at := range []int{m.s.inference_timeout, m.s.operational_timeout, m.s.watchdog_timeout} {
		if at != 0 && (next == 0 || at < next) {
			next = at
		}
	}
	return next
}

// Expire delivers one timeout that is due at now, and says if there was one.
// Call it until it says no.
func (m *Machine) Expire(now int) bool {
	for _, t := range [...]struct{ at, kind int }{
		{m.s.inference_timeout, INFERENCE_TIMEOUT},
		{m.s.operational_timeout, OPERATIONAL_TIMEOUT},
		{m.s.watchdog_timeout, WATCHDOG_TIMEOUT},
	} {
		if t.at != 0 && t.at <= now {
			m.s.step(Event{kind: t.kind}, now)
			return true
		}
	}
	return false
}

// State is all the kernel keeps, to show it, or to keep it and restore it
// after a crash. A restored machine that had something in flight must be told
// that it ended, as kernel.md says.
type State struct {
	Aborted                                  bool
	Inference                                Kind
	InferenceTimeout                         int
	RetryPending                             bool
	OperationalRunning                       bool
	OperationalStartTime, OperationalTimeout int
	OutputWaiting, StopRequested             bool
	WatchdogRunning                          bool
	WatchdogTimeout                          int
	WatchdogChainStarted                     bool
	WatchdogNextSeconds                      int
	WatchdogStop, WatchdogKill               bool
}

func (m *Machine) State() State {
	s := &m.s
	return State{s.aborted, Kind(s.inference), s.inference_timeout, s.retry_pending,
		s.operational_running, s.operational_start_time, s.operational_timeout, s.output_waiting, s.stop_requested,
		s.watchdog_running, s.watchdog_timeout, s.watchdog_chain_started, s.watchdog_next_seconds, s.watchdog_stop, s.watchdog_kill}
}

func (m *Machine) Restore(st State) {
	s := &m.s
	s.aborted, s.inference, s.inference_timeout, s.retry_pending = st.Aborted, int(st.Inference), st.InferenceTimeout, st.RetryPending
	s.operational_running, s.operational_start_time, s.operational_timeout = st.OperationalRunning, st.OperationalStartTime, st.OperationalTimeout
	s.output_waiting, s.stop_requested = st.OutputWaiting, st.StopRequested
	s.watchdog_running, s.watchdog_timeout, s.watchdog_chain_started = st.WatchdogRunning, st.WatchdogTimeout, st.WatchdogChainStarted
	s.watchdog_next_seconds, s.watchdog_stop, s.watchdog_kill = st.WatchdogNextSeconds, st.WatchdogStop, st.WatchdogKill
}

// bridge turns the kernel's private Host calls into Driver calls.
type bridge struct{ d Driver }

func (b bridge) infer(kind int)                 { b.d.Infer(Kind(kind)) }
func (b bridge) resend()                        { b.d.Resend() }
func (b bridge) kill_inference()                { b.d.KillInference() }
func (b bridge) new_context(turnover string)    { b.d.NewContext(turnover) }
func (b bridge) run_operational(program string) { b.d.RunOperational(program) }
func (b bridge) run_watchdog(program string)    { b.d.RunWatchdog(program) }
func (b bridge) run_monitor()                   { b.d.RunMonitor() }
func (b bridge) not_run(program string)         { b.d.NotRun(program) }
func (b bridge) kill_operational()              { b.d.KillOperational() }
func (b bridge) kill_watchdog()                 { b.d.KillWatchdog() }
func (b bridge) inbox_empty() bool              { return b.d.InboxEmpty() }
func (b bridge) context_full() bool             { return b.d.ContextFull() }
func (b bridge) idle()                          { b.d.Idle() }
