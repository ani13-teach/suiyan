package recorder

import (
	"context"
	"errors"
	"io"
	"sync"
	"time"
)

// PCMStream has one reader and a fixed end boundary once recording stops.
type PCMStream struct {
	mu     sync.Mutex
	ring   *Ring
	cursor uint64
	end    uint64
	ended  bool
}

// Stream reads only the current recording; a later Start cannot extend this stream.
func (r *Recorder) Stream() (*PCMStream, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.closed || !r.recording || r.stream != nil {
		return nil, errors.New("recording stream is unavailable")
	}
	s := &PCMStream{ring: r.ring, cursor: r.startMark}
	r.stream = s
	return s, nil
}

func (s *PCMStream) finish(end uint64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.ended {
		s.end, s.ended = end, true
	}
}

// Next returns a 200 ms frame, or the remaining tail after Stop.
func (s *PCMStream) Next(ctx context.Context) ([]byte, error) {
	ticker := time.NewTicker(20 * time.Millisecond)
	defer ticker.Stop()
	for {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		s.mu.Lock()
		s.ring.mu.Lock()
		end := s.ring.total
		if s.ended {
			end = s.end
		}
		if s.ring.total-s.cursor > uint64(len(s.ring.buf)) {
			s.ring.mu.Unlock()
			s.mu.Unlock()
			return nil, errors.New("recording stream buffer overwritten")
		}
		available := end - s.cursor
		if available >= 6400 || s.ended {
			if available == 0 {
				s.ring.mu.Unlock()
				s.mu.Unlock()
				return nil, io.EOF
			}
			n := min(available, uint64(6400))
			out := make([]byte, int(n))
			pos := int(s.cursor % uint64(len(s.ring.buf)))
			first := copy(out, s.ring.buf[pos:])
			copy(out[first:], s.ring.buf[:])
			s.cursor += n
			s.ring.mu.Unlock()
			s.mu.Unlock()
			return out, nil
		}
		s.ring.mu.Unlock()
		s.mu.Unlock()
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-ticker.C:
		}
	}
}
