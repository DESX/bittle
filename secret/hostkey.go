package secret

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"regexp"
	"slices"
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
		"-o", "AddKeysToAgent=no", // a passphrase typed here unlocks one login, not the agent
		"-o", "FingerprintHash=sha256", // what the question's form expects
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
//
// For a hop past the first it only tells the person, and fails: ssh-keyscan
// would run from here, not through the hops before, so it would fetch some
// other host's key, or one an attacker on this side offers.
func (s *Server) AskReplaceKey(ctx context.Context, t Target, knownHosts string) (bool, error) {
	if strings.HasPrefix(t.Host, "-") {
		return false, errors.New("bad host name")
	}
	name, port := knownName(t), t.Port
	if t.Hop > 1 {
		q := &Question{Kind: KindNotice, Target: t,
			Prompt: "The host key of " + name + " has changed. It is reached through the hops before it, so its new key can't be " +
				"fetched safely from here. If you know why it changed, remove the old key from " + knownHosts +
				" (ssh-keygen -R '" + name + "' -f FILE) and connect again."}
		go func() {
			if v := s.ask(context.Background(), q); v != nil {
				clear(v)
			}
		}()
		return false, fmt.Errorf("the host key of hop %d (%s) changed; it can't be replaced from here", t.Hop, name)
	}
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

// oldSSH tells whether ssh is an OpenSSH before 8.4, or not known to be
// later. Those write a server's keyboard-interactive prompt to askpass
// without "(user@host) " before it, so its text could pass for ssh's own
// host-key question.
func (s *Server) oldSSH() bool {
	s.version.Do(func() {
		out, _ := exec.Command(s.o.SSH, "-V").CombinedOutput()
		s.old = !newSSH(string(out))
	})
	return s.old
}

var sshVersion = regexp.MustCompile(`\bOpenSSH_(?:for_Windows_)?([0-9]+)\.([0-9]+)`)

func newSSH(v string) bool {
	m := sshVersion.FindStringSubmatch(v)
	if m == nil {
		return false
	}
	major, _ := strconv.Atoi(m[1])
	minor, _ := strconv.Atoi(m[2])
	return major > 8 || major == 8 && minor >= 4
}

// confirmHostKey checks a host-key question with an old ssh against the
// target's known-hosts file: an unknown key is believed only if the file
// has no key for the host, a key of a new type only if it has keys, none of
// that type. A server's prompt comes after the host key was checked, so the
// file then has the host's key. "" means believed.
func (s *Server) confirmHostKey(kind, prompt string, t Target) string {
	if !s.oldSSH() {
		return ""
	}
	if t.KnownHosts == "" {
		return "a host-key question from an ssh before OpenSSH 8.4, and no Target.KnownHosts to check it against"
	}
	m := hostKeyQuestion.FindStringSubmatch(prompt)
	var types []string
	if _, err := os.Stat(t.KnownHosts); err == nil {
		out, err := exec.Command("ssh-keygen", "-l", "-F", knownName(t), "-f", t.KnownHosts).Output()
		if ee, ok := err.(*exec.ExitError); err != nil && !(ok && ee.ExitCode() == 1 && len(out) == 0) {
			return fmt.Sprintf("ssh-keygen could not read %s: %v", t.KnownHosts, err)
		}
		for _, line := range strings.Split(string(out), "\n") {
			if f := strings.Fields(line); len(f) >= 3 && !strings.HasPrefix(line, "#") {
				types = append(types, f[1])
			}
		}
	} else if !os.IsNotExist(err) {
		return err.Error()
	}
	switch {
	case kind == KindHostKey && len(types) > 0:
		return "a host-key question for a host whose key is known (an ssh before 8.4 shows a server's prompts so)"
	case kind == KindNewKeyType && (len(types) == 0 || m == nil || slices.Contains(types, m[2])):
		return "a new-key-type question that the known-hosts file does not bear out (an ssh before 8.4 shows a server's prompts so)"
	}
	return ""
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
