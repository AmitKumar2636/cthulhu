// Copyright (c) 2026 Storm Dragon
// Authors: Storm Dragon, Angus Kola
// SPDX-License-Identifier: GPL-3.0-or-later

package sound

import (
	"encoding/binary"
	"errors"
	"fmt"
	"math"
)

// WAVHeader describes the decoded format chunk of a WAV stream.
type WAVHeader struct {
	AudioFormat   uint16
	Channels      uint16
	SampleRate    uint32
	BitsPerSample uint16
	BlockAlign    uint16
}

// ErrInvalidWAV is returned when input is not a supported, well-formed WAV.
var ErrInvalidWAV = errors.New("invalid WAV data")

// DecodeWAV validates and parses a RIFF/WAVE stream. The returned PCM slice
// aliases data and must be treated as read-only for as long as data is needed.
func DecodeWAV(data []byte) (WAVHeader, []byte, error) {
	var header WAVHeader
	if len(data) < 12 || string(data[0:4]) != "RIFF" || string(data[8:12]) != "WAVE" {
		return header, nil, ErrInvalidWAV
	}

	var (
		hasFormat bool
		hasData   bool
		payload   []byte
	)
	for offset := 12; offset < len(data); {
		if offset > len(data) || len(data)-offset < 8 {
			return WAVHeader{}, nil, ErrInvalidWAV
		}
		chunkID := string(data[offset : offset+4])
		size := uint64(binary.LittleEndian.Uint32(data[offset+4 : offset+8]))
		start := offset + 8
		if size > uint64(len(data)-start) {
			return WAVHeader{}, nil, ErrInvalidWAV
		}
		end := start + int(size)
		chunk := data[start:end]

		switch chunkID {
		case "fmt ":
			if hasFormat {
				break
			}
			if len(chunk) < 16 {
				return WAVHeader{}, nil, ErrInvalidWAV
			}
			audioFormat := binary.LittleEndian.Uint16(chunk[0:2])
			if audioFormat == 0xFFFE {
				if len(chunk) < 40 {
					return WAVHeader{}, nil, ErrInvalidWAV
				}
				// Verify standard KSDATAFORMAT_SUBTYPE tail: {xxxx0000-0000-0010-8000-00aa00389b71}
				tail := [14]byte{0x00, 0x00, 0x00, 0x00, 0x10, 0x00, 0x80, 0x00, 0x00, 0xaa, 0x00, 0x38, 0x9b, 0x71}
				if [14]byte(chunk[26:40]) != tail {
					return WAVHeader{}, nil, ErrInvalidWAV
				}
				audioFormat = binary.LittleEndian.Uint16(chunk[24:26])
			}
			channels := binary.LittleEndian.Uint16(chunk[2:4])
			sampleRate := binary.LittleEndian.Uint32(chunk[4:8])
			blockAlign := binary.LittleEndian.Uint16(chunk[12:14])
			bits := binary.LittleEndian.Uint16(chunk[14:16])
			if channels == 0 || channels > 8 || sampleRate == 0 || !supportedWAVFormat(audioFormat, bits) {
				return WAVHeader{}, nil, ErrInvalidWAV
			}
			header = WAVHeader{
				AudioFormat:   audioFormat,
				Channels:      channels,
				SampleRate:    sampleRate,
				BitsPerSample: bits,
				BlockAlign:    blockAlign,
			}
			hasFormat = true
		case "data":
			if !hasData {
				payload = chunk
				hasData = true
			}
		}

		offset = end
		if size%2 == 1 && offset < len(data) {
			offset++
		}
	}
	if !hasFormat || !hasData {
		return WAVHeader{}, nil, ErrInvalidWAV
	}
	return header, payload, nil
}

func supportedWAVFormat(format, bits uint16) bool {
	switch format {
	case 1: // PCM
		return bits == 8 || bits == 16 || bits == 24 || bits == 32
	case 3: // IEEE float
		return bits == 32 || bits == 64
	default:
		return false
	}
}

// ComputePanGains returns left and right linear gains for volume in [0, 1]
// and a perspective pan in [-1, 1]. A centered pan leaves both channels at
// volume; hard pans silence the opposite channel.
func ComputePanGains(volume, pan float64) (left, right float64) {
	volume = normalizedVolume(volume)
	pan = normalizedPan(pan)
	left = volume * math.Min(1, 1-pan)
	right = volume * math.Min(1, 1+pan)
	return left, right
}

func normalizedVolume(volume float64) float64 {
	if math.IsNaN(volume) || math.IsInf(volume, 0) || volume <= 0 {
		return 0
	}
	if volume > 1 {
		return 1
	}
	return volume
}

// ApplyPanVolumeS16LE applies gain and pan to little-endian signed 16-bit PCM.
// Mono input is expanded to stereo; stereo input is rebalanced with gain. The
// input slice is never modified.
func ApplyPanVolumeS16LE(pcm []byte, channels int, volume, pan float64) ([]byte, error) {
	if channels != 1 && channels != 2 {
		return nil, fmt.Errorf("unsupported channel count %d", channels)
	}
	if len(pcm)%2 != 0 {
		return nil, errors.New("PCM data is not aligned to 16-bit samples")
	}
	if channels == 2 && len(pcm)%4 != 0 {
		return nil, errors.New("stereo PCM data is not aligned to frames")
	}
	leftGain, rightGain := ComputePanGains(volume, pan)
	if channels == 1 {
		out := make([]byte, 0, len(pcm)*2)
		var frame [4]byte
		for offset := 0; offset < len(pcm); offset += 2 {
			sample := int16(binary.LittleEndian.Uint16(pcm[offset : offset+2]))
			binary.LittleEndian.PutUint16(frame[0:2], uint16(scaledS16(sample, leftGain)))
			binary.LittleEndian.PutUint16(frame[2:4], uint16(scaledS16(sample, rightGain)))
			out = append(out, frame[:]...)
		}
		return out, nil
	}
	out := make([]byte, len(pcm))
	for offset := 0; offset < len(pcm); offset += 4 {
		left := int16(binary.LittleEndian.Uint16(pcm[offset : offset+2]))
		right := int16(binary.LittleEndian.Uint16(pcm[offset+2 : offset+4]))
		binary.LittleEndian.PutUint16(out[offset:offset+2], uint16(scaledS16(left, leftGain)))
		binary.LittleEndian.PutUint16(out[offset+2:offset+4], uint16(scaledS16(right, rightGain)))
	}
	return out, nil
}

func scaledS16(sample int16, gain float64) int16 {
	value := math.Round(float64(sample) * gain)
	if value < math.MinInt16 {
		return math.MinInt16
	}
	if value > math.MaxInt16 {
		return math.MaxInt16
	}
	return int16(value)
}
