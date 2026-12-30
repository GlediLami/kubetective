package collect

import (
	"context"
	"sync"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
)

type listsKey struct{}

// lists are the answers that the parts of one scan share.
type lists struct {
	mu sync.Mutex
	m  map[string]*answer
}

type answer struct {
	mu   sync.Mutex
	done bool
	v    any
	err  error
}

// ShareLists returns a context in which List asks the API server only once for the
// same list. A scan uses it for all of its investigations. It must not live longer
// than that, because the answers get old. Nobody may change what List returns.
func ShareLists(ctx context.Context) context.Context {
	return context.WithValue(ctx, listsKey{}, &lists{m: map[string]*answer{}})
}

// List calls read, or returns the answer of an earlier call with the same key.
// Whoever asks while the first call runs waits for it.
func List[T any](ctx context.Context, key string, read func() (T, error)) (T, error) {
	l, _ := ctx.Value(listsKey{}).(*lists)
	if l == nil {
		return read()
	}
	l.mu.Lock()
	a := l.m[key]
	if a == nil {
		a = &answer{}
		l.m[key] = a
	}
	l.mu.Unlock()
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.done {
		v, _ := a.v.(T)
		return v, a.err
	}
	v, err := read()
	// A refusal stays. A timeout can be gone the next time.
	if err == nil || apierrors.IsForbidden(err) || apierrors.IsNotFound(err) {
		a.done, a.v, a.err = true, v, err
	}
	return v, err
}
