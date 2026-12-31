package alert

import "context"

type stoppingKey struct{}

// WithStopping gives a context a channel that is closed when the server begins to stop.
// The work goes on then, but nothing may wait for something that is only nice to have.
func WithStopping(ctx context.Context, stopping <-chan struct{}) context.Context {
	return context.WithValue(ctx, stoppingKey{}, stopping)
}

// Stopping is that channel. It is nil, and so never closed, without a server.
func Stopping(ctx context.Context) <-chan struct{} {
	c, _ := ctx.Value(stoppingKey{}).(<-chan struct{})
	return c
}
