// Copyright (c) 2026 Storm Dragon
// Authors: Storm Dragon, Angus Kola
// SPDX-License-Identifier: GPL-3.0-or-later

package sound

import (
	"encoding/binary"
	"errors"
	"math"
	"sync"
	"testing"
	"time"
)

func TestSampleFormatBytesAndValidity(t *testing.T) {
	cases := []struct {
		format SampleFormat
		bytes  int
		valid  bool
	}{
		{SampleU8, 1, true},
		{SampleS16, 2, true},
		{SampleS24, 3, true},
		{SampleS32, 4, true},
		{SampleF32, 4, true},
		{SampleF64, 8, true},
		{SampleFormat(-1), 0, false},
		{SampleFormat(6), 0, false},
		{SampleFormat(100), 0, false},
	}
	for _, tc := range cases {
		if got := tc.format.Bytes(); got != tc.bytes {
			t.Errorf("%d.Bytes() = %d, want %d", tc.format, got, tc.bytes)
		}
		if got := tc.format.IsValid(); got != tc.valid {
			t.Errorf("%d.IsValid() = %v, want %v", tc.format, got, tc.valid)
		}
	}
}

func TestFormatNewFormatAndValidation(t *testing.T) {
	valid := []struct {
		tag, channels, rate, bits uint32
		sample                    SampleFormat
		stride                    int
	}{
		{WaveFormatPCM, 1, MinRate, 8, SampleU8, 1},
		{WaveFormatPCM, 2, 44100, 16, SampleS16, 4},
		{WaveFormatPCM, 2, 48000, 24, SampleS24, 6},
		{WaveFormatPCM, 8, MaxRate, 32, SampleS32, 32},
		{WaveFormatIEEEFloat, 4, 44100, 32, SampleF32, 16},
		{WaveFormatIEEEFloat, 1, MaxRate, 64, SampleF64, 8},
	}
	for _, tc := range valid {
		format, ok := NewFormat(tc.tag, tc.channels, tc.rate, tc.bits)
		if !ok {
			t.Fatalf("NewFormat(%d, %d, %d, %d) rejected", tc.tag, tc.channels, tc.rate, tc.bits)
		}
		if format.Sample != tc.sample || format.Channels != tc.channels || format.Rate != tc.rate {
			t.Errorf("NewFormat = %+v, want sample %d channels %d rate %d", format, tc.sample, tc.channels, tc.rate)
		}
		if !format.Valid() {
			t.Errorf("valid format %+v reported invalid", format)
		}
		if got := format.Stride(); got != tc.stride {
			t.Errorf("Stride() = %d, want %d", got, tc.stride)
		}
	}

	invalid := []struct {
		tag, channels, rate, bits uint32
	}{
		{2, 2, 44100, 16},
		{WaveFormatPCM, 2, 44100, 12},
		{WaveFormatPCM, 2, 44100, 0},
		{WaveFormatPCM, 2, 44100, 64},
		{WaveFormatIEEEFloat, 2, 44100, 16},
		{WaveFormatIEEEFloat, 2, 44100, 24},
		{WaveFormatIEEEFloat, 2, 44100, 128},
		{WaveFormatPCM, 0, 44100, 16},
		{WaveFormatPCM, 9, 44100, 16},
		{WaveFormatPCM, 1, 0, 16},
		{WaveFormatPCM, 1, MinRate - 1, 16},
		{WaveFormatPCM, 1, MaxRate + 1, 16},
	}
	for _, tc := range invalid {
		if format, ok := NewFormat(tc.tag, tc.channels, tc.rate, tc.bits); ok {
			t.Errorf("NewFormat(%d, %d, %d, %d) accepted as %+v", tc.tag, tc.channels, tc.rate, tc.bits, format)
		}
	}

	if (Format{Sample: SampleFormat(9), Channels: 1, Rate: 44100}).Valid() {
		t.Error("invalid sample accepted")
	}
	if (Format{Sample: SampleS16, Channels: 0, Rate: 44100}).Valid() {
		t.Error("zero channels accepted")
	}
	if (Format{Sample: SampleS16, Channels: 9, Rate: 44100}).Valid() {
		t.Error("too many channels accepted")
	}
	if (Format{Sample: SampleS16, Channels: 1, Rate: MinRate - 1}).Valid() {
		t.Error("low rate accepted")
	}
}

func TestApplyGainIntegerAndFloatFormats(t *testing.T) {
	var unity [MaxChannels]float32
	for i := range unity {
		unity[i] = 1
	}

	// U8 centered at 128, with clamping and process gain.
	f := Format{Sample: SampleU8, Channels: 1, Rate: 48000}
	src := []byte{228, 28, 128, 255, 0}
	dst := make([]byte, len(src))
	gains := unity
	gains[0] = 0.5
	if got := ApplyGain(f, src, dst, gains, 1); got != 5 {
		t.Fatalf("U8 frames = %d", got)
	}
	want := []byte{178, 78, 128, 192, 64}
	for i := range want {
		if dst[i] != want[i] {
			t.Errorf("U8[%d] = %d, want %d", i, dst[i], want[i])
		}
	}
	// Unity leaves U8 unchanged; gain 2 clamps.
	ApplyGain(f, src, dst, unity, 1)
	for i := range src {
		if dst[i] != src[i] {
			t.Errorf("unity U8[%d] = %d, want %d", i, dst[i], src[i])
		}
	}
	ApplyGain(f, []byte{255, 0}, dst[:2], unity, 2)
	if dst[0] != 255 || dst[1] != 0 {
		t.Errorf("clamped U8 = %v, want [255 0]", dst[:2])
	}

	// S16 per channel and clamping.
	f = Format{Sample: SampleS16, Channels: 2, Rate: 48000}
	src = make([]byte, 8)
	binary.LittleEndian.PutUint16(src[0:], uint16(int16(10000)))
	binary.LittleEndian.PutUint16(src[2:], uint16(55536))
	binary.LittleEndian.PutUint16(src[4:], uint16(int16(10000)))
	binary.LittleEndian.PutUint16(src[6:], uint16(55536))
	dst = make([]byte, len(src))
	gains = unity
	gains[0], gains[1] = 0.5, 0.25
	if got := ApplyGain(f, src, dst, gains, 1); got != 2 {
		t.Fatalf("S16 frames = %d", got)
	}
	want16 := []int16{5000, -2500, 5000, -2500}
	for i, w := range want16 {
		if got := int16(binary.LittleEndian.Uint16(dst[i*2:])); got != w {
			t.Errorf("S16[%d] = %d, want %d", i, got, w)
		}
	}
	extreme := make([]byte, 4)
	binary.LittleEndian.PutUint16(extreme[0:], uint16(int16(32767)))
	binary.LittleEndian.PutUint16(extreme[2:], uint16(0x8000))
	ApplyGain(Format{Sample: SampleS16, Channels: 1, Rate: 48000}, extreme, dst[:4], unity, 2)
	if int16(binary.LittleEndian.Uint16(dst[:2])) != 32767 || int16(binary.LittleEndian.Uint16(dst[2:4])) != -32768 {
		t.Errorf("S16 clamp failed: %x", dst[:4])
	}

	// S24 packed three-byte little endian with sign and clamping.
	f = Format{Sample: SampleS24, Channels: 1, Rate: 48000}
	src = make([]byte, 0, 12)
	values24 := []int32{4000000, -4000000, 8388607, -8388608}
	for _, v := range values24 {
		src = append(src, byte(v), byte(v>>8), byte(v>>16))
	}
	dst = make([]byte, len(src))
	gains = unity
	gains[0] = 0.5
	if got := ApplyGain(f, src, dst, gains, 1); got != 4 {
		t.Fatalf("S24 frames = %d", got)
	}
	want24 := []int32{2000000, -2000000, 4194304, -4194304}
	for i, w := range want24 {
		if got := decodeS24(dst[i*3:]); got != w {
			t.Errorf("S24[%d] = %d, want %d", i, got, w)
		}
	}
	ApplyGain(f, src, dst[:len(src)], unity, 2)
	if decodeS24(dst[0:]) != 8000000 || decodeS24(dst[3:]) != -8000000 ||
		decodeS24(dst[6:]) != 8388607 || decodeS24(dst[9:]) != -8388608 {
		t.Errorf("S24 clamp failed: % x", dst)
	}

	// S32 uses double precision for the scaling.
	f = Format{Sample: SampleS32, Channels: 1, Rate: 48000}
	src = make([]byte, 8)
	binary.LittleEndian.PutUint32(src[0:], uint32(int32(math.MaxInt32)))
	binary.LittleEndian.PutUint32(src[4:], uint32(0x80000000))
	dst = make([]byte, len(src))
	gains = unity
	gains[0] = 0.5
	ApplyGain(f, src, dst, gains, 1)
	if got := int32(binary.LittleEndian.Uint32(dst[:4])); got != 1073741824 {
		t.Errorf("S32 max * 0.5 = %d", got)
	}
	if got := int32(binary.LittleEndian.Uint32(dst[4:])); got != -1073741824 {
		t.Errorf("S32 min * 0.5 = %d", got)
	}
	ApplyGain(f, src, dst, unity, 2)
	if int32(binary.LittleEndian.Uint32(dst[:4])) != math.MaxInt32 ||
		int32(binary.LittleEndian.Uint32(dst[4:])) != math.MinInt32 {
		t.Errorf("S32 clamp failed")
	}

	// F32 always clamps and maps NaN to silence.
	f = Format{Sample: SampleF32, Channels: 1, Rate: 48000}
	src = make([]byte, 16)
	for i, v := range []float32{2, -3, float32(math.NaN()), 0.5} {
		binary.LittleEndian.PutUint32(src[i*4:], math.Float32bits(v))
	}
	dst = make([]byte, len(src))
	ApplyGain(f, src, dst, unity, 1)
	wantF32 := []float32{1, -1, 0, 0.5}
	for i, w := range wantF32 {
		if got := math.Float32frombits(binary.LittleEndian.Uint32(dst[i*4:])); got != w {
			t.Errorf("F32[%d] = %v, want %v", i, got, w)
		}
	}

	// F64 clamps and scales, including NaN.
	f = Format{Sample: SampleF64, Channels: 1, Rate: 48000}
	src = make([]byte, 24)
	for i, v := range []float64{1.5, -0.5, math.NaN()} {
		binary.LittleEndian.PutUint64(src[i*8:], math.Float64bits(v))
	}
	dst = make([]byte, len(src))
	gains = unity
	gains[0] = 0.5
	ApplyGain(f, src, dst, gains, 1)
	wantF64 := []float64{0.75, -0.25, 0}
	for i, w := range wantF64 {
		if got := math.Float64frombits(binary.LittleEndian.Uint64(dst[i*8:])); got != w {
			t.Errorf("F64[%d] = %v, want %v", i, got, w)
		}
	}
	ApplyGain(f, src, dst, unity, 1)
	if math.Float64frombits(binary.LittleEndian.Uint64(dst[0:])) != 1 {
		t.Errorf("F64 clamp failed: %v", math.Float64frombits(binary.LittleEndian.Uint64(dst[0:])))
	}
}

func TestApplyGainChannelAndProcessGainAndPartialFrames(t *testing.T) {
	f := Format{Sample: SampleS16, Channels: 2, Rate: 48000}
	src := make([]byte, 4)
	binary.LittleEndian.PutUint16(src[0:], uint16(int16(10000)))
	binary.LittleEndian.PutUint16(src[2:], uint16(55536))
	var gains [MaxChannels]float32
	gains[0], gains[1] = 0.5, 0.25
	dst := make([]byte, len(src))
	ApplyGain(f, src, dst, gains, 0.5)
	if got := int16(binary.LittleEndian.Uint16(dst[0:])); got != 2500 {
		t.Errorf("left = %d, want 2500", got)
	}
	if got := int16(binary.LittleEndian.Uint16(dst[2:])); got != -1250 {
		t.Errorf("right = %d, want -1250", got)
	}

	// Partial trailing bytes are untouched and do not count as a frame.
	src = []byte{0x10, 0x27, 0x10, 0x27, 0xff}
	dst = []byte{0xaa, 0xaa, 0xaa, 0xaa, 0xbb}
	gains = [MaxChannels]float32{0.5, 0.5}
	if got := ApplyGain(f, src, dst, gains, 1); got != 1 {
		t.Fatalf("partial frames = %d, want 1", got)
	}
	if dst[4] != 0xbb {
		t.Errorf("partial trailing byte overwritten: %x", dst[4])
	}
	if got := int16(binary.LittleEndian.Uint16(dst[0:])); got != 5000 {
		t.Errorf("partial frame left = %d", got)
	}

	// A short destination limits the frames written.
	dstShort := make([]byte, 2)
	if got := ApplyGain(f, src, dstShort, gains, 1); got != 0 {
		t.Errorf("short dst frames = %d, want 0", got)
	}
	if got := ApplyGain(Format{}, src, dst, gains, 1); got != 0 {
		t.Errorf("invalid format frames = %d", got)
	}
}

func TestWriteSilenceAllFormats(t *testing.T) {
	cases := []struct {
		sample SampleFormat
		fill   byte
	}{
		{SampleU8, 0x80},
		{SampleS16, 0x00},
		{SampleS24, 0x00},
		{SampleS32, 0x00},
		{SampleF32, 0x00},
		{SampleF64, 0x00},
	}
	for _, tc := range cases {
		f := Format{Sample: tc.sample, Channels: 2, Rate: 48000}
		stride := f.Stride()
		dst := make([]byte, stride*2+1)
		for i := range dst {
			dst[i] = 0x5a
		}
		WriteSilence(f, dst)
		for i := 0; i < stride*2; i++ {
			if dst[i] != tc.fill {
				t.Errorf("%d silence byte %d = %#x, want %#x", tc.sample, i, dst[i], tc.fill)
			}
		}
		if dst[len(dst)-1] != 0x5a {
			t.Errorf("%d silence overwrote partial trailing byte", tc.sample)
		}
	}
	invalid := []byte{1, 2, 3}
	WriteSilence(Format{Sample: SampleFormat(99), Channels: 1, Rate: 48000}, invalid)
	if invalid[0] != 1 || invalid[1] != 2 || invalid[2] != 3 {
		t.Error("WriteSilence modified dst for invalid format")
	}
}

func TestAudioStreamCreationValidationAndDefaults(t *testing.T) {
	if stream, err := NewAudioStream(Format{}, 0); err == nil || stream != nil {
		t.Fatalf("invalid format accepted: stream=%v err=%v", stream, err)
	}
	f := Format{Sample: SampleS16, Channels: 1, Rate: MinRate}
	stream, err := NewAudioStream(f, 0)
	if err != nil {
		t.Fatalf("NewAudioStream: %v", err)
	}
	if stream.ScheduledBound != DefaultScheduledBound || stream.StartBound != DefaultStartBound {
		t.Errorf("bounds = %v/%v, want %v/%v", stream.ScheduledBound, stream.StartBound, DefaultScheduledBound, DefaultStartBound)
	}
	if len(stream.ring) != MinRate*f.Stride() {
		t.Errorf("default ring bytes = %d, want %d", len(stream.ring), MinRate*f.Stride())
	}
	if stream.BufferedFrames() != 0 || stream.PlayedFrames() != 0 {
		t.Error("new stream not empty")
	}
	if stream.IsPaused() || stream.IsAborted() {
		t.Error("new stream paused or aborted")
	}
}

func TestAudioStreamWriteDrainRoundTripWrapAround(t *testing.T) {
	f := Format{Sample: SampleS16, Channels: 1, Rate: 48000}
	stream, err := NewAudioStream(f, 4)
	if err != nil {
		t.Fatal(err)
	}
	writeFrames := func(values ...int16) int {
		pcm := make([]byte, len(values)*2)
		for i, v := range values {
			binary.LittleEndian.PutUint16(pcm[i*2:], uint16(v))
		}
		n, err := stream.Write(pcm)
		if err != nil {
			t.Fatalf("Write: %v", err)
		}
		return n
	}
	readFrames := func(count int) []int16 {
		buf := make([]byte, count*2)
		if got := stream.Drain(buf); got != count {
			t.Fatalf("Drain returned %d frames, want %d", got, count)
		}
		out := make([]int16, count)
		for i := range out {
			out[i] = int16(binary.LittleEndian.Uint16(buf[i*2:]))
		}
		return out
	}

	if n := writeFrames(100, 200, 300); n != 3 {
		t.Fatalf("wrote %d frames, want 3", n)
	}
	if got := stream.BufferedFrames(); got != 3 {
		t.Fatalf("buffered = %d, want 3", got)
	}
	if got := readFrames(2); got[0] != 100 || got[1] != 200 {
		t.Fatalf("first drain = %v", got)
	}
	if got := writeFrames(400, 500, 600, 700); got != 3 {
		t.Fatalf("wrap write = %d, want 3", got)
	}
	if got := stream.PlayedFrames(); got != 2 {
		t.Fatalf("played before extra drain = %d, want 2", got)
	}
	// Ring positions 2,3,0,1: the read crosses the wrap boundary.
	if got := readFrames(4); got[0] != 300 || got[1] != 400 || got[2] != 500 || got[3] != 600 {
		t.Fatalf("wrap drain = %v", got)
	}
	if got := stream.BufferedFrames(); got != 0 {
		t.Fatalf("buffered after drain = %d, want 0", got)
	}
	if got := stream.PlayedFrames(); got != 6 {
		t.Fatalf("played = %d, want 6", got)
	}
	// Underrun pads with silence and only advances real frames.
	buf := make([]byte, 4*2)
	for i := range buf {
		buf[i] = 0xff
	}
	if got := stream.Drain(buf); got != 4 {
		t.Fatalf("underrun drain returned %d", got)
	}
	for i := 0; i < 4; i++ {
		if v := int16(binary.LittleEndian.Uint16(buf[i*2:])); v != 0 {
			t.Errorf("underrun frame %d = %d, want silence", i, v)
		}
	}
	if got := stream.PlayedFrames(); got != 6 {
		t.Errorf("underrun advanced played to %d, want 6", got)
	}
}

func TestAudioStreamGainApplication(t *testing.T) {
	f := Format{Sample: SampleS16, Channels: 2, Rate: 48000}
	stream, err := NewAudioStream(f, 8)
	if err != nil {
		t.Fatal(err)
	}
	pcm := make([]byte, 4)
	binary.LittleEndian.PutUint16(pcm[0:], uint16(int16(10000)))
	binary.LittleEndian.PutUint16(pcm[2:], uint16(55536))
	if _, err := stream.Write(pcm); err != nil {
		t.Fatal(err)
	}
	stream.SetChannelGain(0, 0.5)
	stream.SetChannelGain(1, 0.25)
	stream.SetProcessGain(0.5)
	buf := make([]byte, 4)
	stream.Drain(buf)
	if got := int16(binary.LittleEndian.Uint16(buf[0:])); got != 2500 {
		t.Errorf("left = %d, want 2500", got)
	}
	if got := int16(binary.LittleEndian.Uint16(buf[2:])); got != -1250 {
		t.Errorf("right = %d, want -1250", got)
	}
}

func TestAudioStreamGainClamping(t *testing.T) {
	f := Format{Sample: SampleS16, Channels: 1, Rate: 48000}
	stream, err := NewAudioStream(f, 8)
	if err != nil {
		t.Fatal(err)
	}
	if got := math.Float32frombits(stream.gains[0].Load()); got != 1 {
		t.Fatalf("default gain = %v, want 1", got)
	}
	if got := math.Float32frombits(stream.processGain.Load()); got != 1 {
		t.Fatalf("default process gain = %v, want 1", got)
	}
	stream.SetChannelGain(-1, 0.5)
	stream.SetChannelGain(MaxChannels, 0.5)
	for _, tc := range []struct {
		gain float64
		want float32
	}{
		{math.NaN(), 0},
		{math.Inf(1), 0},
		{math.Inf(-1), 0},
		{-0.5, 0},
		{0, 0},
		{0.25, 0.25},
		{1, 1},
		{2, 1},
	} {
		stream.SetChannelGain(0, tc.gain)
		if got := math.Float32frombits(stream.gains[0].Load()); got != tc.want {
			t.Errorf("channel gain(%v) = %v, want %v", tc.gain, got, tc.want)
		}
		stream.SetProcessGain(tc.gain)
		if got := math.Float32frombits(stream.processGain.Load()); got != tc.want {
			t.Errorf("process gain(%v) = %v, want %v", tc.gain, got, tc.want)
		}
	}
	// NaN gain turns real samples to silence.
	stream.SetChannelGain(0, math.NaN())
	pcm := make([]byte, 2)
	binary.LittleEndian.PutUint16(pcm, uint16(int16(12345)))
	stream.Write(pcm)
	buf := make([]byte, 2)
	stream.Drain(buf)
	if got := int16(binary.LittleEndian.Uint16(buf)); got != 0 {
		t.Errorf("NaN gain sample = %d, want 0", got)
	}
}

func TestAudioStreamStopStartAbortReset(t *testing.T) {
	f := Format{Sample: SampleS16, Channels: 1, Rate: 48000}
	stream, err := NewAudioStream(f, 8)
	if err != nil {
		t.Fatal(err)
	}
	write := func(vals ...int16) {
		pcm := make([]byte, len(vals)*2)
		for i, v := range vals {
			binary.LittleEndian.PutUint16(pcm[i*2:], uint16(v))
		}
		if _, err := stream.Write(pcm); err != nil {
			t.Fatalf("Write: %v", err)
		}
	}
	drain := func(n int) []int16 {
		buf := make([]byte, n*2)
		if got := stream.Drain(buf); got != n {
			t.Fatalf("Drain = %d frames, want %d", got, n)
		}
		out := make([]int16, n)
		for i := range out {
			out[i] = int16(binary.LittleEndian.Uint16(buf[i*2:]))
		}
		return out
	}
	allSilence := func(vals []int16) bool {
		for _, v := range vals {
			if v != 0 {
				return false
			}
		}
		return true
	}

	write(11, 22, 33, 44)
	if got := drain(1); got[0] != 11 {
		t.Fatalf("initial drain = %v", got)
	}

	stream.Stop()
	if !stream.IsPaused() {
		t.Fatal("Stop did not pause")
	}
	if got := drain(2); !allSilence(got) {
		t.Fatalf("paused drain = %v, want silence", got)
	}
	if stream.BufferedFrames() != 3 {
		t.Fatalf("paused drain changed buffered to %d", stream.BufferedFrames())
	}
	stream.Start()
	if stream.IsPaused() {
		t.Fatal("Start did not resume")
	}
	if got := drain(2); got[0] != 22 || got[1] != 33 {
		t.Fatalf("resumed drain = %v, want [22 33]", got)
	}

	stream.Abort()
	if !stream.IsAborted() {
		t.Fatal("Abort did not set flag")
	}
	if got := drain(2); !allSilence(got) {
		t.Fatalf("aborted drain = %v, want silence", got)
	}
	if n, err := stream.Write([]byte{1, 2}); n != 0 || !errors.Is(err, ErrStreamAborted) {
		t.Fatalf("Write while aborted = (%d, %v)", n, err)
	}
	stream.Start()
	if !stream.IsAborted() {
		t.Fatal("Start cleared abort")
	}
	if got := drain(2); !allSilence(got) {
		t.Fatalf("aborted-after-start drain = %v, want silence", got)
	}
	if stream.BufferedFrames() != 1 {
		t.Fatalf("aborted drain changed buffered to %d, want 1", stream.BufferedFrames())
	}

	stream.Stop()
	stream.Reset()
	if stream.IsAborted() {
		t.Fatal("Reset did not clear abort")
	}
	if !stream.IsPaused() {
		t.Fatal("Reset cleared paused")
	}
	if stream.BufferedFrames() != 0 || stream.PlayedFrames() != 0 {
		t.Fatalf("after reset buffered=%d played=%d", stream.BufferedFrames(), stream.PlayedFrames())
	}
	stream.Start()
	write(77, 88)
	if got := drain(2); got[0] != 77 || got[1] != 88 {
		t.Fatalf("post-reset drain = %v, want [77 88]", got)
	}
	if stream.PlayedFrames() != 2 {
		t.Fatalf("post-reset played = %d, want 2", stream.PlayedFrames())
	}
}

func TestAudioStreamResetDiscardsFullRing(t *testing.T) {
	f := Format{Sample: SampleS16, Channels: 1, Rate: 48000}
	stream, err := NewAudioStream(f, 4)
	if err != nil {
		t.Fatal(err)
	}
	old := make([]byte, 4*2)
	for i := 0; i < 4; i++ {
		binary.LittleEndian.PutUint16(old[i*2:], uint16(int16(100+i)))
	}
	if n, err := stream.Write(old); err != nil || n != 4 {
		t.Fatalf("initial Write = %d, %v", n, err)
	}
	first := make([]byte, 2)
	stream.Drain(first)
	if stream.PlayedFrames() != 1 || stream.BufferedFrames() != 3 {
		t.Fatalf("before reset played=%d buffered=%d", stream.PlayedFrames(), stream.BufferedFrames())
	}
	stream.Reset()
	if stream.PlayedFrames() != 0 || stream.BufferedFrames() != 0 {
		t.Fatalf("after reset played=%d buffered=%d", stream.PlayedFrames(), stream.BufferedFrames())
	}
	fresh := make([]byte, 4*2)
	for i := 0; i < 4; i++ {
		binary.LittleEndian.PutUint16(fresh[i*2:], uint16(int16(500+i)))
	}
	if n, err := stream.Write(fresh); err != nil || n != 4 {
		t.Fatalf("post-reset Write = %d, %v, want 4", n, err)
	}
	out := make([]byte, 4*2)
	if n := stream.Drain(out); n != 4 {
		t.Fatalf("post-reset Drain = %d", n)
	}
	for i := 0; i < 4; i++ {
		if got := int16(binary.LittleEndian.Uint16(out[i*2:])); got != int16(500+i) {
			t.Errorf("post-reset frame %d = %d, want %d", i, got, 500+i)
		}
	}
}

func TestAudioStreamAdvanceClockFallback(t *testing.T) {
	// Never-drained stream: no progress before StartBound, then progress capped at buffered.
	f := Format{Sample: SampleS16, Channels: 1, Rate: MinRate}
	stream, err := NewAudioStream(f, 0) // one second at MinRate
	if err != nil {
		t.Fatal(err)
	}
	written := make([]byte, MinRate*2)
	if n, err := stream.Write(written); err != nil || n != MinRate {
		t.Fatalf("Write = %d, %v", n, err)
	}
	now := time.Now()
	if got := stream.AdvanceClock(now.Add(DefaultStartBound / 2)); got != 0 {
		t.Fatalf("before StartBound played = %d, want 0", got)
	}
	got := stream.AdvanceClock(now.Add(DefaultStartBound + 100*time.Millisecond))
	if got == 0 || got > MinRate {
		t.Fatalf("after StartBound played = %d, want in (0, %d]", got, MinRate)
	}
	if got := stream.AdvanceClock(now.Add(3 * time.Second)); got != MinRate {
		t.Fatalf("after long stall played = %d, want %d", got, MinRate)
	}

	// Healthy Drains prevent fallback progress; a stalled Drain allows it after ScheduledBound.
	stream2, err := NewAudioStream(f, 0)
	if err != nil {
		t.Fatal(err)
	}
	if n, err := stream2.Write(make([]byte, 1000*2)); err != nil || n != 1000 {
		t.Fatalf("Write2 = %d, %v", n, err)
	}
	buf := make([]byte, 2)
	for i := 0; i < 10; i++ {
		stream2.Drain(buf)
		before := stream2.PlayedFrames()
		if after := stream2.AdvanceClock(time.Now()); after != before {
			t.Fatalf("healthy AdvanceClock changed played from %d to %d", before, after)
		}
	}
	before := stream2.PlayedFrames()
	if got := stream2.AdvanceClock(time.Now().Add(DefaultScheduledBound - 5*time.Millisecond)); got != before {
		t.Fatalf("before ScheduledBound played = %d, want %d", got, before)
	}
	if got := stream2.AdvanceClock(time.Now().Add(DefaultScheduledBound + 50*time.Millisecond)); got <= before {
		t.Fatalf("stalled AdvanceClock played = %d, want > %d", got, before)
	}
	if got := stream2.AdvanceClock(time.Now().Add(5 * time.Second)); got != 1000 {
		t.Fatalf("long stalled AdvanceClock = %d, want 1000", got)
	}
}

func TestAudioStreamConcurrentStress(t *testing.T) {
	f := Format{Sample: SampleS16, Channels: 1, Rate: 48000}
	stream, err := NewAudioStream(f, 32)
	if err != nil {
		t.Fatal(err)
	}
	const sample int16 = 12345
	var wg sync.WaitGroup
	var producerErr, consumerErr error
	var errMu sync.Mutex
	recordErr := func(err error) {
		errMu.Lock()
		defer errMu.Unlock()
		if producerErr == nil {
			producerErr = err
		}
	}

	wg.Add(3)
	go func() {
		defer wg.Done()
		pcm := make([]byte, 16*2)
		for i := 0; i < 16; i++ {
			binary.LittleEndian.PutUint16(pcm[i*2:], uint16(sample))
		}
		for i := 0; i < 3000; i++ {
			_, err := stream.Write(pcm[:((i%16)+1)*2])
			if err != nil && !errors.Is(err, ErrStreamAborted) {
				recordErr(err)
				return
			}
		}
	}()
	go func() {
		defer wg.Done()
		buf := make([]byte, 24*2)
		for i := 0; i < 6000; i++ {
			n := stream.Drain(buf)
			if n != 24 {
				errMu.Lock()
				consumerErr = errors.New("drain frame count mismatch")
				errMu.Unlock()
				return
			}
			for j := 0; j < n; j++ {
				v := int16(binary.LittleEndian.Uint16(buf[j*2:]))
				if v != 0 && v != sample {
					errMu.Lock()
					consumerErr = errors.New("corrupt sample in drain")
					errMu.Unlock()
					return
				}
			}
		}
	}()
	go func() {
		defer wg.Done()
		for i := 0; i < 1200; i++ {
			switch i % 4 {
			case 0:
				stream.Stop()
			case 1:
				stream.Start()
			case 2:
				stream.Abort()
			case 3:
				stream.Reset()
			}
		}
	}()
	wg.Wait()
	if producerErr != nil {
		t.Fatalf("producer: %v", producerErr)
	}
	if consumerErr != nil {
		t.Fatalf("consumer: %v", consumerErr)
	}

	// After the stress, the stream remains usable.
	stream.Start()
	stream.Reset()
	pcm := make([]byte, 2)
	binary.LittleEndian.PutUint16(pcm, uint16(sample))
	if n, err := stream.Write(pcm); err != nil || n != 1 {
		t.Fatalf("final Write = %d, %v", n, err)
	}
	buf := make([]byte, 2)
	if n := stream.Drain(buf); n != 1 {
		t.Fatalf("final Drain = %d", n)
	}
	if got := int16(binary.LittleEndian.Uint16(buf)); got != sample {
		t.Fatalf("final sample = %d, want %d", got, sample)
	}
}
