package domain

import (
	"errors"
	"testing"
)

func TestBandStep(t *testing.T) {
	b := Band{ID: "b1", Owner: "ravi", Pos: Point{0, 0}, Target: Point{300, 400}}
	if err := b.Validate(); err != nil {
		t.Fatal(err)
	}
	steps := 0
	for b.Pos != b.Target {
		next := b.Step()
		if d := b.Pos.Dist(next.Pos); d > BandSpeed || d == 0 {
			t.Fatalf("step %d moved %d", steps, d)
		}
		if next.Pos.Dist(b.Target) >= b.Pos.Dist(b.Target) {
			t.Fatalf("step %d did not close in: %v -> %v", steps, b.Pos, next.Pos)
		}
		b = next
		steps++
	}
	// Integer steps round down, so a band may need a step or two more than
	// the exact distance suggests, never fewer.
	if fewest := (500 + BandSpeed - 1) / BandSpeed; steps < fewest || steps > fewest+2 {
		t.Fatalf("%d steps for 500 m", steps)
	}
	if b.Step() != b {
		t.Fatal("a band on its target moved")
	}
	for _, bad := range []Band{{ID: "B", Owner: "ravi"}, {ID: "c7", Owner: "ravi"}, {ID: "b", Owner: ReservedPlayer}, {ID: "b", Owner: "ravi", Pos: Point{-1, 0}}} {
		if err := bad.Validate(); !errors.Is(err, ErrInvalidBand) {
			t.Errorf("%+v: %v", bad, err)
		}
	}
}

var testSeed = []byte("0123456789abcdef")

// TestRaidRollIsKeyed: without the server's seed the rolls cannot be
// predicted, so an attacker cannot pick a winning tick.
func TestRaidRollIsKeyed(t *testing.T) {
	other := []byte("fedcba9876543210")
	same := 0
	for tick := range int64(200) {
		if RaidRoll(testSeed, "b1", "c1", tick) == RaidRoll(other, "b1", "c1", tick) {
			same++
		}
	}
	if same > 20 { // about 2 of 200 agree by chance
		t.Fatalf("%d of 200 rolls match under a different seed", same)
	}
}

func TestRaidOdds(t *testing.T) {
	// The roll is fixed by its inputs and spread evenly enough that the
	// hit rate tracks strength/(strength+defense).
	if RaidRoll(testSeed, "b1", "c1", 10) != RaidRoll(testSeed, "b1", "c1", 10) {
		t.Fatal("roll not deterministic")
	}
	if RaidRoll(testSeed, "b1", "c1", 10) == RaidRoll(testSeed, "b1", "c1", 11) && RaidRoll(testSeed, "b1", "c1", 11) == RaidRoll(testSeed, "b1", "c1", 12) {
		t.Fatal("roll ignores the tick")
	}
	for _, escorts := range []int64{0, 1, 5} {
		def := CaravanDefense(escorts)
		hits := 0
		const n = 4000
		for tick := range int64(n) {
			r := RaidRoll(testSeed, "b1", "c1", tick)
			if r < 0 || r >= 100 {
				t.Fatalf("roll %d", r)
			}
			if RaidHits(r, BandStrength, def) {
				hits++
			}
		}
		want := n * BandStrength / (BandStrength + def)
		if hits < int(want)-n/20 || hits > int(want)+n/20 {
			t.Errorf("escorts %d: %d hits, want about %d", escorts, hits, want)
		}
	}
	if !RaidHits(0, 1, 1) || RaidHits(50, 1, 1) || !RaidHits(49, 1, 1) {
		t.Fatal("hit threshold")
	}
}

func TestLoot(t *testing.T) {
	got := Loot(map[Asset]int64{Rice: 20, Salt: 3, Iron: 1, Fish: 0})
	if got[Rice] != 5 || got[Salt] != 1 || got[Iron] != 1 || len(got) != 3 {
		t.Fatalf("loot %v", got)
	}
}

func TestLootEntry(t *testing.T) {
	e, err := LootEntry("loot:c1:5", "asha", "c1", "ravi", "b1", map[Asset]int64{Rice: 5, Salt: 1})
	if err != nil {
		t.Fatal(err)
	}
	if e.Kind != EntryLoot || e.Postings[0] != (Posting{CargoAccount("asha", "c1"), Rice, -5}) || e.Postings[1] != (Posting{CargoAccount("ravi", "b1"), Rice, 5}) {
		t.Fatalf("entry %+v", e)
	}
	// Bands and caravans have separate ids, so loot cannot land in the
	// raider's own caravan or come out of a band.
	for _, ids := range [][2]string{{"c1", "c1"}, {"c1", "c7"}, {"b2", "b1"}, {"x1", "b1"}} {
		if _, err := LootEntry("k", "asha", ids[0], "ravi", ids[1], map[Asset]int64{Rice: 1}); !errors.Is(err, ErrInvalidEntry) {
			t.Fatalf("loot from %s to %s: got %v", ids[0], ids[1], err)
		}
	}
	if _, err := LootEntry("k", "asha", "c1", "ravi", "b1", map[Asset]int64{Rice: 0}); err == nil {
		t.Fatal("zero loot accepted")
	}
	victim, band := CargoAccount("asha", "c1"), CargoAccount("ravi", "b1")
	cases := []struct {
		name string
		e    JournalEntry
		ok   bool
	}{
		{"cargo to band", entry(EntryLoot, Posting{victim, Rice, -5}, Posting{band, Rice, 5}), true},
		{"self loot", entry(EntryLoot, Posting{victim, Rice, -5}, Posting{CargoAccount("asha", "b1"), Rice, 5}), false},
		{"from port", entry(EntryLoot, Posting{PlayerAccount("kaveri", "asha"), Rice, -5}, Posting{band, Rice, 5}), false},
		{"to port", entry(EntryLoot, Posting{victim, Rice, -5}, Posting{PlayerAccount("kaveri", "ravi"), Rice, 5}), false},
		{"coin", entry(EntryLoot, Posting{victim, Coin, -5}, Posting{band, Coin, 5}), false},
		{"two victims", entry(EntryLoot, Posting{victim, Rice, -3}, Posting{CargoAccount("meera", "c2"), Rice, -2}, Posting{band, Rice, 5}), false},
		{"split loot", entry(EntryLoot, Posting{victim, Rice, -5}, Posting{band, Rice, 3}, Posting{CargoAccount("meera", "b2"), Rice, 2}), false},
		{"from mint", entry(EntryLoot, Posting{Mint, Rice, -5}, Posting{band, Rice, 5}), false},
		{"unload as loot", entry(EntryUnload, Posting{victim, Rice, -5}, Posting{band, Rice, 5}), false},
	}
	for _, c := range cases {
		err := c.e.Validate()
		if c.ok != (err == nil) || (!c.ok && !errors.Is(err, ErrInvalidEntry)) {
			t.Errorf("%s: %v", c.name, err)
		}
	}
	// Conservation: loot moves goods, never makes or destroys them.
	bal := map[BalanceKey]int64{{victim, Rice}: 20}
	next, err := e.Apply(map[BalanceKey]int64{{victim, Rice}: 20, {victim, Salt}: 1})
	if err != nil || next[BalanceKey{victim, Rice}]+next[BalanceKey{band, Rice}] != bal[BalanceKey{victim, Rice}] {
		t.Fatalf("conservation %v %v", next, err)
	}
	if _, err := e.Apply(map[BalanceKey]int64{{victim, Rice}: 4, {victim, Salt}: 1}); !errors.Is(err, ErrInsufficientFunds) {
		t.Fatalf("overdrawn loot %v", err)
	}
}

func TestTripEscorts(t *testing.T) {
	route, _ := Coast().RouteBetween("kaveri", "saltmere")
	trip := Trip{Caravan: "c1", Owner: "asha", Route: route, Speed: 7, Cargo: map[Asset]int64{Rice: 5}, Escorts: MaxEscorts}
	if err := trip.Validate(); err != nil {
		t.Fatal(err)
	}
	for _, n := range []int64{-1, MaxEscorts + 1} {
		trip.Escorts = n
		if err := trip.Validate(); !errors.Is(err, ErrInvalidTrip) {
			t.Errorf("escorts %d: %v", n, err)
		}
	}
}

func TestRaidSeeds(t *testing.T) {
	for _, bad := range [][]byte{nil, {}, []byte("short")} {
		if !errors.Is(ValidRaidSeed(bad), ErrInvalidRaidSeed) {
			t.Fatalf("seed %q accepted", bad)
		}
	}
	if ValidRaidSeed(testSeed) != nil {
		t.Fatal("16-byte seed rejected")
	}
}

// TestOnlyCaravansLoad: band cargo comes from loot, never from a load;
// a band may still unload when it docks.
func TestOnlyCaravansLoad(t *testing.T) {
	if _, err := CargoEntry("k", EntryLoad, "kaveri", "ravi", "band", map[Asset]int64{Rice: 1}); !errors.Is(err, ErrInvalidEntry) {
		t.Fatalf("loaded a band: %v", err)
	}
	if _, err := CargoEntry("k", EntryLoad, "kaveri", "ravi", "c1", map[Asset]int64{Rice: 1}); err != nil {
		t.Fatalf("caravan load: %v", err)
	}
	if _, err := CargoEntry("k", EntryUnload, "kaveri", "ravi", "band", map[Asset]int64{Rice: 1}); err != nil {
		t.Fatalf("band unload at dock: %v", err)
	}
}
