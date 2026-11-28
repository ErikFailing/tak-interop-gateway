// Package cotgen generates a synthetic, clearly labeled search-and-rescue scenario as Cursor-on-Target events, for
// testing the gateway locally. A search team walks its lanes abreast while a fixed marker shows the missing person's
// last known position. Optionally, aircraft orbit that position and vehicles wait at the trailhead; the network does
// what TAK networks do to a feed (rebroadcasts, late relays, a member out of coverage); the clients send the
// non-position traffic they send (GeoChat, a clue marker); and the incident's reported picture fills in (a command
// post, a hiking party, a sighting). The output depends only on the Config, so a given seed and start time always
// produce the same events.
package cotgen

import (
	"encoding/xml"
	"fmt"
	"math"
	"math/rand/v2"
	"time"

	"github.com/erikfailing/tak-interop-gateway/internal/cot"
)

// Label goes in every generated event's remarks so nobody mistakes the data for a real report.
const Label = "Simulated data from cot-gen (tak-interop-gateway). Not a real unit or person."

// Declaration is the XML declaration ATAK writes before every event it sends.
const Declaration = `<?xml version='1.0' encoding='UTF-8' standalone='yes'?>`

const (
	// metersPerDegreeLat is the approximate length of one degree of latitude.
	metersPerDegreeLat = 111_320.0
	// laneSpacing is the gap in meters between team members walking abreast.
	laneSpacing = 20.0
	// baseCourse is the direction the team first sweeps, in degrees from true north.
	baseCourse = 0.0
	// laneLength is how far, in meters, the team walks before turning back: a line search sweeps its lane and returns,
	// so however long the scenario runs, no one gets further from the origin than a lane plus one tick's walk.
	laneLength = 1000.0
	// lkpDistance is how far north of the origin, in meters, the last known position marker sits.
	lkpDistance = 300.0
	// trailheadDistance is how far south of the origin, in meters, the vehicles park and the command post stands.
	trailheadDistance = 150.0
	// The reported picture's timing, in ticks: the command post every icpEvery, the hiking party every partyEvery, and
	// the sighting at sightingFirst and again at sightingSecond.
	icpEvery       = 6
	partyEvery     = 10
	sightingFirst  = 15
	sightingSecond = 30
	// icpStale is how long the command post's marker claims to stay valid: a year, as static markers often do.
	icpStale = 365 * 24 * time.Hour
	// The network's timing, in ticks: a member drops out of coverage at dropoutStart, for dropoutExtra ticks more than
	// a report stays valid; a late relay comes every lateEvery ticks; a GeoChat message every chatEvery; and the clue
	// marker first at clueFirst, then every clueEvery.
	dropoutStart = 12
	dropoutExtra = 6
	lateEvery    = 4
	chatEvery    = 6
	clueFirst    = 7
	clueEvery    = 12
)

// LatLon is a WGS84 position in degrees.
type LatLon struct {
	Lat, Lon float64
}

// Config describes a scenario. The zero value of each optional field leaves that part out.
type Config struct {
	Units    int           // search team members, walking abreast
	Origin   LatLon        // where the westernmost team member starts
	Start    time.Time     // timestamp of the first tick
	Interval time.Duration // simulated time between ticks
	Stale    time.Duration // how long each report stays valid after its timestamp
	Seed     uint64        // drives all randomness; the same seed gives the same scenario

	// Elevation is the ground's height above the WGS84 ellipsoid around the origin, in meters. Zero means unknown: the
	// team and the vehicles then report no height, as a phone without a vertical fix does, and aircraft report theirs
	// above zero.
	Elevation float64
	// Aircraft orbit the last known position: the first is a helicopter, the rest drones.
	Aircraft int
	// Vehicles wait, parked, at the trailhead south of the origin.
	Vehicles int
	// Network adds what a TAK network does to a feed: every tick, one report rebroadcast by the mesh; every fourth, a
	// report from two ticks before, relayed late; and, with two or more team members, the second dropping out of
	// coverage for longer than a report stays valid, then coming back.
	Network bool
	// Chatter adds the non-position traffic TAK clients send: a GeoChat message every sixth tick, and a marker for a
	// clue the team found. The gateway refuses both, since neither is an atom.
	Chatter bool
	// Reports adds the incident's reported picture: the incident command post at the trailhead, marked to stay valid
	// for a year (the platform takes less than 30 days, so the gateway clamps it); a hiking party nearby, neutral, that
	// other teams radio in; and a sighting a member of the public phoned in, pending and of unknown accuracy.
	Reports bool
}

// Validate reports the first problem with the config, or nil.
func (c Config) Validate() error {
	switch {
	case c.Units < 1 || c.Units > 100:
		return fmt.Errorf("units must be between 1 and 100, got %d", c.Units)
	case math.IsNaN(c.Origin.Lat) || c.Origin.Lat < -85 || c.Origin.Lat > 85:
		// The flat-earth step in offset breaks down near the poles.
		return fmt.Errorf("origin latitude must be between -85 and 85, got %v", c.Origin.Lat)
	case math.IsNaN(c.Origin.Lon) || c.Origin.Lon < -180 || c.Origin.Lon > 180:
		return fmt.Errorf("origin longitude must be between -180 and 180, got %v", c.Origin.Lon)
	case c.Start.IsZero():
		return fmt.Errorf("start time must be set")
	case c.Interval <= 0:
		return fmt.Errorf("interval must be positive, got %v", c.Interval)
	case c.Stale <= 0:
		return fmt.Errorf("stale must be positive, got %v", c.Stale)
	case math.IsNaN(c.Elevation) || c.Elevation < -500 || c.Elevation > 9000:
		return fmt.Errorf("elevation must be between -500 and 9000 meters, got %v", c.Elevation)
	case c.Aircraft < 0 || c.Aircraft > 10:
		return fmt.Errorf("aircraft must be between 0 and 10, got %d", c.Aircraft)
	case c.Vehicles < 0 || c.Vehicles > 10:
		return fmt.Errorf("vehicles must be between 0 and 10, got %d", c.Vehicles)
	}
	return nil
}

// member is one search team member walking a straight search lane.
type member struct {
	uid, callsign string
	pos           LatLon
	course        float64 // degrees from true north
	speed         float64 // meters per second
	heading       float64 // the lane direction, baseCourse or its reverse; course wanders a few degrees around it
	walked        float64 // meters walked along the current lane
}

// aircraft is one aircraft flying a circle around the last known position.
type aircraft struct {
	uid, callsign, typ string
	radius             float64 // meters from the last known position
	speed              float64 // meters per second
	agl                float64 // height above the ground, in meters
	bearing            float64 // where it is on the circle: degrees from true north, seen from the center
}

// Scenario holds the moving state between ticks. Create one with New and call Next once per tick.
type Scenario struct {
	cfg     Config
	rng     *rand.Rand
	now     time.Time
	tick    int
	team    []member
	air     []aircraft
	lkp     LatLon
	history [][]cot.Event // the team's reports from the last two ticks, oldest first, for late relays
}

// New builds a scenario: the team lined up abreast at the origin, the last known position marker to their north, any
// aircraft spread around it, and any vehicles at the trailhead.
func New(cfg Config) (*Scenario, error) {
	if err := cfg.Validate(); err != nil {
		return nil, err
	}
	s := &Scenario{
		cfg: cfg,
		// PCG needs two seed words; derive the second from the first so one -seed flag is enough.
		rng: rand.New(rand.NewPCG(cfg.Seed, cfg.Seed^0x9e3779b97f4a7c15)),
		now: cfg.Start.UTC(),
		lkp: offset(cfg.Origin, 0, lkpDistance),
	}
	for i := range cfg.Units {
		s.team = append(s.team, member{
			uid:      fmt.Sprintf("cotgen-sar-%d", i+1),
			callsign: fmt.Sprintf("SIM-SAR-%d", i+1),
			pos:      offset(cfg.Origin, 90, float64(i)*laneSpacing), // each member one lane further east
			course:   baseCourse,
			heading:  baseCourse,
			speed:    1.2 + 0.4*s.rng.Float64(), // a walking pace, 1.2 to 1.6 m/s
		})
	}
	for i := range cfg.Aircraft {
		if i == 0 {
			s.air = append(s.air, aircraft{uid: "cotgen-helo-1", callsign: "SIM-HELO-1", typ: "a-f-A-M-H",
				radius: 600, speed: 35, agl: 150})
			continue
		}
		// Drones fly a tighter, slower circle, spread evenly around it.
		s.air = append(s.air, aircraft{uid: fmt.Sprintf("cotgen-uav-%d", i), callsign: fmt.Sprintf("SIM-UAV-%d", i),
			typ: "a-f-A-M-F-Q", radius: 250, speed: 12, agl: 100, bearing: float64(i) * 360 / float64(cfg.Aircraft)})
	}
	return s, nil
}

// Next returns the events for the current tick, then moves everything on by one interval. A tick holds a report from
// each team member in coverage, the last known position marker, each aircraft and each vehicle, then whatever the
// network and the chatter add.
func (s *Scenario) Next() []cot.Event {
	// 1: The position reports.
	var team []cot.Event
	for i, m := range s.team {
		if !s.outOfCoverage(i) {
			team = append(team, s.memberEvent(m))
		}
	}
	events := append(append([]cot.Event(nil), team...), s.lkpEvent())
	for _, a := range s.air {
		events = append(events, s.aircraftEvent(a))
	}
	for i := range s.cfg.Vehicles {
		events = append(events, s.vehicleEvent(i))
	}

	// 2: The network: the mesh rebroadcasts a report it already carried, and a relay delivers one two ticks late.
	if s.cfg.Network && len(team) > 0 {
		events = append(events, team[s.tick%len(team)])
		if s.tick%lateEvery == lateEvery-1 && len(s.history) == 2 && len(s.history[0]) > 0 {
			old := s.history[0]
			events = append(events, old[s.tick%len(old)])
		}
	}

	// 3: The chatter.
	if s.cfg.Chatter {
		if s.tick%chatEvery == chatEvery-1 && len(s.team) > 0 {
			events = append(events, s.chatEvent(s.team[(s.tick/chatEvery)%len(s.team)]))
		}
		if s.tick >= clueFirst && (s.tick-clueFirst)%clueEvery == 0 {
			events = append(events, s.clueEvent())
		}
	}

	// 4: The reported picture.
	if s.cfg.Reports {
		if s.tick%icpEvery == 0 {
			events = append(events, s.icpEvent())
		}
		if s.tick%partyEvery == 0 {
			events = append(events, s.partyEvent())
		}
		if s.tick == sightingFirst || s.tick == sightingSecond {
			events = append(events, s.sightingEvent())
		}
	}

	// 5: Remember this tick's team reports for late relays, and move on.
	s.history = append(s.history, team)
	if len(s.history) > 2 {
		s.history = s.history[1:]
	}
	s.advance()
	return events
}

// outOfCoverage reports whether team member i is out of radio coverage this tick: with Network set and two or more
// members, the second drops out at dropoutStart for longer than a report stays valid, so its last report expires.
func (s *Scenario) outOfCoverage(i int) bool {
	if !s.cfg.Network || len(s.team) < 2 || i != 1 {
		return false
	}
	length := int(s.cfg.Stale/s.cfg.Interval) + dropoutExtra
	return s.tick >= dropoutStart && s.tick < dropoutStart+length
}

// advance walks every member along its course for one interval, turns them back at the end of the lane, then picks a
// new course a few degrees either side of the lane direction, so the tracks wander like real walkers but the team
// stays abreast. Aircraft move on along their circles. Members out of coverage keep walking: only their reports stop.
func (s *Scenario) advance() {
	dt := s.cfg.Interval.Seconds()
	for i := range s.team {
		m := &s.team[i]
		step := m.speed * dt
		m.pos = offset(m.pos, m.course, step)
		if m.walked += step; m.walked >= laneLength {
			m.walked = 0
			m.heading = normalize(m.heading + 180)
		}
		m.course = normalize(m.heading + s.rng.Float64()*10 - 5)
	}
	for i := range s.air {
		a := &s.air[i]
		a.bearing = normalize(a.bearing + a.speed*dt/a.radius*180/math.Pi)
	}
	s.now = s.now.Add(s.cfg.Interval)
	s.tick++
}

// event fills in what every generated event shares: the version, the times, and the label in the remarks.
func (s *Scenario) event(uid, typ, how string, point cot.Point, detail cot.Detail) cot.Event {
	if detail.Remarks == nil {
		detail.Remarks = &cot.Remarks{Text: Label}
	}
	return cot.Event{
		Version: cot.Version, UID: uid, Type: typ, How: how,
		Time: cot.Timestamp(s.now), Start: cot.Timestamp(s.now), Stale: cot.Timestamp(s.now.Add(s.cfg.Stale)),
		Point: point, Detail: &detail,
	}
}

// ground is a point on the ground at p, with a GPS-like error, and a height when the elevation is known.
func (s *Scenario) ground(p LatLon, ce float64) cot.Point {
	pt := cot.Point{Lat: round7(p.Lat), Lon: round7(p.Lon), HAE: cot.Unknown, CE: cot.Number(ce), LE: cot.Unknown}
	if s.cfg.Elevation != 0 {
		pt.HAE, pt.LE = cot.Number(s.cfg.Elevation), 15
	}
	return pt
}

// memberEvent is a team member's position report.
func (s *Scenario) memberEvent(m member) cot.Event {
	return s.event(m.uid,
		"a-f-G-U-C", // a friendly ground unit, ATAK's default type for a user's own position
		"m-g",       // a machine-generated GPS position
		s.ground(m.pos, 10),
		cot.Detail{
			Contact: &cot.Contact{Callsign: m.callsign},
			Group:   &cot.Group{Name: "Cyan", Role: "Team Member"},
			Track:   &cot.Track{Course: cot.Number(math.Round(m.course*10) / 10), Speed: cot.Number(math.Round(m.speed*100) / 100)},
		})
}

// lkpEvent is the fixed marker for the missing person's last known position.
func (s *Scenario) lkpEvent() cot.Event {
	pt := cot.Point{Lat: round7(s.lkp.Lat), Lon: round7(s.lkp.Lon), HAE: cot.Unknown, CE: 50, LE: cot.Unknown}
	return s.event("cotgen-lkp-1",
		"a-u-G", // a ground thing whose affiliation is unknown
		"h-e",   // a human estimate
		pt, cot.Detail{Contact: &cot.Contact{Callsign: "SIM-LKP"}})
}

// aircraftEvent is an aircraft's position report, flying clockwise around the last known position.
func (s *Scenario) aircraftEvent(a aircraft) cot.Event {
	p := offset(s.lkp, a.bearing, a.radius)
	pt := cot.Point{Lat: round7(p.Lat), Lon: round7(p.Lon), HAE: cot.Number(s.cfg.Elevation + a.agl), CE: 10, LE: 15}
	return s.event(a.uid, a.typ, "m-g", pt, cot.Detail{
		Contact: &cot.Contact{Callsign: a.callsign},
		Track:   &cot.Track{Course: cot.Number(math.Round(normalize(a.bearing+90)*10) / 10), Speed: cot.Number(a.speed)},
	})
}

// vehicleEvent is a parked support vehicle's report: the same position every tick.
func (s *Scenario) vehicleEvent(i int) cot.Event {
	p := offset(offset(s.cfg.Origin, 180, trailheadDistance), 90, float64(i)*15)
	return s.event(fmt.Sprintf("cotgen-vehicle-%d", i+1),
		"a-f-G-E-V-C", // friendly ground equipment: a civilian vehicle
		"m-g", s.ground(p, 10),
		cot.Detail{Contact: &cot.Contact{Callsign: fmt.Sprintf("SIM-VEHICLE-%d", i+1)}})
}

// chatEvent is a GeoChat message to all chat rooms from a team member, with the uid ATAK gives one.
func (s *Scenario) chatEvent(from member) cot.Event {
	n := s.tick/chatEvery + 1
	return s.event(fmt.Sprintf("GeoChat.%s.All Chat Rooms.%d", from.uid, n), "b-t-f", "h-g-i-g-o", s.ground(from.pos, 10),
		cot.Detail{Remarks: &cot.Remarks{Text: fmt.Sprintf("%s: sweep %d complete, nothing found. %s", from.callsign, n, Label)}})
}

// clueEvent is the marker a team member drops where they found a clue: ATAK's spot map marker type.
func (s *Scenario) clueEvent() cot.Event {
	return s.event("cotgen-clue-1", "b-m-p-s-m", "h-g-i-g-o", s.ground(offset(s.lkp, 45, 120), 10),
		cot.Detail{
			Contact: &cot.Contact{Callsign: "SIM-CLUE-1"},
			Remarks: &cot.Remarks{Text: "A blue jacket, found by the search team. " + Label},
		})
}

// icpEvent is the incident command post's marker, placed by hand and set to stay valid for a year.
func (s *Scenario) icpEvent() cot.Event {
	ev := s.event("cotgen-icp-1", "a-f-G-U-H", "h-g-i-g-o", s.ground(offset(offset(s.cfg.Origin, 180, trailheadDistance), 270, 30), 5),
		cot.Detail{Contact: &cot.Contact{Callsign: "SIM-ICP"}})
	ev.Stale = cot.Timestamp(s.now.Add(icpStale))
	return ev
}

// partyEvent is a hiking party another team radioed in: neutral, walking slowly north-east from a spot north-east
// of the origin, its position an estimate good to a couple of hundred meters.
func (s *Scenario) partyEvent() cot.Event {
	elapsed := s.now.Sub(s.cfg.Start).Seconds()
	p := offset(offset(s.cfg.Origin, 45, 800), 45, 0.5*elapsed)
	pt := cot.Point{Lat: round7(p.Lat), Lon: round7(p.Lon), HAE: cot.Unknown, CE: 200, LE: cot.Unknown}
	return s.event("cotgen-party-1", "a-n-G", "h-e", pt, cot.Detail{Contact: &cot.Contact{Callsign: "SIM-HIKERS"}})
}

// sightingEvent is a sighting of someone matching the missing person, phoned in by a member of the public: pending
// until a team checks it, its accuracy unknown. The second call puts it further west.
func (s *Scenario) sightingEvent() cot.Event {
	distance := 500.0
	if s.tick >= sightingSecond {
		distance = 800
	}
	p := offset(s.lkp, 300, distance)
	pt := cot.Point{Lat: round7(p.Lat), Lon: round7(p.Lon), HAE: cot.Unknown, CE: cot.Unknown, LE: cot.Unknown}
	return s.event("cotgen-sighting-1", "a-p-G", "h-e", pt, cot.Detail{Contact: &cot.Contact{Callsign: "SIM-SIGHTING"}})
}

// Encode returns ev as one message the way a TAK client writes it: the XML declaration, then the event.
func Encode(ev cot.Event) ([]byte, error) {
	b, err := xml.Marshal(ev)
	if err != nil {
		return nil, err
	}
	return append([]byte(Declaration), b...), nil
}

// offset returns the position distance meters from p along course degrees from true north. It treats the earth as
// flat, which is accurate to well under a meter over the few hundred meters a search team covers.
func offset(p LatLon, course, distance float64) LatLon {
	rad := course * math.Pi / 180
	dLat := distance * math.Cos(rad) / metersPerDegreeLat
	dLon := distance * math.Sin(rad) / (metersPerDegreeLat * math.Cos(p.Lat*math.Pi/180))
	return LatLon{Lat: p.Lat + dLat, Lon: wrapLon(p.Lon + dLon)}
}

// normalize maps a course into [0, 360).
func normalize(deg float64) float64 {
	deg = math.Mod(deg, 360)
	if deg < 0 {
		deg += 360
	}
	return deg
}

// wrapLon maps a longitude into [-180, 180), for a team that walks across the antimeridian.
func wrapLon(lon float64) float64 {
	return math.Mod(lon+540, 360) - 180
}

// round7 rounds degrees to 7 decimal places (about 1 cm) so the XML isn't full of floating-point noise.
func round7(v float64) cot.Number {
	return cot.Number(math.Round(v*1e7) / 1e7)
}
