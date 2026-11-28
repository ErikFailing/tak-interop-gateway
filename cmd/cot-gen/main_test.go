package main

import (
	"bytes"
	"context"
	"crypto/tls"
	"io"
	"net"
	"strings"
	"testing"
	"time"

	"github.com/erikfailing/tak-interop-gateway/internal/cot"
	"github.com/erikfailing/tak-interop-gateway/internal/cotgen"
	"github.com/erikfailing/tak-interop-gateway/internal/devcert"
	"github.com/erikfailing/tak-interop-gateway/internal/transport"
)

// fixedStart makes every run deterministic.
const fixedStart = "-start=2026-11-27T16:00:00Z"

// lines splits output into non-empty lines.
func lines(s string) []string {
	var out []string
	for _, l := range strings.Split(s, "\n") {
		if l != "" {
			out = append(out, l)
		}
	}
	return out
}

func TestStdout(t *testing.T) {
	var stdout, stderr bytes.Buffer
	if code := run(context.Background(), []string{"-ticks=2", "-units=3", fixedStart}, &stdout, &stderr); code != 0 {
		t.Fatalf("exit code %d, stderr: %s", code, stderr.String())
	}
	got := lines(stdout.String())
	// Each tick: three members, the marker, the helicopter, the vehicle, and one report the mesh rebroadcasts.
	if want := 2 * (3 + 1 + 1 + 1 + 1); len(got) != want {
		t.Fatalf("got %d lines, want %d", len(got), want)
	}
	for _, l := range got {
		if !strings.HasPrefix(l, cotgen.Declaration) {
			t.Errorf("line lacks ATAK's XML declaration: %s", l)
		}
		if _, err := cot.Parse([]byte(l)); err != nil {
			t.Errorf("the gateway's parser refuses a line: %v\n%s", err, l)
		}
	}
}

// TestScenarioFlags checks the flags for the scenario's optional parts: bad values are usage errors, and -chatter
// adds GeoChat.
func TestScenarioFlags(t *testing.T) {
	for _, args := range [][]string{{"-aircraft=11"}, {"-vehicles=-1"}, {"-elevation=10000"}} {
		if code := run(context.Background(), append([]string{"-ticks=1"}, args...), io.Discard, io.Discard); code != 2 {
			t.Errorf("%v: exit code %d, want 2", args, code)
		}
	}
	var stdout bytes.Buffer
	if code := run(context.Background(), []string{"-ticks=6", "-chatter", fixedStart}, &stdout, io.Discard); code != 0 {
		t.Fatalf("exit code %d", code)
	}
	if !strings.Contains(stdout.String(), `type="b-t-f"`) {
		t.Error("-chatter wrote no GeoChat message in six ticks")
	}
}

func TestDeterministicRuns(t *testing.T) {
	var a, b bytes.Buffer
	args := []string{"-ticks=3", fixedStart}
	run(context.Background(), args, &a, io.Discard)
	run(context.Background(), args, &b, io.Discard)
	if a.String() != b.String() {
		t.Error("two runs with the same flags produced different output")
	}
}

func TestBadArguments(t *testing.T) {
	tests := []struct {
		name string
		args []string
	}{
		{"unknown flag", []string{"-bogus"}},
		{"bad origin", []string{"-origin=north"}},
		{"origin out of range", []string{"-origin=91,0"}},
		{"bad start", []string{"-start=yesterday"}},
		{"negative ticks", []string{"-ticks=-1"}},
		{"forever without realtime", []string{"-ticks=0"}},
		{"zero units", []string{"-units=0"}},
		{"stray argument", []string{"-ticks=1", "extra"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var stderr bytes.Buffer
			if code := run(context.Background(), tt.args, io.Discard, &stderr); code != 2 {
				t.Errorf("exit code %d, want 2 (stderr: %s)", code, stderr.String())
			}
		})
	}
}

func TestHelp(t *testing.T) {
	if code := run(context.Background(), []string{"-h"}, io.Discard, io.Discard); code != 0 {
		t.Errorf("exit code %d, want 0", code)
	}
}

// TestTCP sends a run to a local listener, standing in for a TAK server, and checks what arrives.
func TestTCP(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()

	received := make(chan string, 1)
	go func() {
		conn, err := ln.Accept()
		if err != nil {
			received <- ""
			return
		}
		defer conn.Close()
		b, _ := io.ReadAll(conn) // run closes the connection when it finishes
		received <- string(b)
	}()

	args := []string{"-ticks=1", "-units=2", "-aircraft=0", "-vehicles=0", "-network=false", fixedStart, "-tcp=" + ln.Addr().String()}
	var stdout, stderr bytes.Buffer
	if code := run(context.Background(), args, &stdout, &stderr); code != 0 {
		t.Fatalf("exit code %d, stderr: %s", code, stderr.String())
	}
	if stdout.Len() != 0 {
		t.Error("with -tcp, nothing should go to stdout")
	}
	if got := lines(<-received); len(got) != 3 {
		t.Errorf("listener got %d events, want 3", len(got))
	}
}

// TestTLS sends a run over mutual TLS to a listener that requires a client certificate from the development
// authority.
func TestTLS(t *testing.T) {
	f, err := devcert.Generate(t.TempDir(), []string{"localhost", "127.0.0.1"}, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	cfg, err := transport.ServerTLS(f.ServerCert, f.ServerKey, f.CA)
	if err != nil {
		t.Fatal(err)
	}
	ln, err := tls.Listen("tcp", "127.0.0.1:0", cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	received := make(chan string, 1)
	go func() {
		conn, err := ln.Accept()
		if err != nil {
			received <- ""
			return
		}
		defer conn.Close()
		b, _ := io.ReadAll(conn)
		received <- string(b)
	}()
	args := []string{"-ticks=1", "-units=2", "-aircraft=0", "-vehicles=0", "-network=false", fixedStart, "-tcp=" + ln.Addr().String(),
		"-tls-cert=" + f.ClientCert, "-tls-key=" + f.ClientKey, "-tls-ca=" + f.CA}
	var stderr bytes.Buffer
	if code := run(context.Background(), args, io.Discard, &stderr); code != 0 {
		t.Fatalf("exit code %d, stderr: %s", code, stderr.String())
	}
	if got := lines(<-received); len(got) != 3 {
		t.Errorf("listener got %d events over TLS, want 3", len(got))
	}
}

// TestTLSFlags checks that the TLS flags come as a set, with -tcp.
func TestTLSFlags(t *testing.T) {
	for _, args := range [][]string{
		{"-tcp=127.0.0.1:1", "-tls-cert=c.pem"},
		{"-tls-cert=c.pem", "-tls-key=k.pem", "-tls-ca=ca.pem"},
		{"-tls-server-name=x"},
		{"-tcp=127.0.0.1:1", "-tls-cert=missing.pem", "-tls-key=missing.key", "-tls-ca=missing.pem"},
	} {
		var stderr bytes.Buffer
		if code := run(context.Background(), append([]string{"-ticks=1"}, args...), io.Discard, &stderr); code != 2 {
			t.Errorf("%v: exit code %d, want 2 (stderr: %s)", args, code, stderr.String())
		}
	}
}

// TestStopIsClean checks that a stop ends a real-time run at once with status 0, the way Ctrl-C ends a demo, both
// between ticks and mid-stream to a listener.
func TestStopIsClean(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	time.AfterFunc(200*time.Millisecond, cancel)
	start := time.Now()
	if code := run(ctx, []string{"-ticks=0", "-realtime", "-interval=1h"}, io.Discard, io.Discard); code != 0 {
		t.Errorf("stdout: exit code %d, want 0", code)
	}
	if waited := time.Since(start); waited > 5*time.Second {
		t.Errorf("the stop took %v: it waited out the interval", waited)
	}

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	go func() {
		if conn, err := ln.Accept(); err == nil {
			defer conn.Close()
			_, _ = io.Copy(io.Discard, conn)
		}
	}()
	ctx, cancel = context.WithCancel(context.Background())
	time.AfterFunc(200*time.Millisecond, cancel)
	var stderr bytes.Buffer
	if code := run(ctx, []string{"-ticks=0", "-realtime", "-interval=1h", "-tcp=" + ln.Addr().String()}, io.Discard, &stderr); code != 0 {
		t.Errorf("TCP: exit code %d, want 0 (stderr: %s)", code, stderr.String())
	}
}

func TestTCPConnectFailure(t *testing.T) {
	// Grab a free port, then close it, so nothing is listening there.
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := ln.Addr().String()
	ln.Close()
	if code := run(context.Background(), []string{"-ticks=1", "-tcp=" + addr}, io.Discard, io.Discard); code != 1 {
		t.Errorf("exit code %d, want 1", code)
	}
}
