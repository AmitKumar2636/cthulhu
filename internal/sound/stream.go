// Copyright (c) 2026 Storm Dragon
// Authors: Storm Dragon, Angus Kola
// SPDX-License-Identifier: GPL-3.0-or-later

package sound

import (
	"encoding/binary"
	"errors"
	"math"
	"runtime"
	"sync/atomic"
	"time"
)

const (
	MaxChannels           = 8
	MinRate               = 8000
	MaxRate               = 192000
	WaveFormatPCM         = 1
	WaveFormatIEEEFloat   = 3
	DefaultScheduledBound = 50 * time.Millisecond
	DefaultStartBound     = 500 * time.Millisecond
)

var (
	// ErrStreamAborted reports a write to an aborted stream.
	ErrStreamAborted = errors.New("sound: audio stream aborted")
	// ErrInvalidFormat reports a format the stream cannot carry.
	ErrInvalidFormat = errors.New("sound: invalid audio format")
	// ErrStreamCapacity reports a capacity that cannot be allocated.
	ErrStreamCapacity = errors.New("sound: audio stream capacity too large")
)

// SampleFormat is the sample layout of an audio stream.
type SampleFormat int

const (
	SampleU8 SampleFormat = iota
	SampleS16
	SampleS24
	SampleS32
	SampleF32
	SampleF64
)

// Bytes returns the packed byte size of one sample, or zero for an unknown format.
func (f SampleFormat) Bytes() int {
	switch f {
	case SampleU8:
		return 1
	case SampleS16:
		return 2
	case SampleS24:
		return 3
	case SampleS32, SampleF32:
		return 4
	case SampleF64:
		return 8
	default:
		return 0
	}
}

// IsValid reports whether the sample format is one the stream supports.
func (f SampleFormat) IsValid() bool { return f.Bytes() > 0 }

// Format describes the sample layout, channel count, and sample rate of a stream.
type Format struct {
	Sample   SampleFormat
	Channels uint32
	Rate     uint32
}

// NewFormat validates a WAVEFORMATEX-style tag, channel count, rate, and bit depth.
func NewFormat(waveTag, channels, rate, bits uint32) (Format, bool) {
	var sample SampleFormat
	switch {
	case waveTag == WaveFormatPCM && bits == 8:
		sample = SampleU8
	case waveTag == WaveFormatPCM && bits == 16:
		sample = SampleS16
	case waveTag == WaveFormatPCM && bits == 24:
		sample = SampleS24
	case waveTag == WaveFormatPCM && bits == 32:
		sample = SampleS32
	case waveTag == WaveFormatIEEEFloat && bits == 32:
		sample = SampleF32
	case waveTag == WaveFormatIEEEFloat && bits == 64:
		sample = SampleF64
	default:
		return Format{}, false
	}
	if channels == 0 || channels > MaxChannels || rate < MinRate || rate > MaxRate {
		return Format{}, false
	}
	return Format{Sample: sample, Channels: channels, Rate: rate}, true
}

// Stride returns the byte size of one complete frame of the format.
func (f Format) Stride() int { return f.Sample.Bytes() * int(f.Channels) }

// Valid reports whether the format can be carried by an audio stream.
func (f Format) Valid() bool {
	return f.Sample.IsValid() && f.Channels >= 1 && f.Channels <= MaxChannels &&
		f.Rate >= MinRate && f.Rate <= MaxRate
}

// ApplyGain copies complete frames from src to dst, applying each channel's gain scaled by
// processGain, and returns the number of complete frames written. It allocates nothing and is
// safe for the real-time audio path.
func ApplyGain(format Format, src, dst []byte, gains [MaxChannels]float32, processGain float32) int {
	if !format.Valid() {
		return 0
	}
	stride := format.Stride()
	if stride <= 0 {
		return 0
	}
	n := len(src)
	if len(dst) < n {
		n = len(dst)
	}
	frames := n / stride
	if frames == 0 {
		return 0
	}
	channels := int(format.Channels)
	var combined [MaxChannels]float32
	for c := 0; c < channels; c++ {
		combined[c] = gains[c] * processGain
	}
	n = frames * stride
	src = src[:n]
	dst = dst[:n]
	switch format.Sample {
	case SampleU8:
		for f := 0; f < frames; f++ {
			base := f * stride
			for c := 0; c < channels; c++ {
				i := base + c
				g := combined[c]
				v := (float32(src[i])-128.0)*g + 128.0
				dst[i] = roundClampU8(float64(v))
			}
		}
	case SampleS16:
		for f := 0; f < frames; f++ {
			base := f * stride
			for c := 0; c < channels; c++ {
				i := base + c*2
				g := combined[c]
				x := int16(binary.LittleEndian.Uint16(src[i:]))
				v := math.Round(float64(float32(x) * g))
				binary.LittleEndian.PutUint16(dst[i:], uint16(int16(roundClampSigned(v, -32768, 32767))))
			}
		}
	case SampleS24:
		for f := 0; f < frames; f++ {
			base := f * stride
			for c := 0; c < channels; c++ {
				i := base + c*3
				g := combined[c]
				x := decodeS24(src[i:])
				v := math.Round(float64(float32(x) * g))
				y := int32(roundClampSigned(v, -8388608, 8388607))
				dst[i] = byte(y)
				dst[i+1] = byte(y >> 8)
				dst[i+2] = byte(y >> 16)
			}
		}
	case SampleS32:
		for f := 0; f < frames; f++ {
			base := f * stride
			for c := 0; c < channels; c++ {
				i := base + c*4
				g := combined[c]
				x := int32(binary.LittleEndian.Uint32(src[i:]))
				v := math.Round(float64(x) * float64(g))
				y := int32(roundClampSigned(v, -2147483648, 2147483647))
				binary.LittleEndian.PutUint32(dst[i:], uint32(y))
			}
		}
	case SampleF32:
		for f := 0; f < frames; f++ {
			base := f * stride
			for c := 0; c < channels; c++ {
				i := base + c*4
				g := combined[c]
				x := math.Float32frombits(binary.LittleEndian.Uint32(src[i:]))
				y := clampUnitF32(x * g)
				binary.LittleEndian.PutUint32(dst[i:], math.Float32bits(y))
			}
		}
	case SampleF64:
		for f := 0; f < frames; f++ {
			base := f * stride
			for c := 0; c < channels; c++ {
				i := base + c*8
				g := combined[c]
				x := math.Float64frombits(binary.LittleEndian.Uint64(src[i:]))
				y := clampUnitF64(x * float64(g))
				binary.LittleEndian.PutUint64(dst[i:], math.Float64bits(y))
			}
		}
	}
	return frames
}

// WriteSilence fills every complete frame of dst with the format's digital silence.
func WriteSilence(format Format, dst []byte) {
	if !format.Valid() {
		return
	}
	stride := format.Stride()
	if stride <= 0 {
		return
	}
	n := (len(dst) / stride) * stride
	if n == 0 {
		return
	}
	if format.Sample == SampleU8 {
		for i := 0; i < n; i++ {
			dst[i] = 0x80
		}
		return
	}
	clear(dst[:n])
}

func decodeS24(b []byte) int32 {
	v := int32(b[0]) | int32(b[1])<<8 | int32(b[2])<<16
	if v&0x800000 != 0 {
		v |= ^int32(0xFFFFFF)
	}
	return v
}

func roundClampSigned(v float64, min, max int64) int64 {
	if math.IsNaN(v) {
		return 0
	}
	r := math.Round(v)
	if r < float64(min) {
		return min
	}
	if r > float64(max) {
		return max
	}
	return int64(r)
}

func roundClampU8(v float64) uint8 {
	if math.IsNaN(v) {
		return 0
	}
	r := math.Round(v)
	if r < 0 {
		return 0
	}
	if r > 255 {
		return 255
	}
	return uint8(r)
}

func clampUnitF32(v float32) float32 {
	if v != v {
		return 0
	}
	if v > 1 {
		return 1
	}
	if v < -1 {
		return -1
	}
	return v
}

func clampUnitF64(v float64) float64 {
	if v != v {
		return 0
	}
	if v > 1 {
		return 1
	}
	if v < -1 {
		return -1
	}
	return v
}

// AudioStream is a lock-free single-producer, single-consumer ring of audio frames.
//
// The producer writes at writePos and publishes it only after copying the frame bytes into the
// ring. The consumer drains from readPos and advances it only after copying frames out. Reset
// advances skipTo and, once no Drain is mid-copy, readPos, so the producer never overwrites frame
// slots that are still being read. AdvanceClock keeps progress accounting moving when the audio
// daemon stops pulling without freeing ring slots for the producer.
type AudioStream struct {
	format   Format
	stride   int
	capacity uint64
	ring     []byte

	writePos    atomic.Uint64
	readPos     atomic.Uint64
	base        atomic.Uint64
	skipTo      atomic.Uint64
	inCycle     atomic.Bool
	paused      atomic.Bool
	aborted     atomic.Bool
	processGain atomic.Uint32
	gains       [MaxChannels]atomic.Uint32
	clockPos    atomic.Uint64
	clockNS     atomic.Int64
	lastDrainNS atomic.Int64
	openedNS    atomic.Int64
	drainCalls  atomic.Uint64

	// ScheduledBound is how long after the last Drain wall-clock fallback may advance progress.
	ScheduledBound time.Duration
	// StartBound is how long after opening a never-drained stream fallback may advance progress.
	StartBound time.Duration
}

// NewAudioStream creates a stream for format with room for capacityFrames frames. A zero
// capacity defaults to one second of audio at the format's sample rate.
func NewAudioStream(format Format, capacityFrames uint64) (*AudioStream, error) {
	if !format.Valid() {
		return nil, ErrInvalidFormat
	}
	if capacityFrames == 0 {
		capacityFrames = uint64(format.Rate)
	}
	stride := format.Stride()
	maxInt := uint64(^uint(0) >> 1)
	if stride <= 0 || capacityFrames > maxInt/uint64(stride) {
		return nil, ErrStreamCapacity
	}
	ring := make([]byte, int(capacityFrames)*stride)
	stream := &AudioStream{
		format:         format,
		stride:         stride,
		capacity:       capacityFrames,
		ring:           ring,
		ScheduledBound: DefaultScheduledBound,
		StartBound:     DefaultStartBound,
	}
	now := time.Now().UnixNano()
	stream.openedNS.Store(now)
	stream.clockNS.Store(now)
	unity := math.Float32bits(1)
	stream.processGain.Store(unity)
	for i := range stream.gains {
		stream.gains[i].Store(unity)
	}
	return stream, nil
}

// Write copies as many complete frames from pcm as fit ahead of the consumer and returns the
// number of frames written. It never blocks.
func (s *AudioStream) Write(pcm []byte) (int, error) {
	if s.aborted.Load() {
		return 0, ErrStreamAborted
	}
	if s.stride <= 0 {
		return 0, ErrInvalidFormat
	}
	total := len(pcm) / s.stride
	if total == 0 {
		return 0, nil
	}
	write := s.writePos.Load()
	read := s.readPos.Load()
	var occupied uint64
	if write > read {
		occupied = write - read
	}
	if occupied >= s.capacity {
		return 0, nil
	}
	count := uint64(total)
	if space := s.capacity - occupied; count > space {
		count = space
	}
	s.copyIn(write, int(count), pcm)
	s.writePos.Store(write + count)
	return int(count), nil
}

// Drain fills dst with the next available frames, applying gain, and pads underruns, aborted
// streams, and paused streams with silence. It returns the number of complete frames written to
// dst. It allocates nothing and never blocks.
func (s *AudioStream) Drain(dst []byte) int {
	s.inCycle.Store(true)
	frames := 0
	if s.stride > 0 {
		frames = len(dst) / s.stride
	}
	if frames > 0 {
		nbytes := frames * s.stride
		if s.aborted.Load() || s.paused.Load() {
			WriteSilence(s.format, dst[:nbytes])
		} else {
			skip := s.skipTo.Load()
			read := s.readPos.Load()
			if skip > read {
				read = advanceMaxUint64(&s.readPos, skip)
			}
			write := s.writePos.Load()
			var available uint64
			if write > read {
				available = write - read
			}
			consume := uint64(frames)
			if consume > available {
				consume = available
			}
			var channelGains [MaxChannels]float32
			for c := 0; c < int(s.format.Channels) && c < MaxChannels; c++ {
				channelGains[c] = math.Float32frombits(s.gains[c].Load())
			}
			processGain := math.Float32frombits(s.processGain.Load())
			done := 0
			if consume > 0 {
				done = s.copyOut(read, int(consume), dst, channelGains, processGain)
				if done > 0 {
					advanceMaxUint64(&s.readPos, read+uint64(done))
				}
			}
			if done < frames {
				WriteSilence(s.format, dst[done*s.stride:nbytes])
			}
		}
	}
	now := time.Now().UnixNano()
	s.lastDrainNS.Store(now)
	s.drainCalls.Add(1)
	storeMaxInt64(&s.clockNS, now)
	s.inCycle.Store(false)
	return frames
}

// Stop pauses playback with a single atomic store.
func (s *AudioStream) Stop() { s.paused.Store(true) }

// Start resumes playback with a single atomic store without clearing an abort.
func (s *AudioStream) Start() { s.paused.Store(false) }

// Abort silences playback with a single atomic store. Start does not clear it.
func (s *AudioStream) Abort() { s.aborted.Store(true) }

// Reset discards queued frames, starts a new played-progress epoch, and clears the abort flag.
// Paused state is unchanged. It waits briefly if a Drain is actively copying so the producer
// cannot overwrite slots still being read.
func (s *AudioStream) Reset() {
	pos := s.writePos.Load()
	skip := advanceMaxUint64(&s.skipTo, pos)
	advanceMaxUint64(&s.base, skip)
	advanceMaxUint64(&s.clockPos, skip)
	for s.inCycle.Load() {
		runtime.Gosched()
	}
	advanceMaxUint64(&s.readPos, s.skipTo.Load())
	s.aborted.Store(false)
}

// SetChannelGain clamps gain to [0, 1], treating non-finite values as zero.
func (s *AudioStream) SetChannelGain(channel int, gain float64) {
	if channel < 0 || channel >= MaxChannels {
		return
	}
	s.gains[channel].Store(math.Float32bits(clampGain(gain)))
}

// SetProcessGain clamps gain to [0, 1], treating non-finite values as zero.
func (s *AudioStream) SetProcessGain(gain float64) {
	s.processGain.Store(math.Float32bits(clampGain(gain)))
}

func clampGain(gain float64) float32 {
	if math.IsNaN(gain) || math.IsInf(gain, 0) {
		return 0
	}
	if gain < 0 {
		return 0
	}
	if gain > 1 {
		return 1
	}
	return float32(gain)
}

// BufferedFrames returns the number of queued frames not yet consumed or discarded.
func (s *AudioStream) BufferedFrames() uint64 {
	write := s.writePos.Load()
	read := s.consumedFrames()
	if write <= read {
		return 0
	}
	return write - read
}

// PlayedFrames returns the frames played or discarded since the last Reset.
func (s *AudioStream) PlayedFrames() uint64 {
	pos := s.progressPos()
	base := s.base.Load()
	if pos <= base {
		return 0
	}
	return pos - base
}

// IsPaused reports whether the stream is paused.
func (s *AudioStream) IsPaused() bool { return s.paused.Load() }

// IsAborted reports whether the stream is aborted.
func (s *AudioStream) IsAborted() bool { return s.aborted.Load() }

// AdvanceClock advances progress by wall-clock elapsed time when no Drain has occurred recently
// (past StartBound before the first Drain, or past ScheduledBound after Drain has started),
// capped at buffered frames. It returns total PlayedFrames().
func (s *AudioStream) AdvanceClock(now time.Time) uint64 {
	nowNS := now.UnixNano()
	stalled := false
	if s.drainCalls.Load() == 0 {
		if nowNS-s.openedNS.Load() > int64(s.StartBound) {
			stalled = true
		}
	} else {
		if nowNS-s.lastDrainNS.Load() > int64(s.ScheduledBound) {
			stalled = true
		}
	}
	if !stalled {
		storeMaxInt64(&s.clockNS, nowNS)
		return s.PlayedFrames()
	}
	elapsed := nowNS - s.clockNS.Load()
	if elapsed > 0 {
		consumed := s.progressPos()
		write := s.writePos.Load()
		if write > consumed {
			advance := framesForDuration(elapsed, s.format.Rate)
			if available := write - consumed; advance > available {
				advance = available
			}
			if advance > 0 {
				advanceMaxUint64(&s.clockPos, consumed+advance)
			}
		}
	}
	storeMaxInt64(&s.clockNS, nowNS)
	return s.PlayedFrames()
}

func (s *AudioStream) consumedFrames() uint64 {
	read := s.readPos.Load()
	if skip := s.skipTo.Load(); skip > read {
		return skip
	}
	return read
}

func (s *AudioStream) progressPos() uint64 {
	pos := s.consumedFrames()
	if clock := s.clockPos.Load(); clock > pos {
		return clock
	}
	return pos
}

func (s *AudioStream) copyIn(pos uint64, frames int, src []byte) {
	written := 0
	remaining := frames
	for remaining > 0 {
		offset := pos % s.capacity
		chunk := s.capacity - offset
		if chunk > uint64(remaining) {
			chunk = uint64(remaining)
		}
		srcStart := written * s.stride
		srcEnd := srcStart + int(chunk)*s.stride
		dstStart := offset * uint64(s.stride)
		dstEnd := (offset + chunk) * uint64(s.stride)
		copy(s.ring[dstStart:dstEnd], src[srcStart:srcEnd])
		written += int(chunk)
		pos += chunk
		remaining -= int(chunk)
	}
}

func (s *AudioStream) copyOut(pos uint64, frames int, dst []byte, gains [MaxChannels]float32, processGain float32) int {
	written := 0
	remaining := frames
	for remaining > 0 {
		offset := pos % s.capacity
		chunk := s.capacity - offset
		if chunk > uint64(remaining) {
			chunk = uint64(remaining)
		}
		srcStart := offset * uint64(s.stride)
		srcEnd := (offset + chunk) * uint64(s.stride)
		dstStart := written * s.stride
		dstEnd := dstStart + int(chunk)*s.stride
		n := ApplyGain(s.format, s.ring[srcStart:srcEnd], dst[dstStart:dstEnd], gains, processGain)
		if n <= 0 {
			break
		}
		written += n
		pos += uint64(n)
		remaining -= n
		if n != int(chunk) {
			break
		}
	}
	return written
}

func framesForDuration(ns int64, rate uint32) uint64 {
	if ns <= 0 {
		return 0
	}
	elapsed := uint64(ns)
	const second = uint64(time.Second)
	return (elapsed/second)*uint64(rate) + (elapsed%second)*uint64(rate)/second
}

func advanceMaxUint64(target *atomic.Uint64, value uint64) uint64 {
	for {
		current := target.Load()
		if value <= current {
			return current
		}
		if target.CompareAndSwap(current, value) {
			return value
		}
	}
}

func storeMaxInt64(target *atomic.Int64, value int64) int64 {
	for {
		current := target.Load()
		if value <= current {
			return current
		}
		if target.CompareAndSwap(current, value) {
			return value
		}
	}
}
