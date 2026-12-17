#pragma once

#include <atomic>
#include <cstdint>
#include <map>
#include <mutex>
#include <queue>
#include <string>
#include <thread>
#include <vector>

struct PartitionModel {
    int number = 0;
    std::string device_path;
    std::string type_guid;
    std::string name;
    std::string filesystem;
    std::string label;
    uint64_t size_bytes = 0;
    uint64_t used_bytes = 0;
};

struct DiskModel {
    std::string name;
    std::string device_path;
    std::string model;
    std::string bus_type;
    std::string pcie_address;
    std::string table_type;
    uint64_t total_bytes = 0;
    uint64_t used_bytes = 0;
    bool has_usage = false;
    double fill_ratio = 0.0;
    std::string total_formatted;
    std::string used_formatted;
    std::string part_summary;
    std::vector<PartitionModel> partitions;

    std::string DisplayLabel() const;
};

struct EngineEvent {
    std::string type; // "disks", "scan_done", "progress", "log", "done", "error"
    std::vector<DiskModel> disks;
    std::map<std::string, std::string> target_statuses;
    uint64_t bytes_copied = 0;
    uint64_t total_bytes = 0;
    double speed_mbs = 0.0;
    double percentage = 0.0;
    double elapsed_sec = 0.0;
    double eta_sec = 0.0;
    std::string phase_message;
    std::string log_line;
    std::string op_name;
    bool ok = false;
    std::string error;
};

class EngineClient {
public:
    EngineClient() = default;
    ~EngineClient();

    EngineClient(const EngineClient&) = delete;
    EngineClient& operator=(const EngineClient&) = delete;

    bool Start(std::string& out_error);
    void Stop();

    void RequestScan();
    void RequestWipe(const std::vector<std::string>& targets);
    void RequestClone(const std::string& source, const std::vector<std::string>& targets, const std::vector<std::string>& pre_logs = {}, int max_batch_size = 1);
    void RequestCancel();
    void RequestPowerOff();
    void RequestReboot();

    bool PopEvent(EngineEvent& out_ev);

private:
    void SendJsonLine(const std::string& json_line);
    void ReaderLoop();

    int child_pid_ = -1;
    int write_fd_ = -1;
    int read_fd_ = -1;
    std::thread reader_thread_;
    std::atomic<bool> running_{false};
    std::mutex write_mu_;
    std::mutex queue_mu_;
    std::queue<EngineEvent> events_;
};
