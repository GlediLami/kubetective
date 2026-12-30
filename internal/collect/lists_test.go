package collect

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/runtime/schema"
)

func TestListAsksOnce(t *testing.T) {
	var n atomic.Int32
	read := func() (int, error) { return int(n.Add(1)), nil }
	ctx := ShareLists(context.Background())
	var wg sync.WaitGroup
	for range 20 {
		wg.Go(func() {
			if v, err := List(ctx, "events/prod", read); v != 1 || err != nil {
				t.Errorf("%d, %v", v, err)
			}
		})
	}
	wg.Wait()
	if v, _ := List(ctx, "events/shop", read); v != 2 {
		t.Errorf("another namespace: %d", v)
	}
	if v, _ := List(ShareLists(context.Background()), "events/prod", read); v != 3 {
		t.Errorf("another scan: %d", v)
	}
	if v, _ := List(context.Background(), "events/prod", read); v != 4 {
		t.Errorf("without a scan: %d", v)
	}
}

// A timeout stays too. Twenty investigations that each wait for the next one take
// longer than a scan may.
func TestListKeepsEveryError(t *testing.T) {
	ctx, n := ShareLists(context.Background()), 0
	refused := apierrors.NewForbidden(schema.GroupResource{Resource: "events"}, "", errors.New("no"))
	for range 2 {
		if _, err := List(ctx, "a", func() (int, error) { n++; return 0, refused }); !apierrors.IsForbidden(err) {
			t.Error(err)
		}
		if _, err := List(ctx, "b", func() (int, error) { n++; return 0, errors.New("timeout") }); err == nil {
			t.Error("no error")
		}
	}
	if n != 2 {
		t.Errorf("%d reads", n)
	}
}

func TestWaitingForAListEndsWithTheContext(t *testing.T) {
	shared := ShareLists(context.Background())
	started, release := make(chan struct{}), make(chan struct{})
	go func() {
		_, _ = List(shared, "a", func() (int, error) { close(started); <-release; return 1, nil })
	}()
	<-started
	ctx, cancel := context.WithCancel(shared)
	cancel()
	if _, err := List(ctx, "a", func() (int, error) { return 2, nil }); !errors.Is(err, context.Canceled) {
		t.Error(err)
	}
	close(release)
	if v, err := List(shared, "a", func() (int, error) { return 2, nil }); v != 1 || err != nil {
		t.Errorf("%d, %v", v, err)
	}
}

// Whoever has less time than the others must not answer for them.
func TestListOfACallerThatGaveUpIsAskedAgain(t *testing.T) {
	shared := ShareLists(context.Background())
	ctx, cancel := context.WithCancel(shared)
	if _, err := List(ctx, "a", func() (int, error) { cancel(); return 0, ctx.Err() }); err == nil {
		t.Error("no error")
	}
	if v, err := List(shared, "a", func() (int, error) { return 2, nil }); v != 2 || err != nil {
		t.Errorf("%d, %v", v, err)
	}
}
