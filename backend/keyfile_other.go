//go:build !unix

package backend

// keyFileFlags are none where the system has no O_NOFOLLOW: a link is
// followed, but the file it names must still be a regular one.
const keyFileFlags = 0
