// Single-threaded PipeWire control loop. No RT callbacks enter Go and
// only explicitly linked application audio can feed this private stream.
#include <pipewire/pipewire.h>
#include <spa/param/audio/format-utils.h>
#include <unistd.h>
#include <errno.h>

typedef struct Audio Audio;
typedef struct Object {
    struct spa_list link;
    Audio *audio;
    uint32_t id;
    int kind;
    bool inspected;
    struct pw_properties *props;
    struct pw_proxy *proxy;
    struct spa_hook listener;
} Object;

struct Audio {
    struct pw_main_loop *loop;
    struct pw_context *ctx;
    struct pw_core *core;
    struct pw_registry *registry;
    struct pw_stream *stream;
    struct spa_hook registry_hook, core_hook, stream_hook;
    struct spa_list objects;
    bool changed, failed;
    // Up to ~85 ms storage. Data is drained at every loop iteration.
    float pcm[8192];
    size_t samples;
};

static void update(Object *o, const struct spa_dict *props) {
    if (!props) return;
    if (pw_properties_update(o->props, props) != 0 || !o->inspected)
        o->audio->changed = true;
    o->inspected = true;
}
static void node_info(void *data, const struct pw_node_info *i) {
    update(data, i->props);
}
static void client_info(void *data, const struct pw_client_info *i) {
    update(data, i->props);
}
static const struct pw_node_events node_events = {
    PW_VERSION_NODE_EVENTS, .info = node_info,
};
static const struct pw_client_events client_events = {
    PW_VERSION_CLIENT_EVENTS, .info = client_info,
};

static void add(void *data, uint32_t id, uint32_t perms, const char *type,
                uint32_t version, const struct spa_dict *props) {
    (void)perms;
    Audio *a = data;
    if (!props) return;
    int kind;
    if (!strcmp(type, PW_TYPE_INTERFACE_Node)) kind = 1;
    else if (!strcmp(type, PW_TYPE_INTERFACE_Client)) kind = 0;
    else if (!strcmp(type, PW_TYPE_INTERFACE_Port)) kind = 2;
    else if (!strcmp(type, PW_TYPE_INTERFACE_Link)) kind = 3;
    else return;
    Object *o = calloc(1, sizeof(*o));
    if (!o || !(o->props = pw_properties_new_dict(props))) {
        free(o);
        a->failed = true;
        return;
    }
    o->kind = kind;
    o->inspected = kind >= 2;
    o->id = id;
    o->audio = a;
    spa_list_append(&a->objects, &o->link);
    a->changed = true;
    // The global properties alone often omit the owner PID. Query the
    // node and its client so PulseAudio and native applications both work.
    if (!strcmp(type, PW_TYPE_INTERFACE_Node)) {
        o->proxy = pw_registry_bind(a->registry, id, type, SPA_MIN(version, (uint32_t)PW_VERSION_NODE), 0);
        if (o->proxy) pw_node_add_listener((struct pw_node*)o->proxy, &o->listener, &node_events, o);
    } else if (!strcmp(type, PW_TYPE_INTERFACE_Client)) {
        o->proxy = pw_registry_bind(a->registry, id, type, SPA_MIN(version, (uint32_t)PW_VERSION_CLIENT), 0);
        if (o->proxy) pw_client_add_listener((struct pw_client*)o->proxy, &o->listener, &client_events, o);
    }
}
static void dispose(Object *o) {
    if (o->proxy) pw_proxy_destroy(o->proxy);
    pw_properties_free(o->props);
    spa_list_remove(&o->link);
    free(o);
}
static void removed(void *data, uint32_t id) {
    Audio *a = data;
    Object *o;
    spa_list_for_each(o, &a->objects, link) {
        if (o->id == id) {
            dispose(o);
            a->changed = true;
            return;
        }
    }
}
static const struct pw_registry_events registry_events = {
    PW_VERSION_REGISTRY_EVENTS, .global = add, .global_remove = removed,
};

static void core_error(void *data, uint32_t id, int seq, int res, const char *msg) {
    (void)seq; (void)msg;
    // A short-lived client may disappear between registry_bind and
    // listener setup. PipeWire reports ENOENT even on core id 0 for
    // operations on that vanished proxy. The next graph update removes it.
    if ((id == PW_ID_CORE && res != -ENOENT) || res == -EPIPE)
        ((Audio*)data)->failed = true;
}
static const struct pw_core_events core_events = {
    PW_VERSION_CORE_EVENTS, .error = core_error,
};

static void process(void *data) {
    Audio *a = data;
    struct pw_buffer *b = pw_stream_dequeue_buffer(a->stream);
    if (!b) return;
    struct spa_data *d = &b->buffer->datas[0];
    if (d->data && d->chunk && d->chunk->offset <= d->maxsize &&
        d->chunk->size <= d->maxsize - d->chunk->offset) {
        size_t n = (d->chunk->size / (2 * sizeof(float))) * 2;
        if (n + a->samples > SPA_N_ELEMENTS(a->pcm)) a->samples = 0;
        if (n <= SPA_N_ELEMENTS(a->pcm)) {
            memcpy(a->pcm + a->samples, (uint8_t*)d->data + d->chunk->offset, n * sizeof(float));
            a->samples += n;
        }
    }
    pw_stream_queue_buffer(a->stream, b);
}
static void state(void *data, enum pw_stream_state old, enum pw_stream_state next, const char *msg) {
    (void)old; (void)msg;
    if (next == PW_STREAM_STATE_ERROR || next == PW_STREAM_STATE_UNCONNECTED)
        ((Audio*)data)->failed = true;
}
static const struct pw_stream_events events = {
    PW_VERSION_STREAM_EVENTS, .process = process, .state_changed = state,
};

void gm_pw_close(Audio *a) {
    if (a->stream) pw_stream_destroy(a->stream);
    Object *o, *tmp;
    spa_list_for_each_safe(o, tmp, &a->objects, link) dispose(o);
    if (a->registry) pw_proxy_destroy((struct pw_proxy*)a->registry);
    if (a->core) pw_core_disconnect(a->core);
    if (a->ctx) pw_context_destroy(a->ctx);
    if (a->loop) {
        pw_loop_leave(pw_main_loop_get_loop(a->loop));
        pw_main_loop_destroy(a->loop);
    }
    free(a);
}

void gm_pw_init(void) { pw_init(NULL, NULL); }

Audio *gm_pw_open(const char *name) {
    Audio *a = calloc(1, sizeof(*a));
    if (!a) return NULL;
    spa_list_init(&a->objects);
    if (!(a->loop = pw_main_loop_new(NULL))) goto fail;
    pw_loop_enter(pw_main_loop_get_loop(a->loop));
    a->ctx = pw_context_new(pw_main_loop_get_loop(a->loop), NULL, 0);
    if (!a->ctx || !(a->core = pw_context_connect(a->ctx, NULL, 0))) goto fail;
    pw_core_add_listener(a->core, &a->core_hook, &core_events, a);
    a->registry = pw_core_get_registry(a->core, PW_VERSION_REGISTRY, 0);
    if (!a->registry) goto fail;
    pw_registry_add_listener(a->registry, &a->registry_hook, &registry_events, a);
    struct pw_properties *props = pw_properties_new(
        PW_KEY_NODE_NAME, name, PW_KEY_NODE_AUTOCONNECT, "false",
        PW_KEY_MEDIA_CLASS, "Stream/Input/Audio", PW_KEY_MEDIA_TYPE, "Audio",
        PW_KEY_MEDIA_CATEGORY, "Capture", PW_KEY_STREAM_DONT_REMIX, "true",
        PW_KEY_NODE_LATENCY, "480/48000", "adapter.auto-port-config", "{ mode = dsp position = preserve }", NULL);
    if (!props || !(a->stream = pw_stream_new(a->core, name, props))) goto fail;
    pw_stream_add_listener(a->stream, &a->stream_hook, &events, a);
    uint8_t buf[1024];
    struct spa_pod_builder b = SPA_POD_BUILDER_INIT(buf, sizeof buf);
    struct spa_audio_info_raw format = { .format = SPA_AUDIO_FORMAT_F32, .rate = 48000,
        .channels = 2, .position = {SPA_AUDIO_CHANNEL_FL, SPA_AUDIO_CHANNEL_FR} };
    const struct spa_pod *param = spa_format_audio_raw_build(&b, SPA_PARAM_EnumFormat, &format);
    if (!param || pw_stream_connect(a->stream, PW_DIRECTION_INPUT, PW_ID_ANY,
                 PW_STREAM_FLAG_MAP_BUFFERS, &param, 1) < 0) goto fail;
    return a;
fail:
    gm_pw_close(a);
    return NULL;
}

int gm_pw_step(Audio *a, float *samples, uint32_t *node) {
    int ret = pw_loop_iterate(pw_main_loop_get_loop(a->loop), 10);
    if ((ret < 0 && ret != -EINTR) || a->failed) return -1;
    *node = pw_stream_get_node_id(a->stream);
    int n = a->samples;
    a->samples = 0;
    if (a->changed) {
        a->changed = false;
        return -2; // validate the graph before forwarding any further audio
    }
    memcpy(samples, a->pcm, n * sizeof(float));
    return n;
}

// Reference validity ends at the next loop iteration.
Object *gm_pw_next(Audio *a, Object *prev, uint32_t *id, int *type) {
    struct spa_list *item = (prev ? &prev->link : &a->objects)->next;
    if (item == &a->objects) return NULL;
    Object *o = SPA_CONTAINER_OF(item, Object, link);
    *id = o->id;
    *type = o->kind;
    return o;
}
const char *gm_pw_get(Object *o, const char *key) {
    if (!o->inspected) return "";
    const char *v = pw_properties_get(o->props, key);
    return v ? v : "";
}

// Links are owned by this client and never linger on the server.
struct pw_proxy *gm_pw_link(Audio *a, uint32_t out, uint32_t in) {
    char src[16], dst[16];
    snprintf(src, sizeof src, "%u", out);
    snprintf(dst, sizeof dst, "%u", in);
    struct pw_properties *p = pw_properties_new(PW_KEY_LINK_OUTPUT_PORT, src,
        PW_KEY_LINK_INPUT_PORT, dst, PW_KEY_LINK_PASSIVE, "true", NULL);
    if (!p) return NULL;
    struct pw_proxy *proxy = pw_core_create_object(a->core, "link-factory",
        PW_TYPE_INTERFACE_Link, PW_VERSION_LINK, &p->dict, 0);
    pw_properties_free(p);
    return proxy;
}
void gm_pw_unlink(struct pw_proxy *p) { pw_proxy_destroy(p); }
