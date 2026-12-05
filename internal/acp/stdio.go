package acp

import (
	"bufio"
	"context"
	"io"
	"sync"
)

type lineReader struct{ r *bufio.Reader }

func (r *lineReader) ReadMessage() ([]byte, error) { return r.r.ReadBytes('\n') }

type lineWriter struct {
	w  io.Writer
	mu sync.Mutex
}

func (w *lineWriter) WriteMessage(b []byte) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	_, e := w.w.Write(append(b, '\n'))
	return e
}
func ServeStdio(ctx context.Context, in io.Reader, out io.Writer, h Handler) error {
	if closer, ok := h.(interface{ Close() error }); ok {
		defer closer.Close()
	}
	lr := &lineReader{bufio.NewReader(in)}
	lw := &lineWriter{w: out}
	c := NewConn(lr, lw, nil)
	c.SetHandler(h)
	return c.Serve(ctx)
}
