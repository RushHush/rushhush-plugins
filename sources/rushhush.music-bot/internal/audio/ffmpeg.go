package audio

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"strings"
	"sync"
)

func resolveFFmpeg(configured string) (string, error) {
	if path := strings.TrimSpace(configured); path != "" {
		found, err := exec.LookPath(path)
		if err != nil {
			return "", fmt.Errorf("%w: %q not found", ErrFFmpegNotFound, path)
		}
		return found, nil
	}
	found, err := exec.LookPath("ffmpeg")
	if err != nil {
		return "", ErrFFmpegNotFound
	}
	return found, nil
}

func ffmpegArgs(input string) []string {
	args := []string{
		"-hide_banner",
		"-loglevel", "error",
	}
	if input == "pipe:0" {
		args = append(args, "-protocol_whitelist", "pipe")
	} else {
		// Prevent local playlist/concat files from triggering outbound network fetches.
		args = append(args, "-protocol_whitelist", "file,pipe")
	}
	args = append(args,
		"-i", input,
		"-vn",
		"-sn",
		"-dn",
		"-ac", "2",
		"-ar", "48000",
		"-c:a", "libopus",
		"-b:a", "96k",
		"-application", "audio",
		"-frame_duration", "20",
		"-f", "ogg",
		"pipe:1",
	)
	return args
}

func newFFmpegFileSource(ctx context.Context, ffmpegBin, path string) (FrameSource, error) {
	return startFFmpegSource(ctx, ffmpegBin, path, nil, nil)
}

func newFFmpegStreamSource(ctx context.Context, ffmpegBin string, stdin io.Reader, stdinCloser io.Closer) (FrameSource, error) {
	return startFFmpegSource(ctx, ffmpegBin, "pipe:0", stdin, stdinCloser)
}

func startFFmpegSource(ctx context.Context, ffmpegBin, input string, stdin io.Reader, stdinCloser io.Closer) (FrameSource, error) {
	cmdCtx, cancel := context.WithCancel(ctx)
	cmd := exec.CommandContext(cmdCtx, ffmpegBin, ffmpegArgs(input)...)
	if stdin != nil {
		cmd.Stdin = stdin
	}
	var stderrBuf bytes.Buffer
	cmd.Stderr = &limitedBuffer{buf: &stderrBuf, max: 4096}

	stdout, err := cmd.StdoutPipe()
	if err != nil {
		cancel()
		if stdinCloser != nil {
			_ = stdinCloser.Close()
		}
		return nil, fmt.Errorf("audio: ffmpeg stdout pipe: %w", err)
	}
	if err := cmd.Start(); err != nil {
		cancel()
		_ = stdout.Close()
		if stdinCloser != nil {
			_ = stdinCloser.Close()
		}
		return nil, fmt.Errorf("audio: start ffmpeg: %w", err)
	}

	oggReader, err := NewOggOpusReader(stdout)
	if err != nil {
		cancel()
		_ = stdout.Close()
		if stdinCloser != nil {
			_ = stdinCloser.Close()
		}
		_ = cmd.Wait()
		msg := strings.TrimSpace(stderrBuf.String())
		if msg != "" {
			return nil, fmt.Errorf("audio: ffmpeg transcode failed: %s", msg)
		}
		return nil, fmt.Errorf("audio: ffmpeg produced invalid Ogg/Opus output: %w", err)
	}

	return &ffmpegSource{
		ogg:         oggReader,
		cmd:         cmd,
		cancel:      cancel,
		stdinCloser: stdinCloser,
		stderr:      &stderrBuf,
	}, nil
}

type ffmpegSource struct {
	ogg         *OggOpusReader
	cmd         *exec.Cmd
	cancel      context.CancelFunc
	stdinCloser io.Closer
	stderr      *bytes.Buffer
	closeOnce   sync.Once
	closeErr    error
}

func (f *ffmpegSource) NextFrame() (Frame, error) {
	frame, err := f.ogg.NextFrame()
	if errors.Is(err, io.EOF) {
		return Frame{}, io.EOF
	}
	return frame, err
}

func (f *ffmpegSource) Close() error {
	f.closeOnce.Do(func() {
		f.cancel()
		if f.stdinCloser != nil {
			_ = f.stdinCloser.Close()
		}
		_ = f.ogg.Close()
		err := f.cmd.Wait()
		if err != nil && !errors.Is(err, context.Canceled) {
			f.closeErr = err
		}
	})
	return f.closeErr
}

type limitedBuffer struct {
	buf *bytes.Buffer
	max int
}

func (l *limitedBuffer) Write(p []byte) (int, error) {
	rem := l.max - l.buf.Len()
	if rem > 0 {
		if len(p) > rem {
			_, _ = l.buf.Write(p[:rem])
		} else {
			_, _ = l.buf.Write(p)
		}
	}
	return len(p), nil
}
