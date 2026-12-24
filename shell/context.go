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

// Programs names the programs for the first hop; "" finds them on PATH. With
// no hops, Bash runs runner.sh here: see localBash.
type Programs struct{ Bash, SSH, Docker, WSL string }

// localBash is the bash for a run on this machine: Programs.Bash, else on
// Windows Git for Windows' bash.exe, looked for where its installer puts it
// (the bash.exe of System32, first on PATH, would run in WSL instead), else
// bash on PATH.
func localBash(p Programs) string {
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

// command builds the argument list that reaches a bash through the hops. The
// first hop alone gets sshOpts: only it can ask a person anything.
func command(hops []Hop, p Programs, sshOpts []string) []string {
	argv := []string{"bash", "-c", boot}
	if len(hops) == 0 {
		argv[0] = localBash(p)
		return argv
	}
	for i := len(hops) - 1; i >= 0; i-- {
		h := hops[i]
		first := i == 0
		name := func(own, plain string) string {
			if first && own != "" {
				return own
			}
			return plain
		}
		switch h.Kind {
		case "ssh":
			a := []string{name(p.SSH, "ssh"), "-T", "-o", "ConnectTimeout=20", "-o", "ServerAliveInterval=15"}
			if first {
				a = append(a, sshOpts...)
			} else {
				// Nobody can answer a question asked over there.
				a = append(a, "-o", "BatchMode=yes")
			}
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
	return argv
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
