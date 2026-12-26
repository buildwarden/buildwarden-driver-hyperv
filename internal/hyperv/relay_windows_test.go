//go:build windows

package hyperv

import (
	"context"
	"io"
	"testing"
	"time"

	"github.com/Microsoft/go-winio"
)

// The host's own size is read, and is one a relay VM fits in.
func TestReadHostLimits(t *testing.T) {
	l, err := readHostLimits()
	if err != nil || l.cpus < 1 || l.memoryMiB < 512 {
		t.Errorf("%+v, %v", l, err)
	}
}

// A pipe that does not exist is an error at once, so the caller can look
// again; one that does is read to the end its server makes, and closing it
// ends a read that waits.
func TestOpenPipe(t *testing.T) {
	const pipe = `\\.\pipe\warden-driver-hyperv-test-console`
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if _, err := openPipe(ctx, pipe); err == nil || ctx.Err() != nil {
		t.Fatalf("no pipe: %v", err)
	}
	l, err := winio.ListenPipe(pipe, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = l.Close() }()
	go func() {
		if c, err := l.Accept(); err == nil {
			_, _ = c.Write([]byte("first line\n"))
			_ = c.Close()
		}
		_, _ = l.Accept()
	}()
	r, err := openPipe(ctx, pipe)
	if err != nil {
		t.Fatal(err)
	}
	if b, err := io.ReadAll(r); err != nil || string(b) != "first line\n" {
		t.Errorf("read %q, %v", b, err)
	}
	_ = r.Close()
	if r, err = openPipe(ctx, pipe); err != nil {
		t.Fatal(err)
	}
	time.AfterFunc(50*time.Millisecond, func() { _ = r.Close() })
	if _, err := r.Read(make([]byte, 1)); err == nil {
		t.Error("a read outlived its pipe's close")
	}
}
