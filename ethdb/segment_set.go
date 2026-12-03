package ethdb

import (
	"container/list"
	"context"
	"fmt"
	"sync"

	"github.com/gochain/gochain/v5/log"
)

type segmentEntry struct {
	segment Segment
	opened  bool
	refs    int
	opening bool
	openCh  chan struct{}
	openErr error
	closing bool
	closeCh chan struct{}
	removed bool
	lruElem *list.Element
}

// SegmentSet represents a set of immutable segments with bounded lazy open/close
// and per-segment reference counting so an actively read segment is never evicted
// or unmapped while in use.
type SegmentSet struct {
	mu           sync.Mutex
	cond         *sync.Cond
	maxOpenCount int
	openCount    int
	segments     map[string]*segmentEntry
	bySegment    map[Segment]*segmentEntry
	idleLRU      *list.List // front = MRU, back = LRU; only opened && refs == 0 entries
}

// NewSegmentSet returns a new instance of SegmentSet.
func NewSegmentSet(maxOpenCount int) *SegmentSet {
	if maxOpenCount < 1 {
		maxOpenCount = 1
	}

	ss := &SegmentSet{
		maxOpenCount: maxOpenCount,
		segments:     make(map[string]*segmentEntry),
		bySegment:    make(map[Segment]*segmentEntry),
		idleLRU:      list.New(),
	}
	ss.cond = sync.NewCond(&ss.mu)
	return ss
}

// Len returns the number of segments in the set.
func (ss *SegmentSet) Len() int {
	ss.mu.Lock()
	n := len(ss.segments)
	ss.mu.Unlock()
	return n
}

// OpenCount returns the number of currently open (or opening/closing) segments.
func (ss *SegmentSet) OpenCount() int {
	ss.mu.Lock()
	n := ss.openCount
	ss.mu.Unlock()
	return n
}

// Add adds s to the set.
func (ss *SegmentSet) Add(s Segment) {
	ss.mu.Lock()
	defer ss.mu.Unlock()
	e := &segmentEntry{segment: s}
	ss.segments[s.Name()] = e
	ss.bySegment[s] = e
}

// Contains returns true if name is in the set.
func (ss *SegmentSet) Contains(name string) bool {
	ss.mu.Lock()
	_, ok := ss.segments[name]
	ss.mu.Unlock()
	return ok
}

// Remove removes the segment with the given name from the set and closes it
// once no callers hold a reference.
func (ss *SegmentSet) Remove(ctx context.Context, name string) {
	ss.mu.Lock()
	e, ok := ss.segments[name]
	if !ok {
		ss.mu.Unlock()
		return
	}
	delete(ss.segments, name)
	e.removed = true

	if e.opened && e.refs == 0 && !e.closing {
		if e.lruElem != nil {
			ss.idleLRU.Remove(e.lruElem)
			e.lruElem = nil
		}
		e.opened = false
		e.closing = true
		e.closeCh = make(chan struct{})
		ss.mu.Unlock()

		if err := e.segment.Close(); err != nil {
			log.Error("Failed to close removed segment", "name", e.segment.Name(), "path", e.segment.Path(), "error", err)
		}

		ss.mu.Lock()
		e.closing = false
		close(e.closeCh)
		ss.openCount--
		delete(ss.bySegment, e.segment)
		ss.cond.Broadcast()
		ss.mu.Unlock()
		return
	}

	if !e.opened && !e.opening && !e.closing && e.refs == 0 {
		delete(ss.bySegment, e.segment)
	}
	ss.cond.Broadcast()
	ss.mu.Unlock()
}

// Acquire returns a segment by name from the set and increments its reference count.
// If the segment is unopened then it is opened before returning. If a segment
// is successfully returned then Release(s) must always be called by the caller.
func (ss *SegmentSet) Acquire(name string) (Segment, error) {
	ss.mu.Lock()
	defer ss.mu.Unlock()

	for {
		e := ss.segments[name]
		if e == nil {
			return nil, nil
		}

		// Fast path: already open.
		if e.opened {
			if e.lruElem != nil {
				ss.idleLRU.Remove(e.lruElem)
				e.lruElem = nil
			}
			e.refs++
			return e.segment, nil
		}

		// Wait if another goroutine is currently opening this segment.
		if e.opening {
			ch := e.openCh
			ss.mu.Unlock()
			<-ch
			ss.mu.Lock()
			if e.openCh == ch && !e.opened && e.openErr != nil {
				return nil, e.openErr
			}
			continue
		}

		// Wait if this segment is currently being closed/evicted.
		if e.closing {
			ch := e.closeCh
			ss.mu.Unlock()
			<-ch
			ss.mu.Lock()
			continue
		}

		// Need a free open slot. Evict an idle (refs == 0) segment if full.
		if ss.openCount >= ss.maxOpenCount {
			if ss.idleLRU.Len() > 0 {
				back := ss.idleLRU.Back()
				victim := back.Value.(*segmentEntry)
				ss.idleLRU.Remove(back)
				victim.lruElem = nil
				victim.opened = false
				victim.closing = true
				victim.closeCh = make(chan struct{})
				ss.mu.Unlock()

				closeOrPurgeSegment(victim.segment)

				ss.mu.Lock()
				victim.closing = false
				close(victim.closeCh)
				ss.openCount--
				if victim.removed {
					delete(ss.bySegment, victim.segment)
				}
				ss.cond.Broadcast()
				continue
			}
			// All maxOpenCount segments are currently actively referenced or transitioning.
			ss.cond.Wait()
			continue
		}

		// Reserve an open slot and open outside the lock.
		ss.openCount++
		e.opening = true
		e.openCh = make(chan struct{})
		e.openErr = nil
		ss.mu.Unlock()

		var err error
		if opener, ok := e.segment.(interface {
			Open() error
		}); ok {
			err = opener.Open()
		}

		ss.mu.Lock()
		e.opening = false
		e.openErr = err
		close(e.openCh)

		if err != nil {
			ss.openCount--
			if e.removed {
				delete(ss.bySegment, e.segment)
			}
			ss.cond.Broadcast()
			return nil, err
		}

		if e.removed {
			e.closing = true
			e.closeCh = make(chan struct{})
			ss.mu.Unlock()

			if cerr := e.segment.Close(); cerr != nil {
				log.Error("Failed to close removed segment", "name", e.segment.Name(), "path", e.segment.Path(), "error", cerr)
			}

			ss.mu.Lock()
			e.closing = false
			close(e.closeCh)
			ss.openCount--
			delete(ss.bySegment, e.segment)
			ss.cond.Broadcast()
			return nil, nil
		}

		e.opened = true
		e.refs = 1
		ss.cond.Broadcast()
		return e.segment, nil
	}
}

// Release decrements the reference count for a previously acquired segment.
// Once its reference count reaches zero it becomes eligible for LRU eviction.
func (ss *SegmentSet) Release(s Segment) {
	if s == nil {
		return
	}

	ss.mu.Lock()
	e, ok := ss.bySegment[s]
	if !ok || e.refs <= 0 {
		ss.mu.Unlock()
		return
	}
	e.refs--
	if e.refs > 0 {
		ss.mu.Unlock()
		return
	}

	if e.removed {
		if e.opened && !e.closing {
			e.opened = false
			e.closing = true
			e.closeCh = make(chan struct{})
			ss.mu.Unlock()

			if err := e.segment.Close(); err != nil {
				log.Error("Failed to close removed segment", "name", e.segment.Name(), "path", e.segment.Path(), "error", err)
			}

			ss.mu.Lock()
			e.closing = false
			close(e.closeCh)
			ss.openCount--
			delete(ss.bySegment, e.segment)
			ss.cond.Broadcast()
			ss.mu.Unlock()
			return
		}
		if !e.opening && !e.closing {
			delete(ss.bySegment, e.segment)
		}
		ss.cond.Broadcast()
		ss.mu.Unlock()
		return
	}

	if e.opened && e.lruElem == nil {
		e.lruElem = ss.idleLRU.PushFront(e)
	}
	ss.cond.Broadcast()
	ss.mu.Unlock()
}

// ReleaseAndClose decrements the reference count for a previously acquired segment
// and ensures it is closed (rather than returned to the idle cache) once its
// reference count reaches zero. Use this when the caller may have closed or
// invalidated the segment (e.g. on a failed uncompaction).
func (ss *SegmentSet) ReleaseAndClose(s Segment) {
	if s == nil {
		return
	}

	ss.mu.Lock()
	e, ok := ss.bySegment[s]
	if !ok || e.refs <= 0 {
		ss.mu.Unlock()
		return
	}
	e.refs--
	if e.refs > 0 {
		ss.mu.Unlock()
		return
	}

	if e.opened && !e.closing {
		if e.lruElem != nil {
			ss.idleLRU.Remove(e.lruElem)
			e.lruElem = nil
		}
		e.opened = false
		e.closing = true
		e.closeCh = make(chan struct{})
		ss.mu.Unlock()

		if err := e.segment.Close(); err != nil {
			log.Error("Failed to close released segment", "name", e.segment.Name(), "path", e.segment.Path(), "error", err)
		}

		ss.mu.Lock()
		e.closing = false
		close(e.closeCh)
		ss.openCount--
		if e.removed {
			delete(ss.bySegment, e.segment)
		}
		ss.cond.Broadcast()
		ss.mu.Unlock()
		return
	}
	if e.removed && !e.opening && !e.closing {
		delete(ss.bySegment, e.segment)
	}
	ss.cond.Broadcast()
	ss.mu.Unlock()
}

func closeOrPurgeSegment(s Segment) {
	var err error
	var action string
	switch s := s.(type) {
	case interface {
		Segment
		Purge() error
	}:
		log.Info("Purge local segment", "name", s.Name(), "path", s.Path())
		err = s.Purge()
		action = "purge"
	default:
		err = s.Close()
		action = "close"
	}
	if err != nil {
		log.Error(fmt.Sprintf("Failed to %s segment", action), "name", s.Name(), "path", s.Path(), "error", err)
	}
}

func (ss *SegmentSet) Close() error {
	ss.mu.Lock()
	var toClose []*segmentEntry
	for name, e := range ss.segments {
		delete(ss.segments, name)
		e.removed = true
		if e.opened && e.refs == 0 && !e.closing {
			if e.lruElem != nil {
				ss.idleLRU.Remove(e.lruElem)
				e.lruElem = nil
			}
			e.opened = false
			e.closing = true
			e.closeCh = make(chan struct{})
			toClose = append(toClose, e)
		} else if !e.opened && !e.opening && !e.closing && e.refs == 0 {
			delete(ss.bySegment, e.segment)
		}
	}
	ss.cond.Broadcast()
	ss.mu.Unlock()

	for _, e := range toClose {
		closeOrPurgeSegment(e.segment)
	}

	if len(toClose) > 0 {
		ss.mu.Lock()
		for _, e := range toClose {
			e.closing = false
			close(e.closeCh)
			ss.openCount--
			delete(ss.bySegment, e.segment)
		}
		ss.cond.Broadcast()
		ss.mu.Unlock()
	}
	return nil
}

// Slice returns a slice of all segments.
func (ss *SegmentSet) Slice() []Segment {
	ss.mu.Lock()
	a := make([]Segment, 0, len(ss.segments))
	for _, e := range ss.segments {
		a = append(a, e.segment)
	}
	ss.mu.Unlock()
	SortSegments(a)
	return a
}
