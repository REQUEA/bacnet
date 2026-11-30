package linklayer

import "testing"

// A generated device UUID is an RFC 4122 version 4 UUID; a configured one is
// kept.
func TestBACnetSCDeviceUUID(t *testing.T) {
	dl, err := NewBACnetSCDatalink(BACnetSCConfig{})
	if err != nil {
		t.Fatal(err)
	}
	u := dl.DeviceUUID()
	if u[6]>>4 != 4 || u[8]&0xC0 != 0x80 {
		t.Errorf("generated UUID % x: not version 4, RFC 4122 variant", u)
	}
	if p := NewBACnetSCPort(dl); p.DeviceUUID() != u {
		t.Error("port UUID differs from the datalink's")
	}
	want := [16]byte{1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15, 16}
	if dl, err = NewBACnetSCDatalink(BACnetSCConfig{DeviceUUID: want}); err != nil || dl.DeviceUUID() != want {
		t.Errorf("configured UUID: %v", err)
	}
}
