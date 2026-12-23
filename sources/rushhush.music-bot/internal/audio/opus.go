// Package audio provides native pure-Go Opus frame readers (Ogg/Opus and raw RHOP)
// plus an optional ffmpeg subprocess adapter for transcoding other formats to 48kHz Opus.
package audio

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"
)

const (
	// OpusSampleRate is the RTP clock rate for Opus audio (48 kHz).
	OpusSampleRate = 48000
	// DefaultFrameSamples is 20ms at 48 kHz (960 samples).
	DefaultFrameSamples uint32 = 960
	// MaxOpusFrameBytes bounds individual Opus frames emitted for RTP loopback transport.
	MaxOpusFrameBytes = 1434 // 1500 (UDP cap) - 54 (RHLP) - 12 (min RTP header)
)

var (
	// ErrInvalidFormat indicates malformed or unsupported audio container bytes.
	ErrInvalidFormat = errors.New("audio: invalid or unsupported format")
	// ErrFFmpegNotFound indicates non-Opus input was requested when ffmpeg is absent.
	ErrFFmpegNotFound = errors.New("audio: ffmpeg is not installed on PATH; only pre-encoded Ogg/Opus and raw Opus streams are supported natively")
)

// Frame is a single encoded Opus packet ready for RTP packetization.
type Frame struct {
	Data     []byte
	Samples  uint32
	Duration time.Duration
}

// FrameSource yields sequential Opus frames until io.EOF.
type FrameSource interface {
	NextFrame() (Frame, error)
	Close() error
}

// OpusPacketSamples calculates the exact number of 48 kHz PCM samples represented by an
// Opus packet from its RFC 6716 section 3.1 Table-of-Contents (TOC) byte.
func OpusPacketSamples(pkt []byte) (uint32, error) {
	if len(pkt) == 0 {
		return 0, fmt.Errorf("%w: empty opus packet", ErrInvalidFormat)
	}
	toc := pkt[0]
	config := toc >> 3
	code := toc & 0x03

	var frameSamples uint32
	switch {
	case config <= 11: // SILK-only NB/MB/WB: 10, 20, 40, 60 ms
		switch config % 4 {
		case 0:
			frameSamples = 480 // 10 ms
		case 1:
			frameSamples = 960 // 20 ms
		case 2:
			frameSamples = 1920 // 40 ms
		case 3:
			frameSamples = 2880 // 60 ms
		}
	case config <= 15: // Hybrid SWB/FB: 10, 20 ms
		if config%2 == 0 {
			frameSamples = 480 // 10 ms
		} else {
			frameSamples = 960 // 20 ms
		}
	default: // CELT-only NB/WB/SWB/FB: 2.5, 5, 10, 20 ms
		switch config % 4 {
		case 0:
			frameSamples = 120 // 2.5 ms
		case 1:
			frameSamples = 240 // 5 ms
		case 2:
			frameSamples = 480 // 10 ms
		case 3:
			frameSamples = 960 // 20 ms
		}
	}

	var frameCount uint32
	switch code {
	case 0:
		frameCount = 1
	case 1, 2:
		frameCount = 2
	case 3:
		if len(pkt) < 2 {
			return 0, fmt.Errorf("%w: truncated opus code-3 packet", ErrInvalidFormat)
		}
		frameCount = uint32(pkt[1] & 0x3f)
		if frameCount == 0 || frameCount > 48 {
			return 0, fmt.Errorf("%w: invalid opus frame count %d", ErrInvalidFormat, frameCount)
		}
	}

	total := frameSamples * frameCount
	if total == 0 || total > 5760 { // RFC 6716 maximum packet duration is 120 ms (5760 samples at 48 kHz)
		return 0, fmt.Errorf("%w: opus packet duration %d samples out of range", ErrInvalidFormat, total)
	}
	return total, nil
}

// SamplesToDuration converts a 48 kHz sample count to a time.Duration.
func SamplesToDuration(samples uint32) time.Duration {
	return time.Duration(samples) * time.Second / OpusSampleRate
}

// OpenOptions configures format detection and optional ffmpeg transcoding.
type OpenOptions struct {
	FFmpegPath string
	MaxBytes   int64
}

// OpenStream inspects the stream magic bytes and returns a native Ogg/Opus or raw Opus
// FrameSource when possible, falling back to ffmpeg when available.
func OpenStream(ctx context.Context, r io.ReadCloser, nameHint string, opts OpenOptions) (FrameSource, error) {
	if r == nil {
		return nil, errors.New("audio: nil stream")
	}
	br := bufio.NewReaderSize(r, 8192)
	peek, err := br.Peek(4)
	if err != nil && !errors.Is(err, io.EOF) && !errors.Is(err, bufio.ErrBufferFull) {
		_ = r.Close()
		return nil, err
	}
	if len(peek) == 0 {
		_ = r.Close()
		return nil, fmt.Errorf("%w: empty audio input", ErrInvalidFormat)
	}

	switch {
	case bytes.Equal(peek, oggMagic):
		src, err := NewOggOpusReader(&bufferedReadCloser{Reader: br, Closer: r})
		if err == nil {
			return src, nil
		}
		// Could be Ogg Vorbis/FLAC; close and return error (we cannot rewind the consumed reader).
		_ = r.Close()
		return nil, err

	case bytes.Equal(peek, rawOpusMagic):
		return NewRawOpusReader(&bufferedReadCloser{Reader: br, Closer: r})

	default:
		// Non-Opus stream: transcode via ffmpeg reading from stdin pipe (no direct network access).
		ffmpegBin, err := resolveFFmpeg(opts.FFmpegPath)
		if err != nil {
			_ = r.Close()
			return nil, fmt.Errorf("%w (input: %s)", err, sanitizeHint(nameHint))
		}
		return newFFmpegStreamSource(ctx, ffmpegBin, &bufferedReadCloser{Reader: br, Closer: r}, r)
	}
}

// OpenLocalFile opens a validated local file as an Opus FrameSource, using native readers
// for Ogg/Opus and raw Opus files and falling back to ffmpeg for other formats.
func OpenLocalFile(ctx context.Context, path string, opts OpenOptions) (FrameSource, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	var magic [4]byte
	n, _ := io.ReadFull(f, magic[:])
	_ = f.Close()

	if n == 4 && bytes.Equal(magic[:], oggMagic) {
		file, err := os.Open(path)
		if err != nil {
			return nil, err
		}
		src, err := NewOggOpusReader(file)
		if err == nil {
			return src, nil
		}
		_ = file.Close()
		// Fall back to ffmpeg for non-Opus Ogg containers (e.g., Vorbis/FLAC).
		ffmpegBin, ferr := resolveFFmpeg(opts.FFmpegPath)
		if ferr != nil {
			return nil, fmt.Errorf("%w: %v", err, ferr)
		}
		return newFFmpegFileSource(ctx, ffmpegBin, path)
	}

	if n == 4 && bytes.Equal(magic[:], rawOpusMagic) {
		file, err := os.Open(path)
		if err != nil {
			return nil, err
		}
		return NewRawOpusReader(file)
	}

	ffmpegBin, err := resolveFFmpeg(opts.FFmpegPath)
	if err != nil {
		ext := strings.ToLower(filepath.Ext(path))
		if ext == "" {
			ext = "unknown"
		}
		return nil, fmt.Errorf("%w (format: %s)", err, ext)
	}
	return newFFmpegFileSource(ctx, ffmpegBin, path)
}

type bufferedReadCloser struct {
	*bufio.Reader
	io.Closer
}

func sanitizeHint(s string) string {
	s = strings.TrimSpace(s)
	if s == "" {
		return "unknown"
	}
	if len(s) > 64 {
		return s[:64]
	}
	return s
}
