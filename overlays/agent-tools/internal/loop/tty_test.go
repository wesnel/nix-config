package loop

import (
	"bytes"
	"context"
	"errors"
	"io"
	"strings"
)

// fakeTTY stands in for /dev/tty: it reads the operator's answers and keeps
// what was shown.
type fakeTTY struct {
	io.Reader
	shown bytes.Buffer
}

func (f *fakeTTY) Write(p []byte) (int, error) { return f.shown.Write(p) }
func (f *fakeTTY) Close() error                { return nil }

// useTTY has what runs under *ctx read answers from a fake terminal, as
// the operator's is not the test's to use.
func useTTY(ctx *context.Context, answers string) *fakeTTY {
	tty := &fakeTTY{Reader: strings.NewReader(answers)}
	*ctx = alsoOutside(*ctx, func(o *outside) {
		o.openTTY = func() (io.ReadWriteCloser, error) { return tty, nil }
	})
	return tty
}

// noTTY has what runs under *ctx find no terminal.
func noTTY(ctx *context.Context) {
	*ctx = alsoOutside(*ctx, func(o *outside) {
		o.openTTY = func() (io.ReadWriteCloser, error) { return nil, errors.New("device not configured") }
	})
}

// handsToTerminal reports whether a refusal for want of a terminal says to
// hand command over as a plain line for the operator's own terminal, since
// a `!` line in the session has no terminal either.
func handsToTerminal(err error, command string) bool {
	return refusedWell(err) && strings.Contains(err.Error(), "`"+command) &&
		strings.Contains(err.Error(), "a `!` line has none") && strings.Contains(err.Error(), "joined to no other command")
}
