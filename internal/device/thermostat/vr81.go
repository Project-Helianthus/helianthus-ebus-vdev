package thermostat

import "github.com/Project-Helianthus/helianthus-ebus-vdev/internal/bus"

// VR81HC1DiscoveryProfile returns a fresh, offline identification fixture.
// Its identity was emulated with one calorMATIC 470 (docs-ebus #1273).
// It registers no address and starts no responder.
func VR81HC1DiscoveryProfile() bus.LocalProfile {
	return bus.LocalProfile{
		ID:      "vr81-2-hc1-discovery",
		Address: 0x35,
		Failure: bus.LocalFailurePolicy{
			Unavailable: bus.LocalFailureSilence,
			Malformed:   bus.LocalFailureSilence,
			Timeout:     bus.LocalFailureSilence,
		},
		Entries: []bus.LocalProfileEntry{{
			Source:          bus.LocalSourceSelector{Source: 0x10},
			PB:              0x07,
			SB:              0x04,
			RequestLength:   0,
			Operation:       bus.LocalOperationRead,
			MaxEncodedBytes: 12, // LEN + ten identity bytes + CRC, no escapes in this vector.
			Reply:           []byte{0xB5, 'V', '8', '1', '0', '0', 0x02, 0x02, 0x25, 0x02},
		}},
	}
}
