package exitcode

import (
	"errors"
	"fmt"
	"testing"
)

func TestProofOnlyForPassAndFail(t *testing.T) {
	proof := map[Code]bool{Pass: true, Fail: true, Baseline: false, Transient: false, Refused: false}
	for code, want := range proof {
		if got := code.Proof(); got != want {
			t.Errorf("%v.Proof() = %v, want %v", code, got, want)
		}
	}
}

func TestCodeOf(t *testing.T) {
	if got := CodeOf(nil); got != Pass {
		t.Errorf("CodeOf(nil) = %v, want Pass", got)
	}
	if got := CodeOf(errors.New("boom")); got != Fail {
		t.Errorf("plain error = %v, want Fail", got)
	}
	if got := CodeOf(Refusedf("wrong target %q", "prod")); got != Refused {
		t.Errorf("Refusedf = %v, want Refused", got)
	}
	// Wrapped refusal must still be found.
	wrapped := fmt.Errorf("outer: %w", Refusedf("nope"))
	if got := CodeOf(wrapped); got != Refused {
		t.Errorf("wrapped refusal = %v, want Refused", got)
	}
}

func TestErrorString(t *testing.T) {
	e := Refusedf("minor %d unexpected", 1)
	if want := `REFUSED: minor 1 unexpected`; e.Error() != want {
		t.Errorf("Error() = %q, want %q", e.Error(), want)
	}
	if (&Error{Code: Transient}).Error() != "TRANSIENT" {
		t.Errorf("nil-inner Error() = %q", (&Error{Code: Transient}).Error())
	}
}
