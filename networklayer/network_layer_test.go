package networklayer

import (
	"bytes"
	"testing"

	"github.com/REQUEA/bacnet"
)

func TestNPDUMarshalMACLength(t *testing.T) {
	long := make(bacnet.AbstractMAC, 256)
	if _, err := NewNPDU().SetDest(&bacnet.BACnetAddress{Network: 1, Mac: &long}).MarshalBinary(); err == nil {
		t.Error("256-octet destination MAC accepted")
	}
	if _, err := NewNPDU().SetSource(&bacnet.BACnetAddress{Network: 1, Mac: &long}).MarshalBinary(); err == nil {
		t.Error("256-octet source MAC accepted")
	}

	mac := bacnet.AbstractMAC{0x0A, 0x0B}
	b, err := NewNPDU().SetDest(&bacnet.BACnetAddress{Network: 1001, Mac: &mac}).MarshalBinary()
	if err != nil {
		t.Fatal(err)
	}
	// version, control (DNET present), DNET, DLEN, DADR, hop count
	want := []byte{0x01, 0x20, 0x03, 0xE9, 0x02, 0x0A, 0x0B, 0xFF}
	if !bytes.Equal(b, want) {
		t.Errorf("NPDU = % x, want % x", b, want)
	}
}
