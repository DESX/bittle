package kernel

const (
	INBOX = iota
	ABORT
	INFERENCE_DONE
	INFERENCE_TIMEOUT
	INFERENCE_PET
	OPERATIONAL_DONE
	OPERATIONAL_TIMEOUT
	WATCHDOG_DONE
	WATCHDOG_TIMEOUT
	SET_WATCHDOG
	STOP
	KILL
)

const (
	NONE = iota
	OPERATIONAL
	WATCHDOG
	COMPACTION
)

type Event struct {
	kind          int
	text          string
	failed        bool
	seconds       int
	from_watchdog bool
}

type Config struct {
	inbox_grace_seconds       int
	inference_silence_seconds int
	inference_retry_seconds   int
	watchdog_default_seconds  int
	watchdog_min_seconds      int
	watchdog_max_seconds      int
	watchdog_program_seconds  int
}

type Host interface {
	infer(kind int)
	resend()
	kill_inference()
	new_context(turnover string)
	run_operational(program string)
	run_watchdog(program string)
	run_monitor()
	not_run(program string)
	kill_operational()
	kill_watchdog()
	inbox_empty() bool
	context_full() bool
	idle()
}

type Session struct {
	host   Host
	config Config

	aborted bool

	inference         int
	inference_timeout int
	retry_pending     bool

	operational_running    bool
	operational_start_time int
	operational_timeout    int
	output_waiting         bool
	stop_requested         bool

	watchdog_running       bool
	watchdog_timeout       int
	watchdog_chain_started bool
	watchdog_next_seconds  int
	watchdog_stop          bool
	watchdog_kill          bool
}

func (s *Session) step(event Event, now int) {
	infer := func(kind int) {
		if s.host.context_full() {
			kind = COMPACTION
		}
		s.inference = kind
		s.inference_timeout = now + s.config.inference_silence_seconds
		s.host.infer(kind)
	}
	start_watchdog := func() {
		s.watchdog_running, s.watchdog_stop, s.watchdog_kill = true, false, false
		s.watchdog_timeout = now + s.config.watchdog_program_seconds
	}

	switch event.kind {

	case INBOX:
		if s.operational_running {
			if s.operational_timeout > s.operational_start_time+s.config.inbox_grace_seconds {
				s.operational_timeout = s.operational_start_time + s.config.inbox_grace_seconds
			}
		} else if s.inference == NONE && !s.watchdog_running {
			infer(OPERATIONAL)
		}

	case ABORT:
		s.aborted, s.output_waiting = true, false
		s.operational_timeout, s.watchdog_timeout, s.inference_timeout = 0, 0, 0
		if s.retry_pending {
			s.inference, s.retry_pending = NONE, false
		} else if s.inference != NONE {
			s.host.kill_inference()
		}
		if s.watchdog_running {
			s.host.kill_watchdog()
		}
		if s.operational_running {
			s.host.kill_operational()
		}

	case INFERENCE_DONE:
		kind := s.inference
		stale := s.aborted || (kind == WATCHDOG && !s.operational_running)
		if event.failed && !stale {
			s.retry_pending = true
			s.inference_timeout = now + s.config.inference_retry_seconds
			break
		}
		s.inference, s.inference_timeout = NONE, 0
		if stale {
			if !event.failed && !s.aborted {
				s.host.not_run(event.text)
			}
		} else if kind == COMPACTION {
			s.output_waiting = false
			s.host.new_context(event.text)
			if s.operational_running {
				infer(WATCHDOG)
			} else {
				infer(OPERATIONAL)
			}
		} else if kind == OPERATIONAL {
			s.operational_running, s.stop_requested, s.watchdog_chain_started = true, false, false
			s.operational_start_time = now
			s.operational_timeout = now + s.config.watchdog_default_seconds
			if !s.host.inbox_empty() {
				s.operational_timeout = now + s.config.inbox_grace_seconds
			}
			s.host.run_operational(event.text)
		} else {
			start_watchdog()
			s.host.run_watchdog(event.text)
		}

	case INFERENCE_TIMEOUT:
		if s.retry_pending {
			s.retry_pending = false
			s.inference_timeout = now + s.config.inference_silence_seconds
			s.host.resend()
		} else {
			s.inference_timeout = 0
			s.host.kill_inference()
		}

	case INFERENCE_PET:
		if s.inference != NONE && !s.retry_pending && s.inference_timeout != 0 {
			s.inference_timeout = now + s.config.inference_silence_seconds
		}

	case OPERATIONAL_DONE:
		s.operational_running, s.operational_timeout = false, 0
		if s.aborted {
			break
		}
		if s.inference == WATCHDOG && s.retry_pending {
			s.inference, s.retry_pending, s.inference_timeout = NONE, false, 0
		} else if s.inference == WATCHDOG {
			s.host.kill_inference()
		}
		if s.inference != NONE || s.watchdog_running {
			s.output_waiting = true
			break
		}
		s.output_waiting = false
		if s.stop_requested && s.host.inbox_empty() {
			s.host.idle()
		} else {
			infer(OPERATIONAL)
		}

	case OPERATIONAL_TIMEOUT:
		s.operational_timeout = 0
		if s.operational_running && s.inference == NONE && !s.watchdog_running && !s.aborted {
			s.watchdog_chain_started = true
			s.watchdog_next_seconds = s.config.watchdog_default_seconds
			start_watchdog()
			s.host.run_monitor()
		}

	case WATCHDOG_TIMEOUT:
		s.watchdog_timeout = 0
		s.host.kill_watchdog()

	case WATCHDOG_DONE:
		s.watchdog_running, s.watchdog_timeout = false, 0
		if s.aborted || !s.operational_running {
			break
		}
		if s.watchdog_kill {
			s.host.kill_operational()
		} else if !s.watchdog_stop {
			infer(WATCHDOG)
		} else if s.host.inbox_empty() {
			s.operational_timeout = now + s.watchdog_next_seconds
		} else {
			s.operational_timeout = now
		}

	case SET_WATCHDOG:
		seconds := min(max(event.seconds, s.config.watchdog_min_seconds), s.config.watchdog_max_seconds)
		if event.from_watchdog {
			s.watchdog_next_seconds = seconds
		} else if !s.watchdog_chain_started && !s.aborted && s.host.inbox_empty() {
			s.operational_timeout = s.operational_start_time + seconds
		}

	case STOP:
		if event.from_watchdog {
			s.watchdog_stop = true
		} else {
			s.stop_requested = true
		}

	case KILL:
		if event.from_watchdog {
			s.watchdog_kill = true
		}
	}

	settled := s.inference == NONE && !s.watchdog_running
	if s.aborted && settled && !s.operational_running {
		s.aborted = false
		if s.host.inbox_empty() {
			s.host.idle()
		} else {
			infer(OPERATIONAL)
		}
	} else if s.output_waiting && settled {
		s.step(Event{kind: OPERATIONAL_DONE}, now)
	}
}
