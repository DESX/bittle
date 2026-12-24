//go:build !linux

package secret

import "net"

// checkPeer: outside Linux only the folder's mode 0700 and the token keep
// others out. See SECURITY.md.
func checkPeer(c net.Conn) error { return nil }
