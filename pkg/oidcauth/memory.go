package oidcauth

// memory.go is a sign-in that is never written to disk: NewInMemory.
//
// Problem: a person who sets up a machine that runs only agents signs in
// once to make an agent's seat and key (parley agent create
// --sign-in-once). The agent's key is all the machine should keep. A
// Client writes its tokens to <profile>/tokens/oidc.json, so the person's
// refresh token would stay on a machine that they do not use themselves.
//
// Decision: the same Client, with the same flows, checks, refresh and
// revocation, but its store is a value in this process. No profile
// directory, no tokens/ directory, no lock file. Logout revokes the
// refresh token at the provider, when it has a revocation endpoint, and
// drops the tokens. When the process ends without a Logout, the tokens end
// with it; the provider's own expiry ends the refresh token.
//
// A Go string cannot be wiped, so "drops" means no reference is kept: the
// bytes stay in freed memory until the runtime reuses it. That is the same
// as every other secret this process handles (the invitation, the acting
// token).

import (
	"context"
	"fmt"
	"sync"
)

// memoryHold is one sign-in in memory, and the lock that a refresh takes.
type memoryHold struct {
	mu   sync.Mutex
	t    *tokens
	turn chan struct{} // the refresh lock: one holder at a time
}

func newMemoryHold() *memoryHold { return &memoryHold{turn: make(chan struct{}, 1)} }

func (m *memoryHold) load() (tokens, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.t == nil {
		return tokens{}, errNoTokens
	}

	return *m.t, nil
}

func (m *memoryHold) save(t tokens) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	t.Version = storeVersion
	m.t = &t
	return nil
}

func (m *memoryHold) clear() {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.t = nil
}

// lock is the refresh lock in memory: it orders refreshes in this process,
// which is the only one that has the sign-in.
func (m *memoryHold) lock(ctx context.Context) (memoryTurn, error) {
	select {
	case m.turn <- struct{}{}:
		return memoryTurn{m}, nil
	case <-ctx.Done():
		return memoryTurn{}, fmt.Errorf("oidcauth: waiting for the refresh lock: %w", ctx.Err())
	}
}

// memoryTurn releases the lock once.
type memoryTurn struct{ m *memoryHold }

func (t memoryTurn) Close() error {
	if t.m != nil {
		<-t.m.turn
	}

	return nil
}

// NewInMemory is New for a sign-in that is never kept: it writes nothing
// to disk, and ends with Logout or with the process. Login, IDToken,
// Status and Logout work as for a profile's Client. The Client is an
// IDTokenSource for the statefs client, in this process only: no other
// process can ask it for a token.
func NewInMemory(cfg Config, opts ...Option) (*Client, error) {
	c, err := New(cfg, "in memory", opts...)
	if err != nil {
		return nil, err
	}

	c.store = store{mem: newMemoryHold()}
	return c, nil
}

// InMemory says that the sign-in is never written to disk (NewInMemory).
func (c *Client) InMemory() bool { return c.store.mem != nil }
