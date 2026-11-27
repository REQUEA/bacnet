package servicelayer

import (
	"bytes"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/REQUEA/bacnet"
	"github.com/REQUEA/bacnet/internal/encoding"
)

func iHaveBytes(t *testing.T, devInstance uint32, objType bacnet.ObjectType, instance uint32, name string) []byte {
	t.Helper()
	b, err := marshalIHave(oid(bacnet.BacnetDevice, devInstance), oid(objType, instance), encoding.NewCharacterString(name))
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestIHaveUnmarshal(t *testing.T) {
	var ih IHave
	if _, err := ih.Unmarshal(iHaveBytes(t, 2001, bacnet.AnalogOutput, 3, valveName)); err != nil {
		t.Fatal(err)
	}
	wantDev := bacnet.BACnetObjectIdentifier(uint32(bacnet.BacnetDevice)<<22 | 2001)
	wantObj := bacnet.BACnetObjectIdentifier(uint32(bacnet.AnalogOutput)<<22 | 3)
	if ih.Device != wantDev || ih.Object != wantObj || ih.ObjectName != valveName {
		t.Errorf("decoded %+v", ih)
	}
	if _, err := ih.Unmarshal(iHaveBytes(t, 1, bacnet.AnalogOutput, 3, valveName)[:7]); err == nil {
		t.Error("truncated I-Have accepted")
	}
}

func TestWhoHasClient(t *testing.T) {
	sh, mock := makeTestSetup()
	req := NewWhoHasRequestByName(valveName).InRange(10, 20)
	if err := sh.WhoHas(req); err != nil {
		t.Fatal(err)
	}
	sent := unconfirmedSent(mock, bacnet.UnconfirmedServiceChoiceWhoHas)
	if len(sent) != 1 || !bytes.Equal(sent[0][2:], marshalRequest(t, req)) {
		t.Fatalf("Who-Has sent: % x", sent)
	}
	var got WhoHasRequest
	if _, err := got.Unmarshal(sent[0][2:]); err != nil || !got.HasRange || got.Low != 10 || got.High != 20 || got.ObjectName != valveName {
		t.Errorf("Who-Has decodes as %+v, %v", got, err)
	}

	sh.SetCommunicationState(bacnet.CommunicationDisableInitiation, 0)
	if err := sh.WhoHas(req); !errors.Is(err, ErrCommunicationDisabled) {
		t.Errorf("Who-Has while initiation is disabled: %v", err)
	}
}

func TestFindObject(t *testing.T) {
	sh, mock := makeTestSetup()
	var mu sync.Mutex
	var seen []IHave
	sh.SetIHaveCallback(func(ih IHave) {
		mu.Lock()
		seen = append(seen, ih)
		mu.Unlock()
	})

	type result struct {
		found []IHave
		err   error
	}
	done := make(chan result)
	go func() {
		found, err := sh.FindObject(NewWhoHasRequestByID(bacnet.AnalogOutput, 3).InRange(2000, 2999), 300*time.Millisecond)
		done <- result{found, err}
	}()
	for deadline := time.Now().Add(time.Second); len(unconfirmedSent(mock, bacnet.UnconfirmedServiceChoiceWhoHas)) == 0; {
		if time.Now().After(deadline) {
			t.Fatal("Who-Has not sent")
		}
		time.Sleep(5 * time.Millisecond)
	}

	injectUnconfirmed(sh, bacnet.UnconfirmedServiceChoiceIHave, iHaveBytes(t, 2001, bacnet.AnalogOutput, 3, valveName))
	injectUnconfirmed(sh, bacnet.UnconfirmedServiceChoiceIHave, iHaveBytes(t, 2002, bacnet.AnalogOutput, 4, "Other"))   // other object
	injectUnconfirmed(sh, bacnet.UnconfirmedServiceChoiceIHave, iHaveBytes(t, 3001, bacnet.AnalogOutput, 3, valveName)) // out of range

	r := <-done
	if r.err != nil {
		t.Fatal(r.err)
	}
	if len(r.found) != 1 || uint32(r.found[0].Device)&0x3fffff != 2001 || r.found[0].ObjectName != valveName || r.found[0].Source == nil {
		t.Errorf("FindObject = %+v, want the I-Have of device 2001", r.found)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(seen) != 3 {
		t.Errorf("callback got %d I-Have, want 3", len(seen))
	}
	if len(sh.ihave.searches) != 0 {
		t.Error("search still registered after FindObject returned")
	}
}
