package cotgen

import (
	"math"
	"strings"
	"testing"
	"time"

	"github.com/erikfailing/tak-interop-gateway/internal/cot"
)

// full is a scenario with every optional part.
func full() Config {
	cfg := testConfig()
	cfg.Elevation, cfg.Aircraft, cfg.Vehicles, cfg.Network, cfg.Chatter, cfg.Reports = 2880, 3, 2, true, true, true
	return cfg
}

// TestReports checks the reported picture: the command post every icpEvery ticks, valid for a year; the hiking party,
// neutral, every partyEvery; and the sighting, pending and of unknown accuracy, at sightingFirst and sightingSecond,
// further away the second time.
func TestReports(t *testing.T) {
	cfg := full()
	run := ticks(t, cfg, sightingSecond+1)
	var sightings []cot.Event
	for i, tick := range run {
		now := cfg.Start.Add(time.Duration(i) * cfg.Interval)
		icp, party, sighting := find(tick, "cotgen-icp-1"), find(tick, "cotgen-party-1"), find(tick, "cotgen-sighting-1")
		if (len(icp) == 1) != (i%icpEvery == 0) || (len(party) == 1) != (i%partyEvery == 0) ||
			(len(sighting) == 1) != (i == sightingFirst || i == sightingSecond) {
			t.Errorf("tick %d: %d command post, %d party and %d sighting reports", i, len(icp), len(party), len(sighting))
		}
		if len(icp) == 1 && !time.Time(icp[0].Stale).Equal(now.Add(icpStale)) {
			t.Errorf("tick %d: the command post is stale at %v, want a year out", i, time.Time(icp[0].Stale))
		}
		if len(party) == 1 && (party[0].Type != "a-n-G" || party[0].Point.CE != 200) {
			t.Errorf("tick %d: the party is %s, ce %v", i, party[0].Type, party[0].Point.CE)
		}
		sightings = append(sightings, sighting...)
	}
	if len(sightings) == 2 {
		lkp := find(run[0], "cotgen-lkp-1")[0].Point
		near := haversine(float64(lkp.Lat), float64(lkp.Lon), float64(sightings[0].Point.Lat), float64(sightings[0].Point.Lon))
		far := haversine(float64(lkp.Lat), float64(lkp.Lon), float64(sightings[1].Point.Lat), float64(sightings[1].Point.Lon))
		if sightings[0].Type != "a-p-G" || sightings[0].Point.CE != cot.Unknown || far <= near {
			t.Errorf("sightings %s with ce %v at %.0f m, then %.0f m", sightings[0].Type, sightings[0].Point.CE, near, far)
		}
	}
}

// ticks runs n ticks of cfg and returns each tick's events.
func ticks(t *testing.T, cfg Config, n int) [][]cot.Event {
	t.Helper()
	s, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	out := make([][]cot.Event, n)
	for i := range out {
		out[i] = s.Next()
	}
	return out
}

// find returns the tick's events with the given uid.
func find(events []cot.Event, uid string) []cot.Event {
	var out []cot.Event
	for _, ev := range events {
		if ev.UID == uid {
			out = append(out, ev)
		}
	}
	return out
}

// TestOptionalValidate checks the limits on the optional parts.
func TestOptionalValidate(t *testing.T) {
	for name, mutate := range map[string]func(*Config){
		"elevation NaN": func(c *Config) { c.Elevation = math.NaN() }, "elevation too high": func(c *Config) { c.Elevation = 9001 },
		"negative aircraft": func(c *Config) { c.Aircraft = -1 }, "too many aircraft": func(c *Config) { c.Aircraft = 11 },
		"negative vehicles": func(c *Config) { c.Vehicles = -1 }, "too many vehicles": func(c *Config) { c.Vehicles = 11 },
	} {
		cfg := full()
		mutate(&cfg)
		if cfg.Validate() == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	if err := full().Validate(); err != nil {
		t.Errorf("the full scenario: %v", err)
	}
}

// TestAircraft checks the aircraft: a helicopter then drones, each on its circle around the last known position at its
// height above the ground, moving as fast as it reports.
func TestAircraft(t *testing.T) {
	cfg := full()
	run := ticks(t, cfg, 3)
	lkp := find(run[0], "cotgen-lkp-1")[0]
	for _, a := range []struct {
		uid, typ           string
		radius, speed, agl float64
	}{{"cotgen-helo-1", "a-f-A-M-H", 600, 35, 150}, {"cotgen-uav-1", "a-f-A-M-F-Q", 250, 12, 100}, {"cotgen-uav-2", "a-f-A-M-F-Q", 250, 12, 100}} {
		before, after := find(run[1], a.uid), find(run[2], a.uid)
		if len(before) != 1 || len(after) != 1 {
			t.Fatalf("%s: %d and %d reports in two ticks, want one each", a.uid, len(before), len(after))
		}
		b := before[0]
		if b.Type != a.typ || float64(b.Point.HAE) != cfg.Elevation+a.agl {
			t.Errorf("%s: type %s at %v m, want %s at %v m", a.uid, b.Type, b.Point.HAE, a.typ, cfg.Elevation+a.agl)
		}
		if r := haversine(float64(lkp.Point.Lat), float64(lkp.Point.Lon), float64(b.Point.Lat), float64(b.Point.Lon)); math.Abs(r-a.radius) > 2 {
			t.Errorf("%s: %.1f m from the last known position, want %v", a.uid, r, a.radius)
		}
		moved := haversine(float64(b.Point.Lat), float64(b.Point.Lon), float64(after[0].Point.Lat), float64(after[0].Point.Lon))
		if want := a.speed * cfg.Interval.Seconds(); math.Abs(moved-want) > 0.02*want || float64(b.Detail.Track.Speed) != a.speed {
			t.Errorf("%s: moved %.1f m in a tick reporting %v m/s, want about %.1f m", a.uid, moved, b.Detail.Track.Speed, want)
		}
	}
}

// TestVehicles checks that a parked vehicle reports the same position, and the ground's height, every tick.
func TestVehicles(t *testing.T) {
	run := ticks(t, full(), 3)
	first := find(run[0], "cotgen-vehicle-2")
	if len(first) != 1 || first[0].Point.HAE != 2880 || first[0].Type != "a-f-G-E-V-C" {
		t.Fatalf("the second vehicle's first report: %+v", first)
	}
	for _, tick := range run[1:] {
		if got := find(tick, "cotgen-vehicle-2"); len(got) != 1 || got[0].Point != first[0].Point {
			t.Errorf("the parked vehicle moved: %+v", got)
		}
	}
}

// TestNetwork checks what the network adds: a rebroadcast every tick, a report two ticks old every fourth tick, and the
// second member silent from dropoutStart for longer than a report stays valid.
func TestNetwork(t *testing.T) {
	cfg := full()
	length := int(cfg.Stale/cfg.Interval) + dropoutExtra
	run := ticks(t, cfg, dropoutStart+length+2)
	for i, tick := range run {
		now := cfg.Start.Add(time.Duration(i) * cfg.Interval)
		seen := map[string]bool{}
		repeats, late := 0, 0
		for _, ev := range tick {
			key := ev.UID + time.Time(ev.Time).String()
			if seen[key] {
				repeats++
			}
			seen[key] = true
			if time.Time(ev.Time).Equal(now.Add(-2 * cfg.Interval)) {
				late++
			}
		}
		if repeats != 1 {
			t.Errorf("tick %d: %d rebroadcasts, want 1", i, repeats)
		}
		if wantLate := i >= 2 && i%lateEvery == lateEvery-1; (late == 1) != wantLate || late > 1 {
			t.Errorf("tick %d: %d late relays, want %v", i, late, wantLate)
		}
		out := i >= dropoutStart && i < dropoutStart+length
		if got := len(find(tick, "cotgen-sar-2")) == 0; got != out {
			t.Errorf("tick %d: the second member out of coverage = %v, want %v", i, got, out)
		}
	}
	if gap := time.Duration(length) * cfg.Interval; gap <= cfg.Stale {
		t.Errorf("the dropout lasts %v, which doesn't outlast a report's %v", gap, cfg.Stale)
	}
}

// TestChatter checks the non-position traffic: GeoChat on every sixth tick, with ATAK's uid form, and the clue marker,
// each labeled as simulated.
func TestChatter(t *testing.T) {
	run := ticks(t, full(), 20)
	for i, tick := range run {
		var chats, clues int
		for _, ev := range tick {
			switch ev.Type {
			case "b-t-f":
				chats++
				if !strings.HasPrefix(ev.UID, "GeoChat.cotgen-sar-") || !strings.Contains(ev.Detail.Remarks.Text, Label) {
					t.Errorf("tick %d: GeoChat %q, remarks %q", i, ev.UID, ev.Detail.Remarks.Text)
				}
			case "b-m-p-s-m":
				clues++
				if !strings.Contains(ev.Detail.Remarks.Text, Label) {
					t.Errorf("tick %d: the clue marker isn't labeled", i)
				}
			}
		}
		if want := i%chatEvery == chatEvery-1; (chats == 1) != want {
			t.Errorf("tick %d: %d GeoChat messages, want one: %v", i, chats, want)
		}
		if want := i >= clueFirst && (i-clueFirst)%clueEvery == 0; (clues == 1) != want {
			t.Errorf("tick %d: %d clue markers, want one: %v", i, clues, want)
		}
	}
}

// TestEncode checks that an encoded event is the XML declaration ATAK writes, then the event, and that the gateway's
// parser reads it.
func TestEncode(t *testing.T) {
	b, err := Encode(ticks(t, full(), 1)[0][0])
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(string(b), Declaration+"<event ") {
		t.Errorf("Encode = %s", b)
	}
	if _, err := cot.Parse(b); err != nil {
		t.Errorf("the parser refuses an encoded event: %v", err)
	}
}

// TestOptionalPartsLeaveTheTeamAlone checks that turning on the optional parts doesn't change the team's own reports:
// the walkers draw the same random numbers either way.
func TestOptionalPartsLeaveTheTeamAlone(t *testing.T) {
	plain, rich := ticks(t, testConfig(), dropoutStart), ticks(t, full(), dropoutStart) // before anyone drops out
	for i := range plain {
		for _, ev := range plain[i] {
			if !strings.HasPrefix(ev.UID, "cotgen-sar-") {
				continue
			}
			got := find(rich[i], ev.UID)
			if len(got) == 0 || got[0].Point.Lat != ev.Point.Lat || got[0].Point.Lon != ev.Point.Lon || *got[0].Detail.Track != *ev.Detail.Track {
				t.Errorf("tick %d: %s's report differs with the optional parts on", i, ev.UID)
			}
		}
	}
}
