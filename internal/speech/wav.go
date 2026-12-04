package speech

import (
	"encoding/binary"
	"errors"
	"fmt"
)

const (
	RequiredSampleRate    = 16000
	RequiredChannels      = 1
	RequiredBitsPerSample = 16
	RequiredBlockAlign    = RequiredChannels * (RequiredBitsPerSample / 8)
	RequiredByteRate      = RequiredSampleRate * RequiredBlockAlign
)

// WAVInfo describes a validated 16 kHz mono PCM16 WAV buffer.
type WAVInfo struct {
	SampleRate    uint32
	Channels      uint16
	BitsPerSample uint16
	DataBytes     uint32
	DurationMs    int64
}

var (
	ErrBadWAV = errors.New("invalid WAV audio: expected 16 kHz mono PCM16 WAV")
)

// ParseWAV validates that data is a well-formed RIFF/WAVE container holding
// 16 kHz, 1-channel, 16-bit PCM audio, and computes its duration from the
// PCM data chunk byte count. It walks RIFF chunks rather than assuming a fixed
// 44-byte header, and rejects truncated buffers or declared sizes extending
// past the buffer.
func ParseWAV(data []byte) (WAVInfo, error) {
	if len(data) < 12 {
		return WAVInfo{}, fmt.Errorf("%w: file too short", ErrBadWAV)
	}
	if string(data[0:4]) != "RIFF" || string(data[8:12]) != "WAVE" {
		return WAVInfo{}, fmt.Errorf("%w: missing RIFF/WAVE header", ErrBadWAV)
	}
	riffSize := binary.LittleEndian.Uint32(data[4:8])
	riffEnd := int64(8) + int64(riffSize)
	if riffSize < 4 || riffEnd > int64(len(data)) {
		return WAVInfo{}, fmt.Errorf("%w: RIFF size mismatch", ErrBadWAV)
	}
	// Reject trailing unreferenced garbage beyond the declared RIFF container
	// (allow at most 1 pad byte if RIFF size is odd).
	if int64(len(data)) > riffEnd+1 {
		return WAVInfo{}, fmt.Errorf("%w: trailing bytes after RIFF chunk", ErrBadWAV)
	}

	var (
		hasFmt  bool
		hasData bool
		info    WAVInfo
	)

	offset := int64(12)
	for offset < riffEnd {
		if offset+8 > riffEnd {
			return WAVInfo{}, fmt.Errorf("%w: truncated chunk header", ErrBadWAV)
		}
		chunkID := string(data[offset : offset+4])
		chunkSize := int64(binary.LittleEndian.Uint32(data[offset+4 : offset+8]))
		payloadStart := offset + 8
		payloadEnd := payloadStart + chunkSize
		if payloadEnd > riffEnd {
			return WAVInfo{}, fmt.Errorf("%w: chunk %q exceeds RIFF boundary", ErrBadWAV, chunkID)
		}

		switch chunkID {
		case "fmt ":
			if hasFmt {
				return WAVInfo{}, fmt.Errorf("%w: duplicate fmt chunk", ErrBadWAV)
			}
			if chunkSize < 16 {
				return WAVInfo{}, fmt.Errorf("%w: fmt chunk too short", ErrBadWAV)
			}
			fmtData := data[payloadStart:payloadEnd]
			audioFormat := binary.LittleEndian.Uint16(fmtData[0:2])
			channels := binary.LittleEndian.Uint16(fmtData[2:4])
			sampleRate := binary.LittleEndian.Uint32(fmtData[4:8])
			byteRate := binary.LittleEndian.Uint32(fmtData[8:12])
			blockAlign := binary.LittleEndian.Uint16(fmtData[12:14])
			bitsPerSample := binary.LittleEndian.Uint16(fmtData[14:16])

			if audioFormat != 1 {
				return WAVInfo{}, fmt.Errorf("%w: unsupported audio format %d (expected PCM=1)", ErrBadWAV, audioFormat)
			}
			if channels != RequiredChannels {
				return WAVInfo{}, fmt.Errorf("%w: unsupported channels %d (expected 1)", ErrBadWAV, channels)
			}
			if sampleRate != RequiredSampleRate {
				return WAVInfo{}, fmt.Errorf("%w: unsupported sample rate %d (expected 16000)", ErrBadWAV, sampleRate)
			}
			if bitsPerSample != RequiredBitsPerSample {
				return WAVInfo{}, fmt.Errorf("%w: unsupported bits per sample %d (expected 16)", ErrBadWAV, bitsPerSample)
			}
			if blockAlign != RequiredBlockAlign || byteRate != RequiredByteRate {
				return WAVInfo{}, fmt.Errorf("%w: inconsistent blockAlign/byteRate", ErrBadWAV)
			}
			hasFmt = true
			info.SampleRate = sampleRate
			info.Channels = channels
			info.BitsPerSample = bitsPerSample

		case "data":
			if hasData {
				return WAVInfo{}, fmt.Errorf("%w: duplicate data chunk", ErrBadWAV)
			}
			if chunkSize == 0 || chunkSize%RequiredBlockAlign != 0 {
				return WAVInfo{}, fmt.Errorf("%w: invalid PCM data size %d", ErrBadWAV, chunkSize)
			}
			hasData = true
			info.DataBytes = uint32(chunkSize)
			samples := chunkSize / RequiredBlockAlign
			// Compute integer milliseconds rounded to nearest ms (at least 1ms for non-empty PCM).
			ms := (samples*1000 + RequiredSampleRate/2) / RequiredSampleRate
			if ms == 0 {
				ms = 1
			}
			info.DurationMs = ms
		}

		next := payloadEnd
		if chunkSize%2 == 1 {
			next++
		}
		offset = next
	}

	if !hasFmt || !hasData {
		return WAVInfo{}, fmt.Errorf("%w: missing fmt or data chunk", ErrBadWAV)
	}
	return info, nil
}

// BuildSilentWAV constructs a valid 16 kHz mono PCM16 WAV of durationMs
// milliseconds of silence (used for connection tests without external audio).
func BuildSilentWAV(durationMs int) []byte {
	if durationMs <= 0 {
		durationMs = 1000
	}
	samples := (RequiredSampleRate * durationMs) / 1000
	if samples <= 0 {
		samples = RequiredSampleRate
	}
	dataSize := uint32(samples * RequiredBlockAlign)
	buf := make([]byte, 44+dataSize)
	copy(buf[0:4], "RIFF")
	binary.LittleEndian.PutUint32(buf[4:8], 36+dataSize)
	copy(buf[8:12], "WAVE")
	copy(buf[12:16], "fmt ")
	binary.LittleEndian.PutUint32(buf[16:20], 16)
	binary.LittleEndian.PutUint16(buf[20:22], 1) // PCM
	binary.LittleEndian.PutUint16(buf[22:24], RequiredChannels)
	binary.LittleEndian.PutUint32(buf[24:28], RequiredSampleRate)
	binary.LittleEndian.PutUint32(buf[28:32], RequiredByteRate)
	binary.LittleEndian.PutUint16(buf[32:34], RequiredBlockAlign)
	binary.LittleEndian.PutUint16(buf[34:36], RequiredBitsPerSample)
	copy(buf[36:40], "data")
	binary.LittleEndian.PutUint32(buf[40:44], dataSize)
	return buf
}

// TestSampleWAV returns a built-in 1-second 16 kHz mono PCM16 WAV for testing
// speech provider connectivity without depending on external audio files.
func TestSampleWAV() []byte {
	return BuildSilentWAV(1000)
}
