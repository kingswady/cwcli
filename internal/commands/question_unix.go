//go:build linux || darwin

package commands

import (
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"runtime"
	"strings"
	"syscall"
	"time"

	"golang.org/x/sys/unix"
)

// lineAsker asks a question on the terminal at fd, in the mode it is in: there
// a line can be read once it is whole, so waiting for one takes nothing of
// what is typed ahead for the program that has the terminal next.
func lineAsker(fd int, w io.Writer) func(string, time.Duration) (string, bool) {
	return func(question string, wait time.Duration) (string, bool) {
		// A line that is there already was typed for the program after this.
		if typed, err := lineReady(fd, 0); typed || err != nil {
			return "", false
		}
		fmt.Fprint(w, question)
		answer := ""
		if ready, _ := lineReady(fd, wait); ready {
			answer = readLine(fd)
		} else {
			// Half an answer would be the next program's first input.
			_ = dropInput(fd)
		}
		if !strings.HasSuffix(answer, "\n") {
			fmt.Fprintln(w)
		}
		return answer, true
	}
}

// lineReady waits until a whole line (or the end of input) can be read at fd.
// It fails where that cannot be waited for: macOS polls no /dev/tty.
func lineReady(fd int, wait time.Duration) (bool, error) {
	deadline := time.Now().Add(wait)
	for {
		left := max(time.Until(deadline), 0)
		terminal := []unix.PollFd{{Fd: int32(fd), Events: unix.POLLIN}}
		_, err := unix.Poll(terminal, int(left.Milliseconds()))
		if errors.Is(err, unix.EINTR) {
			continue // a signal, such as the ones Go sends itself
		}
		if err == nil && terminal[0].Revents&unix.POLLNVAL != 0 {
			err = unix.EBADF
		}
		return err == nil && terminal[0].Revents&unix.POLLIN != 0, err
	}
}

// readLine reads the one line that is there: a terminal gives no more than
// that at once, and holds no longer one than this.
func readLine(fd int) string {
	line := make([]byte, 4096)
	n, err := unix.Read(fd, line)
	if err != nil {
		return ""
	}
	return string(line[:n])
}

// openBrowser opens address with the system's opener, in a session of its own:
// neither it nor a browser it starts can touch the terminal ssh is about to
// use. It does not wait for them.
func openBrowser(address string) error {
	opener := "xdg-open"
	if runtime.GOOS == "darwin" {
		opener = "open"
	} else if os.Getenv("DISPLAY") == "" && os.Getenv("WAYLAND_DISPLAY") == "" {
		return errors.New("no desktop here")
	}
	cmd := exec.Command(opener, address)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := cmd.Start(); err != nil {
		return err
	}
	go cmd.Wait()
	return nil
}
