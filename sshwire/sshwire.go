// Package sshwire wires secret into shell's and tunnel's ssh: every login
// asks the person through secret's widget, with secret's host-key options
// and the application's own known-hosts file, and the askpass tokens are
// bound to the ssh that was started with them (secret's Bind).
//
// secret, shell and tunnel don't import each other; this package is the
// one place that knows all three, so an application writes one line for
// each instead of the same targets, options and binding.
package sshwire

import (
	"log"
	"strconv"
	"strings"

	"github.com/desx/bittle/secret"
	"github.com/desx/bittle/shell"
	"github.com/desx/bittle/tunnel"
)

// Wire is one application's ssh wiring.
type Wire struct {
	Secret     *secret.Server
	KnownHosts string                           // the application's own known-hosts file
	Logf       func(format string, args ...any) // for a Bind that fails; nil is log.Printf
}

// Shell and Tunnel give o as it is when Secret is nil: ssh then asks
// nothing, as without them.

// Shell gives o with SSHEnv, SSHOptions and SSHStarted set for o.Hops: each
// ssh hop that runs here asks through Secret, for purpose (such as "run
// context of session 3"). A token is void after its secret, or unused after
// secret's TokenLife; the runner does not say when a login is done.
func (w Wire) Shell(o shell.Options, purpose string) shell.Options {
	if w.Secret == nil {
		return o
	}
	hops := o.Hops
	o.SSHEnv = func(hop, _ int) []string { env, _ := w.Secret.Env(w.ShellTarget(hops, hop, purpose)); return env }
	o.SSHOptions = func(hop int) []string { return secret.SSHOptions(w.KnownHosts, w.ShellTarget(hops, hop, purpose)) }
	o.SSHStarted = w.Bind
	return o
}

// Tunnel gives o with KnownHosts, Askpass, SSHFor and Started set: each
// tunnel's ssh asks through Secret, for "a tunnel". A token is void after
// its secret, or unused after secret's TokenLife.
func (w Wire) Tunnel(o tunnel.Options) tunnel.Options {
	if w.Secret == nil {
		return o
	}
	o.KnownHosts = w.KnownHosts
	o.Askpass = func(t string) []string { env, _ := w.Secret.Env(w.TunnelTarget(t)); return env }
	o.SSHFor = func(t string) []string { return secret.SSHOptions(w.KnownHosts, w.TunnelTarget(t)) }
	o.Started = w.Bind
	return o
}

// ShellTarget is hop n (1 is the first) of hops, as secret shows it: its
// user and host, its port (22 when none or not a number), its place among
// the ssh hops that run here (shell.LocalSSH), and purpose.
func (w Wire) ShellTarget(hops []shell.Hop, hop int, purpose string) secret.Target {
	t := w.target(hops[hop-1].Target, purpose)
	if p, err := strconv.Atoi(hops[hop-1].Port); err == nil {
		t.Port = p
	}
	t.Hop, t.Hops = hop, shell.LocalSSH(hops)
	return t
}

// TunnelTarget is a tunnel's target, user@host or host, as secret shows it.
func (w Wire) TunnelTarget(target string) secret.Target {
	return w.target(target, "a tunnel")
}

func (w Wire) target(s, purpose string) secret.Target {
	user, name := "", s
	if i := strings.LastIndex(s, "@"); i >= 0 { // as ssh splits it
		user, name = s[:i], s[i+1:]
	}
	return secret.Target{User: user, Host: name, Port: 22, Hop: 1, Purpose: purpose, KnownHosts: w.KnownHosts}
}

// Bind ties the askpass tokens in env to the ssh process pid that was
// started with them (secret's Bind), so a program that read them from /proc
// can't ask with them. Its shape is shell's SSHStarted and tunnel's
// Started. On an error the tokens are void, and it logs.
func (w Wire) Bind(pid int, env []string) func(bool) {
	done, err := w.Secret.Bind(env, pid)
	if err != nil {
		logf := w.Logf
		if logf == nil {
			logf = log.Printf
		}
		logf("%v", err)
	}
	return done
}
