package check

import (
	"context"
	"errors"
	"io"
	"os"
	"testing"
	"time"
)

func TestRelease(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	ready := make(chan struct{})
	done := make(chan error, 1)
	go func() {
		done <- supervise(ctx, ready, func(in, out *os.File) error {
			if _, err := out.WriteString("R"); err != nil {
				return err
			}
			var b [1]byte
			if _, err := in.Read(b[:]); err != io.EOF {
				return errors.New("expected EOF on release")
			}
			return nil
		})
	}()
	select {
	case <-ready:
	case err := <-done:
		t.Fatalf("early exit: %v", err)
	case <-ctx.Done():
		t.Fatal("no readiness")
	}
	cancel()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}

func TestLaunchFailure(t *testing.T) {
	failure := errors.New("launch failed")
	ready := make(chan struct{})
	err := supervise(t.Context(), ready, func(in, out *os.File) error { return failure })
	if !errors.Is(err, failure) {
		t.Fatal(err)
	}
	select {
	case <-ready:
		t.Fatal("false ready")
	default:
	}
}

func TestBadMarker(t *testing.T) {
	ready := make(chan struct{})
	err := supervise(t.Context(), ready, func(in, out *os.File) error {
		if _, err := out.WriteString("X"); err != nil {
			return err
		}
		_, err := io.Copy(io.Discard, in)
		return err
	})
	if err == nil {
		t.Fatal("bad readiness marker accepted")
	}
	select {
	case <-ready:
		t.Fatal("false ready")
	default:
	}
}

func TestExternalExit(t *testing.T) {
	ready := make(chan struct{})
	err := supervise(t.Context(), ready, func(in, out *os.File) error {
		if _, err := out.WriteString("R"); err != nil {
			return err
		}
		<-ready
		return nil
	})
	if err == nil {
		t.Fatal("unexpected exit ignored")
	}
}
