package recorder

import (
	"bytes"
	"context"
	"errors"
	"io"
	"testing"
	"time"
)

func TestPCMStreamBoundaries(t *testing.T) {
	r := New()
	defer r.Close()
	r.ready = true
	r.ring.Write(bytes.Repeat([]byte{9}, 100))
	if err := r.Start(); err != nil {
		t.Fatal(err)
	}
	s, err := r.Stream()
	if err != nil {
		t.Fatal(err)
	}
	r.ring.Write(bytes.Repeat([]byte{1}, 6400))
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	frame, err := s.Next(ctx)
	if err != nil || !bytes.Equal(frame, bytes.Repeat([]byte{1}, 6400)) {
		t.Fatal("incorrect first frame", err)
	}
	r.ring.Write(bytes.Repeat([]byte{2}, 200))
	if _, err := r.Stop(); err != nil {
		t.Fatal(err)
	}
	if err := r.Start(); err != nil {
		t.Fatal(err)
	}
	r.ring.Write(bytes.Repeat([]byte{3}, 6400))
	frame, err = s.Next(ctx)
	if err != nil || !bytes.Equal(frame, bytes.Repeat([]byte{2}, 200)) {
		t.Fatal("stream crossed stop boundary", err)
	}
	if _, err = s.Next(ctx); err != io.EOF {
		t.Fatal("missing EOF", err)
	}
	if _, err = r.Stop(); err != nil {
		t.Fatal(err)
	}
}

func TestPCMStreamCancellationAndClose(t *testing.T) {
	r := New()
	r.ready = true
	defer r.Close()
	_ = r.Start()
	s, err := r.Stream()
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err = s.Next(ctx); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	r.Close()
	if _, err = s.Next(context.Background()); err != io.EOF {
		t.Fatal(err)
	}
}

func TestPCMStreamRejectsOverwrittenData(t *testing.T) {
	r := New()
	defer r.Close()
	r.ready = true
	r.ring = NewRing(6400)
	_ = r.Start()
	s, err := r.Stream()
	if err != nil {
		t.Fatal(err)
	}
	r.ring.Write(make([]byte, 6400))
	r.ring.Write(make([]byte, 2))
	if _, err = s.Next(context.Background()); err == nil {
		t.Fatal("overwritten data accepted")
	}
}
