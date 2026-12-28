// Copyright (c) 2026 Storm Dragon
// Authors: Storm Dragon, Angus Kola
// SPDX-License-Identifier: GPL-3.0-or-later

package sound

/*
#cgo pkg-config: gstreamer-1.0
#include <gst/gst.h>
#include <stdlib.h>

typedef struct {
    GstElement *pipeline;
    GstElement *source;
    guint64 pts;
    guint32 rate;
} cthulhu_pcm_sink;

static cthulhu_pcm_sink *cthulhu_pcm_open(const char *sink, guint32 rate, gboolean is_test, GError **error) {
    if (!gst_init_check(NULL, NULL, error)) return NULL;
    gchar *description = NULL;
    if (is_test) {
        description = g_strdup_printf(
            "appsrc name=source is-live=false format=time ! "
            "audio/x-raw,format=S16LE,rate=%u,channels=2,layout=interleaved ! "
            "audioconvert ! audioresample ! fakesink sync=false",
            rate);
    } else {
        description = g_strdup_printf(
            "appsrc name=source is-live=true format=time ! "
            "audio/x-raw,format=S16LE,rate=%u,channels=2,layout=interleaved ! "
            "audioconvert ! audioresample ! %s",
            rate, sink);
    }
    GstElement *pipeline = gst_parse_launch(description, error);
    g_free(description);
    if (*error != NULL) {
        if (pipeline) gst_object_unref(pipeline);
        return NULL;
    }
    GstElement *source = gst_bin_get_by_name(GST_BIN(pipeline), "source");
    if (source == NULL) {
        g_set_error_literal(error, g_quark_from_static_string("cthulhu-sound"), 2, "missing appsrc");
        gst_object_unref(pipeline);
        return NULL;
    }
    g_object_set(source, "stream-type", 0, "block", FALSE, NULL);
    if (gst_element_set_state(pipeline, GST_STATE_PLAYING) == GST_STATE_CHANGE_FAILURE) {
        g_set_error_literal(error, g_quark_from_static_string("cthulhu-sound"), 1, "cannot start persistent audio pipeline");
        gst_object_unref(source);
        gst_element_set_state(pipeline, GST_STATE_NULL);
        gst_object_unref(pipeline);
        return NULL;
    }
    cthulhu_pcm_sink *out = g_new0(cthulhu_pcm_sink, 1);
    out->pipeline = pipeline;
    out->source = source;
    out->pts = 0;
    out->rate = rate;
    return out;
}

static int cthulhu_pcm_push(cthulhu_pcm_sink *pcm, const void *data, size_t length, guint64 frames, GError **error) {
    if (pcm == NULL || pcm->source == NULL) return -1;
    GstBuffer *buffer = gst_buffer_new_allocate(NULL, length, NULL);
    gst_buffer_fill(buffer, 0, data, length);
    guint64 duration = gst_util_uint64_scale(frames, GST_SECOND, pcm->rate);
    GST_BUFFER_PTS(buffer) = pcm->pts;
    GST_BUFFER_DURATION(buffer) = duration;
    pcm->pts += duration;
    GstFlowReturn flow = GST_FLOW_OK;
    g_signal_emit_by_name(pcm->source, "push-buffer", buffer, &flow);
    gst_buffer_unref(buffer);
    if (flow != GST_FLOW_OK) {
        g_set_error(error, g_quark_from_static_string("cthulhu-sound"), 3, "audio push failed (%d)", (int)flow);
        return -1;
    }
    return 0;
}

static int cthulhu_pcm_check_error(cthulhu_pcm_sink *pcm, GError **error) {
    if (pcm == NULL || pcm->pipeline == NULL) return -1;
    GstBus *bus = gst_element_get_bus(pcm->pipeline);
    GstMessage *message = gst_bus_pop_filtered(bus, GST_MESSAGE_ERROR);
    gst_object_unref(bus);
    if (message == NULL) return 0;
    gst_message_parse_error(message, error, NULL);
    gst_message_unref(message);
    return -1;
}

static void cthulhu_pcm_flush(cthulhu_pcm_sink *pcm) {
    if (pcm == NULL || pcm->source == NULL || pcm->pipeline == NULL) return;
    gst_element_send_event(pcm->source, gst_event_new_flush_start());
    gst_element_send_event(pcm->source, gst_event_new_flush_stop(TRUE));
    pcm->pts = 0;
}

static void cthulhu_pcm_close(cthulhu_pcm_sink *pcm) {
    if (pcm == NULL) return;
    if (pcm->source != NULL) {
        gst_object_unref(pcm->source);
        pcm->source = NULL;
    }
    if (pcm->pipeline != NULL) {
        gst_element_set_state(pcm->pipeline, GST_STATE_NULL);
        gst_object_unref(pcm->pipeline);
        pcm->pipeline = NULL;
    }
    g_free(pcm);
}
*/
import "C"

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"time"
	"unsafe"
)

const persistentChunkFrames = 1024

type pcmPipelineKey struct {
	sink string
	rate uint32
}

type pcmPipeline struct {
	mu     sync.Mutex
	key    pcmPipelineKey
	isTest bool
	handle *C.cthulhu_pcm_sink
	stream *AudioStream
	closed bool
}

var (
	persistentMu      sync.Mutex
	persistentCache   = make(map[pcmPipelineKey]*pcmPipeline)
	persistentCreated atomic.Uint64
)

func getPersistentPipeline(sink string, rate uint32, isTest bool) (*pcmPipeline, error) {
	key := pcmPipelineKey{sink: sink, rate: rate}
	persistentMu.Lock()
	existing, ok := persistentCache[key]
	if ok && !existing.closed {
		persistentMu.Unlock()
		return existing, nil
	}
	persistentMu.Unlock()

	nativeSink := C.CString(sink)
	defer C.free(unsafe.Pointer(nativeSink))
	var nativeErr *C.GError
	testFlag := C.gboolean(0)
	if isTest {
		testFlag = 1
	}
	handle := C.cthulhu_pcm_open(nativeSink, C.guint32(rate), testFlag, &nativeErr)
	if nativeErr != nil {
		defer C.g_error_free(nativeErr)
		return nil, errors.New(C.GoString(nativeErr.message))
	}
	if handle == nil {
		return nil, errors.New("cannot create persistent audio pipeline")
	}
	format := Format{Sample: SampleS16, Channels: 2, Rate: rate}
	stream, err := NewAudioStream(format, uint64(rate))
	if err != nil {
		C.cthulhu_pcm_close(handle)
		return nil, err
	}
	entry := &pcmPipeline{key: key, isTest: isTest, handle: handle, stream: stream}

	persistentMu.Lock()
	if other, exists := persistentCache[key]; exists && !other.closed {
		persistentMu.Unlock()
		C.cthulhu_pcm_close(handle)
		return other, nil
	}
	persistentCache[key] = entry
	persistentMu.Unlock()
	persistentCreated.Add(1)
	return entry, nil
}

func removePersistentCache(entry *pcmPipeline) {
	persistentMu.Lock()
	if current, ok := persistentCache[entry.key]; ok && current == entry {
		delete(persistentCache, entry.key)
	}
	persistentMu.Unlock()
}

// ClosePersistentPipelines shuts down all cached persistent GStreamer audio
// pipelines and releases their native resources.
func ClosePersistentPipelines() {
	persistentMu.Lock()
	entries := make([]*pcmPipeline, 0, len(persistentCache))
	for _, entry := range persistentCache {
		entries = append(entries, entry)
	}
	clear(persistentCache)
	persistentMu.Unlock()

	for _, entry := range entries {
		entry.mu.Lock()
		if !entry.closed {
			entry.closed = true
			C.cthulhu_pcm_close(entry.handle)
			entry.handle = nil
		}
		entry.mu.Unlock()
	}
}

func playPersistentWAV(ctx context.Context, sink string, isTest bool, data []byte, volume, pan float64) (bool, error) {
	header, payload, err := DecodeWAV(data)
	if err != nil {
		return false, err
	}
	if header.AudioFormat != WaveFormatPCM || header.BitsPerSample != 16 || (header.Channels != 1 && header.Channels != 2) {
		return false, nil
	}
	if header.SampleRate < MinRate || header.SampleRate > MaxRate {
		return false, nil
	}
	stereo, err := ApplyPanVolumeS16LE(payload, int(header.Channels), volume, pan)
	if err != nil {
		return false, err
	}
	if len(stereo) == 0 {
		return true, nil
	}
	entry, err := getPersistentPipeline(sink, header.SampleRate, isTest)
	if err != nil {
		return false, err
	}
	entry.mu.Lock()
	if entry.closed || entry.handle == nil {
		entry.mu.Unlock()
		return false, errors.New("persistent audio pipeline closed")
	}
	defer entry.mu.Unlock()

	stream := entry.stream
	stream.Reset()
	stream.Start()

	const stride = 4 // stereo S16LE
	totalFrames := len(stereo) / stride
	if totalFrames == 0 {
		return true, nil
	}
	chunkBuf := make([]byte, persistentChunkFrames*stride)
	offset := 0
	for offset < len(stereo) {
		if err := ctx.Err(); err != nil {
			stream.Abort()
			C.cthulhu_pcm_flush(entry.handle)
			stream.Reset()
			return true, err
		}
		written, err := stream.Write(stereo[offset:])
		if err != nil {
			return true, err
		}
		offset += written * stride
		for buffered := stream.BufferedFrames(); buffered > 0; buffered = stream.BufferedFrames() {
			if err := ctx.Err(); err != nil {
				stream.Abort()
				C.cthulhu_pcm_flush(entry.handle)
				stream.Reset()
				return true, err
			}
			want := int(buffered)
			if want > persistentChunkFrames {
				want = persistentChunkFrames
			}
			frames := stream.Drain(chunkBuf[:want*stride])
			if frames == 0 {
				break
			}
			nbytes := frames * stride
			var nativeErr *C.GError
			rc := C.cthulhu_pcm_push(entry.handle, unsafe.Pointer(&chunkBuf[0]), C.size_t(nbytes), C.guint64(frames), &nativeErr)
			if nativeErr != nil {
				msg := C.GoString(nativeErr.message)
				C.g_error_free(nativeErr)
				entry.closed = true
				C.cthulhu_pcm_close(entry.handle)
				entry.handle = nil
				removePersistentCache(entry)
				return true, errors.New(msg)
			}
			if rc < 0 {
				entry.closed = true
				C.cthulhu_pcm_close(entry.handle)
				entry.handle = nil
				removePersistentCache(entry)
				return true, errors.New("persistent audio push failed")
			}
			if !isTest {
				chunkDur := time.Duration(frames) * time.Second / time.Duration(header.SampleRate)
				timer := time.NewTimer(chunkDur)
				select {
				case <-ctx.Done():
					timer.Stop()
					stream.Abort()
					C.cthulhu_pcm_flush(entry.handle)
					stream.Reset()
					return true, ctx.Err()
				case <-timer.C:
				}
				stream.AdvanceClock(time.Now())
			}
		}
	}
	var nativeErr *C.GError
	if C.cthulhu_pcm_check_error(entry.handle, &nativeErr) < 0 {
		msg := "persistent audio pipeline error"
		if nativeErr != nil {
			msg = C.GoString(nativeErr.message)
			C.g_error_free(nativeErr)
		}
		entry.closed = true
		C.cthulhu_pcm_close(entry.handle)
		entry.handle = nil
		removePersistentCache(entry)
		return true, errors.New(msg)
	}
	return true, nil
}
