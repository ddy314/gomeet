#include <stdint.h>
#include <stdatomic.h>
#include <gst/app/gstappsink.h>
#include <gst/video/video-event.h>

// Keep GStreamer ownership on this side of the boundary. No callbacks into
// Go, no raw pixel mappings, and no parser/demuxer in the receiving loop.
typedef struct {
    GstElement *pipe;
    GstAppSink *sink;
    GstBus *bus;
    GstElement *encoder;
    gint counts[4];
    _Atomic gint64 pulled;
    gboolean live_screen;
    guint64 last_offset;
    guint request;
    GstSample *sample;
    GstMapInfo map;
} Capture;

int gm_gst_init(void) {
    if (!gst_init_check(NULL, NULL, NULL)) return 0;
    GstElement *src = gst_element_factory_make("pipewiresrc", NULL);
    if (!src) return 1;
    int ok = g_object_class_find_property(G_OBJECT_GET_CLASS(src), "keepalive-time") ? 2 : 1;
    gst_object_unref(src);
    return ok;
}

static void unmap(Capture *c) {
    if (c->sample) {
        gst_buffer_unmap(gst_sample_get_buffer(c->sample), &c->map);
        gst_sample_unref(c->sample);
        c->sample = NULL;
    }
}

void gm_gst_close(Capture *c) {
    unmap(c);
    if (c->pipe) gst_element_set_state(c->pipe, GST_STATE_NULL);
    if (c->encoder) gst_object_unref(c->encoder);
    if (c->bus) gst_object_unref(c->bus);
    if (c->sink) gst_object_unref(c->sink);
    if (c->pipe) gst_object_unref(c->pipe);
    g_free(c);
}

// These counters only see buffer events. No pixels cross the ABI.
static GstPadProbeReturn count_buffer(GstPad *pad, GstPadProbeInfo *info, gpointer count) {
    (void)pad;
    (void)info;
    g_atomic_int_inc((gint *)count);
    return GST_PAD_PROBE_OK;
}

// Only the screenqueue sink's streaming thread accesses last_offset.
// pipewiresrc can give keepalives a new timestamp but the same offset.
static GstPadProbeReturn count_input(GstPad *pad, GstPadProbeInfo *info, gpointer data) {
    Capture *c = data;
    GstBuffer *buffer = GST_PAD_PROBE_INFO_BUFFER(info);
    if (GST_BUFFER_OFFSET_IS_VALID(buffer) && GST_BUFFER_OFFSET(buffer) == c->last_offset)
        g_atomic_int_inc(&c->counts[3]);
    c->last_offset = GST_BUFFER_OFFSET(buffer);
    return count_buffer(pad, info, &c->counts[0]);
}

// Hardware encoders can accept many more pictures even with a single
// appsink slot. If the consumer still holds the previous access unit,
// skip stale raw buffers *before* scaling and encoding. Allow 5 ms for
// the normal copy and packetization path. PipeWire keepalives refresh
// even a desktop that stops changing while the consumer is stalled.
static GstPadProbeReturn admit_screen(GstPad *pad, GstPadProbeInfo *info, gpointer data) {
    Capture *c = data;
    gint64 pulled = atomic_load(&c->pulled);
    if (pulled && g_get_monotonic_time() - pulled >= 5000)
        return GST_PAD_PROBE_DROP;
    return count_buffer(pad, info, &c->counts[1]);
}

static void watch(Capture *c, const char *element, const char *name, unsigned index) {
    GstElement *e = gst_bin_get_by_name(GST_BIN(c->pipe), element);
    if (!e) return;
    GstPad *pad = gst_element_get_static_pad(e, name);
    if (pad) {
        if (index == 0) {
            // Only the desktop configures a leaky screenqueue. Leave
            // cameras, startup probes and lossless test sources alone.
            gint leaky = 0;
            g_object_get(e, "leaky", &leaky, NULL);
            c->live_screen = leaky != 0;
            gst_pad_add_probe(pad, GST_PAD_PROBE_TYPE_BUFFER, count_input, c, NULL);
        } else if (index == 1 && c->live_screen)
            gst_pad_add_probe(pad, GST_PAD_PROBE_TYPE_BUFFER, admit_screen, c, NULL);
        else
            gst_pad_add_probe(pad, GST_PAD_PROBE_TYPE_BUFFER, count_buffer, &c->counts[index], NULL);
        gst_object_unref(pad);
    }
    gst_object_unref(e);
}

void gm_gst_counts(Capture *c, uint32_t *counts) {
    for (guint i = 0; i < G_N_ELEMENTS(c->counts); i++) counts[i] = (uint32_t)g_atomic_int_get(&c->counts[i]);
}

// Only internally constructed pipeline descriptions and portal file
// descriptors are accepted by the Go wrapper.
Capture *gm_gst_open(const char *description) {
    Capture *c = g_new0(Capture, 1);
    atomic_init(&c->pulled, 0);
    GError *e = NULL;
    c->pipe = gst_parse_launch_full(description, NULL, GST_PARSE_FLAG_FATAL_ERRORS, &e);
    if (e) { g_error_free(e); goto fail; }
    if (!c->pipe || !GST_IS_BIN(c->pipe)) goto fail;
    c->last_offset = GST_BUFFER_OFFSET_NONE;
    watch(c, "screenqueue", "sink", 0);
    watch(c, "limiter", "sink", 1);
    watch(c, "limiter", "src", 2);
    c->sink = GST_APP_SINK(gst_bin_get_by_name(GST_BIN(c->pipe), "output"));
    c->encoder = gst_bin_get_by_name(GST_BIN(c->pipe), "encoder");
    c->bus = gst_element_get_bus(c->pipe);
    if (!c->sink || !c->bus ||
        gst_element_set_state(c->pipe, GST_STATE_PLAYING) == GST_STATE_CHANGE_FAILURE) goto fail;
    return c;
fail:
    gm_gst_close(c);
    return NULL;
}

// Return one complete Annex B access unit borrowed until next pull/close.
// 0: no frame yet, -1: EOS, -2: error.
int gm_gst_pull(Capture *c, const uint8_t **data) {
    if (c->live_screen) atomic_store(&c->pulled, 0);
    unmap(c);
    GstMessage *err = gst_bus_pop_filtered(c->bus, GST_MESSAGE_ERROR);
    if (err) {
        gst_message_unref(err);
        return -2;
    }
    GstSample *s = gst_app_sink_try_pull_sample(c->sink, 25 * GST_MSECOND);
    if (!s) {
        return gst_app_sink_is_eos(c->sink) ? -1 : 0;
    }
    GstBuffer *b = gst_sample_get_buffer(s);
    if (!b || !gst_buffer_map(b, &c->map, GST_MAP_READ)) {
        gst_sample_unref(s);
        return -2;
    }
    if (c->live_screen) atomic_store(&c->pulled, g_get_monotonic_time());
    c->sample = s;
    *data = c->map.data;
    if (!c->map.size || c->map.size > G_MAXINT) return -2;
    return (int)c->map.size;
}

// Zero bitrate and no key request checks that this backend supports live
// updates. Drivers without a mutable bitrate property keep restart control.
int gm_gst_update(Capture *c, uint32_t rate, int key) {
    if (!c->encoder) return 0;
    GParamSpec *spec = g_object_class_find_property(G_OBJECT_GET_CLASS(c->encoder), "bitrate");
    if (!spec || !(spec->flags & GST_PARAM_MUTABLE_PLAYING) || !G_IS_PARAM_SPEC_UINT(spec)) return 0;
    if (rate) {
        GParamSpecUInt *bounds = G_PARAM_SPEC_UINT(spec);
        if (rate < bounds->minimum || rate > bounds->maximum) return 0;
        GParamSpec *max_spec = g_object_class_find_property(G_OBJECT_GET_CLASS(c->encoder), "max-bitrate");
        if (max_spec && (max_spec->flags & GST_PARAM_MUTABLE_PLAYING) && G_IS_PARAM_SPEC_UINT(max_spec)) {
            g_object_set(c->encoder, "max-bitrate", rate, NULL);
        }
        g_object_set(c->encoder, "bitrate", rate, NULL);
        guint actual = 0;
        g_object_get(c->encoder, "bitrate", &actual, NULL);
        if (actual != rate) return 0;
    }
    if (!key) return 1;
    GstPad *pad = gst_element_get_static_pad(c->encoder, "src");
    if (!pad) return 0;
    GstEvent *event = gst_video_event_new_upstream_force_key_unit(GST_CLOCK_TIME_NONE, TRUE, ++c->request);
    int sent = gst_pad_send_event(pad, event);
    gst_object_unref(pad);
    return sent;
}
