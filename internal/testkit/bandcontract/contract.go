// Package bandcontract is the behaviour every ports.BandStore must have.
package bandcontract

import (
	"reflect"
	"testing"

	"github.com/Quinos2003/monsoon-exchange/internal/core/domain"
	"github.com/Quinos2003/monsoon-exchange/internal/core/ports"
)

// Run executes the scenarios. newStore must return an empty store.
func Run(t *testing.T, newStore func(t *testing.T) ports.BandStore) {
	t.Run("SaveReplacesPerOwner", func(t *testing.T) {
		s, ctx := newStore(t), t.Context()
		if all, err := s.All(ctx); err != nil || len(all) != 0 {
			t.Fatalf("empty store %v %v", all, err)
		}
		ravi := domain.Band{ID: "band", Owner: "ravi", Pos: domain.Point{X: 1, Y: 2}, Target: domain.Point{X: 3, Y: 4}, ReadyAt: 99}
		asha := domain.Band{ID: "band", Owner: "asha", Pos: domain.Point{X: 5, Y: 6}, Target: domain.Point{X: 5, Y: 6}}
		for _, b := range []domain.Band{ravi, asha} {
			if err := s.Save(ctx, b); err != nil {
				t.Fatal(err)
			}
		}
		ravi.Pos, ravi.ReadyAt = domain.Point{X: 7, Y: 8}, 120
		if err := s.Save(ctx, ravi); err != nil {
			t.Fatal(err)
		}
		all, err := s.All(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(all, []domain.Band{asha, ravi}) {
			t.Fatalf("got %+v", all)
		}
		if reflect.ValueOf(ravi).NumField() != 5 {
			t.Fatal("domain.Band gained a field: store it and cover it here")
		}
	})
}
