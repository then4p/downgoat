package disk

import (
	"testing"
)

func TestGetUsageAndCheckSpace(t *testing.T) {
	dir := t.TempDir()
	usage, err := GetUsage(dir)
	if err != nil {
		t.Fatalf("GetUsage failed: %v", err)
	}
	if usage.TotalBytes == 0 || usage.AvailBytes == 0 {
		t.Fatalf("unexpected zero disk usage: %+v", usage)
	}

	// Small requirement should succeed.
	if _, err := CheckSpace(dir, 1024, 1024); err != nil {
		t.Fatalf("expected sufficient space, got %v", err)
	}

	// Impossibly large requirement should fail.
	if _, err := CheckSpace(dir, usage.AvailBytes+1024*1024, 0); err == nil {
		t.Fatalf("expected insufficient disk space error")
	}
}

func TestFormatBytes(t *testing.T) {
	cases := map[uint64]string{
		500:                "500 B",
		1024:               "1.0 KiB",
		1536 * 1024:        "1.5 MiB",
		2 * 1024 * 1024 * 1024: "2.0 GiB",
	}
	for in, want := range cases {
		if got := FormatBytes(in); got != want {
			t.Errorf("FormatBytes(%d) = %q, want %q", in, got, want)
		}
	}
}
