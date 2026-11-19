#pragma once

#include <memory>
#include <string>
#include <system_error>
#include <variant>
#include <vector>

namespace migration {

struct ShadowVolume {
    std::wstring volume_guid_path;
    std::wstring shadow_device_path;
};

class SnapshotSet {
public:
    virtual ~SnapshotSet() = default;
    virtual const std::vector<ShadowVolume>& volumes() const noexcept = 0;

    // Close after all block readers have released the device paths.
    virtual std::error_code close() noexcept = 0;
};

using SnapshotResult = std::variant<std::unique_ptr<SnapshotSet>, std::error_code>;

// A successful request captures all input paths in one snapshot set.
class VssProvider {
public:
    virtual ~VssProvider() = default;
    virtual SnapshotResult create_set(const std::vector<std::wstring>& volume_guid_paths) = 0;
};

} // namespace migration
