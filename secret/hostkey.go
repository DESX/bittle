package secret

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"regexp"
	"strconv"
	"strings"
)

// SSHOptions are the options every ssh of the application to t gets, so
// that a user setting can't weaken the host-key check: an unknown key is
// asked about, a changed key fails, nothing is added or trusted silently.
// Options on the command line win over the user's config, which is still
// read for the rest (keys, proxies). The known-hosts name is the
// application's own, so a HostKeyAlias can't borrow another host's key.
// ssh does not pass them to a ProxyJump hop: a chain gives each hop its own
// ssh, with its own options and token, as the ProxyCommand of the next (as
// shell does); a ProxyJump hop that ssh starts itself can't ask (checkPeer).
func SSHOptions(knownHosts string, t Target) []string {
	return []string{
		"-o", "StrictHostKeyChecking=ask",
		"-o", `UserKnownHostsFile="` + knownHosts + `"`,
		"-o", "GlobalKnownHostsFile=/dev/null",
		"-o", "KnownHostsCommand=none",
		"-o", "HostKeyAlias=" + knownName(t),
		"-o", "VerifyHostKeyDNS=no",
		"-o", "UpdateHostKeys=no",
		"-o", "CheckHostIP=no",
		"-o", "ControlMaster=no", // a master of the user's would skip the check
		"-o", "ControlPath=none",
		"-o", "ForwardAgent=no",
		"-o", "ForwardX11=no", // Env may set DISPLAY
		"-o", "BatchMode=no",
		"-o", "NumberOfPasswordPrompts=1", // a token serves one secret
	}
}

var changed = regexp.MustCompile(`Host key for (\S+) has changed`)

// ChangedKey tells whether ssh failed because the host key changed. The
// text can come from a hostile server's banner too, so use the host only
// as a hint; AskReplaceKey takes the application's own Target.
func ChangedKey(stderr string) (host string, ok bool) {
	if !strings.Contains(stderr, "REMOTE HOST IDENTIFICATION HAS CHANGED") {
		return "", false
	}
	m := changed.FindStringSubmatch(stderr)
	if m == nil {
		return "", true
	}
	return m[1], true
}

// knownName is how known_hosts and ssh-keyscan name the target.
func knownName(t Target) string {
	if t.Port == 0 || t.Port == 22 {
		return t.Host
	}
	return fmt.Sprintf("[%s]:%d", t.Host, t.Port)
}

// AskReplaceKey shows the person the old and the new fingerprint of t's
// host key, and if they accept, replaces the key in knownHosts, and only
// there. The application calls it once after ChangedKey, then reconnects
// once: a reconnect that meets a changed key again stops.
func (s *Server) AskReplaceKey(ctx context.Context, t Target, knownHosts string) (bool, error) {
	if strings.HasPrefix(t.Host, "-") {
		return false, errors.New("bad host name")
	}
	name, port := knownName(t), t.Port
	if port == 0 {
		port = 22
	}
	out, err := exec.CommandContext(ctx, "ssh-keyscan", "-T", "10", "-p", strconv.Itoa(port), t.Host).Output()
	var keys []byte
	for _, line := range strings.Split(string(out), "\n") {
		if f := strings.Fields(line); len(f) == 3 && f[0] == name {
			keys = append(keys, line+"\n"...)
		}
	}
	if len(keys) == 0 {
		return false, fmt.Errorf("ssh-keyscan found no key for %s: %v", name, err)
	}
	cmd := exec.CommandContext(ctx, "ssh-keygen", "-l", "-f", "-")
	cmd.Stdin = bytes.NewReader(keys)
	fresh, err := cmd.Output()
	if err != nil {
		return false, fmt.Errorf("ssh-keygen: %w", err)
	}
	old, _ := exec.CommandContext(ctx, "ssh-keygen", "-l", "-F", name, "-f", knownHosts).Output()

	q := &Question{Kind: KindChangedKey, Target: t, Fingerprint: uncomment(fresh), Old: uncomment(old),
		Prompt: "The host key of " + name + " has changed. Replace the old key with the new one only if you know why it changed."}
	v := s.ask(ctx, q)
	if v == nil {
		return false, nil
	}
	clear(v)
	if err := exec.CommandContext(ctx, "ssh-keygen", "-R", name, "-f", knownHosts).Run(); err != nil {
		return false, fmt.Errorf("ssh-keygen -R: %w", err)
	}
	os.Remove(knownHosts + ".old") // ssh-keygen's backup
	f, err := os.OpenFile(knownHosts, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return false, err
	}
	if _, err := f.Write(keys); err != nil {
		f.Close()
		return false, err
	}
	return true, f.Close()
}

func uncomment(b []byte) string {
	var keep []string
	for _, line := range strings.Split(strings.TrimSpace(string(b)), "\n") {
		if line != "" && !strings.HasPrefix(line, "#") {
			keep = append(keep, line)
		}
	}
	return strings.Join(keep, "\n")
}
