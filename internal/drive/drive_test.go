package drive

import (
	"context"
	"testing"
)

func TestUnescapeUdevName(t *testing.T) {
	if got := unescapeUdevName(`THE\x20MATRIX\x201999`); got != "THE MATRIX 1999" {
		t.Fatalf("got %q", got)
	}
}

func TestProbeMissingDevice(t *testing.T) {
	st := Probe(context.Background(), "/dev/nonexistent_discgoat_sr99")
	if st.Connected || st.State != StateDisconnected {
		t.Fatalf("expected disconnected, got %+v", st)
	}
}
