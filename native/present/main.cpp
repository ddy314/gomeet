// Optional standalone GPU surface. stdin is the room's decrypted Annex B
// stream; stdout is a status pipe. Never open URLs or load user scripts.
#include <mpv/client.h>
#include <cstdio>
#include <cstdlib>
#include <string>

static void option(mpv_handle *p, const char *name, const char *value) {
    if (mpv_set_option_string(p, name, value) < 0) {
        std::fprintf(stderr, "Unsupported option %s\n", name);
        std::exit(2);
    }
}

static std::string property(mpv_handle *p, const char *key) {
    char *raw = mpv_get_property_string(p, key);
    std::string value = raw ? raw : "";
    mpv_free(raw);
    return value;
}

static int run() {
    auto *p = mpv_create();
    if (!p) return 2;
    option(p, "config", "no");
    option(p, "load-scripts", "no");
    option(p, "osc", "no");
    option(p, "terminal", "no");
    option(p, "input-default-bindings", "no");
    option(p, "input-vo-keyboard", "yes");
    option(p, "audio", "no");
    option(p, "sub", "no");
    option(p, "sub-auto", "no");
    option(p, "osd-level", "0");
    option(p, "title", "GoMeet");
    option(p, "fullscreen", "yes");
    option(p, "cache", "no");
    option(p, "demuxer", "lavf");
    option(p, "demuxer-lavf-format", "h264");
    option(p, "demuxer-lavf-o", "probesize=32,analyzeduration=1,protocol_whitelist=pipe");
    option(p, "demuxer-lavf-buffersize", "4096");
    option(p, "demuxer-readahead-secs", "0");
    option(p, "vd-lavc-threads", "1");
    option(p, "vd-lavc-o", "flags=+low_delay,max_pixels=9437184");
    option(p, "untimed", "yes");
    option(p, "vo", "gpu-next");
    option(p, "gpu-api", "vulkan");
    option(p, "vulkan-swap-mode", "mailbox");
    // Use the compositor’s Vulkan presentation clock only once. Older
    // mpv versions may not expose the Wayland-specific pacing option.
    mpv_set_option_string(p, "wayland-internal-vsync", "no");
    mpv_set_option_string(p, "hwdec-software-fallback", "no");
    option(p, "hwdec", "vulkan,vaapi,nvdec");
    if (mpv_initialize(p) < 0) return 2;
    const char *keys[] = {"define-section", "gomeet",
        "ESC script-message leave\nF11 script-message leave\n"
        "CLOSE_WIN script-message leave\nMBTN_LEFT_DBL script-message leave\n"
        "WHEEL_UP add video-zoom 0.15\nWHEEL_DOWN add video-zoom -0.15\n"
        "Ctrl+0 set video-zoom 0\n0 set video-zoom 0", "force", nullptr};
    const char *enable[] = {"enable-section", "gomeet", "exclusive", nullptr};
    const char *load[] = {"loadfile", "-", nullptr};
    if (mpv_command(p, keys) < 0 || mpv_command(p, enable) < 0 ||
        mpv_command(p, load) < 0) return 2;

    // This is a single-use child. Do not wait for the demuxer to read
    // another stdin packet at shutdown (the presenter may be paused).
    if (mpv_observe_property(p, 1, "time-pos", MPV_FORMAT_DOUBLE) < 0) return 2;
    bool ready = false;
    int64_t lastProgress = 0;
    for (;;) {
        auto *e = mpv_wait_event(p, -1);
        if (e->event_id == MPV_EVENT_CLIENT_MESSAGE) {
            auto *msg = static_cast<mpv_event_client_message *>(e->data);
            if (msg->num_args && std::string(msg->args[0]) == "leave") {
                std::puts("leave");
                std::fflush(stdout);
                return 0;
            }
        }
        if (e->event_id == MPV_EVENT_SHUTDOWN) return 2;
        if (ready && e->event_id == MPV_EVENT_PROPERTY_CHANGE) {
            auto *prop = static_cast<mpv_event_property *>(e->data);
            const auto now = mpv_get_time_us(p);
            if (prop->format == MPV_FORMAT_DOUBLE && now - lastProgress >= 250000) {
                std::puts("frame");
                std::fflush(stdout);
                lastProgress = now;
            }
            continue;
        }
        if (e->event_id == MPV_EVENT_END_FILE) return 2;
        if (e->event_id != MPV_EVENT_PLAYBACK_RESTART &&
            !(ready && e->event_id == MPV_EVENT_VIDEO_RECONFIG)) continue;
        const auto hw = property(p, "hwdec-current");
        const auto format = property(p, "video-out-params/pixelformat");
        if ((format.empty() || hw.empty()) && ready) continue; // between sequence headers
        if (!((hw == "vulkan" && format == "vulkan") ||
              (hw == "nvdec" && format == "cuda") ||
              (hw == "vaapi" && format == "vaapi"))) {
            std::fprintf(stderr, "No direct surface (%s/%s)\n", hw.c_str(), format.c_str());
            return 2;
        }
        if (!ready) {
            std::printf("ready %s\n", hw.c_str());
            std::fflush(stdout);
            ready = true;
        }
    }
}

// Avoid running library global destructors while the demuxer is blocked
// in stdin. The OS closes the single session's handles on process exit.
int main() { std::_Exit(run()); }
