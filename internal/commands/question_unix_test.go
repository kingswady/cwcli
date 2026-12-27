//go:build linux || darwin

package commands

import (
	"bytes"
	"os"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/unix"
	"golang.org/x/term"
)

// terminal is a real pseudo-terminal: what a person types goes in at keys, cw
// and then ssh read at fd.
type terminal struct {
	t    *testing.T
	keys *os.File
	fd   int
}

func newTerminal(t *testing.T) *terminal {
	t.Helper()
	keys, name := openTerminal(t)
	t.Cleanup(func() { keys.Close() })
	fd, err := unix.Open(name, unix.O_RDWR|unix.O_NOCTTY, 0)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { unix.Close(fd) })
	if !term.IsTerminal(fd) {
		t.Fatalf("%s is no terminal", name)
	}
	return &terminal{t: t, keys: keys, fd: fd}
}

// types sends text as if typed, and lets the terminal take it.
func (tt *terminal) types(text string) {
	tt.t.Helper()
	if _, err := tt.keys.WriteString(text); err != nil {
		tt.t.Fatal(err)
	}
	time.Sleep(50 * time.Millisecond)
}

// asSSH reads what the terminal still holds, as ssh does: every key at once.
func (tt *terminal) asSSH() string {
	tt.t.Helper()
	state, err := term.MakeRaw(tt.fd)
	if err != nil {
		tt.t.Fatal(err)
	}
	defer term.Restore(tt.fd, state)
	held := ""
	for {
		if ready, err := lineReady(tt.fd, 50*time.Millisecond); err != nil || !ready {
			return held
		}
		held += readLine(tt.fd)
	}
}

func (tt *terminal) mode() string {
	tt.t.Helper()
	state, err := unix.IoctlGetTermios(tt.fd, readTermios)
	if err != nil {
		tt.t.Fatal(err)
	}
	var said strings.Builder
	for _, flags := range []uint64{uint64(state.Iflag), uint64(state.Oflag), uint64(state.Cflag), uint64(state.Lflag)} {
		said.WriteString(" ")
		said.WriteString(time.Duration(flags).String())
	}
	return said.String()
}

func TestTheQuestionLeavesTheTerminalToSSH(t *testing.T) {
	cases := []struct {
		name   string
		before string // typed before the question
		during string // typed while it waits
		answer string
		asked  bool
		left   string // what ssh gets
		full   bool
	}{
		{name: "yes", during: "y\n", answer: "y\n", asked: true},
		{name: "enter", during: "\n", answer: "\n", asked: true},
		{name: "yes and a command for ssh", during: "y\nls -l\n", answer: "y\n", asked: true, left: "ls -l\n"},
		{name: "yes and half a command", during: "y\nls", answer: "y\n", asked: true, left: "ls"},
		{name: "nothing", asked: true, full: true},
		{name: "half an answer", during: "ye", asked: true, full: true},
		{name: "the end of input", during: "\x04", asked: true},
		{name: "a command typed before", before: "uptime\n", left: "uptime\n"},
		{name: "two typed before", before: "uptime\nls\n", during: "", left: "uptime\nls\n"},
	}
	const wait = time.Second
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			tt := newTerminal(t)
			mode := tt.mode()
			tt.types(tc.before)
			typed := make(chan struct{})
			go func() {
				defer close(typed)
				time.Sleep(100 * time.Millisecond)
				if !tc.asked {
					return
				}
				tt.keys.WriteString(tc.during)
			}()
			var shown bytes.Buffer
			start := time.Now()
			answer, asked := lineAsker(tt.fd, &shown)("Link it now? ", wait)
			took := time.Since(start)
			<-typed
			time.Sleep(50 * time.Millisecond)
			if answer != tc.answer || asked != tc.asked {
				t.Errorf("answer %q, asked %v, want %q, %v", answer, asked, tc.answer, tc.asked)
			}
			if tc.full && took < wait-10*time.Millisecond || took > wait+2*time.Second {
				t.Errorf("took %s of %s", took, wait)
			}
			if asked != strings.Contains(shown.String(), "Link it now? ") {
				t.Errorf("shown %q", shown.String())
			}
			// What ssh prints next starts on a line of its own.
			if asked && !strings.HasSuffix(answer, "\n") && !strings.HasSuffix(shown.String(), "\n") {
				t.Errorf("shown %q", shown.String())
			}
			if now := tt.mode(); now != mode {
				t.Errorf("the terminal's mode changed from %s to %s", mode, now)
			}
			if left := tt.asSSH(); left != tc.left {
				t.Errorf("ssh gets %q, want %q", left, tc.left)
			}
		})
	}
}

func TestTheQuestionIsNotAskedWhereNoLineCanBeWaitedFor(t *testing.T) {
	var shown bytes.Buffer
	if answer, asked := lineAsker(99999, &shown)("Link it now? ", time.Minute); asked || answer != "" || shown.Len() != 0 {
		t.Errorf("answer %q, asked %v, shown %q", answer, asked, shown.String())
	}
}

// The whole command on a real terminal: the question is answered, and what was
// typed after it is there for ssh.
func TestSSHAsksOnARealTerminal(t *testing.T) {
	p, address := offering(t, "")
	h, _ := sshHarness(t, p.Server)
	q := &question{}
	q.at(h)
	tt := newTerminal(t)
	h.app.askLine = lineAsker(tt.fd, h.stderr)
	forSSH := ""
	h.app.sshRunner = func([]string) error {
		forSSH = tt.asSSH()
		return nil
	}
	go func() {
		time.Sleep(200 * time.Millisecond)
		tt.keys.WriteString("y\nuptime\n")
	}()
	if code := h.run("servers", "ssh", "41"); code != 0 {
		t.Fatalf("exit %d: %s", code, h.stderr)
	}
	if strings.Join(q.opened, ",") != address || forSSH != "uptime\n" {
		t.Errorf("opened %q, ssh gets %q", q.opened, forSSH)
	}
}
