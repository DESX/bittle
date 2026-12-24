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
// such as the askpass that the ssh it started runs.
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
	for i := 0; i < 32 && pid > 1; i++ {
		b, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/stat")
		if err != nil {
			break
		}
		// The parent is the second field after the name, which ends with ")".
		f := strings.Fields(string(b[strings.LastIndexByte(string(b), ')')+1:]))
		if len(f) < 2 {
			break
		}
		if pid, _ = strconv.Atoi(f[1]); pid == self {
			return nil
		}
	}
	return fmt.Errorf("peer %d was not started by this process", cred.Pid)
}
