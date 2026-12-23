// Package playercontract is the behaviour every ports.PlayerStore must have.
package playercontract

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/Quinos2003/monsoon-exchange/internal/core/ports"
)

var ctx = context.Background()

func hash(b byte) []byte { return bytes.Repeat([]byte{b}, 32) }

// Run executes the suite. newStore must return an empty store each call.
func Run(t *testing.T, newStore func(t *testing.T) ports.PlayerStore) {
	t.Run("RegisterLookupDelete", func(t *testing.T) {
		s := newStore(t)
		if err := s.Register(ctx, "asha", hash(1), 10); err != nil {
			t.Fatal(err)
		}
		if err := s.Register(ctx, "asha", hash(2), 10); !errors.Is(err, ports.ErrPlayerExists) {
			t.Fatalf("want ErrPlayerExists, got %v", err)
		}
		h, ok, err := s.SecretHash(ctx, "asha")
		if err != nil || !ok || !bytes.Equal(h, hash(1)) {
			t.Fatalf("got %x %v %v", h, ok, err)
		}
		if _, ok, _ := s.SecretHash(ctx, "ravi"); ok {
			t.Fatal("unknown player found")
		}
		if err := s.Delete(ctx, "asha"); err != nil {
			t.Fatal(err)
		}
		if err := s.Register(ctx, "asha", hash(3), 10); err != nil {
			t.Fatalf("re-register after delete: %v", err)
		}
	})
	t.Run("CapHoldsUnderConcurrency", func(t *testing.T) {
		s := newStore(t)
		var ok, limited atomic.Int32
		var wg sync.WaitGroup
		for i := 0; i < 20; i++ {
			wg.Go(func() {
				err := s.Register(ctx, fmt.Sprintf("p%d", i), hash(byte(i)), 5)
				switch {
				case err == nil:
					ok.Add(1)
				case errors.Is(err, ports.ErrPlayerLimit):
					limited.Add(1)
				default:
					t.Errorf("p%d: %v", i, err)
				}
			})
		}
		wg.Wait()
		if ok.Load() != 5 || limited.Load() != 15 {
			t.Fatalf("%d registered, %d limited", ok.Load(), limited.Load())
		}
	})
}
