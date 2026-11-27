package servicelayer

import (
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/REQUEA/bacnet"
)

func TestClientDeviceCommunicationControl(t *testing.T) {
	client, server, serverAddr := makeLoopbackPair(t)
	server.SetPassword("secret")
	server.dm.minute = 50 * time.Millisecond
	ctx, cancel := reqCtx(t)
	defer cancel()

	err := client.DeviceCommunicationControl(ctx, serverAddr, bacnet.CommunicationDisableInitiation, 0, "wrong")
	var e *ErrorResponse
	if !errors.As(err, &e) || e.Class != bacnet.SecurityError || e.Code != bacnet.PasswordFailure {
		t.Fatalf("wrong password: %v", err)
	}
	if err := client.DeviceCommunicationControl(ctx, serverAddr, bacnet.CommunicationDisableInitiation, 0, "secret"); err != nil {
		t.Fatal(err)
	}
	if s := server.CommunicationState(); s != bacnet.CommunicationDisableInitiation {
		t.Fatalf("server state %v", s)
	}
	if err := client.DeviceCommunicationControl(ctx, serverAddr, bacnet.CommunicationEnable, 0, "secret"); err != nil {
		t.Fatal(err)
	}
	if s := server.CommunicationState(); s != bacnet.CommunicationEnable {
		t.Fatalf("server state %v after enable", s)
	}

	// With a duration of one (test) minute, the server enables itself again.
	if err := client.DeviceCommunicationControl(ctx, serverAddr, bacnet.CommunicationDisableInitiation, 1, "secret"); err != nil {
		t.Fatal(err)
	}
	if s := server.CommunicationState(); s != bacnet.CommunicationDisableInitiation {
		t.Fatalf("server state %v", s)
	}
	time.Sleep(150 * time.Millisecond)
	if s := server.CommunicationState(); s != bacnet.CommunicationEnable {
		t.Fatalf("server state %v after the duration", s)
	}

	// A password longer than 20 characters is refused before sending.
	if err := client.DeviceCommunicationControl(ctx, serverAddr, bacnet.CommunicationDisable, 0, strings.Repeat("x", 21)); err == nil {
		t.Error("21-character password accepted")
	}
	if s := server.CommunicationState(); s != bacnet.CommunicationEnable {
		t.Errorf("server state %v", s)
	}
}

func TestClientReinitializeDevice(t *testing.T) {
	client, server, serverAddr := makeLoopbackPair(t)
	server.SetPassword("pw")
	var mu sync.Mutex
	var got []bacnet.ReinitializedState
	server.SetReinitializeHandler(func(s bacnet.ReinitializedState) error {
		mu.Lock()
		defer mu.Unlock()
		got = append(got, s)
		return nil
	})
	ctx, cancel := reqCtx(t)
	defer cancel()

	err := client.ReinitializeDevice(ctx, serverAddr, bacnet.ReinitializeWarmstart, "")
	var e *ErrorResponse
	if !errors.As(err, &e) || e.Code != bacnet.PasswordFailure {
		t.Fatalf("no password: %v", err)
	}
	for _, s := range []bacnet.ReinitializedState{bacnet.ReinitializeActivateChanges, bacnet.ReinitializeWarmstart} {
		if err := client.ReinitializeDevice(ctx, serverAddr, s, "pw"); err != nil {
			t.Fatalf("%v: %v", s, err)
		}
	}
	mu.Lock()
	defer mu.Unlock()
	if len(got) != 2 || got[0] != bacnet.ReinitializeActivateChanges || got[1] != bacnet.ReinitializeWarmstart {
		t.Errorf("handler called with %v", got)
	}
}

// A device whose initiation is disabled does not send these requests either.
func TestClientDeviceManagementDisabled(t *testing.T) {
	client, _, serverAddr := makeLoopbackPair(t)
	client.SetCommunicationState(bacnet.CommunicationDisableInitiation, 0)
	ctx, cancel := reqCtx(t)
	defer cancel()
	if err := client.ReinitializeDevice(ctx, serverAddr, bacnet.ReinitializeWarmstart, ""); !errors.Is(err, ErrCommunicationDisabled) {
		t.Errorf("ReinitializeDevice: %v", err)
	}
	if err := client.DeviceCommunicationControl(ctx, serverAddr, bacnet.CommunicationEnable, 0, ""); !errors.Is(err, ErrCommunicationDisabled) {
		t.Errorf("DeviceCommunicationControl: %v", err)
	}
}
