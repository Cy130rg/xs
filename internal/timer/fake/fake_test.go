package fake

import (
	"context"
	"errors"
	"testing"
)

func TestFakeTimer(t *testing.T) {
	tm := New()
	if tm.Installed() {
		t.Fatal("Installed() on new fake = true, want false")
	}

	canceled, cancel := context.WithCancel(context.Background())
	cancel()
	if err := tm.Install(canceled); !errors.Is(err, context.Canceled) {
		t.Fatalf("Install(canceled) error = %v, want context.Canceled", err)
	}
	if tm.Installed() {
		t.Fatal("Installed() after canceled Install = true, want false")
	}

	if err := tm.Install(context.Background()); err != nil {
		t.Fatalf("Install(): %v", err)
	}
	if !tm.Installed() {
		t.Fatal("Installed() after Install = false, want true")
	}
}
