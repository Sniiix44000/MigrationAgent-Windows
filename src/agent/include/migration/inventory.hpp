#pragma once

#include <string>
#include <system_error>
#include <variant>

namespace migration {

struct InventoryDocument {
    std::string json_utf8;
};

struct InventoryFailure {
    std::error_code native_error;
    std::string operation;
};

using InventoryResult = std::variant<InventoryDocument, InventoryFailure>;

// A future native backend returns the same inventory schema as PowerShell.
class InventoryProvider {
public:
    virtual ~InventoryProvider() = default;
    virtual InventoryResult collect() = 0;
};

} // namespace migration
