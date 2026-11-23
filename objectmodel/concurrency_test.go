package objectmodel

import (
	"sync"
	"testing"

	"github.com/REQUEA/bacnet"
)

// Application code updates values while service handlers read and write them
// from transaction goroutines. Run with -race.
func TestPropertyConcurrentAccess(t *testing.T) {
	ai := NewAnalogInputObject(1, "Temp", bacnet.NoUnits)
	pv := ai.GetProperty(bacnet.PresentValue)
	written, _ := NewRealProperty(false, 42).MarshalValue()

	var wg sync.WaitGroup
	for range 3 {
		wg.Add(3)
		go func() { // application updates
			defer wg.Done()
			for i := range 200 {
				ai.SetPresentValue(float32(i))
				_ = ai.GetPresentValue()
			}
		}()
		go func() { // ReadProperty
			defer wg.Done()
			for range 200 {
				if _, err := pv.MarshalValue(); err != nil {
					t.Error(err)
					return
				}
			}
		}()
		go func() { // WriteProperty
			defer wg.Done()
			for range 200 {
				if err := pv.UnmarshalValue(written); err != nil {
					t.Error(err)
					return
				}
			}
		}()
	}
	wg.Wait()
}
