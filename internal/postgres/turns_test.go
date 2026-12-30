package postgres

import (
	"context"
	"errors"
	"testing"
	"time"
)

func TestTurns(t *testing.T) {
	var turns turns
	ctx := context.Background()
	done, err := turns.take(ctx, "a")
	if err != nil {
		t.Fatal(err)
	}
	// Another user doesn't wait; the same user does, and gives up with its request.
	other, err := turns.take(ctx, "b")
	if err != nil {
		t.Fatal(err)
	}
	other()
	short, cancel := context.WithTimeout(ctx, 20*time.Millisecond)
	defer cancel()
	if _, err := turns.take(short, "a"); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("second write of one user: %v", err)
	}
	next := make(chan func())
	go func() {
		done, _ := turns.take(ctx, "a")
		next <- done
	}()
	done()
	(<-next)()
	if len(turns.users) != 0 {
		t.Fatalf("%d users left behind", len(turns.users))
	}
}
