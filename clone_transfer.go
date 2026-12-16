package gitops

import (
	"io"
	"sync"
	"time"

	gitfilesystem "github.com/go-git/go-git/v5/storage/filesystem"
)

// Count bytes accepted by the pack writer rather than remote compression output.
type cloneTransferStorage struct {
	*gitfilesystem.Storage
	request CloneRequest
}

func (s *cloneTransferStorage) PackfileWriter() (io.WriteCloser, error) {
	w, err := s.Storage.PackfileWriter()
	if err != nil {
		return nil, err
	}
	now := time.Now()
	return &cloneTransferWriter{WriteCloser: w, request: s.request, started: now, last: now}, nil
}

type cloneTransferWriter struct {
	io.WriteCloser
	request       CloneRequest
	started, last time.Time
	bytes         int64
}

func (w *cloneTransferWriter) report(phase string) {
	elapsed := time.Since(w.started)
	rate := int64(0)
	if elapsed > 0 {
		rate = int64(float64(w.bytes) / elapsed.Seconds())
	}
	if w.request.OnProgress != nil {
		w.request.OnProgress(ProgressEvent{Engine: "go-git", Phase: phase, BytesReceived: w.bytes, BytesPerSecond: rate, Elapsed: elapsed})
	}
	if w.request.OnEvent != nil {
		w.request.OnEvent(OperationEvent{Kind: EventProgress, Operation: "clone", Engine: "go-git", Phase: phase, At: time.Now().UTC(), BytesReceived: w.bytes, BytesPerSecond: rate, Elapsed: elapsed})
	}
}

func (w *cloneTransferWriter) Write(p []byte) (int, error) {
	n, err := w.WriteCloser.Write(p)
	w.bytes += int64(n)
	if time.Since(w.last) >= time.Second {
		w.report("receiving_pack")
		w.last = time.Now()
	}
	return n, err
}

func (w *cloneTransferWriter) Close() error {
	w.report("receiving_pack")
	// The pack writer indexes concurrently; Close waits for its final index.
	w.report("finalizing_pack_index")
	done := make(chan struct{})
	var joined sync.WaitGroup
	joined.Add(1)
	go func() {
		defer joined.Done()
		ticker := time.NewTicker(5 * time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-done:
				return
			case <-ticker.C:
				w.report("finalizing_pack_index")
			}
		}
	}()
	err := w.WriteCloser.Close()
	close(done)
	joined.Wait()
	return err
}
