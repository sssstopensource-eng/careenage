// Package exitcode defines the single exit-code contract shared by every tool,
// replay and CI adapter in careenage.
//
// Only Pass and Fail count as proof that a check actually ran. Every other code
// means the run did not produce a usable verdict.
package exitcode

import "fmt"

// Code is the process exit status returned by every careenage command.
type Code int

const (
	// Pass: the change is good.
	Pass Code = 0
	// Fail: the change is bad. This is a real verdict.
	Fail Code = 1
	// Baseline: the from-ref side failed or could not be checked, so the
	// comparison is meaningless.
	Baseline Code = 2
	// Transient: a download failed. This is the only code CI is allowed to
	// retry automatically.
	Transient Code = 3
	// Refused: careenage declined to run because the target was wrong, the
	// Kubernetes minor was unexpected, or the input was unsafe. Nothing ran.
	Refused Code = 4
)

// Proof reports whether a code represents a run that actually produced a
// verdict. Only Pass and Fail do; everything else is "no proof".
func (c Code) Proof() bool { return c == Pass || c == Fail }

// String renders a code for logs.
func (c Code) String() string {
	switch c {
	case Pass:
		return "PASS"
	case Fail:
		return "FAIL"
	case Baseline:
		return "BASELINE"
	case Transient:
		return "TRANSIENT"
	case Refused:
		return "REFUSED"
	default:
		return fmt.Sprintf("UNKNOWN(%d)", int(c))
	}
}

// Error is an error that carries an exit code, so command handlers can return a
// single value that both explains itself and sets the process status.
type Error struct {
	Code Code
	Err  error
}

func (e *Error) Error() string {
	if e.Err == nil {
		return e.Code.String()
	}
	return fmt.Sprintf("%s: %v", e.Code, e.Err)
}

func (e *Error) Unwrap() error { return e.Err }

// Refusedf builds a Refused error with a formatted message.
func Refusedf(format string, a ...any) *Error {
	return &Error{Code: Refused, Err: fmt.Errorf(format, a...)}
}

// Invalidf reports a run that produced no verdict at all: zero samples, an empty
// input set, or a webhook that was never called.
//
// It maps to Baseline (2) because no other code in the contract fits: nothing
// passed, nothing failed, and nothing was refused. It is emphatically not a
// pass, and it is not a failure of the change either, so CI must not read it as
// a green run.
func Invalidf(format string, a ...any) *Error {
	return &Error{Code: Baseline, Err: fmt.Errorf("RUN INVALID: "+format, a...)}
}

// Transientf builds a Transient error with a formatted message. It is for a
// failure that says nothing about the code under test, such as a download that
// did not complete, and which CI may therefore retry.
func Transientf(format string, a ...any) *Error {
	return &Error{Code: Transient, Err: fmt.Errorf(format, a...)}
}

// CodeOf extracts the exit code carried by err, defaulting to Fail for a plain
// error and Pass for nil.
func CodeOf(err error) Code {
	if err == nil {
		return Pass
	}
	if e, ok := errAs(err); ok {
		return e.Code
	}
	return Fail
}

func errAs(err error) (*Error, bool) {
	for err != nil {
		if e, ok := err.(*Error); ok {
			return e, true
		}
		u, ok := err.(interface{ Unwrap() error })
		if !ok {
			return nil, false
		}
		err = u.Unwrap()
	}
	return nil, false
}
