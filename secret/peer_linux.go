//go:build linux

package secret

import (
	"errors"
	"fmt"
	"net"
	"os"
	"strconv"
	"strings"
	"syscall"
)

// checkPeer lets in only a process of this user that this process started,
// such as the askpass that the ssh it started runs. Only the first hop of a
// chain may ask: an askpass whose parent's name (such as ssh) is also the
// name of a process between that parent and this one is an inner hop's,
// which ssh started for ProxyJump with the same environment and token.
func checkPeer(c net.Conn) error {
	uc, ok := c.(*net.UnixConn)
	if !ok {
		return errors.New("not a unix socket")
	}
	raw, err := uc.SyscallConn()
	if err != nil {
		return err
	}
	var cred *syscall.Ucred
	var cerr error
	if err := raw.Control(func(fd uintptr) {
		cred, cerr = syscall.GetsockoptUcred(int(fd), syscall.SOL_SOCKET, syscall.SO_PEERCRED)
	}); err != nil || cerr != nil {
		return fmt.Errorf("no peer credentials: %v %v", err, cerr)
	}
	if int(cred.Uid) != os.Getuid() {
		return fmt.Errorf("peer is user %d", cred.Uid)
	}
	self, pid := os.Getpid(), int(cred.Pid)
	asker := "" // the name of the askpass's parent
	for i := 0; i < 32 && pid > 1; i++ {
		name, parent, ok := stat(pid)
		if !ok {
			break
		}
		if i == 1 {
			asker = name
		} else if i > 1 && name == asker {
			return fmt.Errorf("peer %d is the askpass of an inner hop (%s under %s); only the first hop may ask", cred.Pid, asker, name)
		}
		if pid = parent; pid == self {
			return nil
		}
	}
	return fmt.Errorf("peer %d was not started by this process", cred.Pid)
}

// stat reads a process's name and its parent from /proc.
func stat(pid int) (name string, parent int, ok bool) {
	b, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/stat")
	if err != nil {
		return "", 0, false
	}
	// The name is in parentheses and can hold any byte; the parent is the
	// second field after the last ")".
	open, end := strings.IndexByte(string(b), '('), strings.LastIndexByte(string(b), ')')
	if open < 0 || end < open {
		return "", 0, false
	}
	f := strings.Fields(string(b[end+1:]))
	if len(f) < 2 {
		return "", 0, false
	}
	parent, err = strconv.Atoi(f[1])
	return string(b[open+1 : end]), parent, err == nil
}
