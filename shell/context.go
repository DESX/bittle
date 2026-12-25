package shell

import (
	"cmp"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
)

// Hop is one step of a run context. A context without hops is this machine.
type Hop struct {
	Kind   string // ssh, docker or wsl
	Target string // user@host, a container, a distribution
	Port   string // ssh
}

var (
	hopTarget = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9_.@%:\[\]/-]*$`)
	hopPort   = regexp.MustCompile(`^(.*[^:\]]|.*\]):([0-9]{1,5})$`)
)

// ParseContext reads a run context such as "ssh:me@box > docker:dev".
func ParseContext(s string) ([]Hop, error) {
	var hops []Hop
	parts := strings.Split(s, ">")
	for i, p := range parts {
		p = strings.TrimSpace(p)
		if p == "" && len(parts) == 1 || p == "local" && i == 0 {
			continue
		}
		kind, target, _ := strings.Cut(p, ":")
		kind, target = strings.TrimSpace(kind), strings.TrimSpace(target)
		h := Hop{Kind: kind, Target: target}
		switch kind {
		case "ssh":
			if m := hopPort.FindStringSubmatch(target); m != nil {
				h.Target, h.Port = m[1], m[2]
			}
		case "docker", "wsl":
		default:
			return nil, fmt.Errorf("run context: %q is not local, ssh:user@host, docker:container or wsl:distribution", p)
		}
		// The pattern also keeps a target from being read as an option.
		if !hopTarget.MatchString(h.Target) {
			return nil, fmt.Errorf("run context: %q needs a name after %s:", p, kind)
		}
		hops = append(hops, h)
	}
	return hops, nil
}

// Programs names the programs that run here: SSH for every ssh hop at the
// start of a chain, Docker or WSL for a first hop; "" finds them on PATH. With
// no hops, Bash runs runner.sh here: see LocalBash.
type Programs struct{ Bash, SSH, Docker, WSL string }

// LocalBash is the bash a run on this machine uses: p.Bash, else on Windows
// Git for Windows' bash.exe, looked for where its installer puts it (the
// bash.exe of System32, first on PATH, would run in WSL instead), else bash
// on PATH. Only p.Bash is read. Use it to run something else with the bash
// the runner would use, such as a syntax check.
func LocalBash(p Programs) string {
	if p.Bash != "" || runtime.GOOS != "windows" {
		return cmp.Or(p.Bash, "bash")
	}
	for _, dir := range []string{os.Getenv("ProgramFiles"), os.Getenv("ProgramW6432"), os.Getenv("LOCALAPPDATA") + `\Programs`} {
		b := filepath.Join(dir, "Git", "bin", "bash.exe")
		if _, err := os.Stat(b); err == nil && dir != "" {
			return b
		}
	}
	return "bash"
}

// boot is the command at the far end: it reads the runner script up to a zero
// byte and becomes it, with the rest of stdin left for the runner's commands.
const boot = `IFS= read -r -d "" s; eval "$s"`

// command builds the argument list that reaches a bash through the hops.
// The ssh hops at the start each run here, as their own ssh with their own
// options: hop n+1's reaches its host through a ProxyCommand that is hop n's
// ssh, with -W. So each hop checks its host key as the application says and
// can ask through its own askpass, which ssh does not give a ProxyJump hop.
// A hop after a container or WSL runs over there, and can't ask.
func command(hops []Hop, p Programs, sshOpts func(int) []string) []string {
	argv := []string{"bash", "-c", boot}
	if len(hops) == 0 {
		argv[0] = LocalBash(p)
		return argv
	}
	local := LocalSSH(hops)
	for i := len(hops) - 1; i >= local; i-- {
		h := hops[i]
		name := func(own, plain string) string {
			if i == 0 && own != "" {
				return own
			}
			return plain
		}
		switch h.Kind {
		case "ssh":
			// Nobody can answer a question asked over there.
			a := []string{"ssh", "-T", "-o", "ConnectTimeout=20", "-o", "ServerAliveInterval=15", "-o", "BatchMode=yes"}
			if h.Port != "" {
				a = append(a, "-p", h.Port)
			}
			argv = append(a, "--", h.Target, quoteAll(argv))
		case "docker":
			argv = append([]string{name(p.Docker, "docker"), "exec", "-i", h.Target}, argv...)
		case "wsl":
			argv = append([]string{name(p.WSL, "wsl.exe"), "-d", h.Target, "--exec"}, argv...)
		}
	}
	if local > 0 {
		argv = append(sshArgs(local, hops, p, sshOpts), "--", hops[local-1].Target, quoteAll(argv))
	}
	return argv
}

// hopEnv tells each ssh of a chain its hop (secret.HopEnv).
const hopEnv = "BITTLE_SSH_HOP"

// LocalSSH counts the ssh hops at the start of a chain: those that run here.
func LocalSSH(hops []Hop) int {
	n := 0
	for n < len(hops) && hops[n].Kind == "ssh" {
		n++
	}
	return n
}

// sshArgs is hop n's ssh (1 is the first) up to its target: its options and,
// past the first, the ProxyCommand that reaches it through the hops before.
func sshArgs(n int, hops []Hop, p Programs, opts func(int) []string) []string {
	a := []string{cmp.Or(p.SSH, "ssh"), "-T", "-o", "ConnectTimeout=20", "-o", "ServerAliveInterval=15"}
	if opts != nil {
		a = append(a, opts(n)...)
	}
	if n > 1 {
		a = append(a, "-o", "ProxyCommand="+proxy(n-1, hops, p, opts))
	}
	if h := hops[n-1]; h.Port != "" {
		a = append(a, "-p", h.Port)
	}
	return a
}

// proxy is the ProxyCommand through hop n: its ssh, forwarding to the host
// and port of the ssh that runs it. That ssh expands % in it, then hands it
// to /bin/sh with exec in front: every word is quoted and its % doubled,
// but for -W's own '[%h]:%p', which is what ssh's ProxyJump writes. env
// gives the hop its number without a shell between the ssh processes.
func proxy(n int, hops []Hop, p Programs, opts func(int) []string) string {
	words := append([]string{"env", fmt.Sprintf("%s=%d", hopEnv, n)}, sshArgs(n, hops, p, opts)...)
	var b strings.Builder
	for _, w := range words {
		b.WriteString(strings.ReplaceAll(Quote(w), "%", "%%") + " ")
	}
	b.WriteString("-W '[%h]:%p' -- " + strings.ReplaceAll(Quote(hops[n-1].Target), "%", "%%"))
	return b.String()
}

// quoteAll joins arguments for the remote shell that ssh hands them to.
func quoteAll(argv []string) string {
	out := make([]string, len(argv))
	for i, a := range argv {
		out[i] = Quote(a)
	}
	return strings.Join(out, " ")
}

// Quote makes one shell word of s.
func Quote(s string) string { return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'" }

// escape writes a value for the runner: one word of plain ASCII that printf %b
// turns back into the bytes.
func escape(s string) string {
	if s == "" {
		return "-"
	}
	var b strings.Builder
	b.Grow(len(s) + len(s)/2)
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z', c >= '0' && c <= '9', strings.IndexByte("_./:=,+%@", c) >= 0:
			b.WriteByte(c)
		case c == '\n':
			b.WriteString(`\n`)
		default:
			fmt.Fprintf(&b, `\0%03o`, c)
		}
	}
	return b.String()
}
