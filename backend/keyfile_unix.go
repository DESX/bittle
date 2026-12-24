//go:build unix

package backend

import "syscall"

// keyFileFlags open a key file: not through a symbolic link, and without
// waiting, so a FIFO put in a key file's place can't hang the request.
const keyFileFlags = syscall.O_NOFOLLOW | syscall.O_NONBLOCK
