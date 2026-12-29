package server

import (
	"context"
	"errors"
	"sync"
	"time"

	"github.com/tjx01/lumajar/internal/library"
)

var (
	errTasksClosed = errors.New("server is shutting down")
	errScanRunning = errors.New("scan already in progress")
)

// taskSupervisor owns the lifecycle of background maintenance, scan, backfill, and geocode tasks under one lock.
type taskSupervisor struct {
	mu              sync.Mutex
	ctx             context.Context
	cancel          context.CancelFunc
	wg              sync.WaitGroup
	closed          bool
	now             func() time.Time
	scanState       ScanStatus
	backfillRunning bool
	backfillPending bool
	geocodeRunning  bool
}

func newTaskSupervisor(now func() time.Time) *taskSupervisor {
	ctx, cancel := context.WithCancel(context.Background())
	return &taskSupervisor{
		ctx:    ctx,
		cancel: cancel,
		now:    now,
	}
}

func (t *taskSupervisor) context() context.Context {
	return t.ctx
}

func (t *taskSupervisor) close() {
	t.mu.Lock()
	t.closed = true
	if t.cancel != nil {
		t.cancel()
	}
	t.mu.Unlock()
	t.wg.Wait()
}

func (t *taskSupervisor) run(fn func(ctx context.Context)) bool {
	t.mu.Lock()
	if t.closed {
		t.mu.Unlock()
		return false
	}
	ctx := t.ctx
	t.wg.Add(1)
	t.mu.Unlock()

	go func() {
		defer t.wg.Done()
		fn(ctx)
	}()
	return true
}

func (t *taskSupervisor) getScanStatus() ScanStatus {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.scanState
}

func (t *taskSupervisor) startScan(fn func(ctx context.Context, onProgress func(library.ScanProgress)) error) (ScanStatus, error) {
	t.mu.Lock()
	if t.closed {
		t.mu.Unlock()
		return ScanStatus{}, errTasksClosed
	}
	if t.scanState.Running {
		t.mu.Unlock()
		return ScanStatus{}, errScanRunning
	}
	started := t.now().UTC().Format(time.RFC3339Nano)
	t.scanState = ScanStatus{
		Running:   true,
		StartedAt: &started,
	}
	snapshot := t.scanState
	ctx := t.ctx
	t.wg.Add(1)
	t.mu.Unlock()

	go func() {
		defer t.wg.Done()
		err := fn(ctx, func(prog library.ScanProgress) {
			t.mu.Lock()
			t.scanState.ScannedFiles = prog.ScannedFiles
			t.scanState.AddedAssets = prog.AddedAssets
			t.scanState.QueuedThumbs = prog.QueuedThumbs
			t.mu.Unlock()
		})
		finished := t.now().UTC().Format(time.RFC3339Nano)
		t.mu.Lock()
		t.scanState.Running = false
		t.scanState.FinishedAt = &finished
		if err != nil {
			t.scanState.LastError = err.Error()
		}
		t.mu.Unlock()
	}()
	return snapshot, nil
}

func (t *taskSupervisor) isGeocodeRunning() bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.geocodeRunning
}

func (t *taskSupervisor) startGeocode(fn func(ctx context.Context)) (alreadyRunning bool, err error) {
	t.mu.Lock()
	if t.geocodeRunning {
		t.mu.Unlock()
		return true, nil
	}
	if t.closed {
		t.mu.Unlock()
		return false, errTasksClosed
	}
	t.geocodeRunning = true
	ctx := t.ctx
	t.wg.Add(1)
	t.mu.Unlock()

	go func() {
		defer func() {
			t.mu.Lock()
			t.geocodeRunning = false
			t.mu.Unlock()
			t.wg.Done()
		}()
		fn(ctx)
	}()
	return false, nil
}

func (t *taskSupervisor) triggerBackfill(fn func(ctx context.Context)) {
	t.mu.Lock()
	if t.closed {
		t.mu.Unlock()
		return
	}
	if t.backfillRunning {
		t.backfillPending = true
		t.mu.Unlock()
		return
	}
	t.backfillRunning = true
	t.backfillPending = false
	ctx := t.ctx
	t.wg.Add(1)
	t.mu.Unlock()

	go func() {
		defer t.wg.Done()
		for {
			if ctx.Err() == nil {
				fn(ctx)
			}
			t.mu.Lock()
			if !t.backfillPending || ctx.Err() != nil {
				t.backfillRunning = false
				t.backfillPending = false
				t.mu.Unlock()
				return
			}
			t.backfillPending = false
			t.mu.Unlock()
		}
	}()
}
