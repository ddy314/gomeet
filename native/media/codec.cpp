// C ABI. No callbacks into Go and no retained pointers into the Go heap.
// Decode complete Annex B access units only. No demuxer, file or URL input.
#include <cstdint>
#include <cstring>
#include <new>
#include <algorithm>
#include <wels/codec_api.h>
extern "C" {
#include <libavcodec/avcodec.h>
#include <libavutil/hwcontext.h>
#include <libavutil/opt.h>
#include <libswscale/swscale.h>
#ifdef __linux__
#include <libavutil/hwcontext_drm.h>
#endif
}
#ifdef _WIN32
#define API extern "C" __declspec(dllexport)
#else
#define API extern "C" __attribute__((visibility("default")))
#endif

namespace {
struct Codec {
    AVCodecContext *ctx = nullptr;
    AVPacket *packet = av_packet_alloc();
    AVFrame *frame = av_frame_alloc(), *stage = av_frame_alloc();
    SwsContext *scale = nullptr;
    AVPixelFormat hw = AV_PIX_FMT_NONE;
    ISVCEncoder *svc = nullptr;
    int64_t pts = 0;
    int fps = 0, width = 0, height = 0, rate = 0;
    ~Codec() {
        if (svc) {
            svc->Uninitialize();
            WelsDestroySVCEncoder(svc);
        }
        sws_freeContext(scale);
        av_frame_free(&frame);
        av_frame_free(&stage);
        av_packet_free(&packet);
        avcodec_free_context(&ctx);
    }
    bool valid() const { return frame && stage && packet; }
    static AVPixelFormat fmt(AVCodecContext *ctx, const AVPixelFormat *list) {
        auto c = static_cast<Codec *>(ctx->opaque);
        for (; *list != AV_PIX_FMT_NONE; ++list)
            if (*list == c->hw)
                return *list;
        return AV_PIX_FMT_NONE;
    }
    bool device(AVHWDeviceType type, AVPixelFormat pf) {
        hw = pf;
        return av_hwdevice_ctx_create(&ctx->hw_device_ctx, type, nullptr, nullptr, 0) >= 0;
    }
    bool decoder(int mode) {
        const auto *av = avcodec_find_decoder(AV_CODEC_ID_H264);
        if (!av || !(ctx = avcodec_alloc_context3(av)))
            return false;
        ctx->opaque = this;
        ctx->max_pixels = 9437184;
        ctx->thread_count = mode ? 1 : 4;
        ctx->thread_type = FF_THREAD_SLICE;
        ctx->flags |= AV_CODEC_FLAG_LOW_DELAY;
        ctx->err_recognition = AV_EF_EXPLODE;
        if (mode) {
            ctx->get_format = fmt;
            ctx->extra_hw_frames = 8;
            if (mode == 1 && !device(AV_HWDEVICE_TYPE_CUDA, AV_PIX_FMT_CUDA))
                return false;
            if (mode == 2 && !device(AV_HWDEVICE_TYPE_VAAPI, AV_PIX_FMT_VAAPI))
                return false;
            if (mode == 3 && !device(AV_HWDEVICE_TYPE_D3D11VA, AV_PIX_FMT_D3D11))
                return false;
        }
        return avcodec_open2(ctx, av, nullptr) >= 0;
    }
    bool encoder(int mode) {
        frame->format = (mode == 2 || mode == 3) ? AV_PIX_FMT_NV12 : AV_PIX_FMT_YUV420P;
        frame->width = width;
        frame->height = height;
        if (av_frame_get_buffer(frame, 32) < 0)
            return false;
        if (!mode) {
            if (WelsCreateSVCEncoder(&svc) || !svc)
                return false;
            int log = WELS_LOG_QUIET;
            svc->SetOption(ENCODER_OPTION_TRACE_LEVEL, &log);
            SEncParamExt p{};
            if (svc->GetDefaultParams(&p))
                return false;
            p.iUsageType = CAMERA_VIDEO_REAL_TIME;
            p.iPicWidth = width;
            p.iPicHeight = height;
            p.fMaxFrameRate = static_cast<float>(fps);
            p.iTargetBitrate = rate;
            p.iRCMode = RC_BITRATE_MODE;
            p.iTemporalLayerNum = 1;
            p.iSpatialLayerNum = 1;
            p.uiIntraPeriod = std::max(6, 2 * fps);
            p.iMultipleThreadIdc = 4;
            p.iComplexityMode = LOW_COMPLEXITY;
            p.bEnableFrameSkip = true;
            p.bEnableDenoise = false;
            p.bEnableLongTermReference = false;
            p.bEnableSceneChangeDetect = false;
            p.eSpsPpsIdStrategy = CONSTANT_ID;
            auto &l = p.sSpatialLayers[0];
            l.iVideoWidth = width;
            l.iVideoHeight = height;
            l.fFrameRate = p.fMaxFrameRate;
            l.iSpatialBitrate = rate;
            l.sSliceArgument.uiSliceMode = SM_FIXEDSLCNUM_SLICE;
            l.sSliceArgument.uiSliceNum = height >= 360 ? 4 : 1;
            return svc->InitializeExt(&p) == 0;
        }
        const char *name = mode == 1 ? "h264_nvenc" : mode == 2 ? "h264_vaapi" : "h264_mf";
        auto av = avcodec_find_encoder_by_name(name);
        if (!av || !(ctx = avcodec_alloc_context3(av)))
            return false;
        ctx->width = width;
        ctx->height = height;
        ctx->time_base = {1, fps};
        ctx->framerate = {fps, 1};
        ctx->pix_fmt = static_cast<AVPixelFormat>(frame->format);
        ctx->bit_rate = ctx->rc_max_rate = rate;
        ctx->rc_buffer_size = rate / 2;
        ctx->gop_size = std::max(6, 2 * fps);
        ctx->max_b_frames = 0;
        ctx->flags |= AV_CODEC_FLAG_LOW_DELAY;
        if (mode == 1) {
            av_opt_set(ctx->priv_data, "preset", "p3", 0);
            av_opt_set(ctx->priv_data, "tune", "ull", 0);
            av_opt_set_int(ctx->priv_data, "delay", 0, 0);
            av_opt_set_int(ctx->priv_data, "forced-idr", 1, 0);
            av_opt_set_int(ctx->priv_data, "zerolatency", 1, 0);
            av_opt_set(ctx->priv_data, "rc", "vbr", 0);
        } else if (mode == 2) {
            if (!device(AV_HWDEVICE_TYPE_VAAPI, AV_PIX_FMT_VAAPI))
                return false;
            ctx->hw_frames_ctx = av_hwframe_ctx_alloc(ctx->hw_device_ctx);
            if (!ctx->hw_frames_ctx)
                return false;
            auto *pool = (AVHWFramesContext *)ctx->hw_frames_ctx->data;
            pool->format = ctx->pix_fmt = AV_PIX_FMT_VAAPI;
            pool->sw_format = AV_PIX_FMT_NV12;
            pool->width = width;
            pool->height = height;
            pool->initial_pool_size = 6;
            if (av_hwframe_ctx_init(ctx->hw_frames_ctx) < 0)
                return false;
            av_opt_set_int(ctx->priv_data, "async_depth", 1, 0);
            av_opt_set_int(ctx->priv_data, "idr_interval", 0, 0);
        } else {
            av_opt_set_int(ctx->priv_data, "hw_encoding", 1, 0);
        }
        return avcodec_open2(ctx, av, nullptr) >= 0;
    }
};
} // namespace

API void gm_close(Codec *c) { delete c; }
API Codec *gm_decoder(int mode) {
    auto *c = new (std::nothrow) Codec;
    if (!c || !c->valid() || !c->decoder(mode)) {
        delete c;
        return nullptr;
    }
    return c;
}
API int gm_decode(Codec *c, const uint8_t *data, int n, int *size) {
    if (n <= 0 || n > (16 << 20))
        return -1;
    av_frame_unref(c->frame);
    av_frame_unref(c->stage);
    if (av_new_packet(c->packet, n) < 0)
        return -1;
    memcpy(c->packet->data, data, n);
    int rc = avcodec_send_packet(c->ctx, c->packet);
    av_packet_unref(c->packet);
    if (rc < 0)
        return -1;
    rc = avcodec_receive_frame(c->ctx, c->frame);
    if (rc == AVERROR(EAGAIN))
        return 0;
    if (rc < 0 || c->frame->decode_error_flags || c->frame->width < 2 || c->frame->height < 2)
        return -1;
    size[0] = c->frame->width;
    size[1] = c->frame->height;
    return 1;
}
API int gm_pixels(Codec *c, uint8_t *out, int w, int h) {
    AVFrame *src = c->frame;
    if (src->hw_frames_ctx) {
        if (av_hwframe_transfer_data(c->stage, src, 0) < 0)
            return -1;
        src = c->stage;
    }
    if (src->format != AV_PIX_FMT_YUV420P && src->format != AV_PIX_FMT_NV12 &&
        src->format != AV_PIX_FMT_YUVJ420P)
        return -1;
    uint8_t *planes[] = {out, out + w * h, nullptr, nullptr};
    int strides[] = {w, w, 0, 0};
    c->scale = sws_getCachedContext(c->scale, src->width, src->height, static_cast<AVPixelFormat>(src->format),
                                    w, h, AV_PIX_FMT_NV12, SWS_FAST_BILINEAR, nullptr, nullptr, nullptr);
    if (!c->scale)
        return -1;
    return sws_scale(c->scale, src->data, src->linesize, 0, src->height, planes, strides) == h ? 0 : -1;
}
API Codec *gm_encoder(int mode, int w, int h, int fps, int rate) {
    auto *c = new (std::nothrow) Codec;
    if (!c)
        return nullptr;
    c->width = w;
    c->height = h;
    c->fps = fps;
    c->rate = rate;
    if (!c->valid() || !c->encoder(mode)) {
        delete c;
        return nullptr;
    }
    return c;
}
API int gm_encode(Codec *c, const uint8_t *rgba, int w, int h, int stride, int rate, int key, uint8_t *out,
                  int capacity) {
    auto f = c->frame;
    if (av_frame_make_writable(f) < 0)
        return -1;
    const uint8_t *planes[] = {rgba, nullptr, nullptr, nullptr};
    int strides[] = {stride, 0, 0, 0};
    c->scale = sws_getCachedContext(c->scale, w, h, AV_PIX_FMT_RGBA, c->width, c->height,
                                    static_cast<AVPixelFormat>(f->format), SWS_FAST_BILINEAR, nullptr, nullptr,
                                    nullptr);
    if (!c->scale || sws_scale(c->scale, planes, strides, 0, h, f->data, f->linesize) != c->height)
        return -1;
    if (c->svc) {
        if (rate != c->rate) {
            SBitrateInfo info{SPATIAL_LAYER_ALL, rate};
            if (c->svc->SetOption(ENCODER_OPTION_BITRATE, &info))
                return -1;
            c->rate = rate;
        }
        if (key && c->svc->ForceIntraFrame(true))
            return -1;
        SSourcePicture p{};
        p.iColorFormat = videoFormatI420;
        p.iPicWidth = c->width;
        p.iPicHeight = c->height;
        for (int i = 0; i < 3; ++i) {
            p.pData[i] = f->data[i];
            p.iStride[i] = f->linesize[i];
        }
        p.uiTimeStamp = c->pts++ * 1000 / c->fps;
        SFrameBSInfo bs{};
        if (c->svc->EncodeFrame(&p, &bs))
            return -1;
        int total = 0;
        for (int i = 0; i < bs.iLayerNum; ++i) {
            auto l = &bs.sLayerInfo[i];
            for (int j = 0; j < l->iNalCount; ++j) {
                int n = l->pNalLengthInByte[j];
                if (n < 0 || n > capacity - total)
                    return -1;
                total += n;
            }
        }
        int pos = 0;
        for (int i = 0; i < bs.iLayerNum; ++i) {
            auto l = &bs.sLayerInfo[i];
            int n = 0;
            for (int j = 0; j < l->iNalCount; ++j)
                n += l->pNalLengthInByte[j];
            memcpy(out + pos, l->pBsBuf, n);
            pos += n;
        }
        return pos;
    }
    // NVENC supports live rate control. Other drivers may require reopening.
    if (rate != c->rate) {
        if (c->ctx->codec_id != AV_CODEC_ID_H264 || strcmp(c->ctx->codec->name, "h264_nvenc"))
            return -2;
        c->ctx->bit_rate = c->ctx->rc_max_rate = c->rate = rate;
        c->ctx->rc_buffer_size = rate / 2;
    }
    if (c->hw == AV_PIX_FMT_VAAPI) {
        av_frame_unref(c->stage);
        if (av_hwframe_get_buffer(c->ctx->hw_frames_ctx, c->stage, 0) < 0 ||
            av_hwframe_transfer_data(c->stage, f, 0) < 0)
            return -1;
        f = c->stage;
    }
    f->pts = c->pts++;
    f->pict_type = key ? AV_PICTURE_TYPE_I : AV_PICTURE_TYPE_NONE;
    if (avcodec_send_frame(c->ctx, f) < 0)
        return -1;
    int status = avcodec_receive_packet(c->ctx, c->packet);
    if (status == AVERROR(EAGAIN))
        return 0;
    if (status < 0)
        return -1;
    int n = c->packet->size;
    if (n <= 0 || n > capacity)
        n = -1;
    else
        memcpy(out, c->packet->data, n);
    av_packet_unref(c->packet);
    return n;
}

#ifdef __linux__
// Each successful export owns the mapping (and the VA surface it maps)
// through the final GPU fence. The Go holder releases it exactly once.
API AVFrame *gm_export(Codec *c, uint64_t *d) {
    auto *mapped = av_frame_alloc();
    if (!mapped)
        return nullptr;
    mapped->format = AV_PIX_FMT_DRM_PRIME;
    if (av_hwframe_map(mapped, c->frame, AV_HWFRAME_MAP_READ | AV_HWFRAME_MAP_DIRECT) < 0) {
        av_frame_free(&mapped);
        return nullptr;
    }
    auto *drm = (AVDRMFrameDescriptor *)mapped->data[0];
    int count = 0;
    for (int i = 0; i < drm->nb_layers; ++i) {
        const auto &l = drm->layers[i];
        for (int j = 0; j < l.nb_planes; ++j) {
            if (count >= 2) {
                av_frame_free(&mapped);
                return nullptr;
            }
            auto &pl = l.planes[j];
            auto &obj = drm->objects[pl.object_index];
            if (count && obj.format_modifier != d[0]) {
                av_frame_free(&mapped);
                return nullptr;
            }
            d[0] = obj.format_modifier;
            d[1 + 3 * count] = obj.fd;
            d[2 + 3 * count] = pl.offset;
            d[3 + 3 * count] = pl.pitch;
            ++count;
        }
    }
    if (count != 2 || ((AVHWFramesContext *)c->frame->hw_frames_ctx->data)->sw_format != AV_PIX_FMT_NV12) {
        av_frame_free(&mapped);
        return nullptr;
    }
    return mapped;
}
API void gm_unmap(AVFrame *p) { av_frame_free(&p); }
#endif
