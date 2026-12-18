#pragma once

#include <cstdint>
#include <mutex>
#include <string>
#include <vector>
#include <SDL2/SDL.h>

class DisplayPresenter {
public:
    DisplayPresenter() = default;
    ~DisplayPresenter();

    DisplayPresenter(const DisplayPresenter&) = delete;
    DisplayPresenter& operator=(const DisplayPresenter&) = delete;

    bool Init(std::string& out_info, std::string& out_error);
    // Mostra il fotogramma dell'interfaccia appena disegnato: copia sullo schermo solo l'area cambiata.
    void Present();
    // Sposta il cursore software. Thread-safe: chiamata dal thread di input a ogni movimento,
    // ridisegna solo le due piccole aree (vecchia e nuova posizione) senza attendere il prossimo fotogramma.
    void SetCursorPos(int x, int y);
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

    struct Rect {
        int x0 = 0, y0 = 0, x1 = 0, y1 = 0; // x1/y1 esclusi
        bool Empty() const { return x1 <= x0 || y1 <= y0; }
    };
    Rect CursorRectAt(int x, int y) const;
    // Scrive sullo schermo le aree indicate componendo interfaccia (front_) + cursore. Richiede scan_mu_.
    void FlushRectsLocked(const Rect* rects, int count);
    void WriteRowSegmentLocked(int y, int x0, int x1, const uint32_t* px);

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

    // Ultimo fotogramma dell'interfaccia mostrato (senza cursore), usato per il confronto
    // delle aree cambiate e come sfondo pulito quando si sposta il cursore.
    std::mutex scan_mu_;
    std::vector<uint32_t> front_;
    bool front_valid_ = false;
    std::vector<uint32_t> row_tmp_;
    int cursor_x_ = 0;
    int cursor_y_ = 0;
    int cursor_scale_ = 1;
    bool cursor_has_pos_ = false;
};
