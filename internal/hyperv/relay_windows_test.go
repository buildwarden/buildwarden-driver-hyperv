//go:build windows

package hyperv

import (
	"context"
	"errors"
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

// Hyper-V does not close a VM's serial port when the VM goes off, it
// disconnects it: a read that waits then, and one made after, is at the
// console's end, not at an error that would call relay.log not whole.
func TestOpenPipeOfAVMTurnedOff(t *testing.T) {
	const pipe = `\\.\pipe\warden-driver-hyperv-test-disconnect`
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	l, err := winio.ListenPipe(pipe, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = l.Close() }()
	const said = "last words\n"
	read, served := make(chan struct{}), make(chan error, 1)
	go func() {
		served <- func() error {
			c, err := l.Accept()
			if err != nil {
				return err
			}
			defer func() { _ = c.Close() }()
			if _, err := io.WriteString(c, said); err != nil {
				return err
			}
			// A disconnect drops what nobody has read yet.
			<-read
			time.Sleep(50 * time.Millisecond)
			p, ok := c.(winio.PipeConn)
			if !ok {
				return errors.New("the server's end cannot disconnect")
			}
			return p.Disconnect()
		}()
	}()
	r, err := openPipe(ctx, pipe)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = r.Close() }()
	b := make([]byte, len(said))
	_, err = io.ReadFull(r, b)
	close(read)
	if err != nil || string(b) != said {
		t.Fatalf("read %q, %v", b, err)
	}
	for _, when := range []string{"waiting", "after"} {
		if n, err := r.Read(b); n != 0 || err != io.EOF {
			t.Errorf("a read %s the disconnect: %d, %v", when, n, err)
		}
	}
	if err := <-served; err != nil {
		t.Error(err)
	}
}
