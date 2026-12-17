#pragma once

#include <cstdint>
#include <string>
#include <SDL2/SDL.h>

class DisplayPresenter {
public:
    DisplayPresenter() = default;
    ~DisplayPresenter();

    DisplayPresenter(const DisplayPresenter&) = delete;
    DisplayPresenter& operator=(const DisplayPresenter&) = delete;

    bool Init(std::string& out_info, std::string& out_error);
    void Present();
    void Shutdown();

    int Width() const { return width_; }
    int Height() const { return height_; }
    SDL_Renderer* Renderer() const { return renderer_; }
    const std::string& BackendName() const { return backend_name_; }

private:
    bool InitDRM(std::string& out_info, std::string& out_error);
    bool InitFBDev(std::string& out_info, std::string& out_error);
    void EnterGraphicsTTY();
    void LeaveGraphicsTTY();

    int width_ = 0;
    int height_ = 0;
    std::string backend_name_;

    // TTY VT graphics mode
    int tty_fd_ = -1;
    int prev_kd_mode_ = 0;
    bool tty_graphics_set_ = false;

    // DRM dumb buffer state
    int drm_fd_ = -1;
    uint32_t drm_conn_id_ = 0;
    uint32_t drm_crtc_id_ = 0;
    uint32_t drm_fb_id_ = 0;
    uint32_t drm_handle_ = 0;
    uint32_t drm_pitch_ = 0;
    uint64_t drm_size_ = 0;
    uint8_t* drm_map_ = nullptr;
    bool drm_is_master_ = false;

    // fbdev fallback state
    int fb_fd_ = -1;
    uint8_t* fb_map_ = nullptr;
    size_t fb_map_size_ = 0;
    uint32_t fb_line_len_ = 0;
    uint32_t fb_bpp_ = 32;
    uint32_t fb_red_off_ = 16;
    uint32_t fb_green_off_ = 8;
    uint32_t fb_blue_off_ = 0;

    // SDL2 offscreen software render target
    SDL_Surface* surface_ = nullptr;
    SDL_Renderer* renderer_ = nullptr;
    bool sdl_inited_ = false;
};
