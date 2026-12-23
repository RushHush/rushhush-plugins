package audio

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"testing"
)

func TestOpusPacketSamples(t *testing.T) {
	cases := []struct {
		name string
		pkt  []byte
		want uint32
	}{
		{"SILK NB 10ms", []byte{0x00, 0xaa}, 480},
		{"SILK WB 20ms", []byte{0x48, 0xaa}, 960},
		{"SILK WB 40ms", []byte{0x50, 0xaa}, 1920},
		{"SILK WB 60ms", []byte{0x58, 0xaa}, 2880},
		{"Hybrid FB 20ms", []byte{0x78, 0xaa}, 960},
		{"CELT FB 2.5ms", []byte{0xe0, 0xaa}, 120},
		{"CELT FB 5ms", []byte{0xe8, 0xaa}, 240},
		{"CELT FB 10ms", []byte{0xf0, 0xaa}, 480},
		{"CELT FB 20ms", []byte{0xf8, 0xaa}, 960},
		{"CELT FB 2x20ms (code 1)", []byte{0xf9, 0xaa, 0xbb}, 1920},
		{"CELT FB 3x20ms (code 3)", []byte{0xfb, 0x03, 0xaa}, 2880},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := OpusPacketSamples(tc.pkt)
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if got != tc.want {
				t.Fatalf("got %d samples, want %d", got, tc.want)
			}
		})
	}
	if _, err := OpusPacketSamples(nil); !errors.Is(err, ErrInvalidFormat) {
		t.Fatalf("expected ErrInvalidFormat for empty packet, got %v", err)
	}
}

func TestOggOpusRoundTripAndValidation(t *testing.T) {
	// Include a multi-segment (>255B) Opus frame to exercise Ogg lacing.
	large := make([]byte, 310)
	large[0] = 0xfc // CELT FB 20ms stereo
	for i := 1; i < len(large); i++ {
		large[i] = byte(i)
	}
	frames := [][]byte{
		{0xfc, 0x01, 0x02},
		{0xf8, 0xaa, 0xbb, 0xcc},
		large,
	}

	oggBytes, err := EncodeOggOpus(2, 312, frames)
	if err != nil {
		t.Fatalf("EncodeOggOpus: %v", err)
	}

	src, err := OpenStream(context.Background(), io.NopCloser(bytes.NewReader(oggBytes)), "test.opus", OpenOptions{})
	if err != nil {
		t.Fatalf("OpenStream: %v", err)
	}
	defer func() { _ = src.Close() }()

	for i, want := range frames {
		got, err := src.NextFrame()
		if err != nil {
			t.Fatalf("NextFrame(%d): %v", i, err)
		}
		if !bytes.Equal(got.Data, want) {
			t.Fatalf("frame %d mismatch (got %dB, want %dB)", i, len(got.Data), len(want))
		}
		if got.Samples != 960 {
			t.Fatalf("frame %d samples = %d, want 960", i, got.Samples)
		}
	}
	if _, err := src.NextFrame(); !errors.Is(err, io.EOF) {
		t.Fatalf("expected io.EOF, got %v", err)
	}

	// Corrupt a byte in the final audio page and verify CRC mismatch is detected when read.
	corrupted := append([]byte(nil), oggBytes...)
	corrupted[len(corrupted)-2] ^= 0xff
	corruptReader, err := NewOggOpusReader(io.NopCloser(bytes.NewReader(corrupted)))
	if err != nil {
		// If CRC failed earlier while reading headers, that is also valid.
		if !errors.Is(err, ErrInvalidFormat) {
			t.Fatalf("unexpected error for corrupted CRC: %v", err)
		}
		return
	}
	defer func() { _ = corruptReader.Close() }()
	var gotCRCErr error
	for {
		_, err := corruptReader.NextFrame()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			gotCRCErr = err
			break
		}
	}
	if !errors.Is(gotCRCErr, ErrInvalidFormat) {
		t.Fatalf("expected ErrInvalidFormat for corrupted audio page CRC, got %v", gotCRCErr)
	}

	// Corrupt a byte in the header page and verify NewOggOpusReader rejects it immediately.
	badHeader := append([]byte(nil), oggBytes...)
	badHeader[28] ^= 0xff
	if _, err := NewOggOpusReader(io.NopCloser(bytes.NewReader(badHeader))); !errors.Is(err, ErrInvalidFormat) {
		t.Fatalf("expected ErrInvalidFormat for corrupted header CRC, got %v", err)
	}
}

func TestRawOpusRoundTrip(t *testing.T) {
	frames := [][]byte{
		{0xfc, 0x10, 0x20},
		{0xfc, 0x30, 0x40, 0x50},
	}
	raw, err := EncodeRawOpus(frames)
	if err != nil {
		t.Fatalf("EncodeRawOpus: %v", err)
	}
	src, err := OpenStream(context.Background(), io.NopCloser(bytes.NewReader(raw)), "test.rhop", OpenOptions{})
	if err != nil {
		t.Fatalf("OpenStream: %v", err)
	}
	defer func() { _ = src.Close() }()

	for i, want := range frames {
		got, err := src.NextFrame()
		if err != nil {
			t.Fatalf("NextFrame(%d): %v", i, err)
		}
		if !bytes.Equal(got.Data, want) {
			t.Fatalf("frame %d mismatch", i)
		}
	}
	if _, err := src.NextFrame(); !errors.Is(err, io.EOF) {
		t.Fatalf("expected io.EOF, got %v", err)
	}
}

func TestFFmpegMissingReturnsClearError(t *testing.T) {
	mp3Bytes := []byte("ID3\x03\x00\x00\x00\x00\x00\x00dummy-mp3-data")
	_, err := OpenStream(context.Background(), io.NopCloser(bytes.NewReader(mp3Bytes)), "song.mp3", OpenOptions{
		FFmpegPath: "definitely-nonexistent-ffmpeg-binary-rushhush",
	})
	if !errors.Is(err, ErrFFmpegNotFound) {
		t.Fatalf("expected ErrFFmpegNotFound, got %v", err)
	}

	dir := t.TempDir()
	path := filepath.Join(dir, "song.mp3")
	if err := os.WriteFile(path, mp3Bytes, 0o600); err != nil {
		t.Fatal(err)
	}
	_, err = OpenLocalFile(context.Background(), path, OpenOptions{
		FFmpegPath: "definitely-nonexistent-ffmpeg-binary-rushhush",
	})
	if !errors.Is(err, ErrFFmpegNotFound) {
		t.Fatalf("expected ErrFFmpegNotFound for local mp3, got %v", err)
	}
}
