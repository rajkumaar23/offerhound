package engine

import (
	"context"
	"errors"
	"os"
	"testing"
	"time"
)

func TestStdinGateAnswers(t *testing.T) {
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	defer w.Close()
	if _, err := w.Write([]byte("done\n")); err != nil {
		t.Fatal(err)
	}
	got, err := (StdinGate{in: r}).Ask(context.Background(), "t", "prompt", time.Second)
	if err != nil || got != "done" {
		t.Fatalf("Ask = %q, %v; want done, nil", got, err)
	}
}

// Ctrl-C cancels the run ctx; a prompt parked on Scanln must return
// context.Canceled instead of blocking until the user types something.
func TestStdinGateHonorsCanceledCtx(t *testing.T) {
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	defer w.Close() // nobody writes: Scanln would block forever
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	done := make(chan error, 1)
	go func() {
		got, err := (StdinGate{in: r}).Ask(ctx, "t", "prompt", time.Second)
		if got != "" {
			done <- errors.New("returned answer on canceled ctx")
			return
		}
		done <- err
	}()
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("Ask err = %v, want context.Canceled", err)
		}
	case <-time.After(time.Second):
		t.Fatal("Ask did not return on canceled ctx")
	}
}
