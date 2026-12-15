// This file holds an engine that is created on first use. Falco uses it for
// the larger-memory engine that only image and audio calls need, so a
// deployment that never makes media pays nothing for it.

package pluginrt

import (
	"context"
	"errors"
	"sync"
)

// ErrClosed is returned for a call on an engine that was closed.
var ErrClosed = errors.New("pluginrt: engine closed")

// LazyEngine builds its real engine the first time a call arrives.
type LazyEngine struct {
	build  func(context.Context) (Engine, error)
	mu     sync.Mutex
	engine Engine
	closed bool
}

// NewLazyEngine returns an engine that calls build once, on the first Call.
func NewLazyEngine(build func(context.Context) (Engine, error)) *LazyEngine {
	return &LazyEngine{build: build}
}

// get returns the real engine, building it if needed. A failed build is
// retried on the next call; a closed engine stays closed.
func (l *LazyEngine) get(ctx context.Context) (Engine, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.closed {
		return nil, ErrClosed
	}
	if l.engine == nil {
		e, err := l.build(ctx)
		if err != nil {
			return nil, err
		}
		l.engine = e
	}
	return l.engine, nil
}

// Call runs a plugin call on the real engine.
func (l *LazyEngine) Call(ctx context.Context, call Call) (Response, error) {
	e, err := l.get(ctx)
	if err != nil {
		return Response{}, err
	}
	return e.Call(ctx, call)
}

// Close closes the real engine if it was ever built, and refuses later calls.
func (l *LazyEngine) Close(ctx context.Context) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.closed = true
	if l.engine == nil {
		return nil
	}
	return l.engine.Close(ctx)
}
