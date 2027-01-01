package domain

import (
	"errors"
	"testing"
)

func TestGuildAccounts(t *testing.T) {
	g := GuildAccount("tidecallers")
	if g.Kind() != KindGuild || g.Owner() != "" || g.Port() != "" || g.MayGoNegative() || g.Validate() != nil {
		t.Fatalf("guild account %s parsed wrong", g)
	}
	if TaxSink("kaveri") != "system:tax-kaveri" || !TaxSink("kaveri").MayGoNegative() {
		t.Fatal("tax sink")
	}
	for _, bad := range []AccountID{"guild:", "guild:a:b", "guild:Tide"} {
		if bad.Validate() == nil {
			t.Errorf("%s accepted", bad)
		}
	}
}

func TestTaxOn(t *testing.T) {
	cases := []struct{ coin, bps, want int64 }{{10_000, 500, 500}, {999, 500, 49}, {1, 500, 0}, {12_345, 0, 0}, {-5, 100, 0},
		{1<<60 + 9_999, MaxTaxBps, (1<<60)/10_000*MaxTaxBps + ((1<<60)%10_000+9_999)*MaxTaxBps/10_000}}
	for _, c := range cases {
		if got := TaxOn(c.coin, c.bps); got != c.want {
			t.Errorf("TaxOn(%d, %d) = %d, want %d", c.coin, c.bps, got, c.want)
		}
	}
	for coin := int64(1); coin < 5000; coin++ {
		if TaxOn(coin, MaxTaxBps) >= coin {
			t.Fatalf("tax %d on %d leaves the seller nothing", TaxOn(coin, MaxTaxBps), coin)
		}
	}
}

func TestTaxedTradeConserves(t *testing.T) {
	f := Fill{Port: "kaveri", Buyer: "asha", Seller: "ravi", Good: Rice, Qty: 2, Coin: 2000, Tax: TaxOn(2000, 300)}
	e, err := f.Entry("fill:kaveri:RICE:1")
	if err != nil {
		t.Fatal(err)
	}
	next, err := e.Apply(map[BalanceKey]int64{{asha, Coin}: 2000, {ravi, Rice}: 2})
	if err != nil {
		t.Fatal(err)
	}
	if next[BalanceKey{ravi, Coin}] != 1940 || next[BalanceKey{TaxSink("kaveri"), Coin}] != 60 || next[BalanceKey{asha, Coin}] != 0 {
		t.Fatalf("balances %v", next)
	}
	if _, err := (Fill{Port: "kaveri", Buyer: "asha", Seller: "ravi", Good: Rice, Qty: 1, Coin: 10, Tax: 10}).Entry("k"); err == nil {
		t.Fatal("tax of the whole fill accepted")
	}
	tax := TaxSink("kaveri")
	cases := []struct {
		name string
		e    JournalEntry
		ok   bool
	}{
		{"taxed", entry(EntryTrade, Posting{asha, Coin, -100}, Posting{ravi, Coin, 95}, Posting{tax, Coin, 5}, Posting{ravi, Rice, -1}, Posting{asha, Rice, 1}), true},
		{"tax to other port", entry(EntryTrade, Posting{asha, Coin, -100}, Posting{ravi, Coin, 95}, Posting{TaxSink("saltmere"), Coin, 5}, Posting{ravi, Rice, -1}, Posting{asha, Rice, 1}), false},
		{"tax in rice", entry(EntryTrade, Posting{asha, Coin, -100}, Posting{ravi, Coin, 100}, Posting{ravi, Rice, -2}, Posting{asha, Rice, 1}, Posting{tax, Rice, 1}), false},
		{"tax to mint", entry(EntryTrade, Posting{asha, Coin, -100}, Posting{ravi, Coin, 95}, Posting{Mint, Coin, 5}, Posting{ravi, Rice, -1}, Posting{asha, Rice, 1}), false},
		{"refund from tax", entry(EntryTrade, Posting{asha, Coin, -100}, Posting{ravi, Coin, 105}, Posting{tax, Coin, -5}, Posting{ravi, Rice, -1}, Posting{asha, Rice, 1}), false},
		{"two taxes", entry(EntryTrade, Posting{asha, Coin, -100}, Posting{ravi, Coin, 90}, Posting{tax, Coin, 5}, Posting{SystemAccount("tax-x"), Coin, 5}, Posting{ravi, Rice, -1}, Posting{asha, Rice, 1}), false},
		{"tax only", entry(EntryTrade, Posting{asha, Coin, -5}, Posting{tax, Coin, 5}), false},
		{"stake", entry(EntryFee, Posting{asha, Coin, -500}, Posting{StakeSink, Coin, 500}), true},
		{"stake in rice", entry(EntryFee, Posting{asha, Rice, -5}, Posting{StakeSink, Rice, 5}), false},
		{"fee from hold", entry(EntryFee, Posting{ashaHold, Coin, -5}, Posting{StakeSink, Coin, 5}), false},
		{"fee two payers", entry(EntryFee, Posting{asha, Coin, -5}, Posting{ravi, Coin, -5}, Posting{StakeSink, Coin, 10}), false},
		{"fee to player", entry(EntryFee, Posting{asha, Coin, -5}, Posting{ravi, Coin, 5}), false},
		{"payout", entry(EntryPayout, Posting{tax, Coin, -60}, Posting{GuildAccount("tide"), Coin, 60}), true},
		{"payout to player", entry(EntryPayout, Posting{tax, Coin, -60}, Posting{asha, Coin, 60}), false},
		{"payout two guilds", entry(EntryPayout, Posting{tax, Coin, -60}, Posting{GuildAccount("a"), Coin, 30}, Posting{GuildAccount("b"), Coin, 30}), false},
		{"guild in trade", entry(EntryTrade, Posting{GuildAccount("a"), Coin, -5}, Posting{ravi, Coin, 5}, Posting{ravi, Rice, -1}, Posting{asha, Rice, 1}), false},
		{"mint to guild", entry(EntryMint, Posting{Mint, Coin, -5}, Posting{GuildAccount("a"), Coin, 5}), false},
	}
	for _, c := range cases {
		err := c.e.Validate()
		if c.ok != (err == nil) || (!c.ok && !errors.Is(err, ErrInvalidEntry)) {
			t.Errorf("%s: %v", c.name, err)
		}
	}
}

func TestControlAndStakes(t *testing.T) {
	c := Control{Port: "kaveri", Guild: "tide", Stake: MinClaimStake, TaxBps: MaxTaxBps}
	if err := c.Validate(); err != nil || c.MinChallenge() != MinClaimStake*3/2 {
		t.Fatalf("%v %d", err, c.MinChallenge())
	}
	for _, bad := range []Control{{Port: "kaveri", Guild: "system", Stake: MinClaimStake}, {Port: "kaveri", Guild: "tide", Stake: 1},
		{Port: "kaveri", Guild: "tide", Stake: MinClaimStake, TaxBps: MaxTaxBps + 1}, {Port: "Kaveri", Guild: "tide", Stake: MinClaimStake}} {
		if bad.Validate() == nil {
			t.Errorf("%+v accepted", bad)
		}
	}
	if e, err := StakeEntry("stake:kaveri:1", "kaveri", "asha", MinClaimStake); err != nil || e.Kind != EntryFee {
		t.Fatalf("%+v %v", e, err)
	}
	if e, err := PayoutEntry("payout:kaveri:3", "kaveri", "tide", 60); err != nil || e.Postings[1].Account != GuildAccount("tide") {
		t.Fatalf("%+v %v", e, err)
	}
}

func TestSeasons(t *testing.T) {
	if s, start := SeasonAt(0); s != Dry || start != 0 {
		t.Fatal("tick 0")
	}
	if s, start := SeasonAt(2*SeasonTicks + 5); s != Monsoon || start != 2*SeasonTicks {
		t.Fatal("monsoon")
	}
	if s, _ := SeasonAt(4 * SeasonTicks); s != Dry {
		t.Fatal("cycle")
	}
	if Monsoon.SeaOpen() || !Dry.SeaOpen() || Monsoon.RoadSpeedPct() != 50 || Dry.RoadSpeedPct() != 100 {
		t.Fatal("effects")
	}
	if Monsoon.PricePct(Rice) >= 100 || Monsoon.PricePct(Iron) != 100 || Monsoon.String() != "monsoon" {
		t.Fatal("prices")
	}
}

// TestPayoutAndFeeNeverTouchTheMint: the mint may go negative, so a payout
// or fee through it would print coin. Payouts spend only tax; fees land
// only in sinks of spent coin.
func TestPayoutAndFeeNeverTouchTheMint(t *testing.T) {
	bad := []struct {
		name     string
		kind     string
		from, to AccountID
	}{
		{"payout from the mint", EntryPayout, Mint, GuildAccount("traders")},
		{"payout from stakes", EntryPayout, StakeSink, GuildAccount("traders")},
		{"payout from escorts", EntryPayout, EscortSink, GuildAccount("traders")},
		{"payout from a look-alike", EntryPayout, SystemAccount("tax-"), GuildAccount("traders")},
		{"fee into the mint", EntryFee, PlayerAccount("kaveri", "asha"), Mint},
		{"fee into another sink", EntryFee, PlayerAccount("kaveri", "asha"), SystemAccount("other")},
	}
	// Validate as the ledger does before applying.
	check := func(kind string, from, to AccountID) error {
		e, err := Transfer("k", kind, from, to, Coin, 1000)
		if err != nil {
			return err
		}
		_, err = e.Apply(map[BalanceKey]int64{{Account: from, Asset: Coin}: 1000})
		return err
	}
	for _, c := range bad {
		if err := check(c.kind, c.from, c.to); !errors.Is(err, ErrInvalidEntry) {
			t.Errorf("%s: got %v", c.name, err)
		}
	}
	if err := check(EntryPayout, TaxSink("kaveri"), GuildAccount("traders")); err != nil {
		t.Fatalf("payout of tax: %v", err)
	}
	for _, sink := range []AccountID{StakeSink, EscortSink, TaxSink("kaveri")} {
		if err := check(EntryFee, PlayerAccount("kaveri", "asha"), sink); err != nil {
			t.Fatalf("fee into %s: %v", sink, err)
		}
	}
	if _, err := StakeEntry("k", "kaveri", "asha", 1000); err != nil {
		t.Fatalf("stake: %v", err)
	}
}

// TestTradeTaxIsCapped: the ledger itself refuses tax over MaxTaxBps of the
// coin paid, whatever rate the service computed.
func TestTradeTaxIsCapped(t *testing.T) {
	fill := Fill{Port: "kaveri", Buyer: "asha", Seller: "ravi", Good: Rice, Qty: 1, Coin: 10_000}
	for tax, ok := range map[int64]bool{0: true, 500: true, 501: false, 9_990: false} {
		f := fill
		f.Tax = tax
		_, err := f.Entry("k")
		if ok != (err == nil) {
			t.Errorf("tax %d of 10000: got %v", tax, err)
		}
	}
	if !IsTaxSink(TaxSink("kaveri")) || IsTaxSink(StakeSink) || IsTaxSink(Mint) || IsTaxSink(GuildAccount("tax-kaveri")) {
		t.Fatal("IsTaxSink misclassifies")
	}
}

// TestFeeChecksEveryCredit: a fee split across sinks cannot hide a credit
// to the mint behind a legitimate one.
func TestFeeChecksEveryCredit(t *testing.T) {
	asha := PlayerAccount("kaveri", "asha")
	fee := func(credits ...Posting) error {
		e := JournalEntry{IdempotencyKey: "k", Kind: EntryFee, Postings: append([]Posting{{Account: asha, Asset: Coin, Amount: -10}}, credits...)}
		_, err := e.Apply(map[BalanceKey]int64{{Account: asha, Asset: Coin}: 100})
		return err
	}
	for name, credits := range map[string][]Posting{
		"stake then mint": {{Account: StakeSink, Asset: Coin, Amount: 5}, {Account: Mint, Asset: Coin, Amount: 5}},
		"mint then stake": {{Account: Mint, Asset: Coin, Amount: 5}, {Account: StakeSink, Asset: Coin, Amount: 5}},
	} {
		if err := fee(credits...); !errors.Is(err, ErrInvalidEntry) {
			t.Errorf("%s: got %v", name, err)
		}
	}
	if err := fee(Posting{Account: StakeSink, Asset: Coin, Amount: 5}, Posting{Account: TaxSink("kaveri"), Asset: Coin, Amount: 5}); err != nil {
		t.Fatalf("fee split between stake and tax sinks: %v", err)
	}
}
