package demo

import (
	"context"
	"errors"
	"testing"
	"time"
)

func TestGate_CloseWaitsForWhoIsInside(t *testing.T) {
	g := NewGate()
	at := g.Generation()
	first, ok := g.Enter(at)
	second, ok2 := g.Enter(at)
	if !ok || !ok2 {
		t.Fatal("an open gate refused")
	}
	closed := make(chan error, 1)
	go func() { closed <- g.Close(context.Background()) }()
	for g.Generation() == at {
		time.Sleep(time.Millisecond)
	}
	if _, ok := g.Enter(g.Generation()); ok {
		t.Error("entered a closing gate")
	}
	first()
	select {
	case err := <-closed:
		t.Fatalf("closed with one inside: %v", err)
	case <-time.After(20 * time.Millisecond):
	}
	second()
	if err := <-closed; err != nil {
		t.Fatal(err)
	}
}

func TestGate_CloseGivesUpButStaysClosed(t *testing.T) {
	g := NewGate()
	leave, _ := g.Enter(g.Generation())
	defer leave()
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := g.Close(ctx); !errors.Is(err, context.Canceled) {
		t.Fatalf("Close: %v", err)
	}
	if _, ok := g.Enter(g.Generation()); ok {
		t.Error("entered after a close that gave up")
	}
}

func TestGate_EnteredBeforeACloseIsRefusedAfterIt(t *testing.T) {
	g := NewGate()
	arrived := g.Generation()
	if err := g.Close(context.Background()); err != nil {
		t.Fatal(err)
	}
	g.Open()
	if _, ok := g.Enter(arrived); ok {
		t.Error("a request from before the reset entered")
	}
	leave, ok := g.Enter(g.Generation())
	if !ok {
		t.Fatal("a later request was refused")
	}
	leave()
}

// A request that arrives while the gate is closed read the old data.
func TestGate_EnteredAfterReopenIsRefused(t *testing.T) {
	g := NewGate()
	if err := g.Close(context.Background()); err != nil {
		t.Fatal(err)
	}
	arrived := g.Generation()
	g.Open()
	if _, ok := g.Enter(arrived); ok {
		t.Error("a request from during the reset entered")
	}
}
