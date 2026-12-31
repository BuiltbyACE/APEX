package edge

import (
	"context"
	"log/slog"
	"time"
)

// StartDeadlineWorker runs a synchronous startup catch-up sweep and then sweeps
// due deadlines on the given interval until ctx is cancelled. When interval <= 0
// the worker is disabled and returns an already-closed done channel.
func (s *Server) StartDeadlineWorker(ctx context.Context, interval time.Duration) (<-chan struct{}, error) {
	if interval <= 0 {
		ch := make(chan struct{})
		close(ch)
		return ch, nil
	}
	if _, err := s.Service.ProcessDueDeadlines(ctx); err != nil {
		return nil, err
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				if _, err := s.Service.ProcessDueDeadlines(ctx); err != nil {
					slog.Warn("deadline sweep failed", "error", err)
				}
			}
		}
	}()
	return done, nil
}
