// Dependency-free fallback for systems without the v4l2src plugin. Only
// stream from the explicitly selected video node. Do not scan other devices.
#include <linux/videodev2.h>
#include <sys/ioctl.h>
#include <sys/mman.h>
#include <unistd.h>
#include <fcntl.h>
#include <poll.h>
#include <errno.h>
#include <stdint.h>
#include <stdlib.h>
#include <string.h>

typedef struct {
    int fd, streaming;
    uint32_t w, h, stride, mjpeg;
    void *base[4];
    size_t length[4];
} Camera;

static int control(int fd, unsigned long cmd, void *arg) {
    int rc;
    do { rc = ioctl(fd, cmd, arg); } while (rc < 0 && errno == EINTR);
    return rc;
}

void gm_cam_close(Camera *c) {
    enum v4l2_buf_type type = V4L2_BUF_TYPE_VIDEO_CAPTURE;
    if (c->streaming) control(c->fd, VIDIOC_STREAMOFF, &type);
    for (int i = 0; i < 4; i++)
        if (c->base[i] && c->base[i] != MAP_FAILED) munmap(c->base[i], c->length[i]);
    if (c->fd >= 0) close(c->fd);
    free(c);
}

Camera *gm_cam_open(const char *device, uint32_t *width, uint32_t *height, uint32_t fps) {
    Camera *c = calloc(1, sizeof(*c));
    if (!c) return NULL;
    c->fd = open(device, O_RDWR | O_NONBLOCK | O_CLOEXEC | O_NOFOLLOW);
    if (c->fd < 0) goto fail;
    struct v4l2_capability cap = {0};
    if (control(c->fd, VIDIOC_QUERYCAP, &cap) < 0) goto fail;
    uint32_t flags = cap.capabilities & V4L2_CAP_DEVICE_CAPS ? cap.device_caps : cap.capabilities;
    if (!(flags & V4L2_CAP_VIDEO_CAPTURE) || !(flags & V4L2_CAP_STREAMING)) goto fail;

    enum v4l2_buf_type type = V4L2_BUF_TYPE_VIDEO_CAPTURE;
    for (int i = 0; i < 2; i++) {
        struct v4l2_format fmt = { .type = type };
        struct v4l2_pix_format *p = &fmt.fmt.pix;
        p->width = *width;
        p->height = *height;
        p->pixelformat = i ? V4L2_PIX_FMT_YUYV : V4L2_PIX_FMT_MJPEG;
        p->field = V4L2_FIELD_ANY;
        if (control(c->fd, VIDIOC_S_FMT, &fmt) < 0) continue;
        if (p->pixelformat != V4L2_PIX_FMT_YUYV && p->pixelformat != V4L2_PIX_FMT_MJPEG) continue;
        if (!p->width || p->width > 4096 || p->width % 2 || !p->height || p->height > 2160) continue;
        c->mjpeg = p->pixelformat == V4L2_PIX_FMT_MJPEG;
        if (!c->mjpeg && p->bytesperline < 2 * p->width) continue;
        c->w = p->width;
        c->h = p->height;
        c->stride = p->bytesperline;
        break;
    }
    if (!c->w) goto fail;
    *width = c->w;
    *height = c->h;
    struct v4l2_streamparm parm = { .type = type };
    parm.parm.capture.timeperframe = (struct v4l2_fract){1, fps};
    control(c->fd, VIDIOC_S_PARM, &parm); // not all drivers support this
    struct v4l2_requestbuffers req = { .count = 4, .type = type, .memory = V4L2_MEMORY_MMAP };
    if (control(c->fd, VIDIOC_REQBUFS, &req) < 0 || !req.count || req.count > 4) goto fail;
    for (uint32_t i = 0; i < req.count; i++) {
        struct v4l2_buffer b = { .type = type, .memory = V4L2_MEMORY_MMAP, .index = i };
        if (control(c->fd, VIDIOC_QUERYBUF, &b) < 0 || !b.length || b.length > (32u << 20)) goto fail;
        c->length[i] = b.length;
        c->base[i] = mmap(NULL, b.length, PROT_READ | PROT_WRITE, MAP_SHARED, c->fd, b.m.offset);
        if (c->base[i] == MAP_FAILED || control(c->fd, VIDIOC_QBUF, &b) < 0) goto fail;
    }
    if (control(c->fd, VIDIOC_STREAMON, &type) < 0) goto fail;
    c->streaming = 1;
    return c;
fail:
    gm_cam_close(c);
    return NULL;
}

static uint8_t clamp(int v) {
    return v < 0 ? 0 : v > 255 ? 255 : v;
}
static void pixel(uint8_t *dst, int y, int u, int v) {
    int l = 298 * (y - 16) + 128;
    dst[0] = clamp((l + 409*v) >> 8);
    dst[1] = clamp((l - 100*u - 208*v) >> 8);
    dst[2] = clamp((l + 516*u) >> 8);
    dst[3] = 255;
}

// 0 waits for the next sample, negative signals failure, 1 is a complete
// RGBA image, a larger return value is the number of bytes of JPEG data.
int gm_cam_read(Camera *c, uint8_t *dst, uint32_t size) {
    struct pollfd p = { .fd = c->fd, .events = POLLIN };
    int ready = poll(&p, 1, 30);
    if (!ready || (ready < 0 && errno == EINTR)) return 0;
    if (ready < 0 || !(p.revents & POLLIN)) return -1;
    struct v4l2_buffer b = { .type = V4L2_BUF_TYPE_VIDEO_CAPTURE, .memory = V4L2_MEMORY_MMAP };
    if (control(c->fd, VIDIOC_DQBUF, &b) < 0) return errno == EAGAIN ? 0 : -1;
    if (b.index >= 4 || !c->base[b.index] || b.bytesused > c->length[b.index]) return -1;
    uint8_t *src = c->base[b.index];
    int n = 0;
    if (!(b.flags & V4L2_BUF_FLAG_ERROR) && b.bytesused > 1) {
        if (c->mjpeg && b.bytesused <= size) {
            memcpy(dst, src, b.bytesused);
            n = b.bytesused;
        } else if (!c->mjpeg && (size_t)c->h*c->stride <= b.bytesused && c->w*c->h*4 <= size) {
            for (uint32_t y=0; y<c->h; y++) {
                uint8_t *s = src + y*c->stride;
                for (uint32_t x=0; x<c->w; x+=2, s+=4, dst+=8) {
                    pixel(dst, s[0], s[1]-128, s[3]-128);
                    pixel(dst+4, s[2], s[1]-128, s[3]-128);
                }
            }
            n = 1;
        }
    }
    return control(c->fd, VIDIOC_QBUF, &b) < 0 ? -1 : n;
}
