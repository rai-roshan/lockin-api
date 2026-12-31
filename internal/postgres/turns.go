package postgres

import (
	"context"
	"sync"
)

// turns lets one write per user run at a time in this process. Writes also lock the user's row, but
// a request waiting for that lock holds a database connection, so one user's parallel uploads could
// take every connection. Waiting here holds none. The row lock still decides between instances.
type turns struct {
	mu    sync.Mutex
	users map[string]*turn
}

type turn struct {
	taken chan struct{} // holds one value while a write runs
	count int           // writes running or waiting
}

// take waits for the user's turn. Call done when the write has finished.
func (t *turns) take(ctx context.Context, userID string) (done func(), err error) {
	t.mu.Lock()
	if t.users == nil {
		t.users = map[string]*turn{}
	}
	u := t.users[userID]
	if u == nil {
		u = &turn{taken: make(chan struct{}, 1)}
		t.users[userID] = u
	}
	u.count++
	t.mu.Unlock()

	leave := func() {
		t.mu.Lock()
		defer t.mu.Unlock()
		if u.count--; u.count == 0 {
			delete(t.users, userID)
		}
	}
	select {
	case u.taken <- struct{}{}:
		return func() { <-u.taken; leave() }, nil
	case <-ctx.Done():
		leave()
		return nil, ctx.Err()
	}
}
