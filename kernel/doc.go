// Package kernel is Bittle's step function: for one session, what runs next.
// A Session struct and step(event, now) decide when to ask the model, run its
// program, give a running job a watchdog look, deliver a message, compact and
// stop; the host does all waiting and input and output and reports each end
// as another event. Machine is its form for a host. docs/KERNEL.md is the
// contract a host keeps, and machine_test.go checks every reachable state.
package kernel
