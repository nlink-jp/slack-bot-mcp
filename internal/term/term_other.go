//go:build !darwin && !linux

package term

import "errors"

type state struct{}

var errNoTerminal = errors.New("not supported on this system")

// Where echo cannot be turned off, the terminal is treated as not one: the
// token is read as a plain line, so give it through a pipe.
func getState(int) (*state, error)    { return nil, errNoTerminal }
func setEcho(int, *state, bool) error { return errNoTerminal }
func restore(int, *state)             {}
