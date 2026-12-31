// The capture worker owns this object. No C++ method runs in the speaker
// callback. The bridge borrows PCM buffers only for the duration of a call.
#include <memory>
#include <modules/audio_processing/include/audio_processing.h>
#include <api/scoped_refptr.h>

#ifdef _WIN32
#define API extern "C" __declspec(dllexport)
#else
#define API extern "C" __attribute__((visibility("default")))
#endif

struct Echo {
    rtc::scoped_refptr<webrtc::AudioProcessing> apm{webrtc::AudioProcessingBuilder().Create()};
    const webrtc::StreamConfig format{48000, 1};
};

API Echo* gm_aec_create_v1() noexcept {
    try {
        auto echo = std::make_unique<Echo>();
        if (!echo->apm) return nullptr;
        // WebRTC APM's non-mobile echo controller is AEC3. Leave noise
        // suppression, gain and voice enhancement to GoMeet.
        webrtc::AudioProcessing::Config cfg;
        cfg.echo_canceller.enabled = true;
        cfg.echo_canceller.mobile_mode = false;
        echo->apm->ApplyConfig(cfg);
        if (echo->apm->Initialize() != 0) return nullptr;
        return echo.release();
    } catch (...) {
        return nullptr;
    }
}

API int gm_aec_process_v1(Echo* e, const float* reverse, int count, const float* in, float* out) noexcept {
    if (!e || count < 0 || count > 6 || !in || !out || (count && !reverse)) return -1;
    try {
        // Each channel is mono. Consume actual device periods only, so
        // batching by the audio driver doesn't create synthetic gaps.
        for (int i = 0; i < count; ++i) {
            const float* ref = reverse + i * 480;
            if (e->apm->AnalyzeReverseStream(&ref, e->format) != 0) return -1;
        }
        for (int i = 0; i < 960; i += 480) {
            const float* src = in + i;
            float* dst = out + i;
            // Two 10 ms device periods as initial hardware delay estimate.
            // AEC3 estimates the actual acoustic path from the signal.
            if (e->apm->set_stream_delay_ms(20) != 0 ||
                e->apm->ProcessStream(&src, e->format, e->format, &dst) != 0)
                return -1;
        }
        return 0;
    } catch (...) {
        return -1;
    }
}

API void gm_aec_free_v1(Echo* e) noexcept {
    delete e;
}
