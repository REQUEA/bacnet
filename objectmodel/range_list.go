package objectmodel

import (
	"fmt"
	"slices"
	"sync"
	"time"

	"github.com/REQUEA/bacnet"
)

// RangeListObject is a BACnet object whose Log_Buffer property stores an
// ordered list of records, each raw application-tagged bytes, and is read
// with ReadRange (ASHRAE 135, 15.8). It has none of the other properties of a
// Trend Log: use TrendLog for one.
type RangeListObject struct {
	*ObjectBase
	listProp *RangeListProperty
}

func NewRangeListObject(objType uint16, instance uint32, name string) *RangeListObject {
	lp := &RangeListProperty{now: time.Now}
	o := &RangeListObject{
		ObjectBase: NewObjectBase(bacnet.ObjectType(objType), instance, name),
		listProp:   lp,
	}
	o.properties[bacnet.LogBuffer] = lp
	return o
}

// AppendItem appends a copy of a raw application-tagged record, stamped with
// the current time. It may be called while ReadRange requests read the list.
func (o *RangeListObject) AppendItem(item []byte) {
	o.listProp.append(o.listProp.now(), item)
}

// AppendRecord appends a copy of a raw application-tagged record with the
// time it was taken, which ReadRange by time compares to its reference time.
// Records are expected in time order.
func (o *RangeListObject) AppendRecord(at time.Time, item []byte) {
	o.listProp.append(at, item)
}

// SetBufferSize limits the list to size records, dropping the oldest when a
// record is appended to a full list; 0 means no limit. Sequence numbers keep
// counting, so a dropped record's number is never reused.
func (o *RangeListObject) SetBufferSize(size int) {
	p := o.listProp
	p.mu.Lock()
	defer p.mu.Unlock()
	p.size = size
	p.trim()
}

// rangeRecord is a record of a RangeListProperty.
type rangeRecord struct {
	seq  uint32
	at   time.Time
	data []byte
}

// RangeListProperty is a Property that implements RangeProperty. Records are
// only appended, and never changed once in the list: readers get a slice of
// the list taken under the lock, with its capacity clipped so that an append
// to the list cannot write into it.
//
// Each record has a sequence number: the first record appended is 1, and each
// record appended after it the next number, 0 being skipped when the counter
// wraps (as Total_Record_Count of a Trend Log, ASHRAE 135, 12.25).
type RangeListProperty struct {
	mu      sync.RWMutex
	records []rangeRecord
	lastSeq uint32
	size    int
	now     func() time.Time
}

func (p *RangeListProperty) append(at time.Time, item []byte) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.lastSeq++
	if p.lastSeq == 0 {
		p.lastSeq = 1
	}
	p.records = append(p.records, rangeRecord{seq: p.lastSeq, at: at, data: slices.Clone(item)})
	p.trim()
}

// count returns the number of records in the list.
func (p *RangeListProperty) count() int {
	p.mu.RLock()
	defer p.mu.RUnlock()
	return len(p.records)
}

// total returns the sequence number of the last record appended, 0 if none
// was.
func (p *RangeListProperty) total() uint32 {
	p.mu.RLock()
	defer p.mu.RUnlock()
	return p.lastSeq
}

// purge removes every record. Sequence numbers keep counting.
func (p *RangeListProperty) purge() {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.records = nil
}

// trim drops the oldest records beyond the buffer size. p.mu is held.
// dropOldest removes the oldest record, if any.
func (p *RangeListProperty) dropOldest() {
	p.mu.Lock()
	defer p.mu.Unlock()
	if len(p.records) > 0 {
		p.records = slices.Clone(p.records[1:])
	}
}

func (p *RangeListProperty) trim() {
	if p.size > 0 && len(p.records) > p.size {
		p.records = slices.Clone(p.records[len(p.records)-p.size:])
	}
}

// snapshot returns the records in the list now.
func (p *RangeListProperty) snapshot() []rangeRecord {
	p.mu.RLock()
	defer p.mu.RUnlock()
	return slices.Clip(p.records)
}

// GetValue returns the records' data, oldest first.
func (p *RangeListProperty) GetValue() any {
	records := p.snapshot()
	items := make([][]byte, len(records))
	for i, r := range records {
		items[i] = r.data
	}
	return items
}

func (p *RangeListProperty) IsWritable() bool   { return false }
func (p *RangeListProperty) SetValue(any) error { return fmt.Errorf("read-only") }

// MarshalValue refuses to read the list: a log buffer is read only with
// ReadRange (ASHRAE 135, 12.25.15).
func (p *RangeListProperty) MarshalValue() ([]byte, error) {
	return nil, NewAccessError(bacnet.PropertyError, bacnet.ReadAccessDenied, nil)
}

func (p *RangeListProperty) UnmarshalValue([]byte) error {
	return NewAccessError(bacnet.PropertyError, bacnet.WriteAccessDenied, nil)
}

// ReadByPosition returns the |count| records starting at position ref if
// count is positive, ending at it if count is negative; positions start at 1
// with the oldest record. A position outside the list selects nothing.
func (p *RangeListProperty) ReadByPosition(ref uint32, count int32) (*RangeReadResult, error) {
	if count == 0 {
		return nil, errZeroCount
	}
	records := p.snapshot()
	if ref < 1 || uint64(ref) > uint64(len(records)) {
		return &RangeReadResult{}, nil
	}
	return selectRecords(records, int(ref)-1, count, false), nil
}

// ReadBySequenceNumber returns the records whose sequence numbers are the
// |count| numbers starting at ref if count is positive, ending at it if
// count is negative; those the list no longer holds, or does not hold yet,
// are left out.
func (p *RangeListProperty) ReadBySequenceNumber(ref uint32, count int32) (*RangeReadResult, error) {
	if count == 0 {
		return nil, errZeroCount
	}
	records := p.snapshot()
	n := uint64(abs(count))
	first, last := -1, -1
	for i, r := range records {
		var in bool
		if count > 0 {
			in = uint64(seqDistance(ref, r.seq)) < n
		} else {
			in = uint64(seqDistance(r.seq, ref)) < n
		}
		if in {
			if first < 0 {
				first = i
			}
			last = i
		}
	}
	if first < 0 {
		return &RangeReadResult{}, nil
	}
	return result(records, first, last+1, true), nil
}

// ReadByTime returns, if count is positive, the count records starting with
// the first one newer than ref; if count is negative, the |count| records
// ending with the last one older than ref.
func (p *RangeListProperty) ReadByTime(ref time.Time, count int32) (*RangeReadResult, error) {
	if count == 0 {
		return nil, errZeroCount
	}
	records := p.snapshot()
	if count > 0 {
		for i, r := range records {
			if r.at.After(ref) {
				return selectRecords(records, i, count, true), nil
			}
		}
	} else {
		for i := len(records) - 1; i >= 0; i-- {
			if records[i].at.Before(ref) {
				return selectRecords(records, i, count, true), nil
			}
		}
	}
	return &RangeReadResult{}, nil
}

var errZeroCount = NewAccessError(bacnet.ServicesError, bacnet.ParameterOutOfRange, fmt.Errorf("count of zero"))

// selectRecords returns the |count| records starting at index i if count is
// positive, ending at it if count is negative, as many as there are.
func selectRecords(records []rangeRecord, i int, count int32, withSeq bool) *RangeReadResult {
	if count > 0 {
		return result(records, i, min(i+int(count), len(records)), withSeq)
	}
	return result(records, max(i+int(count)+1, 0), i+1, withSeq)
}

// result returns records[start:end] with its flags, and the sequence number
// of the first record if withSeq.
func result(records []rangeRecord, start, end int, withSeq bool) *RangeReadResult {
	r := &RangeReadResult{
		FirstItem: start == 0,
		LastItem:  end == len(records),
	}
	for _, rec := range records[start:end] {
		r.Items = append(r.Items, rec.data)
	}
	if withSeq {
		seq := records[start].seq
		r.FirstSequenceNumber = &seq
	}
	return r
}

// seqDistance returns how many records after from the record numbered to
// comes, sequence numbers skipping 0 when they wrap.
func seqDistance(from, to uint32) uint32 {
	d := to - from
	if to < from {
		d-- // 0 is skipped
	}
	return d
}

func abs(v int32) uint32 {
	if v < 0 {
		return uint32(-int64(v)) //nolint:gosec // at most 2^31
	}
	return uint32(v)
}
