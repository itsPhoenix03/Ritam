package fsutil

import (
	"errors"
	"io/fs"
	"testing"
	"time"
)

// TestRetryInUseRunsAnOrdinaryFailureOnce: only a file in use is waited
// for. Any other failure, a missing file for one, is returned at once.
func TestRetryInUseRunsAnOrdinaryFailureOnce(t *testing.T) {
	for _, fail := range []error{fs.ErrNotExist, errors.New("disk full")} {
		runs := 0
		start := time.Now()
		err := RetryInUse(func() error { runs++; return fail })
		if !errors.Is(err, fail) || runs != 1 {
			t.Errorf("%v: got %v after %d runs, want it once", fail, err, runs)
		}
		if took := time.Since(start); took > 500*time.Millisecond {
			t.Errorf("%v: returned after %s", fail, took)
		}
	}
	runs := 0
	if err := RetryInUse(func() error { runs++; return nil }); err != nil || runs != 1 {
		t.Errorf("a success is run once: %v after %d runs", err, runs)
	}
}
