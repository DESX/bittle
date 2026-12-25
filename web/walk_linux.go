package web

import "syscall"

// walk opens file from the folder below gives, one name at a time with
// openat and O_NOFOLLOW, so a link at any step below that folder is
// refused, whenever the program made it. The file is opened without
// waiting.
func walk(file string) (int, error) {
	root, rest, err := below(file)
	if err != nil {
		return -1, err
	}
	const dir = syscall.O_RDONLY | syscall.O_DIRECTORY | syscall.O_CLOEXEC
	fd, err := syscall.Open(root, dir, 0)
	if err != nil {
		return -1, err
	}
	for i, name := range rest {
		flags := dir | syscall.O_NOFOLLOW
		if i == len(rest)-1 {
			flags = syscall.O_RDONLY | syscall.O_NOFOLLOW | syscall.O_NONBLOCK | syscall.O_CLOEXEC
		}
		next, err := syscall.Openat(fd, name, flags, 0)
		syscall.Close(fd)
		if err != nil {
			return -1, linked(err)
		}
		fd = next
	}
	return fd, nil
}
