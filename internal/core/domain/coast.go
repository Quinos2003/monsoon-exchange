package domain

// Coast returns the Monsoon coast from the README: Kaveri Reach, Saltmere,
// Ambergate, Tamraghat and Indrasar, joined by roads and sea lanes on a
// 200 x 120 km map split into 40 km zones (5 x 3).
func Coast() World {
	kaveri := Point{30_000, 90_000}
	saltmere := Point{90_000, 105_000}
	ambergate := Point{150_000, 80_000}
	tamraghat := Point{170_000, 30_000}
	indrasar := Point{60_000, 25_000}
	return World{
		Width: 200_000, Height: 120_000, ZoneSize: 40_000,
		Ports: []PortSite{
			{"kaveri", kaveri}, {"saltmere", saltmere}, {"ambergate", ambergate},
			{"tamraghat", tamraghat}, {"indrasar", indrasar},
		},
		Routes: []Route{
			{From: "kaveri", To: "saltmere", Path: Path{kaveri, {60_000, 100_000}, saltmere}},
			{From: "saltmere", To: "ambergate", Path: Path{saltmere, {120_000, 110_000}, ambergate}, Sea: true},
			{From: "ambergate", To: "tamraghat", Path: Path{ambergate, {165_000, 55_000}, tamraghat}},
			{From: "tamraghat", To: "indrasar", Path: Path{tamraghat, {120_000, 10_000}, indrasar}, Sea: true},
			{From: "indrasar", To: "kaveri", Path: Path{indrasar, {40_000, 55_000}, kaveri}},
			{From: "kaveri", To: "ambergate", Path: Path{kaveri, {80_000, 65_000}, {120_000, 70_000}, ambergate}, Sea: true},
		},
	}
}
