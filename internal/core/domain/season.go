package domain

// Season is a phase of the monsoon cycle.
type Season uint8

const (
	Dry Season = iota
	PreMonsoon
	Monsoon
	Retreat
)

func (s Season) String() string {
	return [...]string{"dry", "pre-monsoon", "monsoon", "retreat"}[s%4]
}

// SeasonTicks is the length of one season: 30 minutes of play, so a full
// cycle takes two hours.
const SeasonTicks = 30 * 60 * TicksPerSecond

// SeasonAt returns the season at tick and the tick it started.
func SeasonAt(tick int64) (Season, int64) {
	if tick < 0 {
		tick = 0
	}
	n := tick / SeasonTicks
	return Season(n % 4), n * SeasonTicks
}

// SeaOpen reports whether sea lanes can be sailed in s: the monsoon closes
// them.
func (s Season) SeaOpen() bool { return s != Monsoon }

// RoadSpeedPct is road speed in percent of normal: floods slow roads in
// the monsoon and its retreat.
func (s Season) RoadSpeedPct() int64 {
	switch s {
	case Monsoon:
		return 50
	case Retreat:
		return 75
	}
	return 100
}

// seasonPrices shifts production: what the rains feed gets cheap, what
// they spoil or block gets dear, in percent of normal.
var seasonPrices = map[Season]map[Asset]int64{
	Dry:        {Salt: 85, Fish: 110, Rice: 115},
	PreMonsoon: {Timber: 90, Jute: 110},
	Monsoon:    {Rice: 80, Jute: 85, Salt: 130, Pepper: 120, Cloth: 110},
	Retreat:    {Fish: 85, Indigo: 90, Iron: 110},
}

// PricePct is good's price in season s in percent of normal.
func (s Season) PricePct(good Asset) int64 {
	if p, ok := seasonPrices[s][good]; ok {
		return p
	}
	return 100
}
