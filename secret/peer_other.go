//go:build !linux

package secret

import "net"

// checkPeer: outside Linux only the folder's mode 0700 and the token keep
// others out, and the depth is not known (0). See SECURITY.md.
func checkPeer(c net.Conn) (depth int, err error) { return 0, nil }
