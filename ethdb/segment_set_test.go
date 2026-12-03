package ethdb_test

import (
	"fmt"
	"os"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gochain/gochain/v5/common"
	"github.com/gochain/gochain/v5/ethdb"
	"github.com/gochain/gochain/v5/ethdb/mock"
)

func TestSegmentSet_AcquireRelease(t *testing.T) {
	segment0 := &purgeableSegment{Segment: &mock.Segment{
		PathFunc: func() string { return "/path/to/0000" },
		NameFunc: func() string { return "0000" },
	}}
	segment1 := &purgeableSegment{Segment: &mock.Segment{
		PathFunc: func() string { return "/path/to/0001" },
		NameFunc: func() string { return "0001" },
	}}
	segment2 := &purgeableSegment{Segment: &mock.Segment{
		PathFunc: func() string { return "/path/to/0002" },
		NameFunc: func() string { return "0002" },
	}}

	ss := ethdb.NewSegmentSet(2)
	ss.Add(segment0)
	ss.Add(segment1)
	ss.Add(segment2)

	// Ensure segments are not yet open.
	if segment0.isOpened() {
		t.Fatal("expected unopen(0)")
	} else if segment1.isOpened() {
		t.Fatal("expected unopen(1)")
	} else if segment2.isOpened() {
		t.Fatal("expected unopen(2)")
	}

	// Acquire two segments.
	s0, err := ss.Acquire("0000")
	if err != nil {
		t.Fatal(err)
	} else if s0 != segment0 {
		t.Fatal("unexpected segment(0)")
	}

	s1, err := ss.Acquire("0001")
	if err != nil {
		t.Fatal(err)
	} else if s1 != segment1 {
		t.Fatal("unexpected segment(1)")
	}

	// Ensure only first two segments are open.
	if !segment0.isOpened() {
		t.Fatal("expected open(0)")
	} else if !segment1.isOpened() {
		t.Fatal("expected open(1)")
	} else if segment2.isOpened() {
		t.Fatal("expected unopen(2)")
	}

	// Attempt to acquire a third segment while both slots are actively referenced. Should block.
	acquired := make(chan ethdb.Segment, 1)
	errCh := make(chan error, 1)
	go func() {
		s, err := ss.Acquire("0002")
		if err != nil {
			errCh <- err
			return
		}
		acquired <- s
	}()

	// Wait momentarily for goroutine to attempt acquisition.
	time.Sleep(100 * time.Millisecond)

	// Ensure third segment not acquired yet.
	select {
	case <-acquired:
		t.Fatal("unexpected acquisition(2)")
	case err := <-errCh:
		t.Fatal(err)
	default:
	}

	// Release segment 0 so it becomes idle and eligible for eviction.
	ss.Release(s0)

	// Wait for acquisition to complete.
	var s2 ethdb.Segment
	select {
	case err := <-errCh:
		t.Fatal(err)
	case s2 = <-acquired:
		if s2 != segment2 {
			t.Fatal("unexpected segment(2)")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for acquisition(2)")
	}

	// Ensure only released segment 0 was purged (segment 1 is still referenced!).
	if !segment0.isPurged() {
		t.Fatal("expected purge(0)")
	} else if segment1.isPurged() {
		t.Fatal("unexpected purge(1)")
	} else if segment2.isPurged() {
		t.Fatal("unexpected purge(2)")
	}

	ss.Release(s1)
	ss.Release(s2)
}

// TestSegmentSet_NoEvictWhileInUse reproduces the exact race that caused
// use-after-unmap SIGSEGVs: segment0 is acquired first (oldest), segment1 is
// acquired and released, then segment2 is acquired. Segment0 must NOT be evicted
// while still referenced; segment1 (the idle one) must be evicted instead.
func TestSegmentSet_NoEvictWhileInUse(t *testing.T) {
	segment0 := &purgeableSegment{Segment: &mock.Segment{
		PathFunc: func() string { return "/path/to/0000" },
		NameFunc: func() string { return "0000" },
	}}
	segment1 := &purgeableSegment{Segment: &mock.Segment{
		PathFunc: func() string { return "/path/to/0001" },
		NameFunc: func() string { return "0001" },
	}}
	segment2 := &purgeableSegment{Segment: &mock.Segment{
		PathFunc: func() string { return "/path/to/0002" },
		NameFunc: func() string { return "0002" },
	}}

	ss := ethdb.NewSegmentSet(2)
	ss.Add(segment0)
	ss.Add(segment1)
	ss.Add(segment2)

	s0, err := ss.Acquire("0000")
	if err != nil {
		t.Fatal(err)
	}
	s1, err := ss.Acquire("0001")
	if err != nil {
		t.Fatal(err)
	}
	// Release s1 while s0 is still held.
	ss.Release(s1)

	// Acquire s2: must evict idle s1, NOT active s0.
	s2, err := ss.Acquire("0002")
	if err != nil {
		t.Fatal(err)
	}

	if segment0.isPurged() {
		t.Fatal("segment0 was evicted while still actively referenced")
	}
	if !segment1.isPurged() {
		t.Fatal("expected idle segment1 to be evicted")
	}

	ss.Release(s0)
	ss.Release(s2)
}

// TestSegmentSet_ConcurrentAcquireOpensOnce verifies that concurrent Acquire calls
// for the same closed segment only invoke Open() once (no FD/mmap leak).
func TestSegmentSet_ConcurrentAcquireOpensOnce(t *testing.T) {
	seg := &purgeableSegment{
		Segment: &mock.Segment{
			PathFunc: func() string { return "/path/to/0000" },
			NameFunc: func() string { return "0000" },
		},
		openDelay: 20 * time.Millisecond,
	}

	ss := ethdb.NewSegmentSet(2)
	ss.Add(seg)

	const workers = 32
	var wg sync.WaitGroup
	wg.Add(workers)
	for i := 0; i < workers; i++ {
		go func() {
			defer wg.Done()
			s, err := ss.Acquire("0000")
			if err != nil {
				t.Errorf("Acquire failed: %v", err)
				return
			}
			defer ss.Release(s)
		}()
	}
	wg.Wait()

	if got := atomic.LoadInt64(&seg.openCalls); got != 1 {
		t.Fatalf("expected Open() to be called once, got %d", got)
	}
	if got := ss.OpenCount(); got != 1 {
		t.Fatalf("expected OpenCount=1, got %d", got)
	}
}

func TestSegmentSet_ReleaseAndCloseReopensOnNextAcquire(t *testing.T) {
	seg := &purgeableSegment{Segment: &mock.Segment{
		PathFunc:  func() string { return "/path/to/0000" },
		NameFunc:  func() string { return "0000" },
		CloseFunc: func() error { return nil },
	}}
	ss := ethdb.NewSegmentSet(2)
	ss.Add(seg)

	s, err := ss.Acquire("0000")
	if err != nil {
		t.Fatal(err)
	}
	ss.ReleaseAndClose(s)

	if got := ss.OpenCount(); got != 0 {
		t.Fatalf("expected OpenCount=0 after ReleaseAndClose, got %d", got)
	}

	s2, err := ss.Acquire("0000")
	if err != nil {
		t.Fatal(err)
	}
	defer ss.Release(s2)

	if got := atomic.LoadInt64(&seg.openCalls); got != 2 {
		t.Fatalf("expected Open() to be called again after ReleaseAndClose, got %d", got)
	}
}

// TestTable_ConcurrentFileSegmentReads tests real mmapped FileSegments under
// heavy concurrent read pressure with a tight MaxOpenSegmentCount to verify
// lazy startup (0 open at boot), no SIGSEGV on eviction, and bounded open count.
func TestTable_ConcurrentFileSegmentReads(t *testing.T) {
	dir := MustTempDir()
	defer os.RemoveAll(dir)

	const numSegments = 16
	const partitionSize = 100

	tbl := ethdb.NewTable("test", dir, ethdb.NewBlockNumberPartitioner(partitionSize))
	tbl.MinCompactionAge = 0
	tbl.MinMutableSegmentCount = 1
	tbl.MaxOpenSegmentCount = 3
	if err := tbl.Open(); err != nil {
		t.Fatal(err)
	}

	for i := uint64(0); i < numSegments; i++ {
		key := numHashKey('r', i*partitionSize+1, common.Hash{})
		val := []byte(fmt.Sprintf("val-%d", i))
		if err := tbl.Put(key, val); err != nil {
			t.Fatal(err)
		}
	}
	if err := tbl.Compact(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := tbl.Close(); err != nil {
		t.Fatal(err)
	}

	// Reopen table and ensure FileSegments are NOT eagerly opened/mmapped at startup.
	tbl2 := ethdb.NewTable("test", dir, ethdb.NewBlockNumberPartitioner(partitionSize))
	tbl2.MinMutableSegmentCount = 1
	tbl2.MaxOpenSegmentCount = 3
	if err := tbl2.Open(); err != nil {
		t.Fatal(err)
	}
	defer tbl2.Close()
	for _, seg := range tbl2.SegmentSlice() {
		if fs, ok := seg.(*ethdb.FileSegment); ok && fs.Data() != nil {
			t.Fatalf("expected FileSegment %s to remain unopened at startup", fs.Name())
		}
	}

	// Concurrent reads across all compacted FileSegments forcing heavy eviction.
	const goroutines = 16
	const iters = 200
	var wg sync.WaitGroup
	wg.Add(goroutines)
	for g := 0; g < goroutines; g++ {
		go func(id int) {
			defer wg.Done()
			for j := 0; j < iters; j++ {
				segIdx := uint64((id + j) % numSegments)
				key := numHashKey('r', segIdx*partitionSize+1, common.Hash{})
				want := fmt.Sprintf("val-%d", segIdx)
				got, err := tbl2.Get(key)
				if err != nil {
					t.Errorf("Get(%d) failed: %v", segIdx, err)
					return
				}
				if string(got) != want {
					t.Errorf("Get(%d) = %q, want %q", segIdx, got, want)
					return
				}
			}
		}(g)
	}
	wg.Wait()
}

type purgeableSegment struct {
	ethdb.Segment
	openDelay time.Duration
	openCalls int64
	opened    int32
	purged    int32
}

func (s *purgeableSegment) Open() error {
	if s.openDelay > 0 {
		time.Sleep(s.openDelay)
	}
	atomic.AddInt64(&s.openCalls, 1)
	atomic.StoreInt32(&s.opened, 1)
	return nil
}

func (s *purgeableSegment) Purge() error {
	atomic.StoreInt32(&s.purged, 1)
	return nil
}

func (s *purgeableSegment) isOpened() bool {
	return atomic.LoadInt32(&s.opened) == 1
}

func (s *purgeableSegment) isPurged() bool {
	return atomic.LoadInt32(&s.purged) == 1
}
