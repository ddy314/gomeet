// Media Foundation camera, Windows x64. One outstanding asynchronous read,
// owned by a dedicated MTA capture thread in Go. No camera access on load.
#define WIN32_LEAN_AND_MEAN
#define NOMINMAX
#define _WIN32_WINNT 0x0a00
#include <windows.h>
#include <initguid.h>
#include <d3d10_1.h>
#include <mfapi.h>
#include <mferror.h>
#include <mfidl.h>
#include <mfreadwrite.h>
#include <wrl/client.h>
#include <cstdint>
#include <cstdlib>
#include <new>
using Microsoft::WRL::ComPtr;
#define API extern "C" __declspec(dllexport)
#define CHECK(call)                                                                                          \
    do {                                                                                                     \
        HRESULT hr_ = (call);                                                                                \
        if (FAILED(hr_)) return hr_;                                                                         \
    } while (0)
static constexpr DWORD stream = MF_SOURCE_READER_FIRST_VIDEO_STREAM;

// The callback keeps its own COM lifetime. No callback can reference a Go
// pointer, a closed Camera, or a buffer used by the encoder.
struct Callback final : IMFSourceReaderCallback {
    LONG refs = 1;
    HANDLE ready = CreateEventW(nullptr, FALSE, FALSE, nullptr);
    ComPtr<IMFSample> sample;
    HRESULT status = S_OK;

    ~Callback() {
        if (ready) CloseHandle(ready);
    }
    HRESULT STDMETHODCALLTYPE QueryInterface(REFIID id, void** result) override {
        if (!result) return E_POINTER;
        *result = nullptr;
        if (id != IID_IUnknown && id != __uuidof(IMFSourceReaderCallback)) return E_NOINTERFACE;
        *result = static_cast<IMFSourceReaderCallback*>(this);
        AddRef();
        return S_OK;
    }
    ULONG STDMETHODCALLTYPE AddRef() override { return InterlockedIncrement(&refs); }
    ULONG STDMETHODCALLTYPE Release() override {
        const ULONG left = InterlockedDecrement(&refs);
        if (!left) delete this;
        return left;
    }
    HRESULT STDMETHODCALLTYPE OnFlush(DWORD) override { return S_OK; }
    HRESULT STDMETHODCALLTYPE OnEvent(DWORD, IMFMediaEvent*) override { return S_OK; }
    HRESULT STDMETHODCALLTYPE OnReadSample(HRESULT hr, DWORD, DWORD flags, LONGLONG, IMFSample* s) override {
        status = hr;
        if (flags & (MF_SOURCE_READERF_ERROR | MF_SOURCE_READERF_ENDOFSTREAM |
                     MF_SOURCE_READERF_CURRENTMEDIATYPECHANGED | MF_SOURCE_READERF_NATIVEMEDIATYPECHANGED))
            status = E_FAIL;
        sample = s;
        SetEvent(ready);
        return S_OK;
    }
};

struct Camera {
    ComPtr<IMFMediaSource> source;
    ComPtr<IMFSourceReader> reader;
    ComPtr<Callback> cb;
    UINT32 w = 0, h = 0;
    LONG stride = 0;

    ~Camera() {
        if (reader) reader->Flush(stream);
        reader.Reset();
        if (source) source->Shutdown();
    }

    HRESULT request() { return reader->ReadSample(stream, 0, nullptr, nullptr, nullptr, nullptr); }

    HRESULT open(UINT32 width, UINT32 height, UINT32 fps) {
        ComPtr<IMFAttributes> attrs;
        CHECK(MFCreateAttributes(&attrs, 1));
        CHECK(attrs->SetGUID(MF_DEVSOURCE_ATTRIBUTE_SOURCE_TYPE,
                             MF_DEVSOURCE_ATTRIBUTE_SOURCE_TYPE_VIDCAP_GUID));
        IMFActivate** devices = nullptr;
        UINT32 count = 0;
        CHECK(MFEnumDeviceSources(attrs.Get(), &devices, &count));
        HRESULT hr = count ? devices[0]->ActivateObject(IID_PPV_ARGS(&source)) : E_FAIL;
        for (UINT32 i = 0; i < count; ++i)
            devices[i]->Release();
        CoTaskMemFree(devices);
        CHECK(hr);

        cb.Attach(new (std::nothrow) Callback);
        if (!cb || !cb->ready) return E_OUTOFMEMORY;
        attrs.Reset();
        CHECK(MFCreateAttributes(&attrs, 3));
        CHECK(attrs->SetUnknown(MF_SOURCE_READER_ASYNC_CALLBACK, cb.Get()));
        CHECK(attrs->SetUINT32(MF_SOURCE_READER_ENABLE_VIDEO_PROCESSING, TRUE));
        CHECK(attrs->SetUINT32(MF_LOW_LATENCY, TRUE));
        CHECK(MFCreateSourceReaderFromMediaSource(source.Get(), attrs.Get(), &reader));

        // Prefer a mode close to the requested size and rate. USB devices
        // can expose many variants with identical dimensions.
        ComPtr<IMFMediaType> best;
        uint64_t score = UINT64_MAX;
        for (DWORD i = 0; i < 1024; ++i) {
            ComPtr<IMFMediaType> t;
            if (FAILED(reader->GetNativeMediaType(stream, i, &t))) break;
            UINT32 x = 0, y = 0, num = 0, den = 0;
            if (FAILED(MFGetAttributeSize(t.Get(), MF_MT_FRAME_SIZE, &x, &y)) || x < 2 || y < 2 || x > 2560 ||
                y > 1440)
                continue;
            MFGetAttributeRatio(t.Get(), MF_MT_FRAME_RATE, &num, &den);
            const int rate = den ? static_cast<int>(num / den) : 0;
            const auto cost = std::abs(int(width) - int(x)) + std::abs(int(height) - int(y)) +
                              (rate < int(fps) - 1 ? 500 : 0) + 3LL * std::abs(int(fps) - rate);
            if (uint64_t(cost) < score) {
                best = t;
                score = cost;
            }
        }
        if (best) reader->SetCurrentMediaType(stream, nullptr, best.Get());
        ComPtr<IMFMediaType> rgb;
        CHECK(MFCreateMediaType(&rgb));
        CHECK(rgb->SetGUID(MF_MT_MAJOR_TYPE, MFMediaType_Video));
        CHECK(rgb->SetGUID(MF_MT_SUBTYPE, MFVideoFormat_RGB32));
        CHECK(reader->SetCurrentMediaType(stream, nullptr, rgb.Get()));
        ComPtr<IMFMediaType> actual;
        CHECK(reader->GetCurrentMediaType(stream, &actual));
        GUID subtype;
        CHECK(actual->GetGUID(MF_MT_SUBTYPE, &subtype));
        CHECK(MFGetAttributeSize(actual.Get(), MF_MT_FRAME_SIZE, &w, &h));
        if (subtype != MFVideoFormat_RGB32 || w < 2 || h < 2 || w > 2560 || h > 1440) return E_INVALIDARG;
        UINT32 pitch = 0;
        if (SUCCEEDED(actual->GetUINT32(MF_MT_DEFAULT_STRIDE, &pitch)))
            stride = static_cast<LONG>(pitch);
        else
            CHECK(MFGetStrideForBitmapInfoHeader(MFVideoFormat_RGB32.Data1, w, &stride));
        return request();
    }

    bool convert(BYTE* dst, const BYTE* src, LONG pitch) {
        const auto row = std::abs(int64_t(pitch));
        if (!src || row < w * 4 || row > 65536) return false;
        for (UINT32 y = 0; y < h; ++y) {
            const BYTE* p = src + int64_t(y) * pitch;
            for (UINT32 x = 0; x < w; ++x, p += 4, dst += 4) {
                dst[0] = p[2];
                dst[1] = p[1];
                dst[2] = p[0];
                dst[3] = 255;
            }
        }
        return true;
    }

    int read(BYTE* dst, UINT32 size) {
        if (!dst || size < w * h * 4) return -1;
        DWORD wait = WaitForSingleObject(cb->ready, 25);
        if (wait == WAIT_TIMEOUT) return 0;
        if (wait != WAIT_OBJECT_0 || FAILED(cb->status)) return -1;
        ComPtr<IMFSample> sample;
        sample.Swap(cb->sample);
        if (FAILED(request())) return -1;
        if (!sample) return 0; // stream tick
        ComPtr<IMFMediaBuffer> buf;
        if (FAILED(sample->ConvertToContiguousBuffer(&buf))) return -1;
        ComPtr<IMF2DBuffer> plane;
        BYTE* top = nullptr;
        LONG pitch = 0;
        if (SUCCEEDED(buf.As(&plane)) && SUCCEEDED(plane->Lock2D(&top, &pitch))) {
            const bool ok = convert(dst, top, pitch);
            plane->Unlock2D();
            return ok ? 1 : -1;
        }
        DWORD bytes = 0;
        if (FAILED(buf->Lock(&top, nullptr, &bytes))) return -1;
        const auto row = std::abs(int64_t(stride));
        bool ok = false;
        if (top && row * h <= bytes) {
            if (stride < 0) top += row * (h - 1);
            ok = convert(dst, top, stride);
        }
        buf->Unlock();
        return ok ? 1 : -1;
    }
};

API Camera* gm_camera_open_v1(UINT32 w, UINT32 h, UINT32 fps, UINT32* shape) {
    if (!shape || !w || !h || w > 2560 || h > 1440 || !fps || fps > 120) return nullptr;
    if (FAILED(CoInitializeEx(nullptr, COINIT_MULTITHREADED))) return nullptr;
    if (SUCCEEDED(MFStartup(MF_VERSION))) {
        auto* c = new (std::nothrow) Camera;
        if (c && SUCCEEDED(c->open(w, h, fps))) {
            shape[0] = c->w;
            shape[1] = c->h;
            return c;
        }
        delete c;
        MFShutdown();
    }
    CoUninitialize();
    return nullptr;
}
API int gm_camera_read_v1(Camera* c, BYTE* dst, UINT32 size) {
    return c ? c->read(dst, size) : -1;
}
API void gm_camera_close_v1(Camera* c) {
    if (!c) return;
    delete c;
    MFShutdown();
    CoUninitialize();
}
