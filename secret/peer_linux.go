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
	"time"
)

// bindNeeded: on Linux a token answers only once Bind has tied it to its ssh.
const bindNeeded = true

// fileID is a file as the kernel knows it, whatever its name.
type fileID struct{ dev, ino uint64 }

// proc is what /proc tells of a process.
type proc struct {
	parent int
	start  uint64 // since boot, in clock ticks: with the pid, it names one process
	exe    fileID
}

// askpassPath is the program ssh runs as its askpass: the very file this
// process runs from, which a program that replaces the file on disk can't
// change (/proc/PID/exe opens the running inode, even if it was deleted).
func askpassPath() (string, error) { return "/proc/" + strconv.Itoa(os.Getpid()) + "/exe", nil }

// noDump makes the askpass non-dumpable, so other processes of the user
// can't read its environment or memory in /proc. It comes after the
// server's look at its /proc/PID/exe, which it would forbid.
func noDump() { syscall.RawSyscall(syscall.SYS_PRCTL, syscall.PR_SET_DUMPABLE, 0, 0) }

// checkPeer lets in only a process of this user that runs this program's
// own file and descends from this process, such as the askpass that an ssh
// it started runs, and returns its pid. Which ssh it is under, and where in
// a chain, is checked once its token is known (checkChain).
func (s *Server) checkPeer(c net.Conn) (int, error) {
	uc, ok := c.(*net.UnixConn)
	if !ok {
		return 0, errors.New("not a unix socket")
	}
	raw, err := uc.SyscallConn()
	if err != nil {
		return 0, err
	}
	var cred *syscall.Ucred
	var cerr error
	if err := raw.Control(func(fd uintptr) {
		cred, cerr = syscall.GetsockoptUcred(int(fd), syscall.SOL_SOCKET, syscall.SO_PEERCRED)
	}); err != nil || cerr != nil {
		return 0, fmt.Errorf("no peer credentials: %v %v", err, cerr)
	}
	if int(cred.Uid) != os.Getuid() {
		return 0, fmt.Errorf("peer is user %d", cred.Uid)
	}
	pid := int(cred.Pid)
	p, err := read(pid)
	if err != nil {
		return 0, fmt.Errorf("peer %d: %v", pid, err)
	}
	if p.exe != s.exe {
		return 0, fmt.Errorf("peer %d does not run this program", pid)
	}
	for i, up := 0, p.parent; i < 64 && up > 1; i++ {
		if up == os.Getpid() {
			return pid, nil
		}
		if up, _, err = stat(up); err != nil {
			break
		}
	}
	return 0, fmt.Errorf("peer %d was not started by this process", pid)
}

// execWait is how long identify waits for a child to run its program.
var execWait = 5 * time.Second

// identify reads what Bind keeps of the ssh it is given: a child of this
// process, its start time and its program's file.
//
// exec.Cmd.Start can return while /proc/PID/exe still shows this program,
// the child's file before its execve: on a loaded machine about one start
// in ten, for up to milliseconds. Taken then, the binding would hold this
// program's file, and every askpass under the real ssh would be refused.
// So while the child runs this program's file, identify waits for its
// exec, each time checking that it is still that child (parent and start
// time). A child that never runs another program is refused: an ssh is
// never this program.
func identify(pid int) (*binding, error) {
	self, err := selfExe()
	if err != nil {
		return nil, err
	}
	deadline, pause := time.Now().Add(execWait), 50*time.Microsecond
	var first proc
	for i := 0; ; i++ {
		p, err := read(pid)
		if err != nil {
			return nil, fmt.Errorf("process %d: %v", pid, err)
		}
		if p.parent != os.Getpid() {
			return nil, fmt.Errorf("process %d is not a child of this process", pid)
		}
		if i == 0 {
			first = p
		} else if p.start != first.start {
			return nil, fmt.Errorf("process %d ended while Bind waited for its exec", pid)
		}
		if p.exe != self {
			return &binding{pid: pid, start: p.start, exe: p.exe}, nil
		}
		if time.Now().After(deadline) {
			return nil, fmt.Errorf("process %d still runs this program after %v, not an ssh", pid, execWait)
		}
		time.Sleep(pause)
		pause = min(2*pause, 10*time.Millisecond)
	}
}

// checkChain tells how many ssh processes the askpass has above it, up to
// and including b's: each must run the same program file as b's (ssh, by
// inode, not by name), and the last must be b's own process, by pid and
// start time, still a child of this one. shell's chain is exactly that:
// hop n's askpass is a child of hop n's ssh, and hop n's ssh is the
// ProxyCommand of hop n+1's, started as /bin/sh -c "exec env ... ssh", so
// the shell and env each became the ssh in the same process.
func checkChain(askpass int, b *binding) (depth int, err error) {
	pid, _, err := stat(askpass) // its exe is hidden by now (noDump)
	if err != nil {
		return 0, err
	}
	for depth < 32 {
		depth++
		q, err := read(pid)
		if err != nil {
			return 0, fmt.Errorf("process %d above the askpass: %v", pid, err)
		}
		if q.exe != b.exe {
			return 0, fmt.Errorf("process %d above the askpass is not the program of the ssh its token is bound to", pid)
		}
		if pid == b.pid {
			if q.start != b.start || q.parent != os.Getpid() {
				return 0, fmt.Errorf("process %d is not the ssh its token was bound to", pid)
			}
			return depth, nil
		}
		pid = q.parent
	}
	return 0, errors.New("the askpass is not under the ssh its token is bound to")
}

// read reads a process's parent and start time, and its program's file
// from /proc/PID/exe, which only a dumpable process of this user shows.
func read(pid int) (proc, error) {
	parent, start, err := stat(pid)
	if err != nil {
		return proc{}, err
	}
	exe, err := exeOf(pid)
	return proc{parent: parent, start: start, exe: exe}, err
}

// stat reads a process's parent and start time from /proc/PID/stat.
func stat(pid int) (parent int, start uint64, err error) {
	b, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/stat")
	if err != nil {
		return 0, 0, err
	}
	// The name is in parentheses and can hold any byte; the fields after
	// the last ")" start with the third, the state.
	bad := errors.New("bad stat")
	end := strings.LastIndexByte(string(b), ')')
	if end < 0 {
		return 0, 0, bad
	}
	f := strings.Fields(string(b[end+1:]))
	if len(f) < 20 {
		return 0, 0, bad
	}
	parent, err1 := strconv.Atoi(f[1])
	start, err2 := strconv.ParseUint(f[19], 10, 64) // field 22
	if err1 != nil || err2 != nil {
		return 0, 0, bad
	}
	return parent, start, nil
}

func exeOf(pid int) (fileID, error) {
	fi, err := os.Stat("/proc/" + strconv.Itoa(pid) + "/exe")
	if err != nil {
		return fileID{}, err
	}
	st := fi.Sys().(*syscall.Stat_t)
	return fileID{uint64(st.Dev), st.Ino}, nil
}

// selfExe is this process's program file.
func selfExe() (fileID, error) { return exeOf(os.Getpid()) }
