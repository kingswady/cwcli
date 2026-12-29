//go:build !linux && !darwin

package commands

import (
	"errors"
	"io"
	"time"
)

// lineAsker is nil here: Windows has no wait for a whole line that takes
// nothing of what is typed for ssh, so cw prints the address and does not ask.
func lineAsker(int, io.Writer) func(string, time.Duration) (string, bool) { return nil }

func openBrowser(string) error { return errors.New("cw opens no browser on this system") }
