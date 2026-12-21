#include "app_ui.hpp"

#include <algorithm>
#include <cctype>
#include <cstdio>
#include <cstdlib>
#include <ctime>
#include <dirent.h>
#include <fcntl.h>
#include <limits.h>
#include <unistd.h>

namespace {

// Palette TessyClone Windows (Tema Chiaro / Professionale)
const ImVec4 kColBgWindow      = ImVec4(0.945f, 0.957f, 0.973f, 1.0f); // #F1F4F8
const ImVec4 kColBgCard        = ImVec4(1.000f, 1.000f, 1.000f, 1.0f); // #FFFFFF
const ImVec4 kColBorder        = ImVec4(0.816f, 0.843f, 0.878f, 1.0f); // #D0D7E0
const ImVec4 kColTextPrimary   = ImVec4(0.086f, 0.118f, 0.176f, 1.0f); // #161E2D
const ImVec4 kColTextMuted     = ImVec4(0.392f, 0.455f, 0.545f, 1.0f); // #64748B
const ImVec4 kColHeaderNavy    = ImVec4(0.059f, 0.173f, 0.322f, 1.0f); // #0F2C52
const ImVec4 kColHeaderSub     = ImVec4(0.710f, 0.835f, 0.980f, 1.0f); // #B5D5FA
const ImVec4 kColBlue          = ImVec4(0.145f, 0.388f, 0.922f, 1.0f); // #2563EB
const ImVec4 kColBlueHover     = ImVec4(0.114f, 0.306f, 0.847f, 1.0f); // #1D4ED8
const ImVec4 kColBlueActive    = ImVec4(0.118f, 0.251f, 0.686f, 1.0f); // #1E40AF
const ImVec4 kColRed           = ImVec4(0.863f, 0.149f, 0.149f, 1.0f); // #DC2626
const ImVec4 kColRedHover      = ImVec4(0.725f, 0.110f, 0.110f, 1.0f); // #B91C1C
const ImVec4 kColRedActive     = ImVec4(0.600f, 0.106f, 0.106f, 1.0f); // #991B1B
const ImVec4 kColGreen         = ImVec4(0.086f, 0.639f, 0.290f, 1.0f); // #16A34A
const ImVec4 kColGreenHover    = ImVec4(0.082f, 0.502f, 0.239f, 1.0f); // #15803D
const ImVec4 kColGreenActive   = ImVec4(0.086f, 0.396f, 0.204f, 1.0f); // #166534
const ImVec4 kColGrayBtn       = ImVec4(0.420f, 0.447f, 0.502f, 1.0f); // #6B7280
const ImVec4 kColGrayHover     = ImVec4(0.294f, 0.333f, 0.388f, 1.0f); // #4B5563
const ImVec4 kColGrayActive    = ImVec4(0.216f, 0.255f, 0.318f, 1.0f); // #374151
const ImVec4 kColTableHeader   = ImVec4(0.898f, 0.922f, 0.953f, 1.0f); // #E5EBF3
const ImVec4 kColTableRowAlt   = ImVec4(0.973f, 0.980f, 0.992f, 1.0f); // #F8FAFC
const ImVec4 kColConsoleBg     = ImVec4(0.059f, 0.086f, 0.137f, 1.0f); // #0F1623
const ImVec4 kColConsoleBorder = ImVec4(0.141f, 0.196f, 0.290f, 1.0f); // #24324A

std::string FormatTimestampNow() {
    std::time_t t = std::time(nullptr);
    std::tm tm_val = {};
    localtime_r(&t, &tm_val);
    char buf[16];
    std::snprintf(buf, sizeof(buf), "%02d:%02d:%02d", tm_val.tm_hour, tm_val.tm_min, tm_val.tm_sec);
    return buf;
}

std::string FormatSizeGB(uint64_t bytes) {
    double gb = static_cast<double>(bytes) / (1024.0 * 1024.0 * 1024.0);
    char buf[32];
    std::snprintf(buf, sizeof(buf), "%.1f GB", gb);
    return buf;
}

std::string ShortPCIeLabel(const std::string& bus_type, const std::string& pcie_addr) {
    if (pcie_addr.empty()) return bus_type;
    std::string short_bdf = pcie_addr;
    if (short_bdf.rfind("0000:", 0) == 0 && short_bdf.size() > 5) {
        short_bdf = short_bdf.substr(5);
    }
    return bus_type + " " + short_bdf;
}

bool ContainsCaseInsensitive(const std::string& haystack, const std::string& needle) {
    if (needle.empty()) return true;
    auto it = std::search(
        haystack.begin(), haystack.end(),
        needle.begin(), needle.end(),
        [](unsigned char a, unsigned char b) {
            return std::tolower(a) == std::tolower(b);
        });
    return it != haystack.end();
}

const char* FindExistingFile(const char* const* candidates) {
    for (int i = 0; candidates[i] != nullptr; ++i) {
        if (access(candidates[i], R_OK) == 0) {
            return candidates[i];
        }
    }
    return nullptr;
}

bool ReadSmallTextFile(const std::string& path, std::string& out, size_t max_bytes = 65536) {
    out.clear();
    int fd = ::open(path.c_str(), O_RDONLY | O_CLOEXEC);
    if (fd < 0) return false;
    char buf[4096];
    ssize_t n = 0;
    while (out.size() < max_bytes && (n = ::read(fd, buf, sizeof(buf))) > 0) {
        out.append(buf, static_cast<size_t>(n));
    }
    ::close(fd);
    return true;
}

bool IsPhysicalWatchBlockName(const std::string& name) {
    if (name.rfind("nvme", 0) == 0) {
        return name.find('p') == std::string::npos;
    }
    if (name.rfind("sd", 0) == 0 && name.size() >= 3) {
        unsigned char last = static_cast<unsigned char>(name.back());
        return !std::isdigit(last);
    }
    return false;
}

bool IsDevMountedInMounts(const std::string& dev_path, const std::string& mounts_str) {
    if (mounts_str.empty() || dev_path.empty()) return false;
    size_t pos = 0;
    while ((pos = mounts_str.find(dev_path, pos)) != std::string::npos) {
        bool start_ok = (pos == 0 || mounts_str[pos - 1] == '\n' || mounts_str[pos - 1] == ' ');
        size_t after = pos + dev_path.size();
        if (start_ok) {
            if (after >= mounts_str.size() || mounts_str[after] == ' ' || mounts_str[after] == '\t') {
                return true;
            }
            unsigned char ch = static_cast<unsigned char>(mounts_str[after]);
            if (std::isdigit(ch)) {
                return true;
            }
            if (ch == 'p' && after + 1 < mounts_str.size() &&
                std::isdigit(static_cast<unsigned char>(mounts_str[after + 1]))) {
                return true;
            }
        }
        pos = after;
    }
    return false;
}

std::string SnapshotBlockName(const std::string& entry) {
    size_t colon = entry.find(':');
    return colon == std::string::npos ? entry : entry.substr(0, colon);
}

std::vector<std::string> PollNonBootSysBlockDevices() {
    std::vector<std::string> devs;
    std::string mounts_str;
    ReadSmallTextFile("/proc/mounts", mounts_str, 131072);

    DIR* dir = ::opendir("/sys/block");
    if (!dir) return devs;

    struct dirent* ent = nullptr;
    while ((ent = ::readdir(dir)) != nullptr) {
        std::string name = ent->d_name;
        if (name == "." || name == ".." || !IsPhysicalWatchBlockName(name)) {
            continue;
        }

        std::string sys_dir = "/sys/block/" + name;
        std::string size_str;
        if (!ReadSmallTextFile(sys_dir + "/size", size_str, 128)) {
            continue;
        }
        uint64_t sectors = std::strtoull(size_str.c_str(), nullptr, 10);
        if (sectors == 0) {
            continue;
        }

        std::string dev_path = "/dev/" + name;
        if (IsDevMountedInMounts(dev_path, mounts_str)) {
            continue;
        }

        char resolved_buf[PATH_MAX];
        bool is_usb = false;
        if (::realpath((sys_dir + "/device").c_str(), resolved_buf) != nullptr) {
            std::string resolved = resolved_buf;
            if (ContainsCaseInsensitive(resolved, "/usb")) {
                is_usb = true;
            }
        }
        // Escludi chiavetta USB di boot / piccoli drive USB rimovibili < 16 GiB
        if (is_usb && sectors < (16ULL * 1024ULL * 1024ULL * 1024ULL / 512ULL)) {
            continue;
        }

        devs.push_back(name + ":" + std::to_string(sectors));
    }
    ::closedir(dir);

    std::sort(devs.begin(), devs.end());
    return devs;
}

bool ColoredButton(const char* label, const ImVec2& size, const ImVec4& col, const ImVec4& col_hover, const ImVec4& col_active, bool enabled, ImFont* font) {
    if (!enabled) {
        ImGui::BeginDisabled(true);
    }
    ImGui::PushStyleColor(ImGuiCol_Button, col);
    ImGui::PushStyleColor(ImGuiCol_ButtonHovered, col_hover);
    ImGui::PushStyleColor(ImGuiCol_ButtonActive, col_active);
    ImGui::PushStyleColor(ImGuiCol_Text, ImVec4(1.0f, 1.0f, 1.0f, 1.0f));
    if (font) ImGui::PushFont(font);
    bool clicked = ImGui::Button(label, size);
    if (font) ImGui::PopFont();
    ImGui::PopStyleColor(4);
    if (!enabled) {
        ImGui::EndDisabled();
    }
    return enabled && clicked;
}

} // namespace

void TessyAppUI::Init(int display_w, int display_h, EngineClient* engine, const std::string& display_info, const std::string& input_info) {
    engine_ = engine;
    display_info_ = display_info;

    float sx = static_cast<float>(display_w) / 1280.0f;
    float sy = static_cast<float>(display_h) / 780.0f;
    // Minimo 0.6: anche a 800x600 / 1024x768 l'interfaccia deve stare tutta nello schermo.
    scale_ = std::clamp(std::min(sx, sy), 0.6f, 3.0f);

    ApplyTheme(scale_);

    ImGuiIO& io = ImGui::GetIO();
    // Il cursore è disegnato dal display (DisplayPresenter::SetCursorPos), indipendente dal ridisegno della UI.
    io.MouseDrawCursor = false;

    const char* reg_paths[] = {
        "/usr/share/fonts/dejavu/DejaVuSans.ttf",
        "/usr/share/fonts/TTF/DejaVuSans.ttf",
        nullptr
    };
    const char* bold_paths[] = {
        "/usr/share/fonts/dejavu/DejaVuSans-Bold.ttf",
        "/usr/share/fonts/TTF/DejaVuSans-Bold.ttf",
        nullptr
    };
    const char* mono_paths[] = {
        "/usr/share/fonts/dejavu/DejaVuSansMono.ttf",
        "/usr/share/fonts/TTF/DejaVuSansMono.ttf",
        nullptr
    };

    float base_px = std::round(16.0f * scale_);
    float hdr_px  = std::round(23.0f * scale_);
    float mono_px = std::round(14.5f * scale_);

    ImFontConfig cfg;
    cfg.OversampleH = 2;
    cfg.OversampleV = 2;
    cfg.PixelSnapH = true;

    const char* reg_f = FindExistingFile(reg_paths);
    const char* bold_f = FindExistingFile(bold_paths);
    const char* mono_f = FindExistingFile(mono_paths);

    if (reg_f) {
        font_regular_ = io.Fonts->AddFontFromFileTTF(reg_f, base_px, &cfg);
    } else {
        font_regular_ = io.Fonts->AddFontDefault();
    }
    if (bold_f) {
        font_bold_ = io.Fonts->AddFontFromFileTTF(bold_f, base_px, &cfg);
        font_header_ = io.Fonts->AddFontFromFileTTF(bold_f, hdr_px, &cfg);
    } else {
        font_bold_ = font_regular_;
        font_header_ = font_regular_;
    }
    if (mono_f) {
        font_mono_ = io.Fonts->AddFontFromFileTTF(mono_f, mono_px, &cfg);
    } else {
        font_mono_ = font_regular_;
    }

    phase_message_ = "Pronto. Seleziona il disco SORGENTE (Master) e spunta i dischi di destinazione.";
    AppendLog("TessyClone v2 (Linux UEFI Edition) avviato con interfaccia grafica nativa.");
    AppendLog("Display attivo: " + display_info);
    AppendLog(input_info);
    AppendLog("Motore Smart 1-a-N: partclone.ntfs/ext4 -b (1 target) / buffer RAM 64 MB (2+ target) + sgdisk + ntfsresize.");

    TriggerRefresh();
}

void TessyAppUI::OnInputTopologyChanged(const std::string& input_info) {
    AppendLog("[INPUT] Hotplug rilevato: " + input_info);
}

void TessyAppUI::ApplyTheme(float s) {
    ImGui::StyleColorsLight();
    ImGuiStyle& style = ImGui::GetStyle();
    style.WindowPadding = ImVec2(0.0f, 0.0f);
    style.FramePadding = ImVec2(10.0f * s, 6.0f * s);
    style.ItemSpacing = ImVec2(10.0f * s, 8.0f * s);
    style.CellPadding = ImVec2(8.0f * s, 6.0f * s);
    style.ScrollbarSize = 14.0f * s;
    style.WindowRounding = 0.0f;
    style.ChildRounding = 6.0f * s;
    style.FrameRounding = 5.0f * s;
    style.PopupRounding = 6.0f * s;
    style.ScrollbarRounding = 6.0f * s;
    style.GrabRounding = 4.0f * s;
    style.WindowBorderSize = 0.0f;
    style.ChildBorderSize = 1.0f;
    style.FrameBorderSize = 1.0f;
    style.PopupBorderSize = 1.0f;
    style.MouseCursorScale = std::clamp(s, 1.0f, 1.6f);

    ImVec4* c = style.Colors;
    c[ImGuiCol_WindowBg]         = kColBgWindow;
    c[ImGuiCol_ChildBg]          = kColBgCard;
    c[ImGuiCol_PopupBg]          = kColBgCard;
    c[ImGuiCol_Border]           = kColBorder;
    c[ImGuiCol_Text]             = kColTextPrimary;
    c[ImGuiCol_TextDisabled]     = kColTextMuted;
    c[ImGuiCol_FrameBg]          = ImVec4(1.0f, 1.0f, 1.0f, 1.0f);
    c[ImGuiCol_FrameBgHovered]   = ImVec4(0.93f, 0.96f, 1.0f, 1.0f);
    c[ImGuiCol_FrameBgActive]    = ImVec4(0.86f, 0.92f, 1.0f, 1.0f);
    c[ImGuiCol_CheckMark]        = kColBlue;
    c[ImGuiCol_Header]           = ImVec4(0.859f, 0.918f, 0.996f, 1.0f);
    c[ImGuiCol_HeaderHovered]    = ImVec4(0.902f, 0.945f, 1.000f, 1.0f);
    c[ImGuiCol_HeaderActive]     = ImVec4(0.749f, 0.859f, 0.996f, 1.0f);
    c[ImGuiCol_Button]           = kColBlue;
    c[ImGuiCol_ButtonHovered]    = kColBlueHover;
    c[ImGuiCol_ButtonActive]     = kColBlueActive;
    c[ImGuiCol_TableHeaderBg]    = kColTableHeader;
    c[ImGuiCol_TableBorderStrong]= kColBorder;
    c[ImGuiCol_TableBorderLight] = ImVec4(0.890f, 0.910f, 0.941f, 1.0f);
    c[ImGuiCol_TableRowBg]       = kColBgCard;
    c[ImGuiCol_TableRowBgAlt]    = kColTableRowAlt;
    c[ImGuiCol_ModalWindowDimBg] = ImVec4(0.059f, 0.090f, 0.165f, 0.48f);
    c[ImGuiCol_TitleBg]          = kColHeaderNavy;
    c[ImGuiCol_TitleBgActive]    = kColHeaderNavy;
}

void TessyAppUI::AppendLog(const std::string& line) {
    if (line.empty()) return;
    logs_.push_back({"[" + FormatTimestampNow() + "] " + line});
    if (logs_.size() > 500) {
        logs_.erase(logs_.begin(), logs_.begin() + (logs_.size() - 500));
    }
    scroll_logs_to_bottom_ = true;
}

std::string TessyAppUI::CurrentSourceDev() const {
    if (source_index_ >= 0 && source_index_ < static_cast<int>(disks_.size())) {
        return disks_[source_index_].device_path;
    }
    return "";
}

int TessyAppUI::PickDefaultSourceIndex() const {
    if (disks_.empty()) return 0;

    auto has_ntfs = [](const DiskModel& d) {
        for (const auto& p : d.partitions) {
            if (ContainsCaseInsensitive(p.filesystem, "ntfs")) {
                return true;
            }
        }
        return ContainsCaseInsensitive(d.part_summary, "NTFS");
    };

    // disks_ is already ordered by ascending physical PCIe address (primary slot first):
    // 1) First GPT disk with Windows/NTFS (prefer fixed non-USB disks)
    for (int i = 0; i < static_cast<int>(disks_.size()); ++i) {
        const auto& d = disks_[i];
        if (d.bus_type != "USB" && d.table_type == "GPT" && has_ntfs(d)) {
            return i;
        }
    }
    // 2) First GPT disk (prefer fixed non-USB disks)
    for (int i = 0; i < static_cast<int>(disks_.size()); ++i) {
        const auto& d = disks_[i];
        if (d.bus_type != "USB" && d.table_type == "GPT") {
            return i;
        }
    }
    // 3) First non-RAW fixed disk (e.g. MBR Windows)
    for (int i = 0; i < static_cast<int>(disks_.size()); ++i) {
        const auto& d = disks_[i];
        if (d.bus_type != "USB" && !d.table_type.empty() && d.table_type != "RAW") {
            return i;
        }
    }
    // 4) Fallback: disk in primary PCIe slot (first in list)
    return 0;
}

void TessyAppUI::ApplySourceProtection() {
    std::string src = CurrentSourceDev();
    if (!src.empty()) {
        selected_[src] = false;
    }
    SyncSelectAll();
}

void TessyAppUI::SyncSelectAll() {
    std::string src = CurrentSourceDev();
    int targets = 0;
    int checked = 0;
    for (const auto& d : disks_) {
        if (d.device_path == src) continue;
        targets++;
        auto it = selected_.find(d.device_path);
        if (it != selected_.end() && it->second) {
            checked++;
        }
    }
    select_all_ = (targets > 0 && checked == targets);
}

void TessyAppUI::ToggleSelectAll() {
    bool target_state = !select_all_;
    std::string src = CurrentSourceDev();
    for (const auto& d : disks_) {
        if (d.device_path == src) {
            selected_[d.device_path] = false;
        } else {
            selected_[d.device_path] = target_state;
        }
    }
    SyncSelectAll();
}

std::vector<DiskModel> TessyAppUI::SelectedTargets() const {
    std::vector<DiskModel> out;
    std::string src = CurrentSourceDev();
    for (const auto& d : disks_) {
        if (d.device_path == src) continue;
        auto it = selected_.find(d.device_path);
        if (it != selected_.end() && it->second) {
            out.push_back(d);
        }
    }
    return out;
}

void TessyAppUI::TriggerRefresh() {
    if (running_ || !engine_) return;
    scanning_ = true;
    scan_started_at_ = std::chrono::steady_clock::now();
    auto_select_pending_ = true;
    statuses_.clear();
    last_block_snapshot_ = PollNonBootSysBlockDevices();
    last_block_poll_ = std::chrono::steady_clock::now();
    block_snapshot_ready_ = true;
    AppendLog("Scansione dischi fisici in corso...");
    engine_->RequestScan();
}

void TessyAppUI::TriggerHotplugRefresh() {
    if (running_ || scanning_ || !engine_) return;
    scanning_ = true;
    scan_started_at_ = std::chrono::steady_clock::now();
    auto_select_pending_ = disks_.empty();
    last_block_snapshot_ = PollNonBootSysBlockDevices();
    last_block_poll_ = std::chrono::steady_clock::now();
    block_snapshot_ready_ = true;
    AppendLog("[HOTPLUG] Variazione dischi rilevata in /sys/block: aggiornamento automatico...");
    engine_->RequestScan();
}

void TessyAppUI::PollDiskHotplug() {
    if (scanning_) {
        auto now_sc = std::chrono::steady_clock::now();
        if (std::chrono::duration_cast<std::chrono::seconds>(now_sc - scan_started_at_).count() >= 45) {
            scanning_ = false;
            AppendLog("[AVVISO] Timeout sicurezza scansione UI: ripristino pulsante Aggiorna.");
        }
    }
    if (running_ || scanning_ || !engine_) return;
    if (modal_ == ModalKind::ConfirmWipe ||
        modal_ == ModalKind::ConfirmClone ||
        modal_ == ModalKind::AskShutdown ||
        modal_ == ModalKind::ShutdownCountdown) {
        return;
    }

    auto now = std::chrono::steady_clock::now();
    if (!block_snapshot_ready_) {
        last_block_snapshot_ = PollNonBootSysBlockDevices();
        last_block_poll_ = now;
        block_snapshot_ready_ = true;
        return;
    }
    if (std::chrono::duration_cast<std::chrono::milliseconds>(now - last_block_poll_).count() < 2000) {
        return;
    }
    last_block_poll_ = now;

    auto curr = PollNonBootSysBlockDevices();
    if (curr != last_block_snapshot_) {
        TriggerHotplugRefresh();
    }
}

void TessyAppUI::TriggerEmergencyShell() {
    drop_to_shell_ = true;
    should_quit_ = true;
}

void TessyAppUI::OnEngineEvent(const EngineEvent& ev) {
    if (ev.type == "disks") {
        scanning_ = false;
        if (running_) {
            return;
        }
        if (!ev.error.empty()) {
            auto_select_pending_ = false;
            AppendLog("[ERRORE] Scansione dischi: " + ev.error);
            return;
        }
        std::string prev_src = CurrentSourceDev();
        disks_ = ev.disks;

        auto has_disk_dev = [&](const std::string& dev) {
            for (const auto& d : disks_) {
                if (d.device_path == dev) return true;
            }
            return false;
        };
        auto curr_blocks = PollNonBootSysBlockDevices();
        if (!block_snapshot_ready_) {
            last_block_snapshot_ = curr_blocks;
            last_block_poll_ = std::chrono::steady_clock::now();
            block_snapshot_ready_ = true;
        } else {
            bool all_curr_accounted = true;
            for (const auto& entry : curr_blocks) {
                bool in_prev = std::find(last_block_snapshot_.begin(), last_block_snapshot_.end(), entry) != last_block_snapshot_.end();
                if (!in_prev && !has_disk_dev("/dev/" + SnapshotBlockName(entry))) {
                    all_curr_accounted = false;
                    break;
                }
            }
            bool all_removed_accounted = true;
            for (const auto& entry : last_block_snapshot_) {
                bool still_present = std::find(curr_blocks.begin(), curr_blocks.end(), entry) != curr_blocks.end();
                if (!still_present && has_disk_dev("/dev/" + SnapshotBlockName(entry))) {
                    all_removed_accounted = false;
                    break;
                }
            }
            if (all_curr_accounted && all_removed_accounted) {
                last_block_snapshot_ = curr_blocks;
            }
        }
        int new_idx = -1;
        if (auto_select_pending_ || prev_src.empty()) {
            new_idx = PickDefaultSourceIndex();
            auto_select_pending_ = false;
        } else {
            for (int i = 0; i < static_cast<int>(disks_.size()); ++i) {
                if (disks_[i].device_path == prev_src) {
                    new_idx = i;
                    break;
                }
            }
            if (new_idx < 0) {
                new_idx = PickDefaultSourceIndex();
            }
        }
        source_index_ = new_idx;
        ApplySourceProtection();
        char msg[192];
        if (!disks_.empty() && source_index_ >= 0 && source_index_ < static_cast<int>(disks_.size())) {
            const auto& src = disks_[source_index_];
            std::snprintf(msg, sizeof(msg), "Rilevati %zu dischi fisici. Master: %s (%s%s%s).",
                          disks_.size(), src.device_path.c_str(), src.table_type.c_str(),
                          src.pcie_address.empty() ? "" : ", PCIe ",
                          src.pcie_address.empty() ? "" : src.pcie_address.c_str());
        } else {
            std::snprintf(msg, sizeof(msg), "Rilevati %zu dischi fisici collegati.", disks_.size());
        }
        AppendLog(msg);
    } else if (ev.type == "progress") {
        if (!ev.log_line.empty()) {
            AppendLog(ev.log_line);
        }
        for (const auto& [k, v] : ev.target_statuses) {
            statuses_[k] = v;
        }
        if (ev.total_bytes > 0) {
            bytes_copied_ = std::max(bytes_copied_, ev.bytes_copied);
            total_bytes_ = ev.total_bytes;
            speed_mbs_ = ev.speed_mbs;
            if (ev.percentage > 0.0) {
                pct_ = std::max(pct_, ev.percentage);
            }
            elapsed_sec_ = ev.elapsed_sec;
            eta_sec_ = ev.eta_sec;
        }
        if (!ev.phase_message.empty()) {
            phase_message_ = ev.phase_message;
        }
    } else if (ev.type == "scan_done") {
        scanning_ = false;
    } else if (ev.type == "log") {
        AppendLog(ev.log_line);
        if (ev.log_line.find("Impossibile aggiornare i dischi") != std::string::npos) {
            scanning_ = false;
        }
    } else if (ev.type == "done") {
        running_ = false;
        last_block_snapshot_ = PollNonBootSysBlockDevices();
        last_block_poll_ = std::chrono::steady_clock::now();
        block_snapshot_ready_ = true;
        for (const auto& [k, v] : ev.target_statuses) {
            if (!v.empty()) {
                statuses_[k] = v;
            }
        }
        last_op_error_ = !ev.ok;
        if (!ev.ok) {
            std::string err_txt = ev.error.empty() ? "Verifica i dettagli nel registro console." : ev.error;
            AppendLog("[ERRORE] " + ev.op_name + " fallita: " + err_txt);
            phase_message_ = "ERRORE: " + ev.op_name + " terminata con errori — " + err_txt;
            modal_ = ModalKind::Message;
            modal_title_ = "Errore Operazione";
            modal_body_ = "L'operazione '" + ev.op_name + "' è terminata con errori:\n\n" + err_txt + "\n\nControllare i dischi marcati ERRORE e il registro console in basso.";
            modal_open_pending_ = true;
            return;
        }

        pct_ = 100.0;
        phase_message_ = ev.op_name + " completata con successo!";
        AppendLog("[OK] " + ev.op_name + " completata con successo.");

        if (ev.op_name == "Clonazione" && auto_shutdown_) {
            modal_ = ModalKind::ShutdownCountdown;
            modal_title_ = "CLONAZIONE COMPLETATA";
            countdown_sec_ = kShutdownCountdownSec;
            last_countdown_tick_ = std::chrono::steady_clock::now();
            modal_open_pending_ = true;
            return;
        }

        modal_ = ModalKind::Message;
        modal_title_ = "Operazione Completata";
        modal_body_ = ev.op_name + " completata con successo su tutti i dischi selezionati.";
        modal_open_pending_ = true;
    } else if (ev.type == "error") {
        running_ = false;
        last_op_error_ = true;
        phase_message_ = "ERRORE CRITICO: " + ev.error;
        AppendLog("[ERRORE CRITICO] " + ev.error);
    }
}

void TessyAppUI::OpenConfirmWipe() {
    auto targets = SelectedTargets();
    if (targets.empty()) {
        modal_ = ModalKind::Message;
        modal_title_ = "Nessuna Destinazione";
        modal_body_ = "Spunta almeno un disco di destinazione nella tabella prima di eseguire la pulizia.";
        modal_open_pending_ = true;
        return;
    }

    std::string body = "ATTENZIONE: Tutti i dati e le partizioni sui seguenti dischi saranno eliminati permanentemente:\n\n";
    for (const auto& t : targets) {
        body += "  • " + t.device_path + " (" + t.model + " — " + t.total_formatted + ")\n";
    }
    body += "\nOperazione eseguita: unmount + blkdiscard (TRIM) + wipefs -a + sgdisk --zap-all.\nConfermi l'eliminazione?";

    modal_ = ModalKind::ConfirmWipe;
    modal_title_ = "CONFERMA PULIZIA DISCHI";
    modal_body_ = body;
    modal_open_pending_ = true;
}

void TessyAppUI::OpenConfirmClone() {
    if (disks_.empty() || source_index_ < 0 || source_index_ >= static_cast<int>(disks_.size())) {
        modal_ = ModalKind::Message;
        modal_title_ = "Sorgente Mancante";
        modal_body_ = "Nessun disco SORGENTE (Master) valido disponibile.";
        modal_open_pending_ = true;
        return;
    }

    auto targets = SelectedTargets();
    if (targets.empty()) {
        modal_ = ModalKind::Message;
        modal_title_ = "Destinazioni Mancanti";
        modal_body_ = "Spunta almeno un disco di destinazione nella tabella prima di avviare la clonazione.";
        modal_open_pending_ = true;
        return;
    }

    const DiskModel& src = disks_[source_index_];
    bool src_has_ntfs = false;
    for (const auto& p : src.partitions) {
        if (ContainsCaseInsensitive(p.filesystem, "ntfs")) {
            src_has_ntfs = true;
            break;
        }
    }
    uint64_t src_used = (src.has_usage && src.used_bytes > 0) ? src.used_bytes : src.total_bytes;

    std::string list_txt;
    int smaller_cnt = 0;
    for (const auto& t : targets) {
        std::string tag;
        if (t.total_bytes < src.total_bytes) {
            if (t.total_bytes < src_used + 1024ULL * 1024ULL * 1024ULL) {
                modal_ = ModalKind::Message;
                modal_title_ = "Capienza Insufficiente";
                modal_body_ = "Il disco " + t.device_path + " (" + t.total_formatted + ") è troppo piccolo per i dati occupati della sorgente (" + FormatSizeGB(src_used) + ").";
                modal_open_pending_ = true;
                return;
            }
            tag = "  [Adattamento Smart 512->256]";
            smaller_cnt++;
        } else if (src_has_ntfs && t.total_bytes > src.total_bytes + 256ULL * 1024ULL * 1024ULL) {
            tag = "  [Espansione NTFS + WinRE]";
        }
        list_txt += "  • " + t.device_path + " (" + t.model + " — " + t.total_formatted + ")" + tag + "\n";
    }

    std::string mode_note;
    if (targets.size() == 1) {
        mode_note = "\nModalità: partclone.ntfs/ext4 -b (device-to-device diretto ad alta velocità).";
    } else if (clone_mode_ == 0) {
        mode_note = "\nModalità: 1 alla volta (Sicura) — " + std::to_string(targets.size()) + " dischi clonati in sequenza automatica con DIRECT -b (un disco in scrittura alla volta).";
    } else if (clone_mode_ == 1) {
        if (targets.size() > 2) {
            size_t num_batches = (targets.size() + 1) / 2;
            mode_note = "\nModalità: Max 2 alla volta — " + std::to_string(num_batches) + " batch automatici consecutivi in multicast 64 MB.";
        } else {
            mode_note = "\nModalità: Max 2 alla volta — Multicast simultaneo su 2 dischi con buffer RAM da 64 MB.";
        }
    } else {
        mode_note = "\nModalità: Tutti insieme (Multicast) — Pipeline 1-a-N simultanea con buffer RAM da 64 MB.";
    }

    if (smaller_cnt > 0) {
        mode_note += "\nNota: le destinazioni più piccole verranno adattate preservando i GUID GPT e ridimensionando NTFS.";
    }

    // Prima chiede se spegnere il PC al termine, poi mostra il riepilogo di conferma.
    pending_clone_body_ = "SORGENTE (Master): " + src.device_path + " (" + src.model + " — " + src.total_formatted + ")\n\n"
                        + "DESTINAZIONI (" + std::to_string(targets.size()) + "):\n" + list_txt + mode_note;
    modal_ = ModalKind::AskShutdown;
    modal_title_ = "SPEGNIMENTO AL TERMINE";
    modal_body_ = "Vuoi spegnere il PC al termine?";
    modal_open_pending_ = true;
}

void TessyAppUI::AnswerShutdownPrompt(bool shutdown) {
    auto_shutdown_ = shutdown;
    modal_ = ModalKind::ConfirmClone;
    modal_title_ = "CONFERMA CLONAZIONE SMART";
    modal_body_ = pending_clone_body_
                + "\nSpegnimento PC al termine: " + std::string(shutdown ? "SÌ" : "NO")
                + "\n\nTutti i dischi selezionati saranno sovrascritti. Avviare la clonazione?";
    pending_clone_body_.clear();
    modal_open_pending_ = true;
}

void TessyAppUI::RenderHeaderBar(float w) {
    const float header_h = 56.0f * scale_;
    ImDrawList* dl = ImGui::GetWindowDrawList();
    ImVec2 p0 = ImGui::GetCursorScreenPos();
    dl->AddRectFilled(p0, ImVec2(p0.x + w, p0.y + header_h), ImGui::ColorConvertFloat4ToU32(kColHeaderNavy));

    ImGui::BeginChild("HeaderRegion", ImVec2(w, header_h), ImGuiChildFlags_None, ImGuiWindowFlags_NoScrollbar | ImGuiWindowFlags_NoBackground);

    const float pad_x = 18.0f * scale_;
    ImGui::SetCursorPos(ImVec2(pad_x, 12.0f * scale_));
    if (font_header_) ImGui::PushFont(font_header_);
    ImGui::TextColored(ImVec4(1.0f, 1.0f, 1.0f, 1.0f), "TessyClone v2");
    if (font_header_) ImGui::PopFont();

    ImGui::SameLine(0.0f, 14.0f * scale_);
    ImGui::SetCursorPosY(17.0f * scale_);
    ImGui::TextColored(kColHeaderSub, "Linux UEFI Edition  —  Smart NVMe / SATA Cloner");

    const float btn_h = 34.0f * scale_;
    const float btn_refresh_w = 130.0f * scale_;
    const float btn_power_w = 104.0f * scale_;
    const float right_y = (header_h - btn_h) * 0.5f;

    ImGui::SetCursorPos(ImVec2(w - pad_x - btn_power_w - 10.0f * scale_ - btn_refresh_w, right_y));
    if (ColoredButton(scanning_ ? "Scansione..." : "Aggiorna", ImVec2(btn_refresh_w, btn_h),
                      kColBlue, kColBlueHover, kColBlueActive, !running_ && !scanning_, font_bold_)) {
        TriggerRefresh();
    }

    ImGui::SameLine(0.0f, 10.0f * scale_);
    if (ColoredButton("Spegni PC", ImVec2(btn_power_w, btn_h),
                      ImVec4(0.200f, 0.255f, 0.333f, 1.0f),
                      ImVec4(0.278f, 0.333f, 0.412f, 1.0f),
                      ImVec4(0.118f, 0.161f, 0.231f, 1.0f),
                      !running_, font_bold_)) {
        if (engine_) engine_->RequestPowerOff();
        should_quit_ = true;
    }

    ImGui::EndChild();
}

void TessyAppUI::RenderSelectionBar(float w) {
    const float pad_x = 14.0f * scale_;
    const float bar_h = 48.0f * scale_;

    ImGui::SetCursorPosX(pad_x);
    ImGui::PushStyleVar(ImGuiStyleVar_WindowPadding, ImVec2(14.0f * scale_, 9.0f * scale_));
    ImGui::BeginChild("SelectionBarCard", ImVec2(w - pad_x * 2.0f, bar_h), ImGuiChildFlags_Borders, ImGuiWindowFlags_NoScrollbar);

    bool sa = select_all_;
    if (running_) ImGui::BeginDisabled(true);
    if (ImGui::Checkbox("Seleziona tutti", &sa)) {
        ToggleSelectAll();
    }
    if (running_) ImGui::EndDisabled();

    // Right side: label + ComboBox Disco SORGENTE (Master)
    const float inner_w = w - pad_x * 2.0f;
    const float combo_w = std::min(620.0f * scale_, std::max(260.0f * scale_, inner_w * 0.56f));
    const char* src_lbl = "Disco SORGENTE (Master):";
    if (font_bold_) ImGui::PushFont(font_bold_);
    float lbl_w = ImGui::CalcTextSize(src_lbl).x;
    float right_start = inner_w - 16.0f * scale_ - combo_w - lbl_w - 10.0f * scale_;
    float min_start = 180.0f * scale_;
    if (right_start < min_start) right_start = min_start;

    ImGui::SameLine(right_start);
    ImGui::TextColored(kColTextPrimary, "%s", src_lbl);
    if (font_bold_) ImGui::PopFont();

    ImGui::SameLine(0.0f, 10.0f * scale_);
    ImGui::SetNextItemWidth(combo_w);

    std::string preview = "(Nessun disco fisico rilevato)";
    if (source_index_ >= 0 && source_index_ < static_cast<int>(disks_.size())) {
        preview = disks_[source_index_].DisplayLabel();
    }

    if (running_) ImGui::BeginDisabled(true);
    if (ImGui::BeginCombo("##SourceDiskCombo", preview.c_str())) {
        for (int i = 0; i < static_cast<int>(disks_.size()); ++i) {
            bool is_sel = (i == source_index_);
            std::string item_lbl = disks_[i].DisplayLabel();
            if (ImGui::Selectable(item_lbl.c_str(), is_sel)) {
                source_index_ = i;
                ApplySourceProtection();
                AppendLog("Impostato Disco SORGENTE (Master): " + disks_[i].device_path + " (" + disks_[i].model + ")");
            }
            if (is_sel) {
                ImGui::SetItemDefaultFocus();
            }
        }
        ImGui::EndCombo();
    }
    if (running_) ImGui::EndDisabled();

    ImGui::EndChild();
    ImGui::PopStyleVar();
}

void TessyAppUI::RenderDiskTable(float w, float table_h) {
    const float pad_x = 14.0f * scale_;
    ImGui::SetCursorPosX(pad_x);

    ImGui::PushStyleVar(ImGuiStyleVar_WindowPadding, ImVec2(0.0f, 0.0f));
    ImGui::BeginChild("DiskTableCard", ImVec2(w - pad_x * 2.0f, table_h), ImGuiChildFlags_Borders);

    ImGuiTableFlags tbl_flags = ImGuiTableFlags_Borders | ImGuiTableFlags_RowBg | ImGuiTableFlags_ScrollY |
                                ImGuiTableFlags_Resizable | ImGuiTableFlags_SizingStretchProp;

    if (ImGui::BeginTable("DisksTable", 8, tbl_flags)) {
        ImGui::TableSetupScrollFreeze(0, 1);
        ImGui::TableSetupColumn("Seleziona", ImGuiTableColumnFlags_WidthFixed, 70.0f * scale_);
        ImGui::TableSetupColumn("Unità", ImGuiTableColumnFlags_WidthFixed, 102.0f * scale_);
        ImGui::TableSetupColumn("Modello Hardware", ImGuiTableColumnFlags_WidthStretch, 0.17f);
        ImGui::TableSetupColumn("Bus / PCIe", ImGuiTableColumnFlags_WidthFixed, 112.0f * scale_);
        ImGui::TableSetupColumn("Tabella", ImGuiTableColumnFlags_WidthFixed, 58.0f * scale_);
        ImGui::TableSetupColumn("Capacità", ImGuiTableColumnFlags_WidthFixed, 68.0f * scale_);
        ImGui::TableSetupColumn("Partizioni & Occupazione", ImGuiTableColumnFlags_WidthStretch, 0.44f);
        ImGui::TableSetupColumn("Stato Operativo", ImGuiTableColumnFlags_WidthStretch, 0.19f);

        if (font_bold_) ImGui::PushFont(font_bold_);
        ImGui::TableHeadersRow();
        if (font_bold_) ImGui::PopFont();

        std::string src_dev = CurrentSourceDev();

        for (int i = 0; i < static_cast<int>(disks_.size()); ++i) {
            const DiskModel& d = disks_[i];
            const bool is_src = (d.device_path == src_dev);
            bool is_checked = !is_src && selected_[d.device_path];

            ImGui::TableNextRow(ImGuiTableRowFlags_None, 36.0f * scale_);
            if (is_src) {
                ImGui::TableSetBgColor(ImGuiTableBgTarget_RowBg0, IM_COL32(227, 239, 255, 255));
            } else if (is_checked) {
                ImGui::TableSetBgColor(ImGuiTableBgTarget_RowBg0, IM_COL32(236, 253, 243, 255));
            }

            // Col 0: Seleziona (checkbox cliccabile o badge MASTER)
            ImGui::TableSetColumnIndex(0);
            if (is_src) {
                ImVec2 cp = ImGui::GetCursorScreenPos();
                float avail_w = ImGui::GetContentRegionAvail().x;
                float bw = std::min(avail_w - 4.0f, 68.0f * scale_);
                float bh = 22.0f * scale_;
                ImVec2 bmin(cp.x + (avail_w - bw) * 0.5f, cp.y + 1.0f * scale_);
                ImVec2 bmax(bmin.x + bw, bmin.y + bh);
                ImDrawList* dl = ImGui::GetWindowDrawList();
                dl->AddRectFilled(bmin, bmax, IM_COL32(37, 99, 235, 255), 4.0f * scale_);
                if (font_bold_) ImGui::PushFont(font_bold_);
                ImVec2 ts = ImGui::CalcTextSize("MASTER");
                dl->AddText(ImVec2(bmin.x + (bw - ts.x) * 0.5f, bmin.y + (bh - ts.y) * 0.5f), IM_COL32(255, 255, 255, 255), "MASTER");
                if (font_bold_) ImGui::PopFont();
                ImGui::Dummy(ImVec2(avail_w, bh));
            } else {
                float avail_w = ImGui::GetContentRegionAvail().x;
                float cb_w = ImGui::GetFrameHeight();
                ImGui::SetCursorPosX(ImGui::GetCursorPosX() + std::max(0.0f, (avail_w - cb_w) * 0.5f));
                if (running_) ImGui::BeginDisabled(true);
                std::string cb_id = "##sel_" + d.device_path;
                if (ImGui::Checkbox(cb_id.c_str(), &is_checked)) {
                    selected_[d.device_path] = is_checked;
                    SyncSelectAll();
                }
                if (running_) ImGui::EndDisabled();
            }

            // Col 1: Unità
            ImGui::TableSetColumnIndex(1);
            if (font_bold_) ImGui::PushFont(font_bold_);
            ImGui::TextUnformatted(d.device_path.c_str());
            if (font_bold_) ImGui::PopFont();

            // Col 2: Modello Hardware
            ImGui::TableSetColumnIndex(2);
            ImGui::TextUnformatted(d.model.c_str());

            // Col 3: Bus / PCIe
            ImGui::TableSetColumnIndex(3);
            std::string bus_lbl = ShortPCIeLabel(d.bus_type, d.pcie_address);
            ImGui::TextUnformatted(bus_lbl.c_str());
            if (!d.pcie_address.empty() && ImGui::IsItemHovered()) {
                ImGui::SetTooltip("Indirizzo PCIe fisico: %s", d.pcie_address.c_str());
            }

            // Col 4: Tabella
            ImGui::TableSetColumnIndex(4);
            ImGui::TextUnformatted(d.table_type.c_str());

            // Col 5: Capacità
            ImGui::TableSetColumnIndex(5);
            if (font_bold_) ImGui::PushFont(font_bold_);
            ImGui::TextUnformatted(d.total_formatted.c_str());
            if (font_bold_) ImGui::PopFont();

            // Col 6: Partizioni & Occupazione (barra grafica verde/blu proporzionale)
            ImGui::TableSetColumnIndex(6);
            {
                ImVec2 cp = ImGui::GetCursorScreenPos();
                float avail_w = std::max(60.0f, ImGui::GetContentRegionAvail().x);
                float bar_w = std::clamp(avail_w * 0.24f, 64.0f * scale_, 96.0f * scale_);
                float bar_h = 16.0f * scale_;
                float bar_y = cp.y + 3.0f * scale_;
                ImDrawList* dl = ImGui::GetWindowDrawList();

                dl->AddRectFilled(ImVec2(cp.x, bar_y), ImVec2(cp.x + bar_w, bar_y + bar_h), IM_COL32(226, 232, 240, 255), 3.0f * scale_);
                dl->AddRect(ImVec2(cp.x, bar_y), ImVec2(cp.x + bar_w, bar_y + bar_h), IM_COL32(203, 213, 225, 255), 3.0f * scale_);

                float ratio = static_cast<float>(std::clamp(d.fill_ratio, 0.0, 1.0));
                if (d.has_usage && ratio > 0.0f) {
                    float fill_w = std::max(4.0f * scale_, bar_w * ratio);
                    ImU32 fill_col = is_src ? IM_COL32(37, 99, 235, 255) : IM_COL32(22, 163, 74, 255);
                    dl->AddRectFilled(ImVec2(cp.x + 1.0f, bar_y + 1.0f),
                                      ImVec2(cp.x + std::min(bar_w - 1.0f, fill_w), bar_y + bar_h - 1.0f),
                                      fill_col, 2.5f * scale_);
                } else if (d.table_type != "RAW" && !d.partitions.empty()) {
                    dl->AddRectFilled(ImVec2(cp.x + 1.0f, bar_y + 1.0f),
                                      ImVec2(cp.x + bar_w * 0.20f, bar_y + bar_h - 1.0f),
                                      IM_COL32(100, 116, 139, 180), 2.5f * scale_);
                }

                if (d.has_usage) {
                    char pct_buf[16];
                    std::snprintf(pct_buf, sizeof(pct_buf), "%d%%", static_cast<int>(ratio * 100.0f + 0.5f));
                    ImVec2 ts = ImGui::CalcTextSize(pct_buf);
                    ImU32 txt_col = (ratio > 0.55f) ? IM_COL32(255, 255, 255, 255) : IM_COL32(30, 41, 59, 255);
                    dl->AddText(ImVec2(cp.x + (bar_w - ts.x) * 0.5f, bar_y + (bar_h - ts.y) * 0.5f), txt_col, pct_buf);
                }

                ImGui::SetCursorScreenPos(ImVec2(cp.x + bar_w + 8.0f * scale_, cp.y));
                ImGui::TextUnformatted(d.part_summary.c_str());
            }

            // Col 7: Stato Operativo
            ImGui::TableSetColumnIndex(7);
            std::string status;
            auto sit = statuses_.find(d.device_path);
            if (sit != statuses_.end() && !sit->second.empty()) {
                status = sit->second;
            } else if (is_src) {
                status = "SORGENTE (Master)";
            } else {
                status = "Disponibile";
            }

            ImVec4 st_col = kColTextMuted;
            if (status.find("FALLITO") != std::string::npos || status.find("ERRORE") != std::string::npos) {
                st_col = kColRed;
            } else if (status.find("Completato") != std::string::npos) {
                st_col = kColGreen;
            } else if (is_src) {
                st_col = kColBlue;
            } else if (status != "Disponibile") {
                st_col = ImVec4(0.706f, 0.325f, 0.035f, 1.0f);
            }

            if (font_bold_) ImGui::PushFont(font_bold_);
            ImGui::TextColored(st_col, "%s", status.c_str());
            if (font_bold_) ImGui::PopFont();
        }

        ImGui::EndTable();
    }

    ImGui::EndChild();
    ImGui::PopStyleVar();
}

void TessyAppUI::RenderActionBar(float w) {
    const float pad_x = 14.0f * scale_;
    const float btn_h = 42.0f * scale_;

    ImGui::SetCursorPosX(pad_x);
    ImGui::BeginGroup();

    if (ColoredButton("Pulisci Dischi", ImVec2(178.0f * scale_, btn_h),
                      kColRed, kColRedHover, kColRedActive, !running_, font_bold_)) {
        OpenConfirmWipe();
    }

    ImGui::SameLine(0.0f, 12.0f * scale_);
    if (ColoredButton("Clona su Selezionati", ImVec2(228.0f * scale_, btn_h),
                      kColGreen, kColGreenHover, kColGreenActive, !running_, font_bold_)) {
        OpenConfirmClone();
    }

    ImGui::SameLine(0.0f, 12.0f * scale_);
    if (ColoredButton("Annulla", ImVec2(140.0f * scale_, btn_h),
                      kColGrayBtn, kColGrayHover, kColGrayActive, running_, font_bold_)) {
        if (engine_) engine_->RequestCancel();
    }

    static const char* const kModeLabels[] = {
        "1 alla volta (Sicura)",
        "Max 2 alla volta",
        "Tutti insieme (Multicast)",
    };
    const char* mode_lbl = "Modalità:";
    if (font_bold_) ImGui::PushFont(font_bold_);
    float mode_lbl_w = ImGui::CalcTextSize(mode_lbl).x;
    if (font_bold_) ImGui::PopFont();
    float mode_combo_w = 225.0f * scale_;
    float right_block_w = mode_lbl_w + 6.0f * scale_ + mode_combo_w;
    float right_x = std::max(pad_x + 566.0f * scale_, w - pad_x - right_block_w);
    ImGui::SameLine(right_x);
    ImGui::SetCursorPosY(ImGui::GetCursorPosY() + (btn_h - ImGui::GetFrameHeight()) * 0.5f);
    if (running_) ImGui::BeginDisabled(true);
    ImGui::AlignTextToFramePadding();
    if (font_bold_) ImGui::PushFont(font_bold_);
    ImGui::TextColored(kColTextPrimary, "%s", mode_lbl);
    if (font_bold_) ImGui::PopFont();
    ImGui::SameLine(0.0f, 6.0f * scale_);
    ImGui::SetNextItemWidth(mode_combo_w);
    const char* active_mode_lbl = (clone_mode_ >= 0 && clone_mode_ <= 2) ? kModeLabels[clone_mode_] : kModeLabels[0];
    if (ImGui::BeginCombo("##CloneModeCombo", active_mode_lbl)) {
        for (int mi = 0; mi < 3; ++mi) {
            bool is_sel = (clone_mode_ == mi);
            if (ImGui::Selectable(kModeLabels[mi], is_sel)) {
                clone_mode_ = mi;
            }
            if (is_sel) {
                ImGui::SetItemDefaultFocus();
            }
        }
        ImGui::EndCombo();
    }
    if (running_) ImGui::EndDisabled();

    ImGui::EndGroup();
}

void TessyAppUI::RenderProgressCard(float w) {
    const float pad_x = 14.0f * scale_;
    const float card_h = 68.0f * scale_;

    ImGui::SetCursorPosX(pad_x);
    ImGui::PushStyleVar(ImGuiStyleVar_WindowPadding, ImVec2(14.0f * scale_, 10.0f * scale_));
    ImGui::BeginChild("ProgressCard", ImVec2(w - pad_x * 2.0f, card_h), ImGuiChildFlags_Borders, ImGuiWindowFlags_NoScrollbar);

    const float bar_h = 24.0f * scale_;
    const float inner_w = w - pad_x * 2.0f - 28.0f * scale_;
    const float stats_w = 430.0f * scale_;
    const float bar_w = std::max(200.0f * scale_, inner_w - stats_w - 14.0f * scale_);

    ImVec2 p0 = ImGui::GetCursorScreenPos();
    ImDrawList* dl = ImGui::GetWindowDrawList();
    float frac = static_cast<float>(std::clamp(pct_ / 100.0, 0.0, 1.0));

    ImU32 track_bg = last_op_error_ ? IM_COL32(254, 226, 226, 255) : IM_COL32(229, 231, 235, 255);
    ImU32 track_border = last_op_error_ ? IM_COL32(220, 38, 38, 255) : IM_COL32(209, 213, 219, 255);
    dl->AddRectFilled(p0, ImVec2(p0.x + bar_w, p0.y + bar_h), track_bg, 5.0f * scale_);
    dl->AddRect(p0, ImVec2(p0.x + bar_w, p0.y + bar_h), track_border, 5.0f * scale_);
    if (frac > 0.0f) {
        float fw = std::max(6.0f * scale_, bar_w * frac);
        ImU32 bar_col = last_op_error_ ? IM_COL32(220, 38, 38, 255) : IM_COL32(22, 163, 74, 255);
        dl->AddRectFilled(ImVec2(p0.x + 1.0f, p0.y + 1.0f),
                          ImVec2(p0.x + std::min(bar_w - 1.0f, fw), p0.y + bar_h - 1.0f),
                          bar_col, 4.0f * scale_);
    }

    char pct_txt[24];
    std::snprintf(pct_txt, sizeof(pct_txt), "%.1f%%", pct_);
    if (font_bold_) ImGui::PushFont(font_bold_);
    ImVec2 pts = ImGui::CalcTextSize(pct_txt);
    ImU32 pcol = (frac > 0.52f) ? IM_COL32(255, 255, 255, 255) : IM_COL32(17, 24, 39, 255);
    dl->AddText(ImVec2(p0.x + (bar_w - pts.x) * 0.5f, p0.y + (bar_h - pts.y) * 0.5f), pcol, pct_txt);
    if (font_bold_) ImGui::PopFont();

    ImGui::Dummy(ImVec2(bar_w, bar_h));
    ImGui::SameLine(0.0f, 14.0f * scale_);

    int eta_m = static_cast<int>(eta_sec_) / 60;
    int eta_s = static_cast<int>(eta_sec_) % 60;
    char stats_buf[160];
    std::snprintf(stats_buf, sizeof(stats_buf), "%.1f MB/s   |   %s / %s   |   ETA %02d:%02d",
                  speed_mbs_, FormatSizeGB(bytes_copied_).c_str(), FormatSizeGB(total_bytes_).c_str(), eta_m, eta_s);

    ImGui::SetCursorPosY(ImGui::GetCursorPosY() + 3.0f * scale_);
    if (font_bold_) ImGui::PushFont(font_bold_);
    ImGui::TextColored(kColTextPrimary, "%s", stats_buf);
    if (font_bold_) ImGui::PopFont();

    ImGui::TextColored(last_op_error_ ? kColRed : kColTextMuted, "Fase: %s", phase_message_.c_str());

    ImGui::EndChild();
    ImGui::PopStyleVar();
}

void TessyAppUI::RenderLogConsole(float w, float log_h, const std::string& input_info) {
    const float pad_x = 14.0f * scale_;
    const float footer_h = 22.0f * scale_;
    float box_h = std::max(90.0f * scale_, log_h - footer_h - 6.0f * scale_);

    ImGui::SetCursorPosX(pad_x);
    ImGui::PushStyleColor(ImGuiCol_ChildBg, kColConsoleBg);
    ImGui::PushStyleColor(ImGuiCol_Border, kColConsoleBorder);
    ImGui::PushStyleVar(ImGuiStyleVar_WindowPadding, ImVec2(12.0f * scale_, 8.0f * scale_));

    ImGui::BeginChild("ConsoleLogCard", ImVec2(w - pad_x * 2.0f, box_h), ImGuiChildFlags_Borders, ImGuiWindowFlags_HorizontalScrollbar);
    if (font_mono_) ImGui::PushFont(font_mono_);

    for (const auto& entry : logs_) {
        ImVec4 col = ImVec4(0.863f, 0.898f, 0.945f, 1.0f);
        if (entry.text.find("[ERRORE") != std::string::npos) {
            col = ImVec4(0.988f, 0.451f, 0.451f, 1.0f);
        } else if (entry.text.find("[OK]") != std::string::npos) {
            col = ImVec4(0.525f, 0.937f, 0.675f, 1.0f);
        } else if (entry.text.find("[AVVISO]") != std::string::npos) {
            col = ImVec4(0.992f, 0.824f, 0.341f, 1.0f);
        } else if (entry.text.find("[DIRECT") != std::string::npos ||
                   entry.text.find("[MULTICAST") != std::string::npos ||
                   entry.text.find("[INPUT]") != std::string::npos) {
            col = ImVec4(0.490f, 0.827f, 0.988f, 1.0f);
        }
        ImGui::TextColored(col, "%s", entry.text.c_str());
    }

    if (scroll_logs_to_bottom_) {
        ImGui::SetScrollHereY(1.0f);
        scroll_logs_to_bottom_ = false;
    }

    if (font_mono_) ImGui::PopFont();
    ImGui::EndChild();

    ImGui::PopStyleVar();
    ImGui::PopStyleColor(2);

    ImGui::SetCursorPosX(pad_x);
    ImGui::TextColored(kColTextMuted, "%s  |  %s  |  F5: Aggiorna  |  F12: Shell emergenza",
                       display_info_.c_str(), input_info.c_str());
}

void TessyAppUI::RenderModals(int display_w, int display_h) {
    if (modal_ == ModalKind::ShutdownCountdown) {
        auto now = std::chrono::steady_clock::now();
        if (std::chrono::duration_cast<std::chrono::seconds>(now - last_countdown_tick_).count() >= 1) {
            last_countdown_tick_ = now;
            countdown_sec_--;
            if (countdown_sec_ <= 0) {
                if (engine_) engine_->RequestPowerOff();
                should_quit_ = true;
            }
        }
    }

    if (modal_ == ModalKind::None) return;

    if (modal_open_pending_) {
        ImGui::OpenPopup("ModalDialog");
        modal_open_pending_ = false;
    }

    ImGui::SetNextWindowPos(ImVec2(display_w * 0.5f, display_h * 0.5f), ImGuiCond_Always, ImVec2(0.5f, 0.5f));
    const float modal_w = (modal_ == ModalKind::AskShutdown) ? 420.0f * scale_ : 680.0f * scale_;
    ImGui::SetNextWindowSize(ImVec2(std::min(static_cast<float>(display_w) - 40.0f, modal_w), 0.0f));
    ImGui::PushStyleVar(ImGuiStyleVar_WindowPadding, ImVec2(20.0f * scale_, 18.0f * scale_));

    if (ImGui::BeginPopupModal("ModalDialog", nullptr, ImGuiWindowFlags_AlwaysAutoResize | ImGuiWindowFlags_NoMove | ImGuiWindowFlags_NoTitleBar)) {
        if (font_bold_) ImGui::PushFont(font_bold_);
        ImGui::TextColored(modal_ == ModalKind::ConfirmWipe ? kColRed : kColHeaderNavy, "%s", modal_title_.c_str());
        if (font_bold_) ImGui::PopFont();
        ImGui::Separator();
        ImGui::Spacing();

        ImGui::PushTextWrapPos(ImGui::GetCursorPos().x + 620.0f * scale_);
        if (modal_ == ModalKind::ShutdownCountdown) {
            ImGui::Text("Clonazione completata! Spegnimento automatico tra %d secondi...", countdown_sec_);
        } else {
            ImGui::TextUnformatted(modal_body_.c_str());
        }
        ImGui::PopTextWrapPos();

        ImGui::Spacing();
        ImGui::Spacing();
        const float btn_h = 36.0f * scale_;

        if (ImGui::IsKeyPressed(ImGuiKey_Escape)) {
            modal_ = ModalKind::None;
            ImGui::CloseCurrentPopup();
        } else if (modal_ == ModalKind::Message) {
            if (ColoredButton("OK", ImVec2(140.0f * scale_, btn_h), kColBlue, kColBlueHover, kColBlueActive, true, font_bold_) ||
                ImGui::IsKeyPressed(ImGuiKey_Enter)) {
                modal_ = ModalKind::None;
                ImGui::CloseCurrentPopup();
            }
        } else if (modal_ == ModalKind::AskShutdown) {
            if (ColoredButton("Sì", ImVec2(140.0f * scale_, btn_h), kColGreen, kColGreenHover, kColGreenActive, true, font_bold_)) {
                ImGui::CloseCurrentPopup();
                AnswerShutdownPrompt(true);
            }
            ImGui::SameLine(0.0f, 12.0f * scale_);
            if (ColoredButton("No", ImVec2(140.0f * scale_, btn_h), kColGrayBtn, kColGrayHover, kColGrayActive, true, font_bold_)) {
                ImGui::CloseCurrentPopup();
                AnswerShutdownPrompt(false);
            }
        } else if (modal_ == ModalKind::ShutdownCountdown) {
            if (ColoredButton("Spegni Ora", ImVec2(160.0f * scale_, btn_h), kColRed, kColRedHover, kColRedActive, true, font_bold_)) {
                if (engine_) engine_->RequestPowerOff();
                should_quit_ = true;
                ImGui::CloseCurrentPopup();
            }
            ImGui::SameLine(0.0f, 12.0f * scale_);
            if (ColoredButton("Annulla Spegnimento", ImVec2(190.0f * scale_, btn_h), kColGrayBtn, kColGrayHover, kColGrayActive, true, font_bold_)) {
                modal_ = ModalKind::None;
                ImGui::CloseCurrentPopup();
            }
        } else if (modal_ == ModalKind::ConfirmWipe) {
            if (ColoredButton("SI, PULISCI DISCHI", ImVec2(190.0f * scale_, btn_h), kColRed, kColRedHover, kColRedActive, true, font_bold_)) {
                std::vector<std::string> tgt_paths;
                for (const auto& t : SelectedTargets()) tgt_paths.push_back(t.device_path);
                if (!tgt_paths.empty() && engine_) {
                    running_ = true;
                    last_op_error_ = false;
                    statuses_.clear();
                    pct_ = 0.0;
                    speed_mbs_ = 0.0;
                    bytes_copied_ = 0;
                    total_bytes_ = 0;
                    phase_message_ = "Pulizia dischi (blkdiscard + wipefs + sgdisk) in corso...";
                    engine_->RequestWipe(tgt_paths);
                }
                modal_ = ModalKind::None;
                ImGui::CloseCurrentPopup();
            }
            ImGui::SameLine(0.0f, 12.0f * scale_);
            if (ColoredButton("Annulla", ImVec2(140.0f * scale_, btn_h), kColGrayBtn, kColGrayHover, kColGrayActive, true, font_bold_)) {
                modal_ = ModalKind::None;
                ImGui::CloseCurrentPopup();
            }
        } else if (modal_ == ModalKind::ConfirmClone) {
            if (ColoredButton("AVVIA CLONAZIONE", ImVec2(196.0f * scale_, btn_h), kColGreen, kColGreenHover, kColGreenActive, true, font_bold_)) {
                std::string src = CurrentSourceDev();
                std::vector<std::string> tgt_paths;
                for (const auto& t : SelectedTargets()) tgt_paths.push_back(t.device_path);
                if (!src.empty() && !tgt_paths.empty() && engine_) {
                    running_ = true;
                    last_op_error_ = false;
                    statuses_.clear();
                    pct_ = 0.0;
                    speed_mbs_ = 0.0;
                    bytes_copied_ = 0;
                    total_bytes_ = 0;
                    std::vector<std::string> pre_logs;
                    pre_logs.reserve(logs_.size());
                    for (const auto& entry : logs_) {
                        pre_logs.push_back(entry.text);
                    }
                    int max_batch = (clone_mode_ == 0) ? 1 : (clone_mode_ == 1 ? 2 : 0);
                    phase_message_ = "Avvio clonazione Smart...";
                    engine_->RequestClone(src, tgt_paths, pre_logs, max_batch);
                }
                modal_ = ModalKind::None;
                ImGui::CloseCurrentPopup();
            }
            ImGui::SameLine(0.0f, 12.0f * scale_);
            if (ColoredButton("Annulla", ImVec2(140.0f * scale_, btn_h), kColGrayBtn, kColGrayHover, kColGrayActive, true, font_bold_)) {
                modal_ = ModalKind::None;
                ImGui::CloseCurrentPopup();
            }
        }
        ImGui::EndPopup();
    }

    ImGui::PopStyleVar();
}

void TessyAppUI::Render(int display_w, int display_h, const std::string& input_info) {
    if (ImGui::IsKeyPressed(ImGuiKey_F5) && modal_ == ModalKind::None) {
        TriggerRefresh();
    }

    ImGui::SetNextWindowPos(ImVec2(0.0f, 0.0f));
    ImGui::SetNextWindowSize(ImVec2(static_cast<float>(display_w), static_cast<float>(display_h)));

    ImGuiWindowFlags main_flags = ImGuiWindowFlags_NoTitleBar | ImGuiWindowFlags_NoResize |
                                  ImGuiWindowFlags_NoMove | ImGuiWindowFlags_NoCollapse |
                                  ImGuiWindowFlags_NoBringToFrontOnFocus | ImGuiWindowFlags_NoScrollbar;

    ImGui::Begin("TessyCloneMainWindow", nullptr, main_flags);

    const float w = static_cast<float>(display_w);
    const float h = static_cast<float>(display_h);

    RenderHeaderBar(w);
    ImGui::Dummy(ImVec2(0.0f, 6.0f * scale_));

    RenderSelectionBar(w);
    ImGui::Dummy(ImVec2(0.0f, 6.0f * scale_));

    float fixed_bottom = 42.0f * scale_ + 68.0f * scale_ + 36.0f * scale_;
    float used_top = ImGui::GetCursorPosY();
    float remaining = std::max(220.0f * scale_, h - used_top - fixed_bottom);
    float table_h = std::clamp(remaining * 0.56f, 150.0f * scale_, 420.0f * scale_);

    RenderDiskTable(w, table_h);
    ImGui::Dummy(ImVec2(0.0f, 6.0f * scale_));

    RenderActionBar(w);
    ImGui::Dummy(ImVec2(0.0f, 6.0f * scale_));

    RenderProgressCard(w);
    ImGui::Dummy(ImVec2(0.0f, 6.0f * scale_));

    float log_h = std::max(100.0f * scale_, h - ImGui::GetCursorPosY() - 6.0f * scale_);
    RenderLogConsole(w, log_h, input_info);

    RenderModals(display_w, display_h);

    ImGui::End();
}
