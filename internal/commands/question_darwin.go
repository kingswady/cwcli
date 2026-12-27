package commands

import "golang.org/x/sys/unix"

// dropInput drops what was typed at fd and not read (1 is FREAD: input only).
func dropInput(fd int) error { return unix.IoctlSetPointerInt(fd, unix.TIOCFLUSH, 1) }
