#pragma once

#include <cstdint>
#include <string>
#include <vector>
#include <imgui.h>

class EvdevInput {
public:
    EvdevInput() = default;
    ~EvdevInput();

    EvdevInput(const EvdevInput&) = delete;
    EvdevInput& operator=(const EvdevInput&) = delete;

    void Init(int screen_w, int screen_h);
    void Shutdown();
    void PollEvents(ImGuiIO& io);

    float CursorX() const { return cursor_x_; }
    float CursorY() const { return cursor_y_; }
    bool ConsumeF12Pressed();
    bool ConsumeTopologyChanged();
    int OpenDeviceCount() const { return static_cast<int>(devices_.size()); }
    std::string DeviceSummary() const;

private:
    struct InputDevice {
        int fd = -1;
        uint64_t rdev = 0;
        std::string path;
        std::string name;
        bool is_rel_mouse = false;
        bool is_abs_direct = false;
        bool is_touchpad = false;
        bool is_keyboard = false;
        bool has_wheel_hires = false;

        // Absolute axes ranges
        int abs_x_min = 0, abs_x_max = 32767;
        int abs_y_min = 0, abs_y_max = 32767;
        int mt_x_min = 0, mt_x_max = 32767;
        int mt_y_min = 0, mt_y_max = 32767;
        bool has_mt_pos = false;

        // Touchpad state
        bool finger_down = false;
        bool two_finger_scroll = false;
        bool pad_has_prev = false;
        int pad_last_x = 0;
        int pad_last_y = 0;
        int pad_down_x = 0;
        int pad_down_y = 0;
        int pad_cur_x = 0;
        int pad_cur_y = 0;
        int pad_travel = 0;
        uint64_t pad_down_ms = 0;
        int cur_slot = 0;
        int slot0_track_id = -1;
    };

    void ScanDevices();
    bool TryOpenDevice(const std::string& path, uint64_t rdev);
    void HandleKey(InputDevice& dev, uint16_t code, int32_t value, ImGuiIO& io);

    std::vector<InputDevice> devices_;
    int screen_w_ = 1024;
    int screen_h_ = 768;
    float cursor_x_ = 512.0f;
    float cursor_y_ = 384.0f;
    uint64_t last_scan_ms_ = 0;

    // Modifiers & pending tap click
    bool mod_shift_ = false;
    bool mod_ctrl_ = false;
    bool mod_alt_ = false;
    bool f12_pressed_ = false;
    bool topology_changed_ = false;
    int pending_tap_release_frames_ = 0;
};
