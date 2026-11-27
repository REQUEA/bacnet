package servicelayer

import "testing"

// The decoders of requests and replies read data from the network: no input
// may make them panic.
func FuzzDecoders(f *testing.F) {
	for _, seed := range []string{
		"", "\x0c\x02\x00\x03\xe8\x19\x55", "\x0c\x02\x00\x03\xe8\x19\x55\x3e\x44\x41\xac\x00\x00\x3f",
		"\x0c\x02\x00\x03\xe8\x1e\x09\x55\x1f", "\x09\x01\x1c\x00\x00\x00\x01\x29\x01\x39\x0a",
		"\x19\x01", "\x09\x00", "\x3e\xff", "\x3d\xfe\x01", "\xfe\xff",
	} {
		f.Add([]byte(seed))
	}
	f.Fuzz(func(_ *testing.T, data []byte) {
		for _, req := range []requestDecoder{
			&ReadPropertyRequest{}, &WritePropertyRequest{}, &ReadPropertyMultipleRequest{},
			&WritePropertyMultipleRequest{}, &ReadRangeRequest{}, &SubscribeCOVRequest{},
			&SubscribeCOVPropertyRequest{}, &COVNotificationRequest{},
			&DeviceCommunicationControlRequest{}, &ReinitializeDeviceRequest{}, &WhoHasRequest{},
			&ReadPropertyAck{}, &IAmRequest{}, &IHave{}, &WhoIsRequest{},
		} {
			_, _ = req.Unmarshal(data)
		}
		_, _ = UnmarshalRPMAck(data)
		_, _ = UnmarshalReadRangeAck(data)
	})
}
