package collect

import (
	"context"
	"sync"
)

type listsKey struct{}

// lists are the answers that the parts of one scan share.
type lists struct {
	mu sync.Mutex
	m  map[string]*answer
}

type answer struct {
	ready chan struct{} // closed when the rest is set
	again bool          // whoever asked gave up, so this is no answer
	v     any
	err   error
}

// ShareLists returns a context in which List asks the API server only once for the
// same list. A scan uses it for all of its investigations. It must not live longer
// than that, because the answers get old. Nobody may change what List returns.
func ShareLists(ctx context.Context) context.Context {
	return context.WithValue(ctx, listsKey{}, &lists{m: map[string]*answer{}})
}

// ShareReads does the same for one investigation, and keeps what a scan shares already.
func ShareReads(ctx context.Context) context.Context {
	if ctx.Value(listsKey{}) != nil {
		return ctx
	}
	return ShareLists(ctx)
}

// List calls read, or returns the answer of an earlier call with the same key.
// Whoever asks while the first call runs waits for it, until ctx ends.
//
// An error is an answer too. If each of twenty investigations asked again for a list
// that times out, one after the other, the scan would never end.
func List[T any](ctx context.Context, key string, read func() (T, error)) (T, error) {
	l, _ := ctx.Value(listsKey{}).(*lists)
	if l == nil {
		return read()
	}
	for {
		l.mu.Lock()
		a := l.m[key]
		if a == nil {
			a = &answer{ready: make(chan struct{})}
			l.m[key] = a
			l.mu.Unlock()
			v, err := read()
			l.finish(key, a, v, err, err != nil && ctx.Err() != nil)
			return v, err
		}
		l.mu.Unlock()
		select {
		case <-ctx.Done():
			var none T
			return none, ctx.Err()
		case <-a.ready:
		}
		if !a.again {
			v, _ := a.v.(T)
			return v, a.err
		}
	}
}

func (l *lists) finish(key string, a *answer, v any, err error, gaveUp bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	a.v, a.err, a.again = v, err, gaveUp
	if gaveUp {
		delete(l.m, key)
	}
	close(a.ready)
}
