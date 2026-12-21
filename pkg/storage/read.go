package storage

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
)

func ReadFile(path string, limit int64) ([]byte, error) {
	return ReadFileContext(context.Background(), path, limit)
}

// ReadFileContext checks cancellation between file reads without leaving a
// background goroutine behind when a caller stops.
func ReadFileContext(ctx context.Context, path string, limit int64) ([]byte, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if limit < 0 {
		return nil, fmt.Errorf("file size limit must not be negative")
	}
	file, err := OpenRegularFile(path)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return nil, err
	}
	if info.Size() > limit {
		return nil, fmt.Errorf("%s exceeds %d bytes", path, limit)
	}
	readLimit := limit
	if readLimit < math.MaxInt64 {
		readLimit++
	}
	data, err := io.ReadAll(io.LimitReader(NewContextReader(ctx, file), readLimit))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > limit {
		return nil, fmt.Errorf("%s exceeds %d bytes", path, limit)
	}
	return data, nil
}

// ErrLineTooLong is returned by ReadBoundedLine when a line exceeds maxBytes.
var ErrLineTooLong = errors.New("line exceeds maximum length")

// ReadBoundedLine reads a single '\n'-terminated line from r without buffering
// more than maxBytes in memory. Oversized lines are drained through '\n' so
// framed protocols remain synchronized. Returns io.EOF with any trailing bytes.
func ReadBoundedLine(r *bufio.Reader, maxBytes int) ([]byte, error) {
	if maxBytes <= 0 {
		return nil, fmt.Errorf("maxBytes must be positive")
	}
	var line []byte
	tooLong := false
	for {
		chunk, err := r.ReadSlice('\n')
		if !tooLong && len(chunk) > 0 {
			if len(line)+len(chunk) > maxBytes {
				tooLong = true
				line = nil
			} else {
				line = append(line, chunk...)
			}
		}
		if errors.Is(err, bufio.ErrBufferFull) {
			continue
		}
		if err != nil {
			if errors.Is(err, io.EOF) && (len(line) > 0 || tooLong) {
				if tooLong {
					return nil, fmt.Errorf("%w (%d bytes)", ErrLineTooLong, maxBytes)
				}
				return line, io.EOF
			}
			if tooLong {
				return nil, fmt.Errorf("%w (%d bytes)", ErrLineTooLong, maxBytes)
			}
			return nil, err
		}
		if tooLong {
			return nil, fmt.Errorf("%w (%d bytes)", ErrLineTooLong, maxBytes)
		}
		return line, nil
	}
}

// FileStamp captures immutable metadata used to validate cached file reads.
type FileStamp struct {
	Size        int64
	ModTimeNano int64
	Identity    os.FileInfo
	ChangeStamp int64
	HasChange   bool
}

// NewFileStamp records metadata from info for later cache validation.
func NewFileStamp(info os.FileInfo) FileStamp {
	if info == nil {
		return FileStamp{}
	}
	stamp, ok := FileChangeStamp(info)
	return FileStamp{
		Size:        info.Size(),
		ModTimeNano: info.ModTime().UnixNano(),
		Identity:    info,
		ChangeStamp: stamp,
		HasChange:   ok,
	}
}

// Matches reports whether info still matches the recorded stamp.
func (s FileStamp) Matches(info os.FileInfo) bool {
	if info == nil || s.Size != info.Size() || s.ModTimeNano != info.ModTime().UnixNano() || s.Identity == nil || !os.SameFile(s.Identity, info) {
		return false
	}
	stamp, ok := FileChangeStamp(info)
	return s.HasChange == ok && (!ok || s.ChangeStamp == stamp)
}

// NewContextReader returns an io.Reader that checks ctx cancellation before
// and after each underlying Read call.
func NewContextReader(ctx context.Context, r io.Reader) io.Reader {
	if ctx == nil {
		return r
	}
	return contextReader{ctx: ctx, Reader: r}
}

type contextReader struct {
	ctx context.Context
	io.Reader
}

func (r contextReader) Read(data []byte) (int, error) {
	if err := r.ctx.Err(); err != nil {
		return 0, err
	}
	n, err := r.Reader.Read(data)
	if cancelled := r.ctx.Err(); cancelled != nil {
		return 0, cancelled
	}
	return n, err
}
