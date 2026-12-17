#include "framebuffer.hpp"

#include <cerrno>
#include <cstdio>
#include <cstdlib>
#include <cstring>
#include <fcntl.h>
#include <linux/fb.h>
#include <linux/kd.h>
#include <sys/ioctl.h>
#include <sys/mman.h>
#include <unistd.h>
#include <vector>

#include <drm/drm.h>
#include <drm/drm_mode.h>

namespace {

int drmIoctl(int fd, unsigned long request, void* arg) {
    int ret;
    do {
        ret = ioctl(fd, request, arg);
    } while (ret == -1 && (errno == EINTR || errno == EAGAIN));
    return ret;
}

} // namespace

DisplayPresenter::~DisplayPresenter() {
    Shutdown();
}

void DisplayPresenter::EnterGraphicsTTY() {
    // Non attivare KD_GRAPHICS se si usa console seriale
    FILE* f = std::fopen("/proc/cmdline", "r");
    if (f) {
        char buf[512] = {};
        size_t n = std::fread(buf, 1, sizeof(buf) - 1, f);
        buf[n] = '\0';
        std::fclose(f);
        if (std::strstr(buf, "console=ttyS0") != nullptr) {
            return;
        }
    }

    tty_fd_ = open("/dev/tty1", O_RDWR | O_CLOEXEC);
    if (tty_fd_ < 0) {
        tty_fd_ = open("/dev/tty0", O_RDWR | O_CLOEXEC);
    }
    if (tty_fd_ >= 0) {
        if (ioctl(tty_fd_, KDGETMODE, &prev_kd_mode_) == 0) {
            if (ioctl(tty_fd_, KDSETMODE, KD_GRAPHICS) == 0) {
                tty_graphics_set_ = true;
            }
        }
        // Nascondi cursore hardware tty tramite ANSI
        const char* hide_cursor = "\033[?25l";
        ssize_t ignored = write(tty_fd_, hide_cursor, std::strlen(hide_cursor));
        (void)ignored;
    }
}

void DisplayPresenter::LeaveGraphicsTTY() {
    if (tty_fd_ >= 0) {
        if (tty_graphics_set_) {
            ioctl(tty_fd_, KDSETMODE, prev_kd_mode_);
            tty_graphics_set_ = false;
        }
        const char* show_cursor = "\033[?25h";
        ssize_t ignored = write(tty_fd_, show_cursor, std::strlen(show_cursor));
        (void)ignored;
        close(tty_fd_);
        tty_fd_ = -1;
    }
}

bool DisplayPresenter::InitDRM(std::string& out_info, std::string& out_error) {
    for (int card = 0; card < 4; ++card) {
        char dev_path[64];
        std::snprintf(dev_path, sizeof(dev_path), "/dev/dri/card%d", card);
        int fd = open(dev_path, O_RDWR | O_CLOEXEC);
        if (fd < 0) {
            continue;
        }

        if (drmIoctl(fd, DRM_IOCTL_SET_MASTER, nullptr) == 0) {
            drm_is_master_ = true;
        }

        drm_mode_card_res res = {};
        if (drmIoctl(fd, DRM_IOCTL_MODE_GETRESOURCES, &res) != 0 || res.count_connectors == 0 || res.count_crtcs == 0) {
            close(fd);
            continue;
        }

        std::vector<uint32_t> conns(res.count_connectors);
        std::vector<uint32_t> crtcs(res.count_crtcs);
        std::vector<uint32_t> encs(res.count_encoders ? res.count_encoders : 1);
        std::vector<uint32_t> fbs(res.count_fbs ? res.count_fbs : 1);

        res.connector_id_ptr = reinterpret_cast<uint64_t>(conns.data());
        res.crtc_id_ptr = reinterpret_cast<uint64_t>(crtcs.data());
        res.encoder_id_ptr = reinterpret_cast<uint64_t>(encs.data());
        res.fb_id_ptr = reinterpret_cast<uint64_t>(fbs.data());

        if (drmIoctl(fd, DRM_IOCTL_MODE_GETRESOURCES, &res) != 0) {
            close(fd);
            continue;
        }

        bool found = false;
        uint32_t chosen_conn = 0;
        uint32_t chosen_crtc = 0;
        drm_mode_modeinfo chosen_mode = {};

        for (uint32_t cid : conns) {
            drm_mode_get_connector conn = {};
            conn.connector_id = cid;
            if (drmIoctl(fd, DRM_IOCTL_MODE_GETCONNECTOR, &conn) != 0) {
                continue;
            }
            if (conn.connection != 1 || conn.count_modes == 0) {
                continue;
            }

            std::vector<drm_mode_modeinfo> modes(conn.count_modes);
            std::vector<uint32_t> props(conn.count_props ? conn.count_props : 1);
            std::vector<uint64_t> prop_vals(conn.count_props ? conn.count_props : 1);
            std::vector<uint32_t> conn_encs(conn.count_encoders ? conn.count_encoders : 1);

            conn.modes_ptr = reinterpret_cast<uint64_t>(modes.data());
            conn.props_ptr = reinterpret_cast<uint64_t>(props.data());
            conn.prop_values_ptr = reinterpret_cast<uint64_t>(prop_vals.data());
            conn.encoders_ptr = reinterpret_cast<uint64_t>(conn_encs.data());

            if (drmIoctl(fd, DRM_IOCTL_MODE_GETCONNECTOR, &conn) != 0 || conn.count_modes == 0) {
                continue;
            }

            // Scegli la modalità preferita o a risoluzione maggiore
            chosen_mode = modes[0];
            for (const auto& m : modes) {
                if (m.type & DRM_MODE_TYPE_PREFERRED) {
                    chosen_mode = m;
                    break;
                }
                if (static_cast<uint32_t>(m.hdisplay) * m.vdisplay >
                    static_cast<uint32_t>(chosen_mode.hdisplay) * chosen_mode.vdisplay) {
                    chosen_mode = m;
                }
            }

            // Trova CRTC dall'encoder attuale o disponibile
            if (conn.encoder_id != 0) {
                drm_mode_get_encoder enc = {};
                enc.encoder_id = conn.encoder_id;
                if (drmIoctl(fd, DRM_IOCTL_MODE_GETENCODER, &enc) == 0 && enc.crtc_id != 0) {
                    chosen_crtc = enc.crtc_id;
                }
            }
            if (chosen_crtc == 0) {
                for (uint32_t eid : conn_encs) {
                    drm_mode_get_encoder enc = {};
                    enc.encoder_id = eid;
                    if (drmIoctl(fd, DRM_IOCTL_MODE_GETENCODER, &enc) == 0) {
                        for (uint32_t i = 0; i < crtcs.size() && i < 32; ++i) {
                            if (enc.possible_crtcs & (1u << i)) {
                                chosen_crtc = crtcs[i];
                                break;
                            }
                        }
                    }
                    if (chosen_crtc != 0) {
                        break;
                    }
                }
            }
            if (chosen_crtc == 0 && !crtcs.empty()) {
                chosen_crtc = crtcs[0];
            }

            if (chosen_crtc != 0 && chosen_mode.hdisplay > 0 && chosen_mode.vdisplay > 0) {
                chosen_conn = cid;
                found = true;
                break;
            }
        }

        if (!found) {
            close(fd);
            continue;
        }

        // Crea dumb buffer 32bpp XRGB8888
        drm_mode_create_dumb creq = {};
        creq.width = chosen_mode.hdisplay;
        creq.height = chosen_mode.vdisplay;
        creq.bpp = 32;
        if (drmIoctl(fd, DRM_IOCTL_MODE_CREATE_DUMB, &creq) != 0) {
            close(fd);
            continue;
        }

        drm_mode_fb_cmd fb_cmd = {};
        fb_cmd.width = creq.width;
        fb_cmd.height = creq.height;
        fb_cmd.pitch = creq.pitch;
        fb_cmd.bpp = 32;
        fb_cmd.depth = 24;
        fb_cmd.handle = creq.handle;
        if (drmIoctl(fd, DRM_IOCTL_MODE_ADDFB, &fb_cmd) != 0) {
            drm_mode_destroy_dumb dreq = {creq.handle};
            drmIoctl(fd, DRM_IOCTL_MODE_DESTROY_DUMB, &dreq);
            close(fd);
            continue;
        }

        drm_mode_map_dumb mreq = {};
        mreq.handle = creq.handle;
        if (drmIoctl(fd, DRM_IOCTL_MODE_MAP_DUMB, &mreq) != 0) {
            drmIoctl(fd, DRM_IOCTL_MODE_RMFB, &fb_cmd.fb_id);
            drm_mode_destroy_dumb dreq = {creq.handle};
            drmIoctl(fd, DRM_IOCTL_MODE_DESTROY_DUMB, &dreq);
            close(fd);
            continue;
        }

        void* map = mmap(nullptr, creq.size, PROT_READ | PROT_WRITE, MAP_SHARED, fd, static_cast<off_t>(mreq.offset));
        if (map == MAP_FAILED) {
            drmIoctl(fd, DRM_IOCTL_MODE_RMFB, &fb_cmd.fb_id);
            drm_mode_destroy_dumb dreq = {creq.handle};
            drmIoctl(fd, DRM_IOCTL_MODE_DESTROY_DUMB, &dreq);
            close(fd);
            continue;
        }
        std::memset(map, 0, creq.size);

        drm_mode_crtc crtc_set = {};
        crtc_set.crtc_id = chosen_crtc;
        crtc_set.fb_id = fb_cmd.fb_id;
        crtc_set.set_connectors_ptr = reinterpret_cast<uint64_t>(&chosen_conn);
        crtc_set.count_connectors = 1;
        crtc_set.mode = chosen_mode;
        crtc_set.mode_valid = 1;
        if (drmIoctl(fd, DRM_IOCTL_MODE_SETCRTC, &crtc_set) != 0) {
            munmap(map, creq.size);
            drmIoctl(fd, DRM_IOCTL_MODE_RMFB, &fb_cmd.fb_id);
            drm_mode_destroy_dumb dreq = {creq.handle};
            drmIoctl(fd, DRM_IOCTL_MODE_DESTROY_DUMB, &dreq);
            close(fd);
            continue;
        }

        drm_fd_ = fd;
        drm_conn_id_ = chosen_conn;
        drm_crtc_id_ = chosen_crtc;
        drm_fb_id_ = fb_cmd.fb_id;
        drm_handle_ = creq.handle;
        drm_pitch_ = creq.pitch;
        drm_size_ = creq.size;
        drm_map_ = static_cast<uint8_t*>(map);
        width_ = static_cast<int>(creq.width);
        height_ = static_cast<int>(creq.height);
        backend_name_ = std::string("DRM/KMS (") + dev_path + ")";

        char info_buf[128];
        std::snprintf(info_buf, sizeof(info_buf), "%s %dx%d 32bpp", backend_name_.c_str(), width_, height_);
        out_info = info_buf;
        return true;
    }

    out_error = "Nessun dispositivo DRM/KMS compatibile trovato";
    return false;
}

bool DisplayPresenter::InitFBDev(std::string& out_info, std::string& out_error) {
    int fd = open("/dev/fb0", O_RDWR | O_CLOEXEC);
    if (fd < 0) {
        out_error = std::string("Impossibile aprire /dev/fb0: ") + std::strerror(errno);
        return false;
    }

    fb_fix_screeninfo finfo = {};
    fb_var_screeninfo vinfo = {};
    if (ioctl(fd, FBIOGET_FSCREENINFO, &finfo) != 0 || ioctl(fd, FBIOGET_VSCREENINFO, &vinfo) != 0) {
        out_error = "Impossibile leggere geometria /dev/fb0";
        close(fd);
        return false;
    }

    if (vinfo.xres == 0 || vinfo.yres == 0 || finfo.line_length == 0) {
        out_error = "Risoluzione /dev/fb0 non valida";
        close(fd);
        return false;
    }

    size_t map_len = static_cast<size_t>(finfo.line_length) * vinfo.yres;
    if (finfo.smem_len > 0 && finfo.smem_len < map_len) {
        map_len = finfo.smem_len;
    }
    void* map = mmap(nullptr, map_len, PROT_READ | PROT_WRITE, MAP_SHARED, fd, 0);
    if (map == MAP_FAILED) {
        out_error = std::string("mmap /dev/fb0 fallito: ") + std::strerror(errno);
        close(fd);
        return false;
    }

    fb_fd_ = fd;
    fb_map_ = static_cast<uint8_t*>(map);
    fb_map_size_ = map_len;
    fb_line_len_ = finfo.line_length;
    fb_bpp_ = vinfo.bits_per_pixel;
    fb_red_off_ = vinfo.red.offset;
    fb_green_off_ = vinfo.green.offset;
    fb_blue_off_ = vinfo.blue.offset;
    width_ = static_cast<int>(vinfo.xres);
    height_ = static_cast<int>(vinfo.yres);
    backend_name_ = "Framebuffer (/dev/fb0)";

    char info_buf[128];
    std::snprintf(info_buf, sizeof(info_buf), "%s %dx%d %ubpp", backend_name_.c_str(), width_, height_, fb_bpp_);
    out_info = info_buf;
    return true;
}

bool DisplayPresenter::Init(std::string& out_info, std::string& out_error) {
    EnterGraphicsTTY();

    std::string drm_err, fb_err;
    if (!InitDRM(out_info, drm_err)) {
        if (!InitFBDev(out_info, fb_err)) {
            out_error = "Display init fallito (" + drm_err + "; " + fb_err + ")";
            LeaveGraphicsTTY();
            return false;
        }
    }

    // Inizializza SDL2 con renderer software puro (zero Xorg/Wayland/Mesa/GBM)
    SDL_setenv("SDL_VIDEODRIVER", "dummy", 1);
    SDL_setenv("SDL_AUDIODRIVER", "dummy", 1);
    if (SDL_Init(SDL_INIT_VIDEO | SDL_INIT_TIMER) != 0) {
        out_error = std::string("SDL_Init fallito: ") + SDL_GetError();
        Shutdown();
        return false;
    }
    sdl_inited_ = true;

    surface_ = SDL_CreateRGBSurfaceWithFormat(0, width_, height_, 32, SDL_PIXELFORMAT_ARGB8888);
    if (!surface_) {
        out_error = std::string("SDL_CreateRGBSurfaceWithFormat fallito: ") + SDL_GetError();
        Shutdown();
        return false;
    }

    renderer_ = SDL_CreateSoftwareRenderer(surface_);
    if (!renderer_) {
        out_error = std::string("SDL_CreateSoftwareRenderer fallito: ") + SDL_GetError();
        Shutdown();
        return false;
    }

    return true;
}

void DisplayPresenter::Present() {
    if (!surface_ || !renderer_) {
        return;
    }
    SDL_RenderPresent(renderer_);

    const uint8_t* src = static_cast<const uint8_t*>(surface_->pixels);
    const int src_pitch = surface_->pitch;

    if (drm_map_ != nullptr) {
        if (static_cast<uint32_t>(src_pitch) == drm_pitch_) {
            std::memcpy(drm_map_, src, static_cast<size_t>(drm_pitch_) * height_);
        } else {
            const size_t row_bytes = static_cast<size_t>(width_) * 4;
            for (int y = 0; y < height_; ++y) {
                std::memcpy(drm_map_ + static_cast<size_t>(y) * drm_pitch_,
                            src + static_cast<size_t>(y) * src_pitch, row_bytes);
            }
        }
        drm_clip_rect clip = {0, 0, static_cast<uint16_t>(width_), static_cast<uint16_t>(height_)};
        drm_mode_fb_dirty_cmd dirty = {};
        dirty.fb_id = drm_fb_id_;
        dirty.num_clips = 1;
        dirty.clips_ptr = reinterpret_cast<uint64_t>(&clip);
        drmIoctl(drm_fd_, DRM_IOCTL_MODE_DIRTYFB, &dirty);
        return;
    }

    if (fb_map_ != nullptr) {
        if (fb_bpp_ == 32 && fb_red_off_ == 16 && fb_green_off_ == 8 && fb_blue_off_ == 0) {
            if (static_cast<uint32_t>(src_pitch) == fb_line_len_) {
                std::memcpy(fb_map_, src, static_cast<size_t>(fb_line_len_) * height_);
            } else {
                const size_t row_bytes = static_cast<size_t>(width_) * 4;
                for (int y = 0; y < height_; ++y) {
                    std::memcpy(fb_map_ + static_cast<size_t>(y) * fb_line_len_,
                                src + static_cast<size_t>(y) * src_pitch, row_bytes);
                }
            }
        } else if (fb_bpp_ == 32) {
            for (int y = 0; y < height_; ++y) {
                const uint32_t* srow = reinterpret_cast<const uint32_t*>(src + static_cast<size_t>(y) * src_pitch);
                uint32_t* drow = reinterpret_cast<uint32_t*>(fb_map_ + static_cast<size_t>(y) * fb_line_len_);
                for (int x = 0; x < width_; ++x) {
                    uint32_t p = srow[x];
                    uint32_t r = (p >> 16) & 0xFFu;
                    uint32_t g = (p >> 8) & 0xFFu;
                    uint32_t b = p & 0xFFu;
                    drow[x] = (r << fb_red_off_) | (g << fb_green_off_) | (b << fb_blue_off_);
                }
            }
        } else if (fb_bpp_ == 24) {
            for (int y = 0; y < height_; ++y) {
                const uint32_t* srow = reinterpret_cast<const uint32_t*>(src + static_cast<size_t>(y) * src_pitch);
                uint8_t* drow = fb_map_ + static_cast<size_t>(y) * fb_line_len_;
                for (int x = 0; x < width_; ++x) {
                    uint32_t p = srow[x];
                    drow[x * 3 + 0] = static_cast<uint8_t>(p & 0xFFu);
                    drow[x * 3 + 1] = static_cast<uint8_t>((p >> 8) & 0xFFu);
                    drow[x * 3 + 2] = static_cast<uint8_t>((p >> 16) & 0xFFu);
                }
            }
        } else if (fb_bpp_ == 16) {
            for (int y = 0; y < height_; ++y) {
                const uint32_t* srow = reinterpret_cast<const uint32_t*>(src + static_cast<size_t>(y) * src_pitch);
                uint16_t* drow = reinterpret_cast<uint16_t*>(fb_map_ + static_cast<size_t>(y) * fb_line_len_);
                for (int x = 0; x < width_; ++x) {
                    uint32_t p = srow[x];
                    uint16_t r = static_cast<uint16_t>((p >> 19) & 0x1Fu);
                    uint16_t g = static_cast<uint16_t>((p >> 10) & 0x3Fu);
                    uint16_t b = static_cast<uint16_t>((p >> 3) & 0x1Fu);
                    drow[x] = static_cast<uint16_t>((r << 11) | (g << 5) | b);
                }
            }
        }
    }
}

void DisplayPresenter::Shutdown() {
    if (renderer_) {
        SDL_DestroyRenderer(renderer_);
        renderer_ = nullptr;
    }
    if (surface_) {
        SDL_FreeSurface(surface_);
        surface_ = nullptr;
    }
    if (sdl_inited_) {
        SDL_Quit();
        sdl_inited_ = false;
    }

    if (drm_map_) {
        munmap(drm_map_, drm_size_);
        drm_map_ = nullptr;
    }
    if (drm_fb_id_ != 0 && drm_fd_ >= 0) {
        drmIoctl(drm_fd_, DRM_IOCTL_MODE_RMFB, &drm_fb_id_);
        drm_fb_id_ = 0;
    }
    if (drm_handle_ != 0 && drm_fd_ >= 0) {
        drm_mode_destroy_dumb dreq = {drm_handle_};
        drmIoctl(drm_fd_, DRM_IOCTL_MODE_DESTROY_DUMB, &dreq);
        drm_handle_ = 0;
    }
    if (drm_is_master_ && drm_fd_ >= 0) {
        drmIoctl(drm_fd_, DRM_IOCTL_DROP_MASTER, nullptr);
        drm_is_master_ = false;
    }
    if (drm_fd_ >= 0) {
        close(drm_fd_);
        drm_fd_ = -1;
    }

    if (fb_map_) {
        munmap(fb_map_, fb_map_size_);
        fb_map_ = nullptr;
    }
    if (fb_fd_ >= 0) {
        close(fb_fd_);
        fb_fd_ = -1;
    }

    LeaveGraphicsTTY();
}
