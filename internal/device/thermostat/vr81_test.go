package thermostat

import (
	"bytes"
	"context"
	"errors"
	"io"
	"reflect"
	"testing"

	"github.com/Project-Helianthus/helianthus-ebus-vdev/internal/bus"
	"github.com/Project-Helianthus/helianthus-ebusgo/protocol"
)

func vr81Input() bus.LocalPlanInput {
	return bus.LocalPlanInput{
		Profile: VR81HC1DiscoveryProfile(),
		Binding: bus.LocalPlanBinding{
			Subscriber: 1, Epoch: 2, Worker: 3, Stream: 4, Plan: 5, Source: 6, PlanExpiry: 120,
		},
		Contract: bus.LocalPlanContract{
			Revision: bus.LocalPlanContractRevision, MaxEntries: 1, MaxRequestBytes: 1,
			MaxEncodedResponseBytes: 12, MaxPlanBytes: 13, MaxLeaseTicks: 20,
		},
		Registration: bus.LocalRegistrationView{
			Key:   bus.LocalRegistrationKey{Subscriber: 1, Address: 0x35, Epoch: 2},
			State: bus.LocalRegistrationActive, LeaseExpiry: 130, Source: 6, SourceLeaseExpiry: 140,
		},
		Now: bus.LocalClockReading{Domain: 7, Tick: 100},
	}
}

// Report #1273, one emulated exchange. No escape symbols occur in this vector.
// Keep both observed ACKs separate from the bytes prepared by the compiler.
func vr81Exchange(t *testing.T) []byte {
	t.Helper()
	exchange := []byte{
		0x10, 0x35, 0x07, 0x04, 0x00, 0xA2,
		0x00,
		0x0A, 0xB5, 0x56, 0x38, 0x31, 0x30, 0x30, 0x02, 0x02, 0x25, 0x02, 0xE6,
		0x00,
	}
	if len(exchange) != 20 {
		t.Fatalf("recorded exchange has %d bytes, want 20", len(exchange))
	}
	return exchange
}

func TestVR81HC1DiscoveryPlan(t *testing.T) {
	exchange := vr81Exchange(t)
	request, reply := exchange[:6], exchange[7:19]
	if exchange[6] != protocol.SymbolAck || exchange[19] != protocol.SymbolAck {
		t.Fatalf("unexpected ACKs in %x", exchange)
	}
	if request[4] != 0 || protocol.CRC(request[:5]) != request[5] ||
		reply[0] != 10 || protocol.CRC(reply[:11]) != reply[11] {
		t.Fatalf("invalid length or CRC in %x", exchange)
	}

	// State the entire expected plan independently of the profile and encoder.
	want := bus.LocalPlan{
		ProfileID: "vr81-2-hc1-discovery",
		Identity: bus.LocalPlanIdentity{
			Registration: bus.LocalRegistrationKey{Subscriber: 1, Address: 0x35, Epoch: 2},
			Worker:       3, Stream: 4, Plan: 5, Source: 6,
		},
		Validity: bus.LocalPlanValidity{
			Domain: 7, PlanExpiry: 120, RegistrationExpiry: 130, SourceLeaseExpiry: 140,
		},
		Failure: bus.LocalFailurePolicy{
			Unavailable: bus.LocalFailureSilence,
			Malformed:   bus.LocalFailureSilence,
			Timeout:     bus.LocalFailureSilence,
		},
		Entries: []bus.LocalPlanEntry{{
			Source:      bus.LocalSourceSelector{Source: request[0]},
			Destination: request[1], PB: request[2], SB: request[3],
			RequestLength: 0, Request: nil,
			Operation: bus.LocalOperationRead, Phase: bus.LocalPhaseResponse,
			MaxEncodedBytes: 12, EncodedResponse: reply,
		}},
	}
	got, err := bus.CompileLocalPlan(vr81Input())
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Entries) == 1 && len(got.Entries[0].Request) == 0 {
		got.Entries[0].Request = nil // nil and empty both encode a zero-length request.
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("compiled plan %+v, want %+v", got, want)
	}
}

type vr81Capture struct{ *bytes.Buffer }

func (vr81Capture) Close() error { return nil }

// The final SYN delimits an isolated input for FrameReader only. On the wire
// the request CRC was followed by the target ACK, as recorded in vr81Exchange.
func readVR81Request(raw []byte) (bus.ParsedFrame, error) {
	wire := append(bytes.Clone(raw), protocol.SymbolSyn)
	return bus.NewFrameReader(vr81Capture{bytes.NewBuffer(wire)}).ReadFrame(context.Background())
}

// Check what each input exercises independently of its CRC and selector result.
// The first five negative cases vary one field each. B509 is a separate query.
func checkVR81Variant(t *testing.T, name string, got protocol.Frame) {
	t.Helper()
	want := protocol.Frame{Source: 0x10, Target: 0x35, Primary: 0x07, Secondary: 0x04}
	switch name {
	case "HC1": // Unchanged identification request.
	case "source":
		want.Source = 0x31
	case "destination":
		want.Target = 0x75
	case "primary":
		want.Primary = 0x06
	case "secondary":
		want.Secondary = 0x05
	case "payload":
		want.Data = []byte{0x00}
	case "broadcast":
		want.Target = protocol.AddressBroadcast
	case "B509":
		want.Source, want.Primary, want.Secondary = 0x31, 0xB5, 0x09
		want.Data = []byte{0x24}
	default:
		t.Fatalf("unknown replay case %q", name)
	}
	if got.Source != want.Source || got.Target != want.Target || got.Primary != want.Primary ||
		got.Secondary != want.Secondary || !bytes.Equal(got.Data, want.Data) {
		t.Fatalf("wrong replay vector for %s: got %+v, want %+v", name, got, want)
	}
}

func TestVR81HC1DiscoveryReplay(t *testing.T) {
	plan, err := bus.CompileLocalPlan(vr81Input())
	if err != nil || len(plan.Entries) != 1 {
		t.Fatalf("expected one entry, got %+v, err=%v", plan, err)
	}
	entry := plan.Entries[0]
	seen := make(map[string]bool)
	// Compare valid decoded frames to the single exact selector. The external
	// worker owns runtime admission and transmission.
	for _, tc := range []struct {
		name    string
		request []byte
		match   bool
	}{
		{"HC1", vr81Exchange(t)[:6], true},
		{"source", []byte{0x31, 0x35, 0x07, 0x04, 0x00, 0x64}, false},
		{"destination", []byte{0x10, 0x75, 0x07, 0x04, 0x00, 0xE7}, false},
		{"primary", []byte{0x10, 0x35, 0x06, 0x04, 0x00, 0xB4}, false},
		{"secondary", []byte{0x10, 0x35, 0x07, 0x05, 0x00, 0x39}, false},
		{"payload", []byte{0x10, 0x35, 0x07, 0x04, 0x01, 0x00, 0x59}, false},
		{"broadcast", []byte{0x10, 0xFE, 0x07, 0x04, 0x00, 0xD2}, false},
		{"B509", []byte{0x31, 0x35, 0xB5, 0x09, 0x01, 0x24, 0x4F}, false},
	} {
		if seen[tc.name] {
			t.Fatalf("duplicate replay case %q", tc.name)
		}
		seen[tc.name] = true
		t.Run(tc.name, func(t *testing.T) {
			parsed, err := readVR81Request(tc.request)
			if err != nil || !parsed.CRCValid {
				t.Fatalf("invalid request %x: CRC valid=%v, err=%v", tc.request, parsed.CRCValid, err)
			}
			f := parsed.Frame
			checkVR81Variant(t, tc.name, f)
			match := entry.Source == (bus.LocalSourceSelector{Source: f.Source}) &&
				entry.Destination == f.Target && entry.PB == f.Primary && entry.SB == f.Secondary &&
				int(entry.RequestLength) == len(f.Data) && bytes.Equal(entry.Request, f.Data)
			if match != tc.match {
				t.Fatalf("request %x matched=%v, want %v", tc.request, match, tc.match)
			}
		})
	}
	if len(seen) != 8 {
		t.Fatalf("incomplete replay coverage: got %d cases, want 8", len(seen))
	}
}

func TestVR81HC1MalformedRequests(t *testing.T) {
	badCRC := vr81Exchange(t)[:6]
	badCRC[5] ^= 1
	// EOF alone cannot distinguish a missing CRC from a missing data byte.
	seen := make(map[string]bool)
	for _, tc := range []struct {
		name string
		raw  []byte
	}{
		{"bad CRC", badCRC},
		{"truncated", vr81Exchange(t)[:5]},
		{"missing payload", []byte{0x10, 0x35, 0x07, 0x04, 0x01, 0xA3}},
	} {
		if seen[tc.name] {
			t.Fatalf("duplicate malformed case %q", tc.name)
		}
		seen[tc.name] = true
		t.Run(tc.name, func(t *testing.T) {
			want := vr81Exchange(t)[:5:5]
			switch tc.name {
			case "bad CRC":
				want = append(want, protocol.CRC(want)^1)
			case "truncated": // Missing CRC on the empty request.
			case "missing payload":
				want[4] = 1
				want = append(want, protocol.CRC(want))
			default:
				t.Fatalf("unknown malformed case %q", tc.name)
			}
			if !bytes.Equal(tc.raw, want) {
				t.Fatalf("wrong malformed request for %s: got %x, want %x", tc.name, tc.raw, want)
			}
			parsed, err := readVR81Request(tc.raw)
			if tc.name == "bad CRC" {
				if err != nil || parsed.CRCValid {
					t.Fatalf("expected a frame flagged for bad CRC, got %+v, err=%v", parsed, err)
				}
				checkVR81Variant(t, "HC1", parsed.Frame)
				return
			}
			if !errors.Is(err, io.EOF) {
				t.Fatalf("expected discarded request followed by EOF, got %+v, err=%v", parsed, err)
			}
		})
	}
	if len(seen) != 3 {
		t.Fatalf("incomplete malformed coverage: got %d cases, want 3", len(seen))
	}
}

func TestVR81HC1IndependentProfiles(t *testing.T) {
	first, second := VR81HC1DiscoveryProfile(), VR81HC1DiscoveryProfile()
	if len(first.Entries) != 1 || len(second.Entries) != 1 || len(first.Entries[0].Reply) != 10 {
		t.Fatal("expected a single identification entry with a ten-byte payload")
	}
	first.Entries[0].PB++
	first.Entries[0].Reply[0]++
	if second.Entries[0].PB != 0x07 || !bytes.Equal(second.Entries[0].Reply, vr81Exchange(t)[8:18]) {
		t.Fatalf("another profile changed: %+v", second)
	}
}

// A second invalid field can mask a missing guard that returns the same
// error. Check the entire input against a fresh fixture with one change.
func checkVR81RefusalInput(t *testing.T, name string, got bus.LocalPlanInput) {
	t.Helper()
	want := vr81Input()
	switch name {
	case "retiring":
		want.Registration.State = bus.LocalRegistrationRetiring
	case "contract too small":
		want.Contract.MaxEncodedResponseBytes = 11
	case "response too large":
		want.Profile.Entries[0].MaxEncodedBytes = 11
	case "address occupied":
		want.AddressConflict = true
	case "another subscriber":
		want.Registration.Key.Subscriber = 2
	case "plan expired":
		want.Binding.PlanExpiry = want.Now.Tick
	case "registration expired":
		want.Registration.LeaseExpiry = want.Now.Tick
	case "source expired":
		want.Registration.SourceLeaseExpiry = want.Now.Tick
	default:
		t.Fatalf("unknown refusal case %q", name)
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("wrong refusal input for %s: got %+v, want %+v", name, got, want)
	}
}

func TestVR81HC1DiscoveryRefusals(t *testing.T) {
	seen := make(map[string]bool)
	for _, tc := range []struct {
		name   string
		change func(*bus.LocalPlanInput)
		want   error
	}{
		{"retiring", func(in *bus.LocalPlanInput) { in.Registration.State = bus.LocalRegistrationRetiring }, bus.ErrLocalPlanConflict},
		{"contract too small", func(in *bus.LocalPlanInput) { in.Contract.MaxEncodedResponseBytes = 11 }, bus.ErrLocalPlanOversize},
		{"response too large", func(in *bus.LocalPlanInput) { in.Profile.Entries[0].MaxEncodedBytes = 11 }, bus.ErrLocalPlanOversize},
		{"address occupied", func(in *bus.LocalPlanInput) { in.AddressConflict = true }, bus.ErrLocalPlanConflict},
		{"another subscriber", func(in *bus.LocalPlanInput) { in.Registration.Key.Subscriber++ }, bus.ErrLocalPlanConflict},
		{"plan expired", func(in *bus.LocalPlanInput) { in.Binding.PlanExpiry = in.Now.Tick }, bus.ErrLocalPlanExpired},
		{"registration expired", func(in *bus.LocalPlanInput) { in.Registration.LeaseExpiry = in.Now.Tick }, bus.ErrLocalPlanExpired},
		{"source expired", func(in *bus.LocalPlanInput) { in.Registration.SourceLeaseExpiry = in.Now.Tick }, bus.ErrLocalPlanExpired},
	} {
		if seen[tc.name] {
			t.Fatalf("duplicate refusal case %q", tc.name)
		}
		seen[tc.name] = true
		t.Run(tc.name, func(t *testing.T) {
			input := vr81Input()
			tc.change(&input)
			checkVR81RefusalInput(t, tc.name, input)
			plan, err := bus.CompileLocalPlan(input)
			if !errors.Is(err, tc.want) || !reflect.DeepEqual(plan, bus.LocalPlan{}) {
				t.Fatalf("got %+v and %v, want empty plan and %v", plan, err, tc.want)
			}
			if tc.want == bus.ErrLocalPlanExpired {
				// Equality and a past deadline must both refuse compilation.
				input.Now.Tick++
				plan, err = bus.CompileLocalPlan(input)
				if !errors.Is(err, tc.want) || !reflect.DeepEqual(plan, bus.LocalPlan{}) {
					t.Fatalf("one tick past expiry: got %+v and %v, want empty plan and %v", plan, err, tc.want)
				}
			}
		})
	}
	if len(seen) != 8 {
		t.Fatalf("incomplete refusal coverage: got %d cases, want 8", len(seen))
	}
}
