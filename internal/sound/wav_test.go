// Copyright (c) 2026 Storm Dragon
// Authors: Storm Dragon, Angus Kola
// SPDX-License-Identifier: GPL-3.0-or-later

package sound

import (
	"bytes"
	"encoding/binary"
	"errors"
	"io/fs"
	"math"
	"strings"
	"testing"

	sounds "git.stormux.org/storm/cthulhu/assets/sounds"
)

func wavChunk(id string, data []byte, pad bool) []byte {
	chunk := make([]byte, 0, 8+len(data)+1)
	chunk = append(chunk, id...)
	var size [4]byte
	binary.LittleEndian.PutUint32(size[:], uint32(len(data)))
	chunk = append(chunk, size[:]...)
	chunk = append(chunk, data...)
	if pad && len(data)%2 == 1 {
		chunk = append(chunk, 0)
	}
	return chunk
}

func wavFmt(tag, channels uint16, rate uint32, bits uint16) []byte {
	blockAlign := channels * bits / 8
	format := make([]byte, 16)
	binary.LittleEndian.PutUint16(format[0:2], tag)
	binary.LittleEndian.PutUint16(format[2:4], channels)
	binary.LittleEndian.PutUint32(format[4:8], rate)
	binary.LittleEndian.PutUint32(format[8:12], rate*uint32(blockAlign))
	binary.LittleEndian.PutUint16(format[12:14], blockAlign)
	binary.LittleEndian.PutUint16(format[14:16], bits)
	return format
}

func wavExtensibleFmt(subformat, channels uint16, rate uint32, bits uint16) []byte {
	format := wavFmt(0xFFFE, channels, rate, bits)
	format = append(format, make([]byte, 24)...)
	binary.LittleEndian.PutUint16(format[0:2], 0xFFFE)
	binary.LittleEndian.PutUint16(format[16:18], 22)
	binary.LittleEndian.PutUint16(format[18:20], bits)
	binary.LittleEndian.PutUint32(format[20:24], 3)
	binary.LittleEndian.PutUint16(format[24:26], subformat)
	copy(format[26:40], []byte{0x00, 0x00, 0x00, 0x00, 0x10, 0x00, 0x80, 0x00, 0x00, 0xaa, 0x00, 0x38, 0x9b, 0x71})
	return format
}

func wavFile(chunks ...[]byte) []byte {
	body := make([]byte, 0, 64)
	for _, chunk := range chunks {
		body = append(body, chunk...)
	}
	out := make([]byte, 12, 12+len(body))
	copy(out[0:4], "RIFF")
	binary.LittleEndian.PutUint32(out[4:8], uint32(4+len(body)))
	copy(out[8:12], "WAVE")
	return append(out, body...)
}

func TestDecodeWAVPCM16LE(t *testing.T) {
	pcm := []byte{0x01, 0x00, 0xff, 0x7f, 0x00, 0x80, 0xff, 0xff}
	data := wavFile(wavChunk("fmt ", wavFmt(1, 1, 44100, 16), true), wavChunk("data", pcm, true))
	header, decoded, err := DecodeWAV(data)
	if err != nil {
		t.Fatalf("DecodeWAV failed: %v", err)
	}
	want := WAVHeader{AudioFormat: 1, Channels: 1, SampleRate: 44100, BitsPerSample: 16, BlockAlign: 2}
	if header != want {
		t.Fatalf("header = %+v, want %+v", header, want)
	}
	if !bytes.Equal(decoded, pcm) {
		t.Fatalf("pcm = %x, want %x", decoded, pcm)
	}
}

func TestDecodeWAVIEEEfloat32(t *testing.T) {
	pcm := make([]byte, 16)
	for i := range pcm {
		pcm[i] = byte(i)
	}
	data := wavFile(wavChunk("fmt ", wavFmt(3, 2, 48000, 32), true), wavChunk("data", pcm, true))
	header, decoded, err := DecodeWAV(data)
	if err != nil {
		t.Fatalf("DecodeWAV failed: %v", err)
	}
	want := WAVHeader{AudioFormat: 3, Channels: 2, SampleRate: 48000, BitsPerSample: 32, BlockAlign: 8}
	if header != want {
		t.Fatalf("header = %+v, want %+v", header, want)
	}
	if !bytes.Equal(decoded, pcm) {
		t.Fatalf("pcm = %x, want %x", decoded, pcm)
	}
}

func TestDecodeWAVExtensible(t *testing.T) {
	tests := []struct {
		name        string
		subformat   uint16
		bits        uint16
		wantFormat  uint16
		sampleBytes int
	}{
		{name: "PCM", subformat: 1, bits: 24, wantFormat: 1, sampleBytes: 6},
		{name: "Float", subformat: 3, bits: 64, wantFormat: 3, sampleBytes: 16},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			pcm := []byte{1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15, 16}
			data := wavFile(
				wavChunk("fmt ", wavExtensibleFmt(test.subformat, 2, 96000, test.bits), true),
				wavChunk("data", pcm[:test.sampleBytes], true),
			)
			header, decoded, err := DecodeWAV(data)
			if err != nil {
				t.Fatalf("DecodeWAV failed: %v", err)
			}
			if header.AudioFormat != test.wantFormat || header.Channels != 2 || header.SampleRate != 96000 || header.BitsPerSample != test.bits {
				t.Fatalf("header = %+v", header)
			}
			if !bytes.Equal(decoded, pcm[:test.sampleBytes]) {
				t.Fatalf("pcm = %x", decoded)
			}
		})
	}
}

func TestDecodeWAVSkipsMetadataChunks(t *testing.T) {
	pcm := []byte{0x34, 0x12, 0x78, 0x56}
	data := wavFile(
		wavChunk("JUNK", []byte{1, 2, 3}, true),
		wavChunk("LIST", []byte("INFO odd!"), true),
		wavChunk("data", pcm, true),
		wavChunk("fmt ", wavFmt(1, 2, 22050, 16), true),
		wavChunk("LIST", []byte{9}, true),
	)
	header, decoded, err := DecodeWAV(data)
	if err != nil {
		t.Fatalf("DecodeWAV failed: %v", err)
	}
	if header.Channels != 2 || header.SampleRate != 22050 || header.BitsPerSample != 16 || header.AudioFormat != 1 {
		t.Fatalf("header = %+v", header)
	}
	if !bytes.Equal(decoded, pcm) {
		t.Fatalf("pcm = %x, want %x", decoded, pcm)
	}
}

func TestDecodeWAVRejectsMalformed(t *testing.T) {
	valid := wavFile(
		wavChunk("fmt ", wavFmt(1, 1, 44100, 16), true),
		wavChunk("data", []byte{1, 2, 3, 4}, true),
	)
	notRIFF := append([]byte(nil), valid...)
	copy(notRIFF[0:4], "RIFX")
	notWAVE := append([]byte(nil), valid...)
	copy(notWAVE[8:12], "AVI ")

	tests := []struct {
		name string
		data []byte
	}{
		{name: "empty", data: nil},
		{name: "short RIFF", data: []byte("RIFF")},
		{name: "not RIFF", data: notRIFF},
		{name: "not WAVE", data: notWAVE},
		{name: "truncated chunk header", data: valid[:20]},
		{name: "truncated fmt chunk", data: wavFile(wavChunk("fmt ", []byte{1, 0, 1, 0}, true))},
		{name: "missing fmt", data: wavFile(wavChunk("data", []byte{1, 2}, true))},
		{name: "missing data", data: wavFile(wavChunk("fmt ", wavFmt(1, 1, 44100, 16), true))},
		{name: "truncated data", data: valid[:len(valid)-2]},
		{name: "trailing partial header", data: append(append([]byte(nil), valid...), 1, 2, 3)},
		{name: "zero channels", data: wavFile(wavChunk("fmt ", wavFmt(1, 0, 44100, 16), true), wavChunk("data", []byte{1, 2}, true))},
		{name: "too many channels", data: wavFile(wavChunk("fmt ", wavFmt(1, 9, 44100, 16), true), wavChunk("data", []byte{1, 2}, true))},
		{name: "zero sample rate", data: wavFile(wavChunk("fmt ", wavFmt(1, 1, 0, 16), true), wavChunk("data", []byte{1, 2}, true))},
		{name: "unsupported PCM bits", data: wavFile(wavChunk("fmt ", wavFmt(1, 1, 44100, 12), true), wavChunk("data", []byte{1, 2}, true))},
		{name: "unsupported float bits", data: wavFile(wavChunk("fmt ", wavFmt(3, 1, 44100, 16), true), wavChunk("data", []byte{1, 2}, true))},
		{name: "unsupported format tag", data: wavFile(wavChunk("fmt ", wavFmt(2, 1, 44100, 16), true), wavChunk("data", []byte{1, 2}, true))},
		{name: "short extensible fmt", data: wavFile(wavChunk("fmt ", append(wavFmt(0xFFFE, 2, 48000, 16), 0, 0, 0, 0), true), wavChunk("data", []byte{1, 2, 3, 4}, true))},
		{name: "extensible bad subformat", data: wavFile(wavChunk("fmt ", wavExtensibleFmt(2, 2, 48000, 16), true), wavChunk("data", []byte{1, 2, 3, 4}, true))},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			header, pcm, err := DecodeWAV(test.data)
			if !errors.Is(err, ErrInvalidWAV) {
				t.Fatalf("err = %v, want ErrInvalidWAV", err)
			}
			if header != (WAVHeader{}) || pcm != nil {
				t.Fatalf("unexpected result: header=%+v pcm=%x", header, pcm)
			}
		})
	}
}

func TestComputePanGains(t *testing.T) {
	tests := []struct {
		name      string
		volume    float64
		pan       float64
		wantLeft  float64
		wantRight float64
	}{
		{name: "center", volume: 0.8, pan: 0, wantLeft: 0.8, wantRight: 0.8},
		{name: "hard left", volume: 0.6, pan: -1, wantLeft: 0.6, wantRight: 0},
		{name: "hard right", volume: 0.6, pan: 1, wantLeft: 0, wantRight: 0.6},
		{name: "half right", volume: 1, pan: 0.5, wantLeft: 0.5, wantRight: 1},
		{name: "quarter left", volume: 1, pan: -0.25, wantLeft: 1, wantRight: 0.75},
		{name: "nan volume", volume: math.NaN(), pan: 0, wantLeft: 0, wantRight: 0},
		{name: "inf volume", volume: math.Inf(1), pan: -1, wantLeft: 0, wantRight: 0},
		{name: "negative volume", volume: -0.5, pan: 0, wantLeft: 0, wantRight: 0},
		{name: "clamped volume", volume: 2.5, pan: 0, wantLeft: 1, wantRight: 1},
		{name: "nan pan", volume: 0.75, pan: math.NaN(), wantLeft: 0.75, wantRight: 0.75},
		{name: "inf pan", volume: 0.75, pan: math.Inf(-1), wantLeft: 0.75, wantRight: 0.75},
		{name: "out of range pan", volume: 0.5, pan: 2, wantLeft: 0.5, wantRight: 0.5},
		{name: "negative out of range pan", volume: 0.5, pan: -3, wantLeft: 0.5, wantRight: 0.5},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			left, right := ComputePanGains(test.volume, test.pan)
			if math.Abs(left-test.wantLeft) > 1e-12 || math.Abs(right-test.wantRight) > 1e-12 {
				t.Fatalf("gains = (%v, %v), want (%v, %v)", left, right, test.wantLeft, test.wantRight)
			}
		})
	}
}

func encodeS16(samples ...int16) []byte {
	out := make([]byte, len(samples)*2)
	for i, sample := range samples {
		binary.LittleEndian.PutUint16(out[i*2:i*2+2], uint16(sample))
	}
	return out
}

func decodeS16(data []byte) []int16 {
	out := make([]int16, len(data)/2)
	for i := range out {
		out[i] = int16(binary.LittleEndian.Uint16(data[i*2 : i*2+2]))
	}
	return out
}

func assertSamples(t *testing.T, got []byte, want ...int16) {
	t.Helper()
	decoded := decodeS16(got)
	if len(decoded) != len(want) {
		t.Fatalf("sample count = %d, want %d", len(decoded), len(want))
	}
	for i := range want {
		if decoded[i] != want[i] {
			t.Fatalf("samples = %v, want %v", decoded, want)
		}
	}
}

func TestApplyPanVolumeS16LEMono(t *testing.T) {
	mono := encodeS16(1000, -2000, 32767, -32768)
	original := append([]byte(nil), mono...)

	out, err := ApplyPanVolumeS16LE(mono, 1, 1, 0)
	if err != nil {
		t.Fatalf("ApplyPanVolumeS16LE failed: %v", err)
	}
	assertSamples(t, out, 1000, 1000, -2000, -2000, 32767, 32767, -32768, -32768)
	if !bytes.Equal(mono, original) {
		t.Fatal("input slice was modified")
	}

	out, err = ApplyPanVolumeS16LE(mono, 1, 1, -1)
	if err != nil {
		t.Fatalf("hard left failed: %v", err)
	}
	assertSamples(t, out, 1000, 0, -2000, 0, 32767, 0, -32768, 0)

	out, err = ApplyPanVolumeS16LE(mono, 1, 1, 1)
	if err != nil {
		t.Fatalf("hard right failed: %v", err)
	}
	assertSamples(t, out, 0, 1000, 0, -2000, 0, 32767, 0, -32768)

	out, err = ApplyPanVolumeS16LE(mono, 1, 1, 0.5)
	if err != nil {
		t.Fatalf("half right failed: %v", err)
	}
	assertSamples(t, out, 500, 1000, -1000, -2000, 16384, 32767, -16384, -32768)

	out, err = ApplyPanVolumeS16LE(mono, 1, math.NaN(), 0)
	if err != nil {
		t.Fatalf("nan volume failed: %v", err)
	}
	assertSamples(t, out, 0, 0, 0, 0, 0, 0, 0, 0)

	out, err = ApplyPanVolumeS16LE(mono, 1, 3, math.NaN())
	if err != nil {
		t.Fatalf("clamped volume failed: %v", err)
	}
	assertSamples(t, out, 1000, 1000, -2000, -2000, 32767, 32767, -32768, -32768)
}

func TestApplyPanVolumeS16LEStereo(t *testing.T) {
	stereo := encodeS16(1000, 2000, -3000, -4000, 32767, -32768)

	out, err := ApplyPanVolumeS16LE(stereo, 2, 0.5, 0)
	if err != nil {
		t.Fatalf("ApplyPanVolumeS16LE failed: %v", err)
	}
	assertSamples(t, out, 500, 1000, -1500, -2000, 16384, -16384)

	out, err = ApplyPanVolumeS16LE(stereo, 2, 1, -1)
	if err != nil {
		t.Fatalf("hard left failed: %v", err)
	}
	assertSamples(t, out, 1000, 0, -3000, 0, 32767, 0)

	out, err = ApplyPanVolumeS16LE(stereo, 2, 1, 1)
	if err != nil {
		t.Fatalf("hard right failed: %v", err)
	}
	assertSamples(t, out, 0, 2000, 0, -4000, 0, -32768)

	out, err = ApplyPanVolumeS16LE(stereo, 2, 2, 0)
	if err != nil {
		t.Fatalf("volume clamp failed: %v", err)
	}
	assertSamples(t, out, 1000, 2000, -3000, -4000, 32767, -32768)

	out, err = ApplyPanVolumeS16LE(stereo, 2, math.Inf(1), 0)
	if err != nil {
		t.Fatalf("inf volume failed: %v", err)
	}
	assertSamples(t, out, 0, 0, 0, 0, 0, 0)
}

func TestApplyPanVolumeS16LEErrors(t *testing.T) {
	if _, err := ApplyPanVolumeS16LE([]byte{1, 2}, 0, 1, 0); err == nil {
		t.Fatal("expected error for zero channels")
	}
	if _, err := ApplyPanVolumeS16LE([]byte{1, 2, 3, 4, 5, 6}, 3, 1, 0); err == nil {
		t.Fatal("expected error for three channels")
	}
	if _, err := ApplyPanVolumeS16LE([]byte{1, 2, 3}, 1, 1, 0); err == nil {
		t.Fatal("expected error for misaligned mono data")
	}
	if _, err := ApplyPanVolumeS16LE([]byte{1, 2, 3, 4, 5, 6}, 2, 1, 0); err == nil {
		t.Fatal("expected error for misaligned stereo frames")
	}
	if _, err := ApplyPanVolumeS16LE([]byte{1}, 2, 1, 0); err == nil {
		t.Fatal("expected error for short stereo data")
	}
}

func TestEmbeddedWAVDecode(t *testing.T) {
	entries, err := fs.ReadDir(sounds.Default, "default")
	if err != nil {
		t.Skipf("embedded sounds unavailable: %v", err)
	}
	decoded := 0
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".wav") {
			continue
		}
		data, err := fs.ReadFile(sounds.Default, "default/"+entry.Name())
		if err != nil {
			t.Fatalf("read %s: %v", entry.Name(), err)
		}
		header, pcm, err := DecodeWAV(data)
		if err != nil {
			t.Fatalf("decode %s: %v", entry.Name(), err)
		}
		if header.Channels == 0 || header.Channels > 8 || header.SampleRate == 0 || header.BitsPerSample == 0 {
			t.Fatalf("%s: invalid header %+v", entry.Name(), header)
		}
		if len(pcm) == 0 {
			t.Fatalf("%s: empty PCM payload", entry.Name())
		}
		frameBytes := int(header.Channels) * int(header.BitsPerSample) / 8
		if frameBytes == 0 || len(pcm)%frameBytes != 0 {
			t.Fatalf("%s: PCM length %d not aligned to %d-byte frames", entry.Name(), len(pcm), frameBytes)
		}
		decoded++
	}
	if decoded == 0 {
		t.Skip("no embedded WAV files found")
	}
}
