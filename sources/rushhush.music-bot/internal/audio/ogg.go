package audio

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
)

var (
	oggMagic      = []byte("OggS")
	opusHeadMagic = []byte("OpusHead")
	opusTagsMagic = []byte("OpusTags")
	oggCRCTable   = buildOggCRCTable()
)

const (
	oggHeaderSize      = 27
	oggFlagContinued   = 0x01
	oggFlagBOS         = 0x02
	oggFlagEOS         = 0x04
	maxOggPacketBytes  = 64 * 1024
	maxOggHeaderPacket = 16 * 1024
)

func buildOggCRCTable() [256]uint32 {
	var table [256]uint32
	for i := 0; i < 256; i++ {
		r := uint32(i) << 24
		for j := 0; j < 8; j++ {
			if r&0x80000000 != 0 {
				r = (r << 1) ^ 0x04c11db7
			} else {
				r <<= 1
			}
		}
		table[i] = r
	}
	return table
}

func oggCRC32(data []byte) uint32 {
	var crc uint32
	for _, b := range data {
		crc = (crc << 8) ^ oggCRCTable[byte(crc>>24)^b]
	}
	return crc
}

type oggPage struct {
	headerType byte
	granulePos uint64
	serial     uint32
	sequence   uint32
	segments   []byte
	body       []byte
}

func readOggPage(r io.Reader) (*oggPage, error) {
	var hdr [oggHeaderSize]byte
	if _, err := io.ReadFull(r, hdr[:]); err != nil {
		if errors.Is(err, io.EOF) {
			return nil, io.EOF
		}
		return nil, fmt.Errorf("%w: truncated ogg header: %v", ErrInvalidFormat, err)
	}
	if !bytes.Equal(hdr[0:4], oggMagic) {
		return nil, fmt.Errorf("%w: bad ogg magic %q", ErrInvalidFormat, hdr[0:4])
	}
	if hdr[4] != 0 {
		return nil, fmt.Errorf("%w: unsupported ogg version %d", ErrInvalidFormat, hdr[4])
	}
	segCount := int(hdr[26])
	segs := make([]byte, segCount)
	if _, err := io.ReadFull(r, segs); err != nil {
		return nil, fmt.Errorf("%w: truncated ogg segment table: %v", ErrInvalidFormat, err)
	}
	bodyLen := 0
	for _, s := range segs {
		bodyLen += int(s)
	}
	body := make([]byte, bodyLen)
	if _, err := io.ReadFull(r, body); err != nil {
		return nil, fmt.Errorf("%w: truncated ogg page body: %v", ErrInvalidFormat, err)
	}

	expectedCRC := binary.LittleEndian.Uint32(hdr[22:26])
	// Zero out checksum field when computing CRC per RFC 3533 section 6.
	hdr[22], hdr[23], hdr[24], hdr[25] = 0, 0, 0, 0
	var crc uint32
	for _, b := range hdr[:] {
		crc = (crc << 8) ^ oggCRCTable[byte(crc>>24)^b]
	}
	for _, b := range segs {
		crc = (crc << 8) ^ oggCRCTable[byte(crc>>24)^b]
	}
	for _, b := range body {
		crc = (crc << 8) ^ oggCRCTable[byte(crc>>24)^b]
	}
	if crc != expectedCRC {
		return nil, fmt.Errorf("%w: ogg CRC mismatch (got 0x%08x, want 0x%08x)", ErrInvalidFormat, crc, expectedCRC)
	}

	return &oggPage{
		headerType: hdr[5],
		granulePos: binary.LittleEndian.Uint64(hdr[6:14]),
		serial:     binary.LittleEndian.Uint32(hdr[14:18]),
		sequence:   binary.LittleEndian.Uint32(hdr[18:22]),
		segments:   segs,
		body:       body,
	}, nil
}

// OggOpusReader demuxes an RFC 7845 Ogg/Opus stream into individual Opus packets.
type OggOpusReader struct {
	rc io.ReadCloser

	serial        uint32
	serialSet     bool
	sawHead       bool
	sawTags       bool
	sawEOS        bool
	channels      uint8
	preSkip       uint16
	pendingPacket []byte
	queuedPackets [][]byte
}

// NewOggOpusReader validates the Ogg/Opus identification header and returns a FrameSource.
func NewOggOpusReader(rc io.ReadCloser) (*OggOpusReader, error) {
	if rc == nil {
		return nil, errors.New("audio: nil ogg reader")
	}
	o := &OggOpusReader{rc: rc}
	for !o.sawHead || !o.sawTags {
		pkt, err := o.nextRawPacket()
		if err != nil {
			return nil, fmt.Errorf("%w: failed to read Ogg/Opus headers: %v", ErrInvalidFormat, err)
		}
		if !o.sawHead {
			if len(pkt) < 19 || !bytes.Equal(pkt[:8], opusHeadMagic) {
				return nil, fmt.Errorf("%w: ogg stream does not start with OpusHead", ErrInvalidFormat)
			}
			version := pkt[8]
			if version != 1 {
				return nil, fmt.Errorf("%w: unsupported OpusHead version %d", ErrInvalidFormat, version)
			}
			o.channels = pkt[9]
			if o.channels == 0 {
				return nil, fmt.Errorf("%w: invalid OpusHead channel count 0", ErrInvalidFormat)
			}
			o.preSkip = binary.LittleEndian.Uint16(pkt[10:12])
			o.sawHead = true
			continue
		}
		if !o.sawTags {
			if len(pkt) < 8 || !bytes.Equal(pkt[:8], opusTagsMagic) {
				return nil, fmt.Errorf("%w: missing OpusTags header", ErrInvalidFormat)
			}
			o.sawTags = true
		}
	}
	return o, nil
}

// Channels returns the channel count reported in OpusHead.
func (o *OggOpusReader) Channels() uint8 { return o.channels }

// PreSkip returns the pre-skip sample count reported in OpusHead.
func (o *OggOpusReader) PreSkip() uint16 { return o.preSkip }

func (o *OggOpusReader) nextRawPacket() ([]byte, error) {
	for {
		if len(o.queuedPackets) > 0 {
			pkt := o.queuedPackets[0]
			o.queuedPackets = o.queuedPackets[1:]
			return pkt, nil
		}
		if o.sawEOS {
			return nil, io.EOF
		}

		page, err := readOggPage(o.rc)
		if err != nil {
			return nil, err
		}

		if !o.serialSet {
			o.serial = page.serial
			o.serialSet = true
		} else if page.serial != o.serial {
			// Ignore interleaved logical bitstreams other than our Opus stream.
			continue
		}

		if page.headerType&oggFlagContinued == 0 && len(o.pendingPacket) > 0 {
			o.pendingPacket = o.pendingPacket[:0]
		}

		offset := 0
		for _, segLen := range page.segments {
			end := offset + int(segLen)
			chunk := page.body[offset:end]
			offset = end

			maxLen := maxOggPacketBytes
			if !o.sawTags {
				maxLen = maxOggHeaderPacket
			}
			if len(o.pendingPacket)+len(chunk) > maxLen {
				return nil, fmt.Errorf("%w: ogg packet exceeds %d bytes", ErrInvalidFormat, maxLen)
			}
			o.pendingPacket = append(o.pendingPacket, chunk...)

			if segLen < 255 {
				pkt := make([]byte, len(o.pendingPacket))
				copy(pkt, o.pendingPacket)
				o.pendingPacket = o.pendingPacket[:0]
				o.queuedPackets = append(o.queuedPackets, pkt)
			}
		}

		if page.headerType&oggFlagEOS != 0 {
			o.sawEOS = true
		}
	}
}

// NextFrame returns the next encoded Opus audio packet from the Ogg container.
func (o *OggOpusReader) NextFrame() (Frame, error) {
	for {
		pkt, err := o.nextRawPacket()
		if err != nil {
			return Frame{}, err
		}
		if len(pkt) == 0 {
			continue
		}
		if len(pkt) > MaxOpusFrameBytes {
			return Frame{}, fmt.Errorf("%w: opus frame %d bytes exceeds RTP limit %d", ErrInvalidFormat, len(pkt), MaxOpusFrameBytes)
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
}

// Close closes the underlying stream.
func (o *OggOpusReader) Close() error {
	if o.rc == nil {
		return nil
	}
	return o.rc.Close()
}

// EncodeOggOpus packs raw Opus frames into a valid RFC 7845 Ogg/Opus byte slice.
// Intended for tests and pre-encoded asset tooling.
func EncodeOggOpus(channels uint8, preSkip uint16, frames [][]byte) ([]byte, error) {
	if channels == 0 {
		channels = 2
	}
	var buf bytes.Buffer
	const serial uint32 = 0x52484d42 // "RHMB"
	var seq uint32
	var granule uint64

	head := make([]byte, 19)
	copy(head[0:8], opusHeadMagic)
	head[8] = 1 // version
	head[9] = channels
	binary.LittleEndian.PutUint16(head[10:12], preSkip)
	binary.LittleEndian.PutUint32(head[12:16], OpusSampleRate)
	binary.LittleEndian.PutUint16(head[16:18], 0)
	head[18] = 0
	if err := writeOggPacketPage(&buf, oggFlagBOS, 0, serial, seq, head); err != nil {
		return nil, err
	}
	seq++

	vendor := []byte("rushhush-music-bot")
	tags := make([]byte, 8+4+len(vendor)+4)
	copy(tags[0:8], opusTagsMagic)
	binary.LittleEndian.PutUint32(tags[8:12], uint32(len(vendor)))
	copy(tags[12:12+len(vendor)], vendor)
	binary.LittleEndian.PutUint32(tags[12+len(vendor):], 0)
	if err := writeOggPacketPage(&buf, 0, 0, serial, seq, tags); err != nil {
		return nil, err
	}
	seq++

	for i, frame := range frames {
		samples, err := OpusPacketSamples(frame)
		if err != nil {
			return nil, err
		}
		granule += uint64(samples)
		var flag byte
		if i == len(frames)-1 {
			flag = oggFlagEOS
		}
		if err := writeOggPacketPage(&buf, flag, granule, serial, seq, frame); err != nil {
			return nil, err
		}
		seq++
	}
	return buf.Bytes(), nil
}

func writeOggPacketPage(w *bytes.Buffer, headerType byte, granule uint64, serial, seq uint32, packet []byte) error {
	var segs []byte
	rem := len(packet)
	for rem >= 255 {
		segs = append(segs, 255)
		rem -= 255
	}
	segs = append(segs, byte(rem))
	if len(segs) > 255 {
		return errors.New("audio: packet too large for single ogg page")
	}

	hdr := make([]byte, oggHeaderSize)
	copy(hdr[0:4], oggMagic)
	hdr[4] = 0
	hdr[5] = headerType
	binary.LittleEndian.PutUint64(hdr[6:14], granule)
	binary.LittleEndian.PutUint32(hdr[14:18], serial)
	binary.LittleEndian.PutUint32(hdr[18:22], seq)
	hdr[26] = byte(len(segs))

	page := make([]byte, 0, len(hdr)+len(segs)+len(packet))
	page = append(page, hdr...)
	page = append(page, segs...)
	page = append(page, packet...)
	crc := oggCRC32(page)
	binary.LittleEndian.PutUint32(page[22:26], crc)

	_, err := w.Write(page)
	return err
}
