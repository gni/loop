package sse

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"strings"
)

const MaxEventBytes = 8 << 20

type Event struct {
	Name string
	Data string
	ID   string
}

type ctxReader struct {
	r   io.Reader
	ctx context.Context
}

func (c *ctxReader) Read(p []byte) (int, error) {
	if c.ctx != nil {
		if err := c.ctx.Err(); err != nil {
			return 0, err
		}
	}
	n, err := c.r.Read(p)
	if c.ctx != nil {
		if cerr := c.ctx.Err(); cerr != nil {
			return 0, cerr
		}
	}
	return n, err
}

type Reader struct {
	br         *bufio.Reader
	source     *ctxReader
	closer     io.Closer
	OnActivity func()
	remaining  int64
	limited    bool
}

// NewLimitedReader bounds one finite response, including comments and metadata.
// Long-lived event subscriptions should use NewReader instead.
func NewLimitedReader(input io.Reader, maxBytes int64) *Reader {
	r := NewReader(input)
	r.remaining, r.limited = maxBytes, true
	return r
}

func NewReader(input io.Reader) *Reader {
	source := &ctxReader{r: input}
	closer, _ := input.(io.Closer)
	return &Reader{br: bufio.NewReaderSize(source, 32<<10), source: source, closer: closer}
}

// readLine reads one LF-delimited line via bufio.Reader, safely handling lines
// larger than 64 KiB while enforcing MaxEventBytes and any response byte cap.
func (r *Reader) readLine() (string, error) {
	var buf bytes.Buffer
	for {
		frag, err := r.br.ReadSlice('\n')
		if len(frag) > 0 {
			if r.limited {
				r.remaining -= int64(len(frag))
				if r.remaining < 0 {
					return "", fmt.Errorf("SSE response exceeds byte limit")
				}
			}
			if buf.Len()+len(frag) > MaxEventBytes+2 {
				return "", fmt.Errorf("SSE line exceeds 8 MiB")
			}
			buf.Write(frag)
		}
		if errors.Is(err, bufio.ErrBufferFull) {
			continue
		}
		if err != nil {
			if errors.Is(err, io.EOF) && buf.Len() > 0 {
				return trimLineEnding(buf.String()), nil
			}
			return "", err
		}
		return trimLineEnding(buf.String()), nil
	}
}

func trimLineEnding(s string) string {
	s = strings.TrimSuffix(s, "\n")
	return strings.TrimSuffix(s, "\r")
}

func (r *Reader) Read(ctx context.Context) (Event, error) {
	if ctx != nil {
		if err := ctx.Err(); err != nil {
			return Event{}, err
		}
	}
	r.source.ctx = ctx
	defer func() { r.source.ctx = nil }()
	if ctx != nil && ctx.Done() != nil && r.closer != nil {
		closed := make(chan struct{})
		stop := context.AfterFunc(ctx, func() {
			defer close(closed)
			_ = r.closer.Close()
		})
		defer func() {
			if !stop() {
				<-closed
			}
		}()
	}

	var event Event
	var data strings.Builder
	seen := false
	for {
		line, err := r.readLine()
		if err != nil {
			if ctx != nil {
				if cerr := ctx.Err(); cerr != nil {
					return Event{}, cerr
				}
			}
			if errors.Is(err, io.EOF) {
				if seen {
					event.Data = strings.TrimSuffix(data.String(), "\n")
					return event, nil
				}
				return Event{}, io.EOF
			}
			return Event{}, err
		}
		if ctx != nil {
			if cerr := ctx.Err(); cerr != nil {
				return Event{}, cerr
			}
		}
		if r.OnActivity != nil {
			r.OnActivity()
		}
		if line == "" {
			if seen {
				event.Data = strings.TrimSuffix(data.String(), "\n")
				return event, nil
			}
			event = Event{}
			continue
		}
		if strings.HasPrefix(line, ":") {
			continue
		}
		field, value, _ := strings.Cut(line, ":")
		value = strings.TrimPrefix(value, " ")
		switch field {
		case "event":
			event.Name = value
		case "id":
			if !strings.ContainsRune(value, '\x00') {
				event.ID = value
			}
		case "data":
			if data.Len()+len(value)+1 > MaxEventBytes {
				return Event{}, fmt.Errorf("SSE event exceeds 8 MiB")
			}
			data.WriteString(value)
			data.WriteByte('\n')
			seen = true
		}
	}
}
