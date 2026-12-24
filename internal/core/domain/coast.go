package domain

// Coast returns the Monsoon coast: five ports joined by roads and sea
// lanes on a 200 x 120 km map, split into 40 km zones (5 x 3).
func Coast() World {
	kaveri := Point{30_000, 90_000}
	saltmere := Point{90_000, 105_000}
	tamarind := Point{150_000, 80_000}
	lotusgate := Point{170_000, 30_000}
	cinnabar := Point{60_000, 25_000}
	return World{
		Width: 200_000, Height: 120_000, ZoneSize: 40_000,
		Ports: []PortSite{
			{"kaveri", kaveri}, {"saltmere", saltmere}, {"tamarind", tamarind},
			{"lotusgate", lotusgate}, {"cinnabar", cinnabar},
		},
		Routes: []Route{
			{From: "kaveri", To: "saltmere", Path: Path{kaveri, {60_000, 100_000}, saltmere}},
			{From: "saltmere", To: "tamarind", Path: Path{saltmere, {120_000, 110_000}, tamarind}, Sea: true},
			{From: "tamarind", To: "lotusgate", Path: Path{tamarind, {165_000, 55_000}, lotusgate}},
			{From: "lotusgate", To: "cinnabar", Path: Path{lotusgate, {120_000, 10_000}, cinnabar}, Sea: true},
			{From: "cinnabar", To: "kaveri", Path: Path{cinnabar, {40_000, 55_000}, kaveri}},
			{From: "kaveri", To: "tamarind", Path: Path{kaveri, {80_000, 65_000}, {120_000, 70_000}, tamarind}, Sea: true},
		},
	}
}
