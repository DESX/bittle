//go:build !linux

package secret

import (
	"net"
	"os"
)

// Outside Linux no peer is checked: only the folder's mode 0700 and the
// token keep others out, a token needs no Bind, and the depth is not known
// (0). See SECURITY.md.
const bindNeeded = false

type fileID struct{}

// askpassPath is the program's path as the system gives it; a program that
// can replace that file can become the askpass (SECURITY.md).
func askpassPath() (string, error) { return os.Executable() }

func noDump() {}

func (s *Server) checkPeer(c net.Conn) (int, error) { return 0, nil }

func identify(pid int) (*binding, error) { return &binding{pid: pid}, nil }

func checkChain(askpass int, b *binding) (depth int, err error) { return 0, nil }

func selfExe() (fileID, error) { return fileID{}, nil }
