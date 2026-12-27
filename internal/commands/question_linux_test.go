package commands

import (
	"os"
	"strconv"
	"testing"

	"golang.org/x/sys/unix"
)

const readTermios = unix.TCGETS

// openTerminal is a new pseudo-terminal: the side a person types at, and the
// name of the side a program reads.
func openTerminal(t *testing.T) (*os.File, string) {
	t.Helper()
	keys, err := os.OpenFile("/dev/ptmx", os.O_RDWR, 0)
	if err != nil {
		t.Fatal(err)
	}
	if err := unix.IoctlSetPointerInt(int(keys.Fd()), unix.TIOCSPTLCK, 0); err != nil {
		t.Fatal(err)
	}
	number, err := unix.IoctlGetInt(int(keys.Fd()), unix.TIOCGPTN)
	if err != nil {
		t.Fatal(err)
	}
	return keys, "/dev/pts/" + strconv.Itoa(number)
}
