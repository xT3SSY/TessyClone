#include "engine_client.hpp"

#include <cerrno>
#include <cstdio>
#include <cstring>
#include <nlohmann/json.hpp>
#include <signal.h>
#include <sys/wait.h>
#include <unistd.h>

using json = nlohmann::json;

std::string DiskModel::DisplayLabel() const {
    std::string loc = pcie_address.empty() ? device_path : (device_path + " | " + pcie_address);
    return "[" + loc + "] " + model + " (" + total_formatted + " — " + table_type + " — " + bus_type + ")";
}

EngineClient::~EngineClient() {
    Stop();
}

bool EngineClient::Start(std::string& out_error) {
    int to_child[2] = {-1, -1};
    int from_child[2] = {-1, -1};
    if (pipe(to_child) != 0 || pipe(from_child) != 0) {
        out_error = std::string("pipe() fallito: ") + std::strerror(errno);
        return false;
    }

    pid_t pid = fork();
    if (pid < 0) {
        out_error = std::string("fork() fallito: ") + std::strerror(errno);
        close(to_child[0]);
        close(to_child[1]);
        close(from_child[0]);
        close(from_child[1]);
        return false;
    }

    if (pid == 0) {
        dup2(to_child[0], STDIN_FILENO);
        dup2(from_child[1], STDOUT_FILENO);
        close(to_child[0]);
        close(to_child[1]);
        close(from_child[0]);
        close(from_child[1]);

        const char* bin = "/usr/bin/tessyclone-engine";
        if (access(bin, X_OK) != 0) {
            bin = "./tessyclone-engine";
        }
        const char* argv[] = {bin, nullptr};
        execvp(bin, const_cast<char* const*>(argv));
        _exit(127);
    }

    close(to_child[0]);
    close(from_child[1]);
    child_pid_ = pid;
    write_fd_ = to_child[1];
    read_fd_ = from_child[0];
    running_ = true;

    reader_thread_ = std::thread(&EngineClient::ReaderLoop, this);
    return true;
}

void EngineClient::Stop() {
    if (write_fd_ >= 0) {
        SendJsonLine("{\"cmd\":\"quit\"}");
        close(write_fd_);
        write_fd_ = -1;
    }
    running_ = false;
    if (read_fd_ >= 0) {
        close(read_fd_);
        read_fd_ = -1;
    }
    if (reader_thread_.joinable()) {
        reader_thread_.join();
    }
    if (child_pid_ > 0) {
        int status = 0;
        if (waitpid(child_pid_, &status, WNOHANG) == 0) {
            kill(child_pid_, SIGTERM);
            waitpid(child_pid_, &status, 0);
        }
        child_pid_ = -1;
    }
}

void EngineClient::SendJsonLine(const std::string& json_line) {
    std::lock_guard<std::mutex> lock(write_mu_);
    if (write_fd_ < 0) {
        return;
    }
    std::string line = json_line + "\n";
    size_t sent = 0;
    while (sent < line.size()) {
        ssize_t w = write(write_fd_, line.data() + sent, line.size() - sent);
        if (w <= 0) {
            if (w < 0 && errno == EINTR) continue;
            break;
        }
        sent += static_cast<size_t>(w);
    }
}

void EngineClient::RequestScan() {
    SendJsonLine("{\"cmd\":\"scan\"}");
}

void EngineClient::RequestWipe(const std::vector<std::string>& targets) {
    json j;
    j["cmd"] = "wipe";
    j["targets"] = targets;
    SendJsonLine(j.dump());
}

void EngineClient::RequestClone(const std::string& source, const std::vector<std::string>& targets, const std::vector<std::string>& pre_logs, int max_batch_size) {
    json j;
    j["cmd"] = "clone";
    j["source"] = source;
    j["targets"] = targets;
    j["max_batch_size"] = max_batch_size;
    if (!pre_logs.empty()) {
        j["pre_logs"] = pre_logs;
    }
    SendJsonLine(j.dump());
}

void EngineClient::RequestCancel() {
    SendJsonLine("{\"cmd\":\"cancel\"}");
}

void EngineClient::RequestPowerOff() {
    SendJsonLine("{\"cmd\":\"poweroff\"}");
}

void EngineClient::RequestReboot() {
    SendJsonLine("{\"cmd\":\"reboot\"}");
}

bool EngineClient::PopEvent(EngineEvent& out_ev) {
    std::lock_guard<std::mutex> lock(queue_mu_);
    if (events_.empty()) {
        return false;
    }
    out_ev = std::move(events_.front());
    events_.pop();
    return true;
}

void EngineClient::ReaderLoop() {
    std::string buffer;
    char chunk[8192];

    while (running_) {
        ssize_t n = read(read_fd_, chunk, sizeof(chunk));
        if (n < 0) {
            if (errno == EINTR) continue;
            break;
        }
        if (n == 0) {
            break;
        }
        buffer.append(chunk, static_cast<size_t>(n));

        size_t pos = 0;
        while (true) {
            size_t nl = buffer.find('\n', pos);
            if (nl == std::string::npos) {
                buffer.erase(0, pos);
                break;
            }
            std::string line = buffer.substr(pos, nl - pos);
            pos = nl + 1;
            if (line.empty()) continue;

            try {
                auto j = json::parse(line);
                EngineEvent ev;
                ev.type = j.value("type", "");
                ev.bytes_copied = j.value("bytes_copied", uint64_t{0});
                ev.total_bytes = j.value("total_bytes", uint64_t{0});
                ev.speed_mbs = j.value("speed_mbs", 0.0);
                ev.percentage = j.value("percentage", 0.0);
                ev.elapsed_sec = j.value("elapsed_sec", 0.0);
                ev.eta_sec = j.value("eta_sec", 0.0);
                ev.phase_message = j.value("phase_message", "");
                ev.log_line = j.value("log_line", "");
                ev.op_name = j.value("op_name", "");
                ev.ok = j.value("ok", false);
                ev.error = j.value("error", "");

                if (j.contains("target_statuses") && j["target_statuses"].is_object()) {
                    for (auto& [k, v] : j["target_statuses"].items()) {
                        ev.target_statuses[k] = v.is_string() ? v.get<std::string>() : "";
                    }
                }

                if (j.contains("disks") && j["disks"].is_array()) {
                    for (const auto& jd : j["disks"]) {
                        DiskModel dm;
                        dm.name = jd.value("name", "");
                        dm.device_path = jd.value("device_path", "");
                        dm.model = jd.value("model", "");
                        dm.bus_type = jd.value("bus_type", "");
                        dm.pcie_address = jd.value("pcie_address", "");
                        dm.table_type = jd.value("table_type", "");
                        dm.total_bytes = jd.value("total_bytes", uint64_t{0});
                        dm.used_bytes = jd.value("used_bytes", uint64_t{0});
                        dm.has_usage = jd.value("has_usage", false);
                        dm.fill_ratio = jd.value("fill_ratio", 0.0);
                        dm.total_formatted = jd.value("total_formatted", "");
                        dm.used_formatted = jd.value("used_formatted", "");
                        dm.part_summary = jd.value("part_summary", "");

                        if (jd.contains("partitions") && jd["partitions"].is_array()) {
                            for (const auto& jp : jd["partitions"]) {
                                PartitionModel pm;
                                pm.number = jp.value("number", 0);
                                pm.device_path = jp.value("device_path", "");
                                pm.type_guid = jp.value("type_guid", "");
                                pm.name = jp.value("name", "");
                                pm.filesystem = jp.value("filesystem", "");
                                pm.label = jp.value("label", "");
                                pm.size_bytes = jp.value("size_bytes", uint64_t{0});
                                pm.used_bytes = jp.value("used_bytes", uint64_t{0});
                                dm.partitions.push_back(std::move(pm));
                            }
                        }
                        ev.disks.push_back(std::move(dm));
                    }
                }

                std::lock_guard<std::mutex> lock(queue_mu_);
                events_.push(std::move(ev));
            } catch (...) {
                // Ignora righe JSON malformate
            }
        }
    }

    if (running_) {
        EngineEvent ev;
        ev.type = "error";
        ev.error = "Motore backend tessyclone-engine terminato inaspettatamente.";
        std::lock_guard<std::mutex> lock(queue_mu_);
        events_.push(std::move(ev));
    }
}
