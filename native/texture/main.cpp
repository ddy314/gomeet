// In-process Media Foundation decoder. The window duplicates each newly
// published NT handle. No raw video crosses the C ABI.
#include <new>
#include <cstring>
#define WIN32_LEAN_AND_MEAN
#define NOMINMAX
#define _WIN32_WINNT 0x0a00
#include <windows.h>
#include <initguid.h>
#include <d3d10_1.h>
#include <d3d11.h>
#include <dxgi1_2.h>
#include <mfapi.h>
#include <mferror.h>
#include <mftransform.h>
#include <wmcodecdsp.h>
#include <wrl/client.h>
#include <cstdint>


using Microsoft::WRL::ComPtr;

#define CHECK(expr) do { HRESULT hr_ = (expr); if (FAILED(hr_)) return hr_; } while (0)

// Match MyGo's display adapter on hybrid desktops. The default DXGI
// adapter in a helper process need not drive the primary display.
static ComPtr<IDXGIAdapter1> displayAdapter() {
    ComPtr<IDXGIFactory1> factory;
    if (FAILED(CreateDXGIFactory1(IID_PPV_ARGS(&factory)))) return {};
    for (UINT i = 0; ; ++i) {
        ComPtr<IDXGIAdapter1> adapter;
        if (FAILED(factory->EnumAdapters1(i, &adapter))) return {};
        for (UINT j = 0; ; ++j) {
            ComPtr<IDXGIOutput> output;
            if (FAILED(adapter->EnumOutputs(j, &output))) break;
            DXGI_OUTPUT_DESC d{};
            if (SUCCEEDED(output->GetDesc(&d)) && d.AttachedToDesktop &&
                !d.DesktopCoordinates.left && !d.DesktopCoordinates.top) return adapter;
        }
    }
}

struct Surface {
    ComPtr<ID3D11Texture2D> texture;
    ComPtr<IDXGIKeyedMutex> mutex;
    HANDLE handle = nullptr;
    UINT width = 0, height = 0;

    ~Surface() { if (handle) CloseHandle(handle); }

    HRESULT create(ID3D11Device *dev, UINT w, UINT h) {
        D3D11_TEXTURE2D_DESC d{};
        d.Width = w;
        d.Height = h;
        d.ArraySize = d.MipLevels = d.SampleDesc.Count = 1;
        d.Format = DXGI_FORMAT_B8G8R8A8_UNORM;
        d.BindFlags = D3D11_BIND_RENDER_TARGET | D3D11_BIND_SHADER_RESOURCE;
        d.MiscFlags = D3D11_RESOURCE_MISC_SHARED_NTHANDLE | D3D11_RESOURCE_MISC_SHARED_KEYEDMUTEX;
        CHECK(dev->CreateTexture2D(&d, nullptr, &texture));
        CHECK(texture.As(&mutex));
        ComPtr<IDXGIResource1> shared;
        CHECK(texture.As(&shared));
        CHECK(shared->CreateSharedHandle(nullptr, DXGI_SHARED_RESOURCE_READ | DXGI_SHARED_RESOURCE_WRITE, nullptr, &handle));
        width = w;
        height = h;
        return S_OK;
    }
};

struct Record { uint64_t handle; uint32_t width, height; };

struct Decoder {
    Record output{};
    ComPtr<ID3D11Device> dev;
    ComPtr<ID3D11DeviceContext> context;
    ComPtr<ID3D11VideoDevice> video;
    ComPtr<ID3D11VideoContext> renderer;
    ComPtr<ID3D11VideoProcessorEnumerator> caps;
    ComPtr<ID3D11VideoProcessor> processor;
    ComPtr<IMFDXGIDeviceManager> manager;
    ComPtr<IMFTransform> decoder;
    Surface surfaces[6]; // one per adaptive size, held through engine shutdown
    Surface *target = nullptr;
    UINT width = 0, height = 0, paddedW = 0, paddedH = 0;
    LONGLONG stamp = 0;

    HRESULT format() {
        for (DWORD i = 0; i < 64; ++i) {
            ComPtr<IMFMediaType> type;
            CHECK(decoder->GetOutputAvailableType(0, i, &type));
            GUID subtype;
            CHECK(type->GetGUID(MF_MT_SUBTYPE, &subtype));
            if (subtype != MFVideoFormat_NV12) continue;
            CHECK(decoder->SetOutputType(0, type.Get(), 0));
            width = height = 0;
            MFGetAttributeSize(type.Get(), MF_MT_FRAME_SIZE, &width, &height);
            if (width > 2560 || height > 1440) return E_INVALIDARG;
            target = nullptr;
            return S_OK;
        }
        return E_FAIL;
    }

    HRESULT init() {
        auto adapter = displayAdapter();
        CHECK(D3D11CreateDevice(adapter.Get(), adapter ? D3D_DRIVER_TYPE_UNKNOWN : D3D_DRIVER_TYPE_HARDWARE, nullptr,
            D3D11_CREATE_DEVICE_BGRA_SUPPORT | D3D11_CREATE_DEVICE_VIDEO_SUPPORT,
            nullptr, 0, D3D11_SDK_VERSION, &dev, nullptr, &context));
        ComPtr<ID3D10Multithread> mt;
        CHECK(dev.As(&mt));
        mt->SetMultithreadProtected(TRUE);
        CHECK(dev.As(&video));
        CHECK(context.As(&renderer));
        UINT token;
        CHECK(MFCreateDXGIDeviceManager(&token, &manager));
        CHECK(manager->ResetDevice(dev.Get(), token));
        CHECK(CoCreateInstance(__uuidof(CMSH264DecoderMFT), nullptr, CLSCTX_INPROC_SERVER, IID_PPV_ARGS(&decoder)));
        ComPtr<IMFAttributes> attr;
        CHECK(decoder->GetAttributes(&attr));
        CHECK(attr->SetUINT32(MF_LOW_LATENCY, TRUE));
        CHECK(decoder->ProcessMessage(MFT_MESSAGE_SET_D3D_MANAGER, reinterpret_cast<ULONG_PTR>(manager.Get())));
        ComPtr<IMFMediaType> input;
        CHECK(MFCreateMediaType(&input));
        CHECK(input->SetGUID(MF_MT_MAJOR_TYPE, MFMediaType_Video));
        CHECK(input->SetGUID(MF_MT_SUBTYPE, MFVideoFormat_H264));
        CHECK(decoder->SetInputType(0, input.Get(), 0));
        CHECK(format());
        CHECK(decoder->ProcessMessage(MFT_MESSAGE_NOTIFY_BEGIN_STREAMING, 0));
        return decoder->ProcessMessage(MFT_MESSAGE_NOTIFY_START_OF_STREAM, 0);
    }

    HRESULT configure(UINT w, UINT h) {
        if (!width || !height || width > w || height > h || w > 2560 || h > 1472) return E_INVALIDARG;
        D3D11_VIDEO_PROCESSOR_CONTENT_DESC desc{};
        desc.InputFrameFormat = D3D11_VIDEO_FRAME_FORMAT_PROGRESSIVE;
        desc.InputWidth = paddedW = w;
        desc.InputHeight = paddedH = h;
        desc.OutputWidth = width;
        desc.OutputHeight = height;
        desc.InputFrameRate = desc.OutputFrameRate = {60, 1};
        desc.Usage = D3D11_VIDEO_USAGE_PLAYBACK_NORMAL;
        processor.Reset();
        caps.Reset();
        CHECK(video->CreateVideoProcessorEnumerator(&desc, &caps));
        CHECK(video->CreateVideoProcessor(caps.Get(), 0, &processor));
        RECT crop{0, 0, static_cast<LONG>(width), static_cast<LONG>(height)};
        renderer->VideoProcessorSetStreamSourceRect(processor.Get(), 0, TRUE, &crop);
        renderer->VideoProcessorSetStreamAutoProcessingMode(processor.Get(), 0, FALSE);
        for (auto &s : surfaces) {
            if (!s.handle) CHECK(s.create(dev.Get(), width, height));
            if (s.width == width && s.height == height) {
                target = &s;
                return S_OK;
            }
        }
        return E_FAIL;
    }

    HRESULT show(IMFSample *sample) {
        ComPtr<IMFMediaBuffer> buffer;
        ComPtr<IMFDXGIBuffer> gpu;
        ComPtr<ID3D11Texture2D> src;
        CHECK(sample->GetBufferByIndex(0, &buffer));
        CHECK(buffer.As(&gpu)); // system-memory fallback belongs to GoMeet
        CHECK(gpu->GetResource(IID_PPV_ARGS(&src)));
        D3D11_TEXTURE2D_DESC d;
        src->GetDesc(&d);
        if (d.Format != DXGI_FORMAT_NV12) return E_FAIL;
        if (!target || paddedW != d.Width || paddedH != d.Height) CHECK(configure(d.Width, d.Height));
        UINT index;
        CHECK(gpu->GetSubresourceIndex(&index));
        D3D11_VIDEO_PROCESSOR_INPUT_VIEW_DESC vi{};
        vi.ViewDimension = D3D11_VPIV_DIMENSION_TEXTURE2D;
        vi.Texture2D.ArraySlice = index / d.MipLevels;
        D3D11_VIDEO_PROCESSOR_OUTPUT_VIEW_DESC vo{};
        vo.ViewDimension = D3D11_VPOV_DIMENSION_TEXTURE2D;
        ComPtr<ID3D11VideoProcessorInputView> in;
        ComPtr<ID3D11VideoProcessorOutputView> out;
        CHECK(video->CreateVideoProcessorInputView(src.Get(), caps.Get(), &vi, &in));
        CHECK(video->CreateVideoProcessorOutputView(target->texture.Get(), caps.Get(), &vo, &out));
        D3D11_VIDEO_PROCESSOR_STREAM stream{};
        stream.Enable = TRUE;
        stream.pInputSurface = in.Get();
        HRESULT lock = target->mutex->AcquireSync(0, 5);
        if (lock == WAIT_TIMEOUT) return S_FALSE;
        if (lock != S_OK) return E_FAIL;
        HRESULT blit = renderer->VideoProcessorBlt(processor.Get(), out.Get(), 0, 1, &stream);
        CHECK(target->mutex->ReleaseSync(0));
        CHECK(blit);
        output = {reinterpret_cast<uintptr_t>(target->handle), width, height};
        return S_OK;
    }

    HRESULT push(const uint8_t *bytes, DWORD size) {
        output = {};
        ComPtr<IMFSample> sample;
        ComPtr<IMFMediaBuffer> data;
        CHECK(MFCreateSample(&sample));
        CHECK(MFCreateMemoryBuffer(size, &data));
        BYTE *p;
        CHECK(data->Lock(&p, nullptr, nullptr));
        memcpy(p, bytes, size);
        CHECK(data->Unlock());
        CHECK(data->SetCurrentLength(size));
        CHECK(sample->AddBuffer(data.Get()));
        CHECK(sample->SetSampleTime(stamp));
        CHECK(sample->SetSampleDuration(166667));
        stamp += 166667;
        CHECK(decoder->ProcessInput(0, sample.Get(), 0));
        for (int i = 0; i < 16; ++i) {
            MFT_OUTPUT_DATA_BUFFER output{};
            DWORD flags = 0;
            HRESULT hr = decoder->ProcessOutput(0, 1, &output, &flags);
            if (output.pEvents) output.pEvents->Release();
            ComPtr<IMFSample> frame;
            frame.Attach(output.pSample);
            if (hr == MF_E_TRANSFORM_NEED_MORE_INPUT) return S_OK;
            if (hr == MF_E_TRANSFORM_STREAM_CHANGE) { CHECK(format()); continue; }
            CHECK(hr);
            if (frame) CHECK(show(frame.Get()));
        }
        return E_FAIL;
    }
};

#define API extern "C" __declspec(dllexport)
API Decoder *gm_texture_open() {
    if (FAILED(CoInitializeEx(nullptr, COINIT_MULTITHREADED))) return nullptr;
    if (FAILED(MFStartup(MF_VERSION))) {CoUninitialize();return nullptr;}
    auto d = new(std::nothrow) Decoder;
    if (d && SUCCEEDED(d->init())) return d;
    delete d;
    MFShutdown();
    CoUninitialize();
    return nullptr;
}
API int gm_texture_push(Decoder *d, const uint8_t *bytes, uint32_t n, Record *out) {
    if (!n || n > (4u << 20) || FAILED(d->push(bytes,n))) return -1;
    *out = d->output;
    return out->handle ? 1 : 0;
}
API void gm_texture_close(Decoder *d) {
    delete d;
    MFShutdown();
    CoUninitialize();
}
