#include "evdev_input.hpp"

#include <algorithm>
#include <chrono>
#include <cctype>
#include <cstdio>
#include <cstring>
#include <dirent.h>
#include <errno.h>
#include <fcntl.h>
#include <linux/input.h>
#include <poll.h>
#include <sys/ioctl.h>
#include <sys/stat.h>
#include <unistd.h>

namespace {

constexpr size_t BitWordCount(size_t bits) {
    return (bits + sizeof(unsigned long) * 8 - 1) / (sizeof(unsigned long) * 8);
}

bool TestBit(const unsigned long* bits, size_t bit) {
    const size_t w = bit / (sizeof(unsigned long) * 8);
    const size_t b = bit % (sizeof(unsigned long) * 8);
    return (bits[w] & (1UL << b)) != 0;
}

uint64_t NowMs() {
    using namespace std::chrono;
    return static_cast<uint64_t>(duration_cast<milliseconds>(steady_clock::now().time_since_epoch()).count());
}

ImGuiKey LinuxKeyToImGuiKey(uint16_t code) {
    switch (code) {
        case KEY_TAB: return ImGuiKey_Tab;
        case KEY_LEFT: return ImGuiKey_LeftArrow;
        case KEY_RIGHT: return ImGuiKey_RightArrow;
        case KEY_UP: return ImGuiKey_UpArrow;
        case KEY_DOWN: return ImGuiKey_DownArrow;
        case KEY_PAGEUP: return ImGuiKey_PageUp;
        case KEY_PAGEDOWN: return ImGuiKey_PageDown;
        case KEY_HOME: return ImGuiKey_Home;
        case KEY_END: return ImGuiKey_End;
        case KEY_INSERT: return ImGuiKey_Insert;
        case KEY_DELETE: return ImGuiKey_Delete;
        case KEY_BACKSPACE: return ImGuiKey_Backspace;
        case KEY_SPACE: return ImGuiKey_Space;
        case KEY_ENTER: return ImGuiKey_Enter;
        case KEY_KPENTER: return ImGuiKey_KeypadEnter;
        case KEY_ESC: return ImGuiKey_Escape;
        case KEY_LEFTSHIFT: return ImGuiKey_LeftShift;
        case KEY_RIGHTSHIFT: return ImGuiKey_RightShift;
        case KEY_LEFTCTRL: return ImGuiKey_LeftCtrl;
        case KEY_RIGHTCTRL: return ImGuiKey_RightCtrl;
        case KEY_LEFTALT: return ImGuiKey_LeftAlt;
        case KEY_RIGHTALT: return ImGuiKey_RightAlt;
        case KEY_A: return ImGuiKey_A;
        case KEY_B: return ImGuiKey_B;
        case KEY_C: return ImGuiKey_C;
        case KEY_D: return ImGuiKey_D;
        case KEY_E: return ImGuiKey_E;
        case KEY_F: return ImGuiKey_F;
        case KEY_G: return ImGuiKey_G;
        case KEY_H: return ImGuiKey_H;
        case KEY_I: return ImGuiKey_I;
        case KEY_J: return ImGuiKey_J;
        case KEY_K: return ImGuiKey_K;
        case KEY_L: return ImGuiKey_L;
        case KEY_M: return ImGuiKey_M;
        case KEY_N: return ImGuiKey_N;
        case KEY_O: return ImGuiKey_O;
        case KEY_P: return ImGuiKey_P;
        case KEY_Q: return ImGuiKey_Q;
        case KEY_R: return ImGuiKey_R;
        case KEY_S: return ImGuiKey_S;
        case KEY_T: return ImGuiKey_T;
        case KEY_U: return ImGuiKey_U;
        case KEY_V: return ImGuiKey_V;
        case KEY_W: return ImGuiKey_W;
        case KEY_X: return ImGuiKey_X;
        case KEY_Y: return ImGuiKey_Y;
        case KEY_Z: return ImGuiKey_Z;
        case KEY_0: return ImGuiKey_0;
        case KEY_1: return ImGuiKey_1;
        case KEY_2: return ImGuiKey_2;
        case KEY_3: return ImGuiKey_3;
        case KEY_4: return ImGuiKey_4;
        case KEY_5: return ImGuiKey_5;
        case KEY_6: return ImGuiKey_6;
        case KEY_7: return ImGuiKey_7;
        case KEY_8: return ImGuiKey_8;
        case KEY_9: return ImGuiKey_9;
        case KEY_F1: return ImGuiKey_F1;
        case KEY_F2: return ImGuiKey_F2;
        case KEY_F3: return ImGuiKey_F3;
        case KEY_F4: return ImGuiKey_F4;
        case KEY_F5: return ImGuiKey_F5;
        case KEY_F6: return ImGuiKey_F6;
        case KEY_F7: return ImGuiKey_F7;
        case KEY_F8: return ImGuiKey_F8;
        case KEY_F9: return ImGuiKey_F9;
        case KEY_F10: return ImGuiKey_F10;
        case KEY_F11: return ImGuiKey_F11;
        case KEY_F12: return ImGuiKey_F12;
        default: return ImGuiKey_None;
    }
}

char LinuxKeyToAscii(uint16_t code, bool shift) {
    switch (code) {
        case KEY_A: return shift ? 'A' : 'a';
        case KEY_B: return shift ? 'B' : 'b';
        case KEY_C: return shift ? 'C' : 'c';
        case KEY_D: return shift ? 'D' : 'd';
        case KEY_E: return shift ? 'E' : 'e';
        case KEY_F: return shift ? 'F' : 'f';
        case KEY_G: return shift ? 'G' : 'g';
        case KEY_H: return shift ? 'H' : 'h';
        case KEY_I: return shift ? 'I' : 'i';
        case KEY_J: return shift ? 'J' : 'j';
        case KEY_K: return shift ? 'K' : 'k';
        case KEY_L: return shift ? 'L' : 'l';
        case KEY_M: return shift ? 'M' : 'm';
        case KEY_N: return shift ? 'N' : 'n';
        case KEY_O: return shift ? 'O' : 'o';
        case KEY_P: return shift ? 'P' : 'p';
        case KEY_Q: return shift ? 'Q' : 'q';
        case KEY_R: return shift ? 'R' : 'r';
        case KEY_S: return shift ? 'S' : 's';
        case KEY_T: return shift ? 'T' : 't';
        case KEY_U: return shift ? 'U' : 'u';
        case KEY_V: return shift ? 'V' : 'v';
        case KEY_W: return shift ? 'W' : 'w';
        case KEY_X: return shift ? 'X' : 'x';
        case KEY_Y: return shift ? 'Y' : 'y';
        case KEY_Z: return shift ? 'Z' : 'z';
        case KEY_0: return shift ? ')' : '0';
        case KEY_1: return shift ? '!' : '1';
        case KEY_2: return shift ? '@' : '2';
        case KEY_3: return shift ? '#' : '3';
        case KEY_4: return shift ? '$' : '4';
        case KEY_5: return shift ? '%' : '5';
        case KEY_6: return shift ? '^' : '6';
        case KEY_7: return shift ? '&' : '7';
        case KEY_8: return shift ? '*' : '8';
        case KEY_9: return shift ? '(' : '9';
        case KEY_SPACE: return ' ';
        case KEY_MINUS: return shift ? '_' : '-';
        case KEY_EQUAL: return shift ? '+' : '=';
        case KEY_DOT: return shift ? '>' : '.';
        case KEY_COMMA: return shift ? '<' : ',';
        case KEY_SLASH: return shift ? '?' : '/';
        default: return 0;
    }
}

} // namespace

EvdevInput::~EvdevInput() {
    Shutdown();
}

void EvdevInput::Init(int screen_w, int screen_h) {
    screen_w_ = std::max(1, screen_w);
    screen_h_ = std::max(1, screen_h);
    cursor_x_ = static_cast<float>(screen_w_) * 0.5f;
    cursor_y_ = static_cast<float>(screen_h_) * 0.5f;
    ScanDevices();
    topology_changed_ = false;
    last_scan_ms_ = NowMs();
}

void EvdevInput::Shutdown() {
    for (auto& d : devices_) {
        if (d.fd >= 0) {
            close(d.fd);
            d.fd = -1;
        }
    }
    devices_.clear();
}

void EvdevInput::ScanDevices() {
    struct ScannedNode {
        std::string path;
        uint64_t rdev = 0;
    };

    DIR* dir = opendir("/dev/input");
    if (!dir) {
        return;
    }

    std::vector<ScannedNode> nodes;
    while (dirent* ent = readdir(dir)) {
        if (std::strncmp(ent->d_name, "event", 5) == 0 && std::isdigit(static_cast<unsigned char>(ent->d_name[5]))) {
            std::string full = std::string("/dev/input/") + ent->d_name;
            struct stat st = {};
            if (stat(full.c_str(), &st) == 0 && S_ISCHR(st.st_mode)) {
                nodes.push_back({full, static_cast<uint64_t>(st.st_rdev)});
            }
        }
    }
    closedir(dir);

    std::sort(nodes.begin(), nodes.end(), [](const ScannedNode& a, const ScannedNode& b) {
        return a.path < b.path;
    });

    bool changed = false;

    // Chiude e rimuove i device scollegati o sostituiti sullo stesso nodo event*
    for (auto it = devices_.begin(); it != devices_.end();) {
        bool keep = false;
        if (it->fd >= 0) {
            for (const auto& n : nodes) {
                if (n.path == it->path && n.rdev == it->rdev) {
                    pollfd pfd = {it->fd, 0, 0};
                    int pr = poll(&pfd, 1, 0);
                    if (pr >= 0 && (pfd.revents & (POLLERR | POLLHUP | POLLNVAL)) == 0) {
                        keep = true;
                    }
                    break;
                }
            }
        }
        if (!keep) {
            if (it->fd >= 0) {
                close(it->fd);
            }
            if (it->is_keyboard) {
                mod_shift_ = false;
                mod_ctrl_ = false;
                mod_alt_ = false;
            }
            it = devices_.erase(it);
            changed = true;
        } else {
            ++it;
        }
    }

    for (const auto& n : nodes) {
        bool already = false;
        for (const auto& d : devices_) {
            if (d.path == n.path && d.rdev == n.rdev) {
                already = true;
                break;
            }
        }
        if (!already && TryOpenDevice(n.path, n.rdev)) {
            changed = true;
        }
    }

    if (changed) {
        topology_changed_ = true;
    }
}

bool EvdevInput::TryOpenDevice(const std::string& path, uint64_t rdev) {
    int fd = open(path.c_str(), O_RDONLY | O_NONBLOCK | O_CLOEXEC);
    if (fd < 0) {
        return false;
    }

    unsigned long ev_bits[BitWordCount(EV_MAX + 1)] = {};
    unsigned long rel_bits[BitWordCount(REL_MAX + 1)] = {};
    unsigned long abs_bits[BitWordCount(ABS_MAX + 1)] = {};
    unsigned long key_bits[BitWordCount(KEY_MAX + 1)] = {};
    unsigned long prop_bits[BitWordCount(INPUT_PROP_MAX + 1)] = {};

    if (ioctl(fd, EVIOCGBIT(0, sizeof(ev_bits)), ev_bits) < 0) {
        close(fd);
        return false;
    }

    if (TestBit(ev_bits, EV_REL)) {
        ioctl(fd, EVIOCGBIT(EV_REL, sizeof(rel_bits)), rel_bits);
    }
    if (TestBit(ev_bits, EV_ABS)) {
        ioctl(fd, EVIOCGBIT(EV_ABS, sizeof(abs_bits)), abs_bits);
    }
    if (TestBit(ev_bits, EV_KEY)) {
        ioctl(fd, EVIOCGBIT(EV_KEY, sizeof(key_bits)), key_bits);
    }
    ioctl(fd, EVIOCGPROP(sizeof(prop_bits)), prop_bits);

    InputDevice dev;
    dev.fd = fd;
    dev.rdev = rdev;
    dev.path = path;
    char name_buf[128] = {};
    if (ioctl(fd, EVIOCGNAME(sizeof(name_buf) - 1), name_buf) >= 0) {
        dev.name = name_buf;
    }

    const bool has_rel_xy = TestBit(ev_bits, EV_REL) && TestBit(rel_bits, REL_X) && TestBit(rel_bits, REL_Y);
    const bool has_abs_xy = TestBit(ev_bits, EV_ABS) && TestBit(abs_bits, ABS_X) && TestBit(abs_bits, ABS_Y);
    const bool has_mt_xy = TestBit(ev_bits, EV_ABS) && TestBit(abs_bits, ABS_MT_POSITION_X) && TestBit(abs_bits, ABS_MT_POSITION_Y);
    const bool has_finger = TestBit(key_bits, BTN_TOOL_FINGER);
    const bool is_direct = TestBit(prop_bits, INPUT_PROP_DIRECT);
    const bool is_pointer_prop = TestBit(prop_bits, INPUT_PROP_POINTER);
    const bool has_mouse_btn = TestBit(key_bits, BTN_LEFT) || TestBit(key_bits, BTN_TOUCH);

    if (has_rel_xy) {
        dev.is_rel_mouse = true;
    }
    if (TestBit(rel_bits, REL_WHEEL_HI_RES)) {
        dev.has_wheel_hires = true;
    }

    if ((has_abs_xy || has_mt_xy) && (has_finger || is_pointer_prop) && !is_direct) {
        dev.is_touchpad = true;
    } else if (has_abs_xy && has_mouse_btn && !dev.is_rel_mouse) {
        dev.is_abs_direct = true;
    }

    if (TestBit(ev_bits, EV_KEY) && (TestBit(key_bits, KEY_ENTER) || TestBit(key_bits, KEY_A) || TestBit(key_bits, KEY_ESC))) {
        dev.is_keyboard = true;
    }

    if (!dev.is_rel_mouse && !dev.is_abs_direct && !dev.is_touchpad && !dev.is_keyboard) {
        close(fd);
        return false;
    }

    if (dev.is_abs_direct || dev.is_touchpad) {
        input_absinfo ai = {};
        if (has_abs_xy) {
            if (ioctl(fd, EVIOCGABS(ABS_X), &ai) == 0 && ai.maximum > ai.minimum) {
                dev.abs_x_min = ai.minimum;
                dev.abs_x_max = ai.maximum;
            }
            if (ioctl(fd, EVIOCGABS(ABS_Y), &ai) == 0 && ai.maximum > ai.minimum) {
                dev.abs_y_min = ai.minimum;
                dev.abs_y_max = ai.maximum;
            }
        }
        if (has_mt_xy) {
            dev.has_mt_pos = true;
            if (ioctl(fd, EVIOCGABS(ABS_MT_POSITION_X), &ai) == 0 && ai.maximum > ai.minimum) {
                dev.mt_x_min = ai.minimum;
                dev.mt_x_max = ai.maximum;
            }
            if (ioctl(fd, EVIOCGABS(ABS_MT_POSITION_Y), &ai) == 0 && ai.maximum > ai.minimum) {
                dev.mt_y_min = ai.minimum;
                dev.mt_y_max = ai.maximum;
            }
        }
    }

    devices_.push_back(std::move(dev));
    return true;
}

void EvdevInput::HandleKey(InputDevice& dev, uint16_t code, int32_t value, ImGuiIO& io) {
    const bool down = (value != 0);

    if (code == BTN_LEFT) {
        if (value != 2) io.AddMouseButtonEvent(0, down);
        return;
    }
    if (code == BTN_RIGHT) {
        if (value != 2) io.AddMouseButtonEvent(1, down);
        return;
    }
    if (code == BTN_MIDDLE) {
        if (value != 2) io.AddMouseButtonEvent(2, down);
        return;
    }
    if (code == BTN_TOUCH) {
        if (dev.is_abs_direct) {
            if (value != 2) io.AddMouseButtonEvent(0, down);
            return;
        }
        if (dev.is_touchpad && value != 2) {
            if (down) {
                if (!dev.finger_down) {
                    dev.finger_down = true;
                    dev.pad_has_prev = false;
                    dev.pad_travel = 0;
                    dev.pad_down_x = dev.pad_cur_x;
                    dev.pad_down_y = dev.pad_cur_y;
                    dev.pad_down_ms = NowMs();
                }
            } else {
                uint64_t dur = NowMs() - dev.pad_down_ms;
                int span = dev.has_mt_pos ? (dev.mt_x_max - dev.mt_x_min) : (dev.abs_x_max - dev.abs_x_min);
                int max_tap_travel = std::max(12, span / 35);
                if (dev.finger_down && !dev.two_finger_scroll && dur < 240 && dev.pad_travel <= max_tap_travel) {
                    io.AddMouseButtonEvent(0, true);
                    pending_tap_release_frames_ = 2;
                }
                dev.finger_down = false;
                dev.pad_has_prev = false;
            }
        }
        return;
    }
    if (code == BTN_TOOL_DOUBLETAP && dev.is_touchpad && value != 2) {
        dev.two_finger_scroll = down;
        dev.pad_has_prev = false;
        return;
    }
    if (code == BTN_TOOL_FINGER && dev.is_touchpad && value != 2) {
        if (down) {
            if (!dev.finger_down) {
                dev.finger_down = true;
                dev.pad_has_prev = false;
                dev.pad_travel = 0;
                dev.pad_down_x = dev.pad_cur_x;
                dev.pad_down_y = dev.pad_cur_y;
                dev.pad_down_ms = NowMs();
            }
        } else {
            dev.finger_down = false;
            dev.pad_has_prev = false;
        }
        return;
    }

    if (code == KEY_LEFTSHIFT || code == KEY_RIGHTSHIFT) mod_shift_ = down;
    if (code == KEY_LEFTCTRL || code == KEY_RIGHTCTRL) mod_ctrl_ = down;
    if (code == KEY_LEFTALT || code == KEY_RIGHTALT) mod_alt_ = down;

    io.AddKeyEvent(ImGuiMod_Shift, mod_shift_);
    io.AddKeyEvent(ImGuiMod_Ctrl, mod_ctrl_);
    io.AddKeyEvent(ImGuiMod_Alt, mod_alt_);

    if (code == KEY_F12 && value == 1) {
        f12_pressed_ = true;
    }

    if (value != 2) {
        ImGuiKey k = LinuxKeyToImGuiKey(code);
        if (k != ImGuiKey_None) {
            io.AddKeyEvent(k, down);
        }
    }

    if (down && !mod_ctrl_ && !mod_alt_) {
        char ch = LinuxKeyToAscii(code, mod_shift_);
        if (ch != 0) {
            io.AddInputCharacter(static_cast<unsigned int>(ch));
        }
    }
}

void EvdevInput::PollEvents(ImGuiIO& io) {
    uint64_t now = NowMs();
    if (now - last_scan_ms_ >= 1000) {
        ScanDevices();
        last_scan_ms_ = now;
    }

    if (pending_tap_release_frames_ > 0) {
        pending_tap_release_frames_--;
        if (pending_tap_release_frames_ == 0) {
            io.AddMouseButtonEvent(0, false);
        }
    }

    bool pos_changed = false;
    float wheel_v = 0.0f;
    float wheel_h = 0.0f;
    bool disconnected = false;

    for (auto& dev : devices_) {
        if (dev.fd < 0) continue;

        input_event evs[64];
        while (true) {
            ssize_t r = read(dev.fd, evs, sizeof(evs));
            if (r < 0) {
                if (errno == EAGAIN || errno == EWOULDBLOCK) {
                    break;
                }
                if (errno == ENODEV) {
                    close(dev.fd);
                    dev.fd = -1;
                    disconnected = true;
                }
                break;
            }
            size_t count = static_cast<size_t>(r) / sizeof(input_event);
            for (size_t i = 0; i < count; ++i) {
                const input_event& ev = evs[i];
                if (ev.type == EV_KEY) {
                    HandleKey(dev, ev.code, ev.value, io);
                } else if (ev.type == EV_REL) {
                    if (ev.code == REL_X) {
                        cursor_x_ += static_cast<float>(ev.value);
                        pos_changed = true;
                    } else if (ev.code == REL_Y) {
                        cursor_y_ += static_cast<float>(ev.value);
                        pos_changed = true;
                    } else if (ev.code == REL_WHEEL_HI_RES) {
                        wheel_v += static_cast<float>(ev.value) / 120.0f;
                    } else if (ev.code == REL_WHEEL && !dev.has_wheel_hires) {
                        wheel_v += static_cast<float>(ev.value);
                    } else if (ev.code == REL_HWHEEL) {
                        wheel_h += static_cast<float>(ev.value);
                    }
                } else if (ev.type == EV_ABS) {
                    if (dev.is_abs_direct) {
                        if (ev.code == ABS_X && dev.abs_x_max > dev.abs_x_min) {
                            cursor_x_ = static_cast<float>(ev.value - dev.abs_x_min) /
                                        static_cast<float>(dev.abs_x_max - dev.abs_x_min) *
                                        static_cast<float>(screen_w_ - 1);
                            pos_changed = true;
                        } else if (ev.code == ABS_Y && dev.abs_y_max > dev.abs_y_min) {
                            cursor_y_ = static_cast<float>(ev.value - dev.abs_y_min) /
                                        static_cast<float>(dev.abs_y_max - dev.abs_y_min) *
                                        static_cast<float>(screen_h_ - 1);
                            pos_changed = true;
                        }
                    } else if (dev.is_touchpad) {
                        if (ev.code == ABS_MT_SLOT) {
                            dev.cur_slot = ev.value;
                        } else if (ev.code == ABS_MT_TRACKING_ID && dev.cur_slot == 0) {
                            dev.slot0_track_id = ev.value;
                            if (ev.value < 0) {
                                dev.pad_has_prev = false;
                            }
                        }

                        bool is_x = dev.has_mt_pos ? (ev.code == ABS_MT_POSITION_X && dev.cur_slot == 0) : (ev.code == ABS_X);
                        bool is_y = dev.has_mt_pos ? (ev.code == ABS_MT_POSITION_Y && dev.cur_slot == 0) : (ev.code == ABS_Y);

                        if (is_x) {
                            dev.pad_cur_x = ev.value;
                        } else if (is_y) {
                            dev.pad_cur_y = ev.value;
                        }
                    }
                } else if (ev.type == EV_SYN && ev.code == SYN_REPORT && dev.is_touchpad) {
                    if (dev.finger_down) {
                        if (!dev.pad_has_prev) {
                            dev.pad_last_x = dev.pad_cur_x;
                            dev.pad_last_y = dev.pad_cur_y;
                            dev.pad_has_prev = true;
                        } else {
                            int dx = dev.pad_cur_x - dev.pad_last_x;
                            int dy = dev.pad_cur_y - dev.pad_last_y;
                            dev.pad_last_x = dev.pad_cur_x;
                            dev.pad_last_y = dev.pad_cur_y;
                            dev.pad_travel += std::abs(dx) + std::abs(dy);

                            int span_x = std::max(1, dev.has_mt_pos ? (dev.mt_x_max - dev.mt_x_min) : (dev.abs_x_max - dev.abs_x_min));
                            int span_y = std::max(1, dev.has_mt_pos ? (dev.mt_y_max - dev.mt_y_min) : (dev.abs_y_max - dev.abs_y_min));

                            if (dev.two_finger_scroll) {
                                float scroll_delta = -static_cast<float>(dy) / static_cast<float>(span_y) * 24.0f;
                                wheel_v += scroll_delta;
                            } else {
                                float scale_x = static_cast<float>(screen_w_) * 1.15f / static_cast<float>(span_x);
                                float scale_y = static_cast<float>(screen_h_) * 1.15f / static_cast<float>(span_y);
                                cursor_x_ += static_cast<float>(dx) * scale_x;
                                cursor_y_ += static_cast<float>(dy) * scale_y;
                                pos_changed = true;
                            }
                        }
                    }
                }
            }
        }
    }

    if (disconnected) {
        devices_.erase(std::remove_if(devices_.begin(), devices_.end(),
                                      [](const InputDevice& d) { return d.fd < 0; }),
                       devices_.end());
        topology_changed_ = true;
    }

    if (pos_changed) {
        cursor_x_ = std::clamp(cursor_x_, 0.0f, static_cast<float>(screen_w_ - 1));
        cursor_y_ = std::clamp(cursor_y_, 0.0f, static_cast<float>(screen_h_ - 1));
    }
    io.AddMousePosEvent(cursor_x_, cursor_y_);

    if (wheel_v != 0.0f || wheel_h != 0.0f) {
        io.AddMouseWheelEvent(wheel_h, wheel_v);
    }
}

bool EvdevInput::ConsumeF12Pressed() {
    bool v = f12_pressed_;
    f12_pressed_ = false;
    return v;
}

bool EvdevInput::ConsumeTopologyChanged() {
    bool v = topology_changed_;
    topology_changed_ = false;
    return v;
}

std::string EvdevInput::DeviceSummary() const {
    int mice = 0, pads = 0, kbds = 0;
    for (const auto& d : devices_) {
        if (d.is_rel_mouse || d.is_abs_direct) mice++;
        if (d.is_touchpad) pads++;
        if (d.is_keyboard) kbds++;
    }
    char buf[128];
    std::snprintf(buf, sizeof(buf), "Input evdev: %d mouse, %d touchpad, %d tastiere", mice, pads, kbds);
    return buf;
}
