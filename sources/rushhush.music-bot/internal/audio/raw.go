package audio

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
)

var rawOpusMagic = []byte("RHOP")

const rawOpusVersion byte = 1

// RawOpusReader reads length-prefixed raw Opus packets with header:
//   [0..4) magic "RHOP"
//   [4]    version 0x01
//   repeated: uint16-BE length + raw Opus packet bytes
type RawOpusReader struct {
	rc io.ReadCloser
}

// NewRawOpusReader validates the RHOP header and returns a FrameSource.
func NewRawOpusReader(rc io.ReadCloser) (*RawOpusReader, error) {
	if rc == nil {
		return nil, errors.New("audio: nil raw opus reader")
	}
	var hdr [5]byte
	if _, err := io.ReadFull(rc, hdr[:]); err != nil {
		_ = rc.Close()
		return nil, fmt.Errorf("%w: truncated RHOP header: %v", ErrInvalidFormat, err)
	}
	if !bytes.Equal(hdr[0:4], rawOpusMagic) || hdr[4] != rawOpusVersion {
		_ = rc.Close()
		return nil, fmt.Errorf("%w: invalid RHOP header", ErrInvalidFormat)
	}
	return &RawOpusReader{rc: rc}, nil
}

// NextFrame reads the next length-prefixed Opus packet.
func (r *RawOpusReader) NextFrame() (Frame, error) {
	var lenBuf [2]byte
	if _, err := io.ReadFull(r.rc, lenBuf[:]); err != nil {
		if errors.Is(err, io.EOF) {
			return Frame{}, io.EOF
		}
		return Frame{}, fmt.Errorf("%w: truncated raw opus frame length: %v", ErrInvalidFormat, err)
	}
	n := int(binary.BigEndian.Uint16(lenBuf[:]))
	if n == 0 || n > MaxOpusFrameBytes {
		return Frame{}, fmt.Errorf("%w: raw opus frame length %d outside [1, %d]", ErrInvalidFormat, n, MaxOpusFrameBytes)
	}
	pkt := make([]byte, n)
	if _, err := io.ReadFull(r.rc, pkt); err != nil {
		return Frame{}, fmt.Errorf("%w: truncated raw opus frame payload: %v", ErrInvalidFormat, err)
	}
	samples, err := OpusPacketSamples(pkt)
	if err != nil {
		return Frame{}, err
	}
	return Frame{
		Data:     pkt,
		Samples:  samples,
		Duration: SamplesToDuration(samples),
	}, nil
}

// Close closes the underlying reader.
func (r *RawOpusReader) Close() error {
	if r.rc == nil {
		return nil
	}
	return r.rc.Close()
}

// EncodeRawOpus serializes raw Opus packets using the RHOP v1 framing format.
func EncodeRawOpus(frames [][]byte) ([]byte, error) {
	var buf bytes.Buffer
	buf.Write(rawOpusMagic)
	buf.WriteByte(rawOpusVersion)
	var lenBuf [2]byte
	for _, f := range frames {
		if len(f) == 0 || len(f) > MaxOpusFrameBytes {
			return nil, fmt.Errorf("%w: raw opus frame length %d outside [1, %d]", ErrInvalidFormat, len(f), MaxOpusFrameBytes)
		}
		if _, err := OpusPacketSamples(f); err != nil {
			return nil, err
		}
		binary.BigEndian.PutUint16(lenBuf[:], uint16(len(f)))
		buf.Write(lenBuf[:])
		buf.Write(f)
	}
	return buf.Bytes(), nil
}
