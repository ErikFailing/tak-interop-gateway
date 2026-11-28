# TAK Interop Gateway

A gateway that translates TAK Cursor-on-Target (CoT) traffic into entities for the Anduril Lattice SDK, with a
validator, Entity Preflight, that checks every entity against the platform's documented acceptance rules before it is
sent.

> **Status: early development.** The whole path works: `takgw serve` reads CoT from stdin, from TAK clients
> connecting in (plain TCP or mutual TLS), or from a TAK server it connects to over mutual TLS; maps it, filters out
> repeats, late arrivals, impossible jumps and impersonation, checks it with Entity Preflight, and publishes it, as
> JSON lines or to Lattice through the official Go SDK, alongside an asset for the gateway itself that shows whether
> its feed can be trusted; and `takgw readback` checks what the platform stored. The Lattice side is tested against an
> in-process fake of its REST API, and the TAK side against local TLS stand-ins; neither has yet been run against a
> live system.

## Components

One binary, `takgw`, with four commands, and two test tools:

- `takgw serve`: the gateway. Reads CoT from stdin, a listener (plain TCP or mutual TLS), or a TAK server's
  streaming TLS port, maps each event to an entity, drops repeats, late arrivals, unchanged reports, physically
  impossible jumps and other senders' claims on live tracks, checks what's left with Entity Preflight, and publishes
  it: as JSON lines by default, or to a Lattice environment with `-lattice`. With `-health-position` it also publishes
  itself as an asset.
- `takgw preflight`: Entity Preflight as a standalone tool. Reads entity JSON and reports any entity that breaks a
  documented rule, so other integrations can run it in their own CI.
- `takgw readback`: a round-trip check. Publishes the project's own simulated test entities, reads each back in a
  separate request, and reports any field the platform dropped or changed.
- `takgw devcerts`: writes a throwaway certificate authority, a server certificate and two client certificates for
  trying mutual TLS locally. Not for production.
- `cot-gen`: a synthetic, labeled search-and-rescue scenario as CoT, for test data (below).
- `hostile-sender`: fires a catalogue of hostile and broken CoT at a gateway you run, to show it refusing each.

## Running the gateway offline

`serve`'s output is `preflight`'s input, so the whole path can be checked with no Lattice environment:

```console
$ go run ./cmd/cot-gen -ticks 10 | go run ./cmd/takgw serve -stdin -source demo -simulated | go run ./cmd/takgw preflight -strict
takgw serve: 82 messages: 52 published, 30 dropped (repeated 10, out-of-order 2, unchanged 18), 0 unparsable, 0 unmappable, 0 rejected by preflight, 0 publish errors, 0 stream errors; 7 entities tracked
takgw preflight: 52 entities checked: 0 errors, 0 warnings, 0 unreadable
```

Each tick holds four walkers, a helicopter circling the last known position, the position marker itself and a parked
vehicle, and the network rebroadcasts one report a tick and relays one late every fourth tick; the gateway drops those
as repeated or out of order. The walkers and the helicopter move every tick, so all their reports are published. The
marker and the vehicle never move, so after their first publish they're held back until the 30-second refresh is due,
on the gateway's clock; written all at once, this run is over before then. Over TCP, in real time:

```bash
go run ./cmd/takgw serve -listen 127.0.0.1:8087 -source demo -simulated -out entities.jsonl   # Ctrl-C to stop
go run ./cmd/cot-gen -tcp 127.0.0.1:8087 -realtime -ticks 0                                   # in another terminal
```

`-listen` without TLS takes plain TCP with no authentication, so anyone who can reach the port can inject tracks:
bind it to a loopback address or a trusted network (serve warns when it isn't loopback), or use mutual TLS, below.
`-source` names the feed and is part of every entity ID, so keep it stable. Pass `-simulated` for test data. Run
`takgw serve -h` for every flag.

## Mutual TLS, and connecting to a TAK server

TAK servers authenticate clients by certificate, so the gateway speaks mutual TLS in both directions. With
`-tls-cert`, `-tls-key` and `-tls-ca`, `-listen` accepts only clients whose certificate the given authority signed,
and `-connect` dials a TAK server with the gateway's own certificate, trusting only the given authority for the
server's. There is no option to skip verification. To try it locally:

```bash
go run ./cmd/takgw devcerts -dir devcerts      # a throwaway CA, server and client certificate; never overwrites
go run ./cmd/takgw serve -source demo -simulated -listen 127.0.0.1:8089 \
  -tls-cert devcerts/server.pem -tls-key devcerts/server.key -tls-ca devcerts/ca.pem
go run ./cmd/cot-gen -tcp 127.0.0.1:8089 -realtime -ticks 0 \
  -tls-cert devcerts/client.pem -tls-key devcerts/client.key -tls-ca devcerts/ca.pem
```

serve logs each client's certificate name, and refuses a client without a trusted certificate at the handshake,
which must finish within 5 seconds. A client takes one of the `-max-conns` slots only once its handshake is done, and
the handshakes in progress are capped, in all and from any one address, so clients that connect and stall can't lock
out the ones with certificates. Against a TAK server's streaming port (often 8089), with a client certificate the
server's authority issued:

```bash
go run ./cmd/takgw serve -source tak-main -connect tak.example.org:8089 \
  -tls-cert takgw.pem -tls-key takgw.key -tls-ca tak-ca.pem
```

`-connect` reconnects with backoff (1 second doubling to a minute, with jitter) whenever the connection fails or the
server closes it, and only ever reads. TAK's certificate tools write PKCS #12 files; the gateway reads PEM, so convert
them with openssl (add `-legacy` if OpenSSL 3 refuses an older file):

```bash
openssl pkcs12 -in takgw.p12 -clcerts -nokeys -out takgw.pem          # the gateway's certificate
openssl pkcs12 -in takgw.p12 -nocerts -nodes -out takgw.key           # its private key: keep it private
openssl pkcs12 -in truststore.p12 -nokeys -out tak-ca.pem             # the server's authority
```

`.gitignore` excludes `devcerts/`, `*.key`, `*.p12` and `*.pfx`, so none of these end up in a commit.

## Feed integrity, and the gateway on the picture

A gateway is a trust boundary: whatever it accepts, the operating picture shows. Besides parsing strictly and
checking every entity with preflight, serve drops three kinds of report that parse fine but shouldn't be believed:

- **Impossible jumps.** A report whose position implies a speed nothing in its environment can reach, judged by the
  source's own timestamps less both reports' position uncertainty: a GPS glitch, a replayed track, a spoofed
  position. The limits are generous (about Mach 3.2 in the air, 500 km/h on land, 97 knots on the water, 49 knots
  below it, none in space), so only the physically impossible trips them. Each report's uncertainty excuses at most a
  kilometer, and a report that changes environment is held to the stricter of the two limits, so neither claiming
  vast uncertainty nor retyping a ground unit as a satellite gets a jump through.
- **Impersonation.** Each track is bound to the identity it is published from: the client certificate under mutual
  TLS (its common name, or its fingerprint if it has none), or the remote IP on plain TCP. While that identity keeps
  reporting, another one sending the same uid is dropped. The binding lapses after 90 seconds of silence, so a device
  that reconnects gets its track back and nobody can squat a uid.
- **Future stamps.** A report stamped more than 5 minutes ahead of the gateway's clock. Published, it would make every
  honest report after it look out of date, freezing the track until the false time passed.

All three are logged as warnings, and all three show on the gateway's own asset. With `-health-position
lat,lon[,hae]`, serve publishes itself every 30 seconds as a friendly ground asset whose health rolls up three
components: input (failing while the TAK server connection is down, and a warning until the first attempt to connect
has finished), feed integrity (a warning while any of these reports, new entities refused at the entity limit,
connections ended by unreadable input or failed handshakes, or a spike of unparsable or rejected messages arrive),
and publishing (a warning while some publishes fail, failing while none get through). On a clean stop it publishes
itself once more as offline; if the gateway dies, the asset expires within 90 seconds. Its ID comes from a namespace
of its own, so no CoT uid can overwrite it.

`hostile-sender` fires 40 hostile cases at a gateway you run, each with the outcome the gateway must give; the same
catalogue is a test suite. Over mutual TLS, with the second identity `devcerts` writes for the impersonation case:

```bash
go run ./cmd/takgw devcerts -dir devcerts
go run ./cmd/takgw serve -source demo -simulated -listen 127.0.0.1:8089 -health-position 40.3428,-105.6836 \
  -tls-cert devcerts/server.pem -tls-key devcerts/server.key -tls-ca devcerts/ca.pem
go run ./cmd/hostile-sender -tcp 127.0.0.1:8089 -tls-ca devcerts/ca.pem \
  -tls-cert devcerts/client.pem -tls-key devcerts/client.key \
  -intruder-cert devcerts/intruder.pem -intruder-key devcerts/intruder.key
```

From one such run, with `cot-gen` streaming a normal feed alongside:

```text
level=WARN msg="dropped a suspect report" name=HOSTILE-TEST reason=implausible err="... over the 140 m/s limit for ENVIRONMENT_LAND"
level=WARN msg="dropped a suspect report" name=HOSTILE-TEST reason=origin-conflict err="... the entity is being published from another origin ..."
level=WARN msg="dropped a suspect report" name=HOSTILE-TEST reason=future-time err="... the report is stamped further ahead of the gateway's clock than a clock should drift ..."
level=WARN msg="dropped a suspect report" name=HOSTILE-TEST reason=implausible err="... over the 140 m/s limit for ENVIRONMENT_LAND (last published as ENVIRONMENT_LAND, now reported as ENVIRONMENT_SPACE)"
level=WARN msg="dropped a suspect report" name=HOSTILE-TEST reason=implausible err="... moving 100076 m in 1s means at least 99066 m/s, over the 140 m/s limit for ENVIRONMENT_LAND"
level=WARN msg="connection closed on error" err="transport: malformed CoT stream: xml: encoding \"ISO-8859-1\" declared but Decoder.CharsetReader is nil"
level=WARN msg="connection closed on error" err="transport: malformed CoT stream: XML syntax error on line 1: invalid character entity &lol9;"
level=WARN msg="connection closed on error" err="transport: CoT message exceeds the size limit: limit 65536 bytes"
level=WARN msg="connection closed on error" err="transport: stream ended in the middle of a message: XML syntax error on line 2: unexpected EOF"
takgw serve: 116 messages: 62 published, 29 dropped (repeated 9, out-of-order 3, unchanged 12, future-time 1, implausible 3, origin-conflict 1), 22 unparsable, 3 unmappable, 0 rejected by preflight, 0 publish errors, 4 stream errors; 25 entities tracked
```

The three implausible jumps are a teleport, a ground unit retyped as a satellite, and a report claiming 20,000 km of
uncertainty: only a kilometer of it counts. The gateway's asset went from healthy to a warning for three intervals
("in the last 5s: 3 implausible jumps, 1 report from another origin for a live track, 1 report stamped too far in the
future", then "15 unparsable messages", then "3 connections ended by unreadable input or failed handshakes, 7
unparsable messages"), back to healthy, and to offline at the stop. The connection cut off mid-message is a stream
error but not suspect, since a dropped connection does the same. The entity-limit case needs the gateway run with
`-max-entities 8` to show; `hostile-sender -list` describes every case.

## Publishing to Lattice, and readback

`takgw readback` publishes six simulated test entities, built by the real parser and mapper, then reads each back
and diffs it field by field. With no flags it runs against an in-process fake of the Lattice REST API, through the
real SDK adapter, with random tokens, so the whole path, both credentials included, is exercised without an
environment:

```console
$ go run ./cmd/takgw readback
takgw readback: offline, against an in-process fake of the Lattice REST API (-live for a real environment)
PASS  SIM-SAR-1              9ee568df-43fb-592b-8503-f5ce4d660ba3  (1 field(s) added by the platform; -v lists them)
...
takgw readback: 6 entities: 6 passed, 0 failed
```

A field the platform drops or changes fails the run; a field it adds, such as `createdTime`, is listed with `-v` but
allowed. For a real environment, use a development sandbox you own, with credentials in the environment, never in a
file in the repository:

```bash
export LATTICE_ENDPOINT=<environment_id>.env.sandboxes.developer.anduril.com   # a hostname, no https://
export ENVIRONMENT_TOKEN=...                                                   # the environment's bearer token
export SANDBOXES_TOKEN=...                                                     # Sandboxes only
go run ./cmd/takgw readback -live                                              # test entities expire after 2 minutes
cot-gen -ticks 0 -realtime | takgw serve -stdin -source demo -simulated -lattice
```

The adapter sends the environment token as the bearer token and the Sandboxes token in `anduril-sandbox-authorization`,
as Anduril's guide says; it never logs either, and refuses plain http to anything but loopback. With `-lattice`, an
entity the platform rejects is logged and counted, and the gateway carries on; refused credentials stop it.

## Entity Preflight

`takgw preflight` reads Lattice entities in the REST API's JSON shape, one object per line, and checks each against
the rules in [docs/rules.md](docs/rules.md). Each rule cites the section of Anduril's public integration guide, or the
line of the Go SDK, that it encodes, pinned to the commit it was read from. Enum values are checked by asking the
installed SDK's own parsers, and field names by walking the SDK's own types, so a value like `"FRIENDLY"` (instead of
`"DISPOSITION_FRIENDLY"`) or a key like `source_update_time` is caught before the server silently drops or rejects it.
A line the checker can't read unambiguously is refused outright: a duplicate key, a value of the wrong type, or a time
that isn't an RFC 3339 string. The API's times are protobuf Timestamps, which take no other form in JSON, although the
Go SDK, when it decodes, also reads Unix seconds, times with no time zone and bare dates.

```console
$ takgw preflight -now 2026-11-27T18:00:00Z entities.jsonl
entities.jsonl:1: warning known-fields provenance.source_update_time: is not a JSON name the SDK declares; the REST API spells this field "sourceUpdateTime"
entities.jsonl:1: error provenance-data-type provenance.dataType: is not set
entities.jsonl:1: error enum-values milView.disposition: "FRIENDLY" is not a value of this enum in lattice-sdk-go v5.5.0
entities.jsonl:1: warning source-update-time-set provenance.sourceUpdateTime: is not set
entities.jsonl:1: warning classification-set dataClassification.default.level: is not set
takgw preflight: 1 entities checked: 2 errors, 3 warnings, 0 unreadable
```

It exits 0 when every entity passes, 1 when any breaks an error rule (or a warning rule, with `-strict`), and 2 for a
usage error or a line that isn't one entity. One checker sees every line in order, so a republish whose source update
time didn't change, which the server discards, is caught too. Run `takgw preflight -h` for every flag. The rules are
also a Go package, [`preflight`](preflight), for integrations that want to check entities in their own tests.

Passing preflight is necessary, not sufficient: the documentation can lag the server, which is what `readback` is for.

## Design

- **Ports and adapters.** A pure core (parsing, mapping, state, validation) with the network at the edges, so the core
  can be fuzzed and tested without a live environment. The offline publisher runs the same code path a real deployment
  will.
- **Bounded by design.** Frame size, XML depth and element count, queued messages, concurrent connections, idle
  connections and tracked entities all have limits, so a hostile or broken feed can't exhaust memory.
- **Hostile input is a test suite.** Every case `hostile-sender` sends has the exact outcome the gateway must give,
  and a test runs each through the real framer and pipeline.
- **A narrow SDK boundary.** The official Lattice Go SDK is imported only by Entity Preflight, which asks it for enum
  values and field names, and by the publish adapter. A depguard lint rule enforces this. No SDK code, generated stubs
  or `.proto` files are committed to this repository.
- **What preflight checks is what gets sent.** The adapter converts entities to the SDK's type through JSON, with no
  hand-written field mapping, and a test proves the SDK's request body matches the model's JSON field for field.

See [docs/architecture.md](docs/architecture.md).

## Building

```bash
go build ./...
go test -race ./...
```

## Fuzzing

```bash
go test -run='^$' -fuzz=FuzzParse ./internal/cot           # runs until Ctrl-C; add -fuzztime=60s to bound it
go test -run='^$' -fuzz=FuzzFramer ./internal/transport
go test -run='^$' -fuzz=FuzzMap ./internal/mapping
go test -run='^$' -fuzz=FuzzCheckJSON -fuzzminimizetime=5s ./preflight
go test -run='^$' -fuzz=FuzzPipeline -fuzzminimizetime=5s ./internal/pipeline
```

Give `FuzzCheckJSON` and `FuzzPipeline` the `-fuzzminimizetime=5s`. Go's fuzzer shrinks each input that finds new
coverage before keeping it, for up to a minute by default, and a worker shrinking an input isn't fuzzing. These two
targets' execs are slow, so with the default every worker ends up shrinking at once and fuzzing stops: a 60-second
`FuzzPipeline` run from its seeds went 54 seconds without a worker finishing a job, and kept 2 new inputs. With 5
seconds, the same run kept 140; `FuzzCheckJSON` kept 79 instead of 15.

- `FuzzParse` checks that the CoT parser never panics and that anything it accepts survives a marshal and re-parse
  unchanged.
- `FuzzFramer` checks that splitting a TCP stream into messages doesn't depend on how the bytes arrive, never invents
  or reorders data, respects the size limit, and agrees with the parser.
- `FuzzMap` checks that every entity the mapper returns holds its invariants and survives a JSON round trip.
- `FuzzCheckJSON` checks that Entity Preflight never panics on arbitrary input, refuses what it can't read with a
  typed error, and gives the same answer every time.
- `FuzzPipeline` is the end-to-end oracle. It feeds a fuzzed TCP stream through the framer, parser, mapper, state
  stage, Entity Preflight and an in-memory publisher, and checks what comes out, not just that nothing crashed: every
  entity published must pass preflight cleanly, both as a value and as JSON, and every publish-or-drop decision must
  match an independent reference model of the state policy. Planting nine bugs, four in the mapper and five in the
  state stage, confirmed that it catches each one.

Failing inputs are saved under each package's `testdata/fuzz/` and replayed by plain `go test` from then on.

## Test data: `cot-gen`

`cot-gen` writes a synthetic search-and-rescue scenario as CoT events, one per line, each after the XML declaration
ATAK writes. A search team sweeps its lanes abreast while a fixed marker shows the missing person's last known
position, a helicopter circles it with drones if asked for (`-aircraft`), vehicles wait at the trailhead
(`-vehicles`), and the walkers and vehicles report the ground's height (`-elevation`). By default the network does what
TAK networks do (`-network`): it rebroadcasts one report a tick, relays one late every fourth tick, and loses a member
from coverage for longer than its reports stay valid, then gets it back. Two kinds of traffic are opt-in, since a real
TAK server would keep them: `-chatter` adds GeoChat messages and a clue marker, which the gateway refuses because they
aren't position reports, and `-reports` a command post marked to stay valid for a year (the gateway clamps it under
30 days), a neutral hiking party and a pending sighting. Every event is labeled as simulated in its remarks, and a
given `-seed` and `-start` always produce the same output. `TestGenuineTraffic` runs the whole scenario through the
gateway and checks that every message comes to what its place in the stream calls for.

```bash
# Three ticks, to stdout
go run ./cmd/cot-gen -ticks 3

# Stream to a local TAK server's TCP input in real time, until Ctrl-C
go run ./cmd/cot-gen -tcp 127.0.0.1:8087 -realtime -ticks 0
```

Run `go run ./cmd/cot-gen -h` for every flag.

## Disclaimer

This is an independent, unofficial project. It is not affiliated with, endorsed by or sponsored by Anduril Industries
or the TAK Product Center. Product names are trademarks of their respective owners. Use of the Lattice SDK is subject
to its own license terms.

## License

Apache License 2.0. See [LICENSE](LICENSE).
