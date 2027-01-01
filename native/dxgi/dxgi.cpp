// Windows 11 x64. Keep the selected desktop on its original D3D11 adapter.
// Only an encoded H.264 access unit crosses the ABI. No SDK runtime ships.
#define WIN32_LEAN_AND_MEAN
#define NOMINMAX
#define _WIN32_WINNT 0x0a00
#include <windows.h>
#include <initguid.h>
#include <d3d11.h>
#include <dxgi1_2.h>
#include <wrl/client.h>
#include <nvEncodeAPI.h>
#include <new>
#include <cstring>

using Microsoft::WRL::ComPtr;
#define API extern "C" __declspec(dllexport)
#define DX(call)                                                                                             \
    do {                                                                                                     \
        if (FAILED(call)) return false;                                                                      \
    } while (0)
#define NV(call)                                                                                             \
    do {                                                                                                     \
        if ((call) != NV_ENC_SUCCESS) return false;                                                          \
    } while (0)

struct Desktop {
    ComPtr<ID3D11Device> device;
    ComPtr<ID3D11DeviceContext> context;
    ComPtr<IDXGIOutputDuplication> dup;
    ComPtr<ID3D11Texture2D> desktop, input;
    ComPtr<ID3D11VideoContext> video;
    ComPtr<ID3D11VideoProcessor> scaler;
    ComPtr<ID3D11VideoProcessorInputView> src;
    ComPtr<ID3D11VideoProcessorOutputView> dst;
    HMODULE lib = nullptr;
    NV_ENCODE_API_FUNCTION_LIST nv{};
    NV_ENC_INITIALIZE_PARAMS init{};
    NV_ENC_CONFIG config{};
    void* encoder = nullptr;
    NV_ENC_REGISTERED_PTR registered = nullptr;
    NV_ENC_OUTPUT_PTR output = nullptr;
    UINT sourceW = 0, sourceH = 0;
    uint64_t tick = 0;
    bool valid = false;

    ~Desktop() {
        if (encoder) {
            if (registered) nv.nvEncUnregisterResource(encoder, registered);
            if (output) nv.nvEncDestroyBitstreamBuffer(encoder, output);
            nv.nvEncDestroyEncoder(encoder);
        }
        if (lib) FreeLibrary(lib);
    }

    bool textures(UINT w, UINT h, UINT fps) {
        D3D11_TEXTURE2D_DESC t{};
        t.Width = sourceW;
        t.Height = sourceH;
        t.Format = DXGI_FORMAT_B8G8R8A8_UNORM;
        t.MipLevels = t.ArraySize = t.SampleDesc.Count = 1;
        t.BindFlags = D3D11_BIND_SHADER_RESOURCE | D3D11_BIND_RENDER_TARGET;
        DX(device->CreateTexture2D(&t, nullptr, &desktop));
        if (sourceW == w && sourceH == h) {
            input = desktop;
            return true;
        }

        // Scale on the GPU using the native D3D11 video processor. NVENC
        // performs BGRA to YUV conversion for both paths.
        ComPtr<ID3D11VideoDevice> vd;
        DX(device.As(&vd));
        DX(context.As(&video));
        D3D11_VIDEO_PROCESSOR_CONTENT_DESC desc{};
        desc.InputFrameFormat = D3D11_VIDEO_FRAME_FORMAT_PROGRESSIVE;
        desc.InputWidth = sourceW;
        desc.InputHeight = sourceH;
        desc.OutputWidth = w;
        desc.OutputHeight = h;
        desc.InputFrameRate = desc.OutputFrameRate = {fps, 1};
        desc.Usage = D3D11_VIDEO_USAGE_PLAYBACK_NORMAL;
        ComPtr<ID3D11VideoProcessorEnumerator> caps;
        DX(vd->CreateVideoProcessorEnumerator(&desc, &caps));
        DX(vd->CreateVideoProcessor(caps.Get(), 0, &scaler));
        t.Width = w;
        t.Height = h;
        DX(device->CreateTexture2D(&t, nullptr, &input));
        D3D11_VIDEO_PROCESSOR_INPUT_VIEW_DESC in{};
        in.ViewDimension = D3D11_VPIV_DIMENSION_TEXTURE2D;
        DX(vd->CreateVideoProcessorInputView(desktop.Get(), caps.Get(), &in, &src));
        D3D11_VIDEO_PROCESSOR_OUTPUT_VIEW_DESC out{};
        out.ViewDimension = D3D11_VPOV_DIMENSION_TEXTURE2D;
        DX(vd->CreateVideoProcessorOutputView(input.Get(), caps.Get(), &out, &dst));
        video->VideoProcessorSetStreamAutoProcessingMode(scaler.Get(), 0, FALSE);
        video->VideoProcessorSetStreamFrameFormat(scaler.Get(), 0, D3D11_VIDEO_FRAME_FORMAT_PROGRESSIVE);
        return true;
    }

    bool open(UINT index, UINT sw, UINT sh, UINT w, UINT h, UINT fps, UINT rate) {
        sourceW = sw;
        sourceH = sh;
        ComPtr<IDXGIFactory1> factory;
        ComPtr<IDXGIAdapter1> adapter;
        ComPtr<IDXGIOutput> monitor;
        ComPtr<IDXGIOutput1> out;
        DX(CreateDXGIFactory1(IID_PPV_ARGS(&factory)));
        DX(factory->EnumAdapters1(0, &adapter));
        DXGI_ADAPTER_DESC1 ad{};
        DX(adapter->GetDesc1(&ad));
        if (ad.VendorId != 0x10de) return false;
        DX(adapter->EnumOutputs(index, &monitor));
        DX(monitor.As(&out));
        DXGI_OUTPUT_DESC info{};
        DX(out->GetDesc(&info));
        const auto& r = info.DesktopCoordinates;
        if (!info.AttachedToDesktop || info.Rotation != DXGI_MODE_ROTATION_IDENTITY ||
            UINT(r.right - r.left) != sw || UINT(r.bottom - r.top) != sh)
            return false;
        DX(D3D11CreateDevice(adapter.Get(), D3D_DRIVER_TYPE_UNKNOWN, nullptr,
                             D3D11_CREATE_DEVICE_BGRA_SUPPORT | D3D11_CREATE_DEVICE_VIDEO_SUPPORT, nullptr, 0,
                             D3D11_SDK_VERSION, &device, nullptr, &context));
        DX(out->DuplicateOutput(device.Get(), &dup));
        if (!textures(w, h, fps)) return false;

        lib = LoadLibraryExW(L"nvEncodeAPI64.dll", nullptr, LOAD_LIBRARY_SEARCH_SYSTEM32);
        if (!lib) return false;
        auto create = reinterpret_cast<decltype(&NvEncodeAPICreateInstance)>(
            GetProcAddress(lib, "NvEncodeAPICreateInstance"));
        if (!create) return false;
        nv.version = NV_ENCODE_API_FUNCTION_LIST_VER;
        NV(create(&nv));
        NV_ENC_OPEN_ENCODE_SESSION_EX_PARAMS session{};
        session.version = NV_ENC_OPEN_ENCODE_SESSION_EX_PARAMS_VER;
        session.apiVersion = NVENCAPI_VERSION;
        session.deviceType = NV_ENC_DEVICE_TYPE_DIRECTX;
        session.device = device.Get();
        NV(nv.nvEncOpenEncodeSessionEx(&session, &encoder));

        init.version = NV_ENC_INITIALIZE_PARAMS_VER;
        init.encodeGUID = NV_ENC_CODEC_H264_GUID;
        init.presetGUID = NV_ENC_PRESET_P3_GUID;
        init.tuningInfo = NV_ENC_TUNING_INFO_ULTRA_LOW_LATENCY;
        init.encodeWidth = init.darWidth = w;
        init.encodeHeight = init.darHeight = h;
        init.frameRateNum = fps;
        init.frameRateDen = 1;
        init.enablePTD = 1;
        NV_ENC_PRESET_CONFIG preset{};
        preset.version = NV_ENC_PRESET_CONFIG_VER;
        preset.presetCfg.version = NV_ENC_CONFIG_VER;
        NV(nv.nvEncGetEncodePresetConfigEx(encoder, init.encodeGUID, init.presetGUID, init.tuningInfo,
                                           &preset));
        config = preset.presetCfg;
        config.version = NV_ENC_CONFIG_VER;
        config.frameIntervalP = 1;
        config.gopLength = fps < 3 ? 6 : 2 * fps;
        auto& avc = config.encodeCodecConfig.h264Config;
        avc.repeatSPSPPS = 1;
        avc.outputAUD = 1;
        avc.idrPeriod = config.gopLength;
        auto& rc = config.rcParams;
        rc.rateControlMode = NV_ENC_PARAMS_RC_VBR;
        rc.averageBitRate = rc.maxBitRate = rate;
        rc.enableLookahead = 0;
        rc.lookaheadDepth = 0;
        rc.zeroReorderDelay = 1;
        rc.vbvBufferSize = rc.vbvInitialDelay = rate / 2;
        init.encodeConfig = &config;
        NV(nv.nvEncInitializeEncoder(encoder, &init));
        NV_ENC_REGISTER_RESOURCE reg{};
        reg.version = NV_ENC_REGISTER_RESOURCE_VER;
        reg.resourceType = NV_ENC_INPUT_RESOURCE_TYPE_DIRECTX;
        reg.resourceToRegister = input.Get();
        reg.width = w;
        reg.height = h;
        reg.bufferFormat = NV_ENC_BUFFER_FORMAT_ARGB;
        reg.bufferUsage = NV_ENC_INPUT_IMAGE;
        NV(nv.nvEncRegisterResource(encoder, &reg));
        registered = reg.registeredResource;
        NV_ENC_CREATE_BITSTREAM_BUFFER bs{};
        bs.version = NV_ENC_CREATE_BITSTREAM_BUFFER_VER;
        NV(nv.nvEncCreateBitstreamBuffer(encoder, &bs));
        output = bs.bitstreamBuffer;
        return true;
    }

    bool update(UINT bitrate) {
        if (!bitrate || bitrate == config.rcParams.averageBitRate) return true;
        NV_ENC_RECONFIGURE_PARAMS next{};
        next.version = NV_ENC_RECONFIGURE_PARAMS_VER;
        next.reInitEncodeParams = init;
        config.rcParams.averageBitRate = config.rcParams.maxBitRate = bitrate;
        NV(nv.nvEncReconfigureEncoder(encoder, &next));
        return true;
    }

    bool capture(IDXGIResource* frame) {
        ComPtr<ID3D11Texture2D> texture;
        DX(frame->QueryInterface(IID_PPV_ARGS(&texture)));
        D3D11_TEXTURE2D_DESC d{};
        texture->GetDesc(&d);
        if (d.Width != sourceW || d.Height != sourceH || d.Format != DXGI_FORMAT_B8G8R8A8_UNORM) return false;
        // Hold a persistent GPU copy for a refresh of a stationary desktop.
        context->CopyResource(desktop.Get(), texture.Get());
        if (scaler) {
            D3D11_VIDEO_PROCESSOR_STREAM stream{};
            stream.Enable = TRUE;
            stream.pInputSurface = src.Get();
            DX(video->VideoProcessorBlt(scaler.Get(), dst.Get(), 0, 1, &stream));
        }
        return true;
    }

    int read(BYTE* data, UINT capacity, UINT bitrate, bool key) {
        if (!update(bitrate)) return -1;
        DXGI_OUTDUPL_FRAME_INFO info{};
        ComPtr<IDXGIResource> frame;
        HRESULT hr = dup->AcquireNextFrame(0, &info, &frame);
        if (hr == DXGI_ERROR_WAIT_TIMEOUT) {
            if (!key || !valid) return 0;
        } else {
            if (FAILED(hr)) return -1;
            valid = frame && capture(frame.Get());
            frame.Reset();
            if (FAILED(dup->ReleaseFrame()) || !valid) return -1;
        }
        NV_ENC_MAP_INPUT_RESOURCE map{};
        map.version = NV_ENC_MAP_INPUT_RESOURCE_VER;
        map.registeredResource = registered;
        if (nv.nvEncMapInputResource(encoder, &map) != NV_ENC_SUCCESS) return -1;
        NV_ENC_PIC_PARAMS pic{};
        pic.version = NV_ENC_PIC_PARAMS_VER;
        pic.inputBuffer = map.mappedResource;
        pic.bufferFmt = map.mappedBufferFmt;
        pic.inputWidth = init.encodeWidth;
        pic.inputHeight = init.encodeHeight;
        pic.pictureStruct = NV_ENC_PIC_STRUCT_FRAME;
        pic.outputBitstream = output;
        pic.inputTimeStamp = tick++;
        if (key) pic.encodePicFlags = NV_ENC_PIC_FLAG_FORCEIDR | NV_ENC_PIC_FLAG_OUTPUT_SPSPPS;
        int n = -1;
        if (nv.nvEncEncodePicture(encoder, &pic) == NV_ENC_SUCCESS) {
            NV_ENC_LOCK_BITSTREAM lock{};
            lock.version = NV_ENC_LOCK_BITSTREAM_VER;
            lock.outputBitstream = output;
            if (nv.nvEncLockBitstream(encoder, &lock) == NV_ENC_SUCCESS) {
                if (lock.bitstreamSizeInBytes && lock.bitstreamSizeInBytes <= capacity) {
                    n = int(lock.bitstreamSizeInBytes);
                    std::memcpy(data, lock.bitstreamBufferPtr, n);
                }
                if (nv.nvEncUnlockBitstream(encoder, output) != NV_ENC_SUCCESS) n = -1;
            }
        }
        if (nv.nvEncUnmapInputResource(encoder, map.mappedResource) != NV_ENC_SUCCESS) return -1;
        return n;
    }
};

API Desktop* gm_dxgi_open_v1(UINT index, UINT sw, UINT sh, UINT w, UINT h, UINT fps, UINT rate) {
    if (index > 63 || sw < 2 || sh < 2 || sw > 16384 || sh > 16384 || w < 2 || h < 2 || w > 2560 ||
        h > 1440 || ((w | h) & 1) || !fps || fps > 120 || !rate)
        return nullptr;
    auto* d = new (std::nothrow) Desktop;
    if (d && d->open(index, sw, sh, w, h, fps, rate)) return d;
    delete d;
    return nullptr;
}
API int gm_dxgi_read_v1(Desktop* d, BYTE* data, UINT cap, UINT rate, int key) {
    return d && data ? d->read(data, cap, rate, key != 0) : -1;
}
API void gm_dxgi_close_v1(Desktop* d) {
    delete d;
}
