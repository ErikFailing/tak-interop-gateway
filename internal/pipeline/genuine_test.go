package pipeline_test

import (
	"bytes"
	"context"
	"errors"
	"io"
	"strings"
	"testing"
	"time"

	"github.com/erikfailing/tak-interop-gateway/entity"
	"github.com/erikfailing/tak-interop-gateway/internal/cot"
	"github.com/erikfailing/tak-interop-gateway/internal/cotgen"
	"github.com/erikfailing/tak-interop-gateway/internal/mapping"
	"github.com/erikfailing/tak-interop-gateway/internal/pipeline"
	"github.com/erikfailing/tak-interop-gateway/internal/publish"
	"github.com/erikfailing/tak-interop-gateway/internal/state"
	"github.com/erikfailing/tak-interop-gateway/internal/transport"
)

// genuine is the whole cot-gen scenario: the team, a helicopter and two drones with altitude, a parked vehicle, the
// network's rebroadcasts and late relays and a member out of coverage, the clients' GeoChat and clue marker, and the
// reported picture: a command post marked valid for a year, a neutral hiking party and a pending sighting.
var genuine = cotgen.Config{
	Units: 4, Origin: cotgen.LatLon{Lat: 40.3428, Lon: -105.6836}, Start: start, Interval: 5 * time.Second,
	Stale: 2 * time.Minute, Seed: 1, Elevation: 2880, Aircraft: 3, Vehicles: 1, Network: true, Chatter: true, Reports: true,
}

// expected is what a genuine message should come to, worked out from its place in the stream alone.
type expected int

const (
	moving     expected = iota // a track that moved: published
	stationary                 // the marker or a parked vehicle: published, or held back as unchanged until a refresh
	repeat                     // the same uid and time as a report already sent: dropped as repeated
	late                       // older than the uid's newest report: dropped as out of order
	notAtom                    // GeoChat or a map marker: refused by the mapper
)

// TestGenuineTraffic streams five minutes of the whole scenario, written the way a TAK client writes it (an XML
// declaration before each event), through the framer and the pipeline. Every message must come to what its place in
// the stream calls for, every entity published must pass preflight with no finding, and the member that drops out of
// coverage for longer than its reports stay valid must be published again when it comes back.
func TestGenuineTraffic(t *testing.T) {
	// 1: Generate the stream, working out each message's expected outcome as it's written.
	s, err := cotgen.New(genuine)
	if err != nil {
		t.Fatal(err)
	}
	var stream bytes.Buffer
	var want []expected
	var times []time.Time
	newest := map[string]time.Time{}
	for range 60 {
		for _, ev := range s.Next() {
			b, err := cotgen.Encode(ev)
			if err != nil {
				t.Fatal(err)
			}
			stream.Write(append(b, '\n'))
			at := time.Time(ev.Time)
			prev, seen := newest[ev.UID]
			switch {
			case strings.HasPrefix(ev.Type, "b-"):
				want = append(want, notAtom)
			case seen && at.Equal(prev):
				want = append(want, repeat)
			case seen && at.Before(prev):
				want = append(want, late)
			case ev.UID == "cotgen-lkp-1" || ev.UID == "cotgen-icp-1" || strings.HasPrefix(ev.UID, "cotgen-vehicle-"):
				want = append(want, stationary)
			default:
				want = append(want, moving)
			}
			if at.After(prev) {
				newest[ev.UID] = at
			}
			times = append(times, at)
		}
	}

	// 2: Run it through the gateway, the clock just behind the newest report, as a live feed's would be.
	var now time.Time
	p, err := pipeline.New(pipeline.Config{Mapping: feed, Publisher: &publish.Memory{}, Clock: func() time.Time { return now }})
	if err != nil {
		t.Fatal(err)
	}
	fr := transport.NewFramer(&stream, cot.DefaultLimits.MaxBytes)
	counts := map[expected]int{}
	published := map[string]int{}
	var returned bool // the member out of coverage was published again after its reports had expired
	var lastSeen time.Time
	for i := 0; ; i++ {
		msg, err := fr.Next()
		if errors.Is(err, io.EOF) {
			if i != len(want) {
				t.Fatalf("framed %d messages, generated %d", i, len(want))
			}
			break
		}
		if err != nil {
			t.Fatalf("message %d: framer: %v", i, err)
		}
		if at := times[i].Add(200 * time.Millisecond); at.After(now) {
			now = at
		}
		res, err := p.Process(context.Background(), msg, "genuine")
		counts[want[i]]++

		// 3: The outcome the message's place in the stream calls for.
		ok := false
		switch want[i] {
		case moving:
			ok = err == nil
		case stationary:
			ok = err == nil || errors.Is(err, state.ErrUnchanged)
		case repeat:
			ok = errors.Is(err, state.ErrRepeated)
		case late:
			ok = errors.Is(err, state.ErrOutOfOrder)
		case notAtom:
			ok = errors.Is(err, pipeline.ErrMap) && errors.Is(err, mapping.ErrNotAnAtom)
		}
		if !ok {
			t.Fatalf("message %d (expected kind %d): err %v\n%s", i, want[i], err, msg)
		}
		if err != nil {
			continue
		}

		// 4: What was published.
		if res.Violations != nil {
			t.Errorf("message %d published with findings: %v", i, res.Violations)
		}
		name := *res.Entity.Aliases.Name
		published[name]++
		if name == "SIM-SAR-2" {
			if !lastSeen.IsZero() && times[i].Sub(lastSeen) > genuine.Stale {
				returned = true
			}
			lastSeen = times[i]
		}
		if name == "SIM-ICP" {
			// The marker claims a year; the platform takes under 30 days, so the mapper clamps it.
			if limit := now.Add(mapping.MaxExpiry); res.Entity.ExpiryTime.After(limit) {
				t.Errorf("the command post's expiry %v is past %v", *res.Entity.ExpiryTime, limit)
			}
		}
		if d := *res.Entity.MilView.Disposition; (name == "SIM-HIKERS") != (d == entity.DispositionNeutral) ||
			(name == "SIM-SIGHTING") != (d == entity.DispositionPending) {
			t.Errorf("%s published as %s", name, d)
		}
		if strings.HasPrefix(name, "SIM-HELO") || strings.HasPrefix(name, "SIM-UAV") {
			if *res.Entity.MilView.Environment != entity.EnvironmentAir || res.Entity.Location.Position.AltitudeHaeMeters == nil {
				t.Errorf("aircraft %s published without the air environment or an altitude", name)
			}
		}
	}

	// 5: Every kind of message turned up, and the stream's long-run behavior held.
	for kind, label := range map[expected]string{moving: "moving", stationary: "stationary", repeat: "repeat", late: "late", notAtom: "non-atom"} {
		if counts[kind] == 0 {
			t.Errorf("the scenario produced no %s message", label)
		}
	}
	if !returned {
		t.Error("the member out of coverage was never published again after its reports expired")
	}
	// The marker never changes, so it goes out once and then on every 30-second refresh: at least once a minute.
	if n := published["SIM-LKP"]; n < 5 {
		t.Errorf("the unchanging marker was published %d times in five minutes, want a refresh at least every minute", n)
	}
	t.Logf("messages by kind: moving %d, stationary %d, repeat %d, late %d, non-atom %d; published %v",
		counts[moving], counts[stationary], counts[repeat], counts[late], counts[notAtom], published)
}
