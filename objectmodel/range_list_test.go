package objectmodel

import (
	"errors"
	"math"
	"slices"
	"testing"
	"time"

	"github.com/REQUEA/bacnet"
)

// rangeLog returns a log of n records, record i (from 1) being the byte i
// taken i minutes after t0.
func rangeLog(n int, t0 time.Time) *RangeListObject {
	log := NewRangeListObject(uint16(bacnet.Trendlog), 1, "Log")
	for i := 1; i <= n; i++ {
		log.AppendRecord(t0.Add(time.Duration(i)*time.Minute), []byte{byte(i)})
	}
	return log
}

// wantRange checks the records read, their flags, and the first sequence
// number (0: none).
func wantRange(t *testing.T, r *RangeReadResult, err error, items []byte, first, last bool, seq uint32) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
	var got []byte
	for _, it := range r.Items {
		got = append(got, it...)
	}
	var gotSeq uint32
	if r.FirstSequenceNumber != nil {
		gotSeq = *r.FirstSequenceNumber
	}
	if !slices.Equal(got, items) || r.FirstItem != first || r.LastItem != last || r.MoreItems || gotSeq != seq {
		t.Errorf("items %v first %v last %v more %v seq %d, want %v %v %v false %d",
			got, r.FirstItem, r.LastItem, r.MoreItems, gotSeq, items, first, last, seq)
	}
}

func TestRangeListByPosition(t *testing.T) {
	p := rangeLog(5, time.Now()).listProp
	r, err := p.ReadByPosition(2, 2)
	wantRange(t, r, err, []byte{2, 3}, false, false, 0)
	r, err = p.ReadByPosition(4, -3) // ending at 4
	wantRange(t, r, err, []byte{2, 3, 4}, false, false, 0)
	r, err = p.ReadByPosition(2, -5)
	wantRange(t, r, err, []byte{1, 2}, true, false, 0)
	r, err = p.ReadByPosition(4, 10)
	wantRange(t, r, err, []byte{4, 5}, false, true, 0)
	r, err = p.ReadByPosition(0, 1)
	wantRange(t, r, err, nil, false, false, 0)
	r, err = p.ReadByPosition(6, -1)
	wantRange(t, r, err, nil, false, false, 0)
}

func TestRangeListBySequenceNumber(t *testing.T) {
	log := rangeLog(5, time.Now())
	log.SetBufferSize(3) // keeps the records numbered 3, 4 and 5
	p := log.listProp
	r, err := p.ReadByPosition(1, 1)
	wantRange(t, r, err, []byte{3}, true, false, 0)
	r, err = p.ReadBySequenceNumber(4, 1)
	wantRange(t, r, err, []byte{4}, false, false, 4)
	r, err = p.ReadBySequenceNumber(2, 2) // 2 is no longer held
	wantRange(t, r, err, []byte{3}, true, false, 3)
	r, err = p.ReadBySequenceNumber(5, -10)
	wantRange(t, r, err, []byte{3, 4, 5}, true, true, 3)
	r, err = p.ReadBySequenceNumber(6, 1)
	wantRange(t, r, err, nil, false, false, 0)

	log.AppendItem([]byte{6}) // numbered 6; drops 3
	r, err = p.ReadBySequenceNumber(3, 4)
	wantRange(t, r, err, []byte{4, 5, 6}, true, true, 4)
}

func TestRangeListSequenceNumberWraps(t *testing.T) {
	log := NewRangeListObject(uint16(bacnet.Trendlog), 1, "Log")
	log.listProp.lastSeq = math.MaxUint32 - 1
	for _, b := range []byte{'a', 'b', 'c'} { // numbered 2^32-1, 1, 2
		log.AppendItem([]byte{b})
	}
	p := log.listProp
	r, err := p.ReadBySequenceNumber(math.MaxUint32, 2)
	wantRange(t, r, err, []byte("ab"), true, false, math.MaxUint32)
	r, err = p.ReadBySequenceNumber(2, -2)
	wantRange(t, r, err, []byte("bc"), false, true, 1)
}

func TestRangeListByTime(t *testing.T) {
	t0 := time.Date(2026, 11, 27, 10, 0, 0, 0, time.Local)
	p := rangeLog(5, t0).listProp
	minute := func(m int) time.Time { return t0.Add(time.Duration(m) * time.Minute) }
	r, err := p.ReadByTime(minute(2), 2) // newer than 10:02
	wantRange(t, r, err, []byte{3, 4}, false, false, 3)
	r, err = p.ReadByTime(minute(3), -5) // older than 10:03
	wantRange(t, r, err, []byte{1, 2}, true, false, 1)
	r, err = p.ReadByTime(minute(4).Add(time.Second), -1)
	wantRange(t, r, err, []byte{4}, false, false, 4)
	r, err = p.ReadByTime(minute(5), 1)
	wantRange(t, r, err, nil, false, false, 0)
	r, err = p.ReadByTime(minute(1), -1)
	wantRange(t, r, err, nil, false, false, 0)
}

func TestRangeListErrors(t *testing.T) {
	p := rangeLog(2, time.Now()).listProp
	var ae *AccessError
	if _, err := p.ReadByPosition(1, 0); !errors.As(err, &ae) || ae.Code != bacnet.ParameterOutOfRange {
		t.Errorf("count 0: %v", err)
	}
	// The log buffer is read only with ReadRange.
	if _, err := p.MarshalValue(); !errors.As(err, &ae) || ae.Code != bacnet.ReadAccessDenied {
		t.Errorf("MarshalValue: %v", err)
	}
}
