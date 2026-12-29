package vcodec

import (
	"context"
	"fmt"
	"runtime"
	"time"
)

func (o Options) deviceArgs() []string {
	if o.Encoder == "h264_vaapi" {
		return []string{"-init_hw_device", "vaapi=va", "-filter_hw_device", "va"}
	}
	return nil
}

// Upload once and keep the scaled NV12 surface on the encoder's device.
// On older CUDA builds scale_cuda can't convert RGB. The probe exercises
// the real input format so these builds keep working with software filters.
func (o Options) gpuScale(camera, direct bool) string {
	upload, scale, pad := "hwupload_cuda,", "scale_cuda", "pad_cuda"
	opts := ":interp_algo=bilinear"
	if o.Encoder == "h264_vaapi" {
		upload, scale, pad, opts = "hwupload,", "scale_vaapi", "pad_vaapi", ""
	}
	if direct {
		upload = ""
	}
	if camera && o.Encoder == "h264_vaapi" {
		opts += ":out_range=tv"
	}
	if !camera {
		// Match the software RGB -> limited-range BT.601 conversion.
		if o.Encoder == "h264_vaapi" {
			opts += ":out_range=tv:out_color_matrix=bt470bg"
		} else {
			opts += ":out_range=tv:out_color_matrix=bt601"
		}
	}
	scale = upload + scale + fmt.Sprintf("=%d:%d:format=nv12:force_original_aspect_ratio=decrease:force_divisible_by=2%s", o.Width, o.Height, opts)
	if camera {
		if direct && o.Encoder == "h264_nvenc" {
			scale += ",colorspace_cuda=range=tv,setparams=range=tv"
		}
		scale = fmt.Sprintf("fps=%d,", o.FPS) + scale + fmt.Sprintf(",%s=%d:%d:(ow-iw)/2:(oh-ih)/2", pad, o.Width, o.Height)
	}
	return scale + ",setsar=1"
}

func (o Options) mjpegArgs() []string {
	// Fail promptly instead of endlessly discarding unsupported packets.
	if o.Encoder == "h264_vaapi" {
		return []string{"-xerror", "-hwaccel", "vaapi", "-hwaccel_device", "va", "-hwaccel_output_format", "vaapi"}
	}
	return []string{"-xerror", "-hwaccel", "cuda", "-hwaccel_output_format", "cuda", "-c:v", "mjpeg_cuvid"}
}

func chooseEncoder(ctx context.Context, path string, o Options, camera bool) Options {
	auto := o.Encoder == "" || o.Encoder == "auto"
	candidates := []string{o.Encoder}
	if auto {
		candidates = []string{"h264_nvenc"}
		if runtime.GOOS == "linux" {
			candidates = append(candidates, "h264_vaapi")
		}
		candidates = append(candidates, "h264_qsv")
		if runtime.GOOS == "windows" {
			candidates = append(candidates, "h264_amf")
		}
	}
	for _, name := range candidates {
		if ctx.Err() != nil {
			break
		}
		o.Encoder = name
		if name == "h264_nvenc" || name == "h264_vaapi" {
			o.gpuFilters = true
			if o.probe(ctx, path, camera) {
				return o
			}
			o.gpuFilters = false
		}
		if !auto || o.probe(ctx, path, camera) {
			return o
		}
	}
	o.Encoder = "libx264"
	return o
}

// Check both IDRs for headers at the requested rate, shortening only the GOP.
func (o Options) probe(ctx context.Context, path string, camera bool) bool {
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	format := "rgba"
	if camera {
		format = "yuv420p"
	}
	args := append(o.deviceArgs(), "-loglevel", "error", "-filter_threads", "2", "-f", "lavfi", "-i",
		fmt.Sprintf("color=size=%dx%d:rate=%d,format=%s", o.Width, o.Height, o.FPS, format), "-frames:v", "3")
	out := o.outputArgs(camera)
	for i, arg := range out {
		if arg == "-g" {
			out[i+1] = "2"
		}
	}
	data, err := command(ctx, path, append(args, out...)...).Output()
	return err == nil && validProbe(data)
}
