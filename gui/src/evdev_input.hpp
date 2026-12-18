#pragma once

#include <atomic>
#include <condition_variable>
#include <cstdint>
#include <functional>
#include <mutex>
#include <string>
#include <thread>
#include <vector>
#include <imgui.h>

// Lettura input evdev (mouse, touchpad, touchscreen, tastiere) in un thread dedicato.
// Il thread aggiorna la posizione del cursore appena arriva un movimento (callback verso il display,
// indipendente dal ridisegno dell'interfaccia) e accoda gli eventi per ImGui, che il thread
// principale applica in PollEvents().
class EvdevInput {
public:
    EvdevInput() = default;
    ~EvdevInput();

    EvdevInput(const EvdevInput&) = delete;
    EvdevInput& operator=(const EvdevInput&) = delete;

    // Callback chiamata dal thread di input a ogni spostamento del cursore (coordinate schermo).
    void SetCursorCallback(std::function<void(int, int)> cb) { cursor_cb_ = std::move(cb); }

    void Init(int screen_w, int screen_h);
    void Shutdown();

    // Applica a ImGui gli eventi accodati dal thread di input (da chiamare nel thread principale).
    void PollEvents(ImGuiIO& io);

    // Attende fino a timeout_ms che arrivi un input "urgente" (click, tasto, rotella).
    // I soli movimenti non svegliano: il cursore viene già ridisegnato dal thread di input.
    bool WaitForUrgentInput(int timeout_ms);

    // Millisecondi dall'ultimo evento di input di qualsiasi tipo (movimento incluso).
    uint64_t MillisSinceLastActivity() const;

    float CursorX() const { return cursor_x_pub_.load(); }
    float CursorY() const { return cursor_y_pub_.load(); }
    bool ConsumeF12Pressed();
    bool ConsumeTopologyChanged();
    int OpenDeviceCount() const;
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

        // Movimento relativo accumulato fino al SYN_REPORT (per l'accelerazione)
        int rel_acc_x = 0;
        int rel_acc_y = 0;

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

    // Evento destinato a ImGui, registrato dal thread di input e riapplicato nel thread principale.
    struct InputOp {
        enum class Kind { MousePos, MouseButton, Key, Char, Wheel } kind = Kind::MousePos;
        float a = 0.0f;
        float b = 0.0f;
        int i = 0;
        bool down = false;
    };

    // Stessa interfaccia di ImGuiIO per gli eventi usati: HandleKey resta invariata nella logica.
    class OpRecorder {
    public:
        void AddMousePosEvent(float x, float y);
        void AddMouseButtonEvent(int button, bool down);
        void AddKeyEvent(ImGuiKey key, bool down);
        void AddInputCharacter(unsigned int c);
        void AddMouseWheelEvent(float wh, float wv);
        std::vector<InputOp> ops;
        bool urgent = false;
    };

    void ThreadMain();
    void ProcessPendingInput(OpRecorder& rec, bool& pos_changed);
    void ApplyPointerDelta(float dx, float dy);
    void ScanDevices();
    bool TryOpenDevice(const std::string& path, uint64_t rdev);
    void HandleKey(InputDevice& dev, uint16_t code, int32_t value, OpRecorder& io);
    void UpdateSummaryLocked();

    // Stato posseduto dal thread di input
    std::vector<InputDevice> devices_;
    int screen_w_ = 1024;
    int screen_h_ = 768;
    float cursor_x_ = 512.0f;
    float cursor_y_ = 384.0f;
    uint64_t last_scan_ms_ = 0;
    bool mod_shift_ = false;
    bool mod_ctrl_ = false;
    bool mod_alt_ = false;

    // Stato condiviso con il thread principale
    std::thread thread_;
    std::atomic<bool> stop_{false};
    std::atomic<bool> f12_pressed_{false};
    std::atomic<bool> topology_changed_{false};
    std::atomic<uint64_t> last_activity_ms_{0};
    std::atomic<float> cursor_x_pub_{512.0f};
    std::atomic<float> cursor_y_pub_{384.0f};
    std::function<void(int, int)> cursor_cb_;

    mutable std::mutex mu_;
    std::condition_variable cv_;
    std::vector<InputOp> queued_ops_;
    bool urgent_pending_ = false;
    std::string summary_;
    int device_count_ = 0;
};
