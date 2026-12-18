#pragma once

#include <chrono>
#include <map>
#include <string>
#include <vector>
#include <imgui.h>

#include "engine_client.hpp"

enum class ModalKind {
    None,
    ConfirmWipe,
    ConfirmClone,
    AskShutdown,
    Message,
    ShutdownCountdown,
};

// Secondi di attesa prima dello spegnimento automatico a fine clonazione.
constexpr int kShutdownCountdownSec = 5;

struct LogEntry {
    std::string text;
};

class TessyAppUI {
public:
    void Init(int display_w, int display_h, EngineClient* engine, const std::string& display_info, const std::string& input_info);
    void ApplyTheme(float ui_scale);
    void OnEngineEvent(const EngineEvent& ev);
    void OnInputTopologyChanged(const std::string& input_info);
    void PollDiskHotplug();
    void Render(int display_w, int display_h, const std::string& input_info);

    bool ShouldExitToShell() const { return drop_to_shell_; }
    bool ShouldQuit() const { return should_quit_; }
    void TriggerRefresh();
    void TriggerEmergencyShell();

private:
    void TriggerHotplugRefresh();
    void AppendLog(const std::string& line);
    std::string CurrentSourceDev() const;
    int PickDefaultSourceIndex() const;
    void ApplySourceProtection();
    void SyncSelectAll();
    void ToggleSelectAll();
    std::vector<DiskModel> SelectedTargets() const;

    void OpenConfirmWipe();
    void OpenConfirmClone();
    void AnswerShutdownPrompt(bool shutdown);
    void RenderHeaderBar(float w);
    void RenderSelectionBar(float w);
    void RenderDiskTable(float w, float table_h);
    void RenderActionBar(float w);
    void RenderProgressCard(float w);
    void RenderLogConsole(float w, float log_h, const std::string& input_info);
    void RenderModals(int display_w, int display_h);

    EngineClient* engine_ = nullptr;
    float scale_ = 1.0f;
    ImFont* font_regular_ = nullptr;
    ImFont* font_bold_ = nullptr;
    ImFont* font_header_ = nullptr;
    ImFont* font_mono_ = nullptr;

    std::vector<DiskModel> disks_;
    int source_index_ = 0;
    std::map<std::string, bool> selected_;
    std::map<std::string, std::string> statuses_;
    bool select_all_ = false;
    int clone_mode_ = 0; // 0 = 1 alla volta (Sicura), 1 = Max 2 alla volta, 2 = Tutti insieme (Multicast)
    bool auto_shutdown_ = false;

    bool running_ = false;
    bool scanning_ = false;
    std::chrono::steady_clock::time_point scan_started_at_;
    bool auto_select_pending_ = true;
    bool last_op_error_ = false;
    double pct_ = 0.0;
    double speed_mbs_ = 0.0;
    uint64_t bytes_copied_ = 0;
    uint64_t total_bytes_ = 0;
    double elapsed_sec_ = 0.0;
    double eta_sec_ = 0.0;
    std::string phase_message_;
    std::vector<LogEntry> logs_;
    bool scroll_logs_to_bottom_ = true;

    ModalKind modal_ = ModalKind::None;
    bool modal_open_pending_ = false;
    std::string modal_title_;
    std::string modal_body_;
    std::string pending_clone_body_;
    int countdown_sec_ = kShutdownCountdownSec;
    std::chrono::steady_clock::time_point last_countdown_tick_;

    std::string display_info_;
    std::chrono::steady_clock::time_point last_block_poll_;
    std::vector<std::string> last_block_snapshot_;
    bool block_snapshot_ready_ = false;
    bool drop_to_shell_ = false;
    bool should_quit_ = false;
};
